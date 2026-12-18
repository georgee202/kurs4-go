package main

import (
	"bytes"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"
)

const (
	incidentRule    = "Kurs4 Shell in Demo Container"
	podPath         = "/api/v1/namespaces/kurs4-demo/pods/incident-demo"
	statusLabel     = "security.kurs4/status"
	isolatableLabel = "security.kurs4/isolatable"
)

type event struct {
	Rule         string         `json:"rule"`
	Time         time.Time      `json:"time"`
	OutputFields map[string]any `json:"output_fields"`
}

type pod struct {
	Metadata struct {
		UID    string            `json:"uid"`
		Labels map[string]string `json:"labels"`
	} `json:"metadata"`
}

type responder struct {
	client       *http.Client
	apiURL       string
	webhookToken string
	tokenFile    string
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(logger)
	secret := os.Getenv("WEBHOOK_TOKEN")
	if len(secret) < 32 {
		slog.Error("WEBHOOK_TOKEN must contain at least 32 bytes")
		os.Exit(1)
	}
	ca, err := os.ReadFile("/var/run/secrets/kubernetes.io/serviceaccount/ca.crt")
	if err != nil {
		slog.Error("cannot read API CA", "error", err)
		os.Exit(1)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		slog.Error("invalid API CA")
		os.Exit(1)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	r := responder{
		client: &http.Client{Transport: transport, Timeout: 5 * time.Second},
		apiURL: "https://kubernetes.default.svc", webhookToken: secret,
		tokenFile: "/var/run/secrets/kubernetes.io/serviceaccount/token",
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("POST /events", r.handle)
	server := &http.Server{Addr: ":8080", Handler: mux, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10}
	slog.Info("incident responder ready", "target_namespace", "kurs4-demo", "target_pod", "incident-demo")
	if err := server.ListenAndServe(); err != nil {
		slog.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

func (r responder) handle(w http.ResponseWriter, req *http.Request) {
	if subtle.ConstantTimeCompare([]byte(req.Header.Get("X-Kurs4-Token")), []byte(r.webhookToken)) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	var alert event
	if err := json.NewDecoder(http.MaxBytesReader(w, req.Body, 1<<20)).Decode(&alert); err != nil {
		http.Error(w, "invalid event", http.StatusBadRequest)
		return
	}
	if alert.Rule != incidentRule || alert.OutputFields["k8s.ns.name"] != "kurs4-demo" ||
		alert.OutputFields["k8s.pod.name"] != "incident-demo" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	uid, _ := alert.OutputFields["k8s.pod.id"].(string)
	if uid == "" || uid == "<NA>" || time.Since(alert.Time) > 10*time.Minute || time.Until(alert.Time) > time.Minute {
		http.Error(w, "invalid or stale incident", http.StatusBadRequest)
		return
	}
	current, err := r.getPod()
	if err != nil {
		slog.Error("pod lookup failed", "error", err)
		http.Error(w, "pod lookup failed", http.StatusBadGateway)
		return
	}
	if current.Metadata.UID != uid || current.Metadata.Labels[isolatableLabel] != "true" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if current.Metadata.Labels[statusLabel] == "quarantined" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if current.Metadata.Labels[statusLabel] != "active" {
		http.Error(w, "unexpected pod status", http.StatusConflict)
		return
	}
	patch, _ := json.Marshal([]map[string]string{
		{"op": "test", "path": "/metadata/uid", "value": uid},
		{"op": "test", "path": "/metadata/labels/security.kurs4~1isolatable", "value": "true"},
		{"op": "test", "path": "/metadata/labels/security.kurs4~1status", "value": "active"},
		{"op": "replace", "path": "/metadata/labels/security.kurs4~1status", "value": "quarantined"},
	})
	resp, err := r.request(http.MethodPatch, patch)
	if err != nil {
		slog.Error("isolation failed", "error", err)
		http.Error(w, "isolation failed", http.StatusBadGateway)
		return
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// A simultaneous event may have completed the same action first.
		updated, lookupErr := r.getPod()
		if lookupErr == nil && updated.Metadata.UID == uid && updated.Metadata.Labels[statusLabel] == "quarantined" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		slog.Error("API rejected isolation", "status", resp.StatusCode)
		http.Error(w, "isolation failed", http.StatusBadGateway)
		return
	}
	slog.Info("pod quarantined", "namespace", "kurs4-demo", "pod", "incident-demo", "pod_uid", uid,
		"rule", alert.Rule, "event_time", alert.Time.UTC(), "reaction_ms", time.Since(alert.Time).Milliseconds())
	w.WriteHeader(http.StatusNoContent)
}

func (r responder) request(method string, body []byte) (*http.Response, error) {
	token, err := os.ReadFile(r.tokenFile)
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequest(method, r.apiURL+podPath, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	if method == http.MethodPatch {
		request.Header.Set("Content-Type", "application/json-patch+json")
	}
	return r.client.Do(request)
}

func (r responder) getPod() (pod, error) {
	var result pod
	resp, err := r.request(http.MethodGet, nil)
	if err != nil {
		return result, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return result, fmt.Errorf("API HTTP %d", resp.StatusCode)
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&result)
	return result, err
}
