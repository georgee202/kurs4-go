package gateway

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
)

const testSecret = "unit-test-key-for-gateway-0123456789"

func TestGatewayHTTP(t *testing.T) {
	backend := func(instance string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.Header.Get("Authorization") != "" || req.Header.Get("X-Authenticated-Subject") != "student" {
				t.Error("authentication credentials or subject forwarded incorrectly")
			}
			fmt.Fprint(w, instance)
		}))
	}
	a, b := backend("a"), backend("b")
	defer a.Close()
	defer b.Close()
	app, err := New(testSecret, 0.001, 2, []Route{{Prefix: "/api/orders/", Upstreams: []string{a.URL, b.URL}}})
	if err != nil {
		t.Fatal(err)
	}
	token, err := IssueToken(testSecret, "student", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		token  string
		status int
		body   string
	}{
		{"", 401, "authentication required"},
		{token + "x", 401, "authentication required"},
		{token, 200, "a"}, {token, 200, "b"}, {token, 429, "rate limit"},
	} {
		r := httptest.NewRequest("GET", "/api/orders/", nil)
		r.Header.Set("Authorization", "Bearer "+test.token)
		r.Header.Set("X-Authenticated-Subject", "forged")
		w := httptest.NewRecorder()
		app.ServeHTTP(w, r)
		if w.Code != test.status || !strings.Contains(w.Body.String(), test.body) {
			t.Fatalf("got status %d and body %q, want %d and %q", w.Code, w.Body, test.status, test.body)
		}
	}
	w := httptest.NewRecorder()
	app.Metrics.ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	if !strings.Contains(w.Body.String(), `gateway_requests_total{code="429",route="/api/orders/"} 1`) {
		t.Fatal("rate limit metric missing")
	}
}

func TestGatewayGRPC(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	backend := grpc.NewServer()
	service := health.NewServer()
	service.SetServingStatus("", healthpb.HealthCheckResponse_SERVING)
	healthpb.RegisterHealthServer(backend, service)
	go func() { _ = backend.Serve(listener) }()
	defer backend.Stop()
	app, err := New(testSecret, 10, 10, []Route{{Prefix: "/grpc.health.v1.Health/", Upstreams: []string{"http://" + listener.Addr().String()}, GRPC: true}})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(app)
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)
	server.Config.Protocols = protocols
	server.Start()
	defer server.Close()
	conn, err := grpc.NewClient(strings.TrimPrefix(server.URL, "http://"), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	token, err := IssueToken(testSecret, "student", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client := healthpb.NewHealthClient(conn)
	if _, err := client.Check(ctx, &healthpb.HealthCheckRequest{}); err == nil {
		t.Fatal("unauthenticated gRPC request succeeded")
	}
	ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+token)
	result, err := client.Check(ctx, &healthpb.HealthCheckRequest{})
	if err != nil || result.GetStatus() != healthpb.HealthCheckResponse_SERVING {
		t.Fatalf("gRPC health: %v, %v", result, err)
	}
	stream, err := client.Watch(ctx, &healthpb.HealthCheckRequest{})
	if err != nil {
		t.Fatal(err)
	}
	message, err := stream.Recv()
	if err != nil && err != io.EOF {
		t.Fatal(err)
	}
	if message.GetStatus() != healthpb.HealthCheckResponse_SERVING {
		t.Fatal("gRPC stream did not deliver health status")
	}
}
