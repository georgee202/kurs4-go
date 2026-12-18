package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"kurs4/gateway/internal/gateway"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	mode := "serve"
	if len(os.Args) > 1 {
		mode = os.Args[1]
	}
	secret := os.Getenv("GATEWAY_JWT_SECRET")
	switch mode {
	case "token":
		if len(os.Args) != 3 {
			return errors.New("usage: gateway token SUBJECT")
		}
		token, err := gateway.IssueToken(secret, os.Args[2], 30*time.Minute)
		if err != nil {
			return err
		}
		fmt.Println(token)
		return nil
	case "backend":
		return serveBackend(env("ADDR", "127.0.0.1:8081"), env("INSTANCE", "backend"))
	case "grpc-backend":
		listener, err := net.Listen("tcp", env("ADDR", "127.0.0.1:9091"))
		if err != nil {
			return err
		}
		return healthServer().Serve(listener)
	case "grpc-check":
		token := os.Getenv("GATEWAY_TOKEN")
		if token == "" {
			return errors.New("set GATEWAY_TOKEN to the demo bearer token")
		}
		conn, err := grpc.NewClient("127.0.0.1:8085", grpc.WithTransportCredentials(insecure.NewCredentials()))
		if err != nil {
			return err
		}
		defer conn.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+token)
		result, err := healthpb.NewHealthClient(conn).Check(ctx, &healthpb.HealthCheckRequest{})
		if err != nil {
			return err
		}
		fmt.Printf("gRPC health: %s\n", result.GetStatus())
		return nil
	case "demo":
		if secret == "" {
			var key [32]byte
			if _, err := rand.Read(key[:]); err != nil {
				return err
			}
			secret = hex.EncodeToString(key[:])
		}
		return demo(secret)
	case "serve":
		return serveGateway(secret, configuredRoutes())
	default:
		return errors.New("usage: gateway [serve|demo|backend|grpc-backend|grpc-check|token SUBJECT]")
	}
}

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func configuredRoutes() []gateway.Route {
	var routes []gateway.Route
	for _, entry := range []struct {
		prefix, variable string
		grpc             bool
	}{
		{"/api/orders/", "ORDERS_URLS", false},
		{"/api/products/", "PRODUCTS_URLS", false},
		{"/grpc.health.v1.Health/", "GRPC_URLS", true},
	} {
		if value := os.Getenv(entry.variable); value != "" {
			routes = append(routes, gateway.Route{Prefix: entry.prefix, Upstreams: strings.Split(value, ","), GRPC: entry.grpc})
		}
	}
	return routes
}

func serveGateway(secret string, routes []gateway.Route) error {
	rate, err := strconv.ParseFloat(env("RATE_PER_SECOND", "5"), 64)
	if err != nil {
		return err
	}
	burst, err := strconv.Atoi(env("RATE_BURST", "10"))
	if err != nil {
		return err
	}
	app, err := gateway.New(secret, rate, burst, routes)
	if err != nil {
		return err
	}
	server := newHTTPServer(env("ADDR", "127.0.0.1:8085"), app)
	metrics := newHTTPServer(env("METRICS_ADDR", "127.0.0.1:9090"), app.Metrics)
	metricsListener, err := net.Listen("tcp", metrics.Addr)
	if err != nil {
		return err
	}
	defer metricsListener.Close()
	listener, err := net.Listen("tcp", server.Addr)
	if err != nil {
		return err
	}
	defer listener.Close()
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	go func() {
		if err := metrics.Serve(metricsListener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Print(err)
			cancel()
		}
	}()
	go func() {
		<-ctx.Done()
		shutdown, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		_ = server.Shutdown(shutdown)
		_ = metrics.Shutdown(shutdown)
	}()
	log.Printf("Gateway listening on %s; metrics on %s", server.Addr, metrics.Addr)
	cert, key := os.Getenv("TLS_CERT"), os.Getenv("TLS_KEY")
	if cert != "" || key != "" {
		err = server.ServeTLS(listener, cert, key)
	} else {
		err = server.Serve(listener)
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func newHTTPServer(addr string, handler http.Handler) *http.Server {
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetHTTP2(true)
	protocols.SetUnencryptedHTTP2(true)
	return &http.Server{Addr: addr, Handler: handler, Protocols: protocols,
		ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 64 << 10}
}

func backendHandler(instance string) http.Handler {
	mux := http.NewServeMux()
	for _, path := range []string{"/api/orders/", "/api/products/"} {
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{
				"service": strings.Split(r.URL.Path, "/")[2], "instance": instance,
				"subject": r.Header.Get("X-Authenticated-Subject"), "protocol": r.Proto,
			})
		})
	}
	return mux
}

func serveBackend(addr, instance string) error {
	return newHTTPServer(addr, backendHandler(instance)).ListenAndServe()
}

func healthServer() *grpc.Server {
	server := grpc.NewServer()
	service := health.NewServer()
	service.SetServingStatus("", healthpb.HealthCheckResponse_SERVING)
	healthpb.RegisterHealthServer(server, service)
	return server
}

func demo(secret string) error {
	if err := gateway.ValidateSecret(secret); err != nil {
		return err
	}
	var addresses []string
	for _, instance := range []string{"backend-a", "backend-b"} {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return err
		}
		defer listener.Close()
		server := newHTTPServer(listener.Addr().String(), backendHandler(instance))
		defer server.Close()
		addresses = append(addresses, "http://"+listener.Addr().String())
		go func() { _ = server.Serve(listener) }()
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer listener.Close()
	grpcServer := healthServer()
	defer grpcServer.Stop()
	go func() { _ = grpcServer.Serve(listener) }()
	routes := []gateway.Route{
		{Prefix: "/api/orders/", Upstreams: addresses},
		{Prefix: "/api/products/", Upstreams: addresses},
		{Prefix: "/grpc.health.v1.Health/", Upstreams: []string{"http://" + listener.Addr().String()}, GRPC: true},
	}
	token, err := gateway.IssueToken(secret, "student", 30*time.Minute)
	if err != nil {
		return err
	}
	fmt.Printf("Local demo token (30 minutes):\n%s\n", token)
	return serveGateway(secret, routes)
}
