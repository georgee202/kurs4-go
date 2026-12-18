package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestResponderOnlyQuarantinesDesignatedPod(t *testing.T) {
	const expectedUID = "demo-test-uid"
	const token = "0123456789abcdef0123456789abcdef"
	state := "active"
	patches := 0
	var mu sync.Mutex
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if req.URL.Path != podPath || req.Header.Get("Authorization") != "Bearer api-token" {
			t.Error("incorrect API request")
			http.Error(w, "forbidden", 403)
			return
		}
		if req.Method == http.MethodPatch {
			var ops []map[string]string
			if err := json.NewDecoder(req.Body).Decode(&ops); err != nil || len(ops) != 4 || ops[3]["value"] != "quarantined" {
				t.Error("incorrect patch")
				http.Error(w, "bad patch", 400)
				return
			}
			state = "quarantined"
			patches++
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"metadata": map[string]any{"uid": expectedUID, "labels": map[string]string{isolatableLabel: "true", statusLabel: state}}})
	}))
	defer api.Close()
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte("api-token"), 0600); err != nil {
		t.Fatal(err)
	}
	r := responder{client: api.Client(), apiURL: api.URL, webhookToken: token, tokenFile: file}
	for _, test := range []struct {
		header, rule, uid string
		code, patches     int
	}{
		{"", incidentRule, expectedUID, 401, 0},
		{token, "Other rule", expectedUID, 204, 0},
		{token, incidentRule, "incorrect-uid", 204, 0},
		{token, incidentRule, expectedUID, 204, 1},
		{token, incidentRule, expectedUID, 204, 1},
	} {
		body, _ := json.Marshal(event{Rule: test.rule, Time: time.Now(), OutputFields: map[string]any{"k8s.ns.name": "kurs4-demo", "k8s.pod.name": "incident-demo", "k8s.pod.id": test.uid}})
		req := httptest.NewRequest(http.MethodPost, "/events", bytes.NewReader(body))
		req.Header.Set("X-Kurs4-Token", test.header)
		w := httptest.NewRecorder()
		r.handle(w, req)
		mu.Lock()
		count := patches
		mu.Unlock()
		if w.Code != test.code || count != test.patches {
			t.Fatalf("got status %d and %d patches; want %d and %d", w.Code, count, test.code, test.patches)
		}
	}
}
