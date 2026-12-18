package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

type Route struct {
	Prefix    string
	Upstreams []string
	GRPC      bool
}

type subjectKey struct{}

type Gateway struct {
	http.Handler
	Metrics http.Handler
}

func New(secret string, rate float64, burst int, routes []Route) (*Gateway, error) {
	if err := ValidateSecret(secret); err != nil {
		return nil, err
	}
	if rate <= 0 || math.IsNaN(rate) || math.IsInf(rate, 0) || burst <= 0 || len(routes) == 0 {
		return nil, fmt.Errorf("positive rate, burst and at least one route are required")
	}
	registry := prometheus.NewRegistry()
	registry.MustRegister(prometheus.NewGoCollector(), prometheus.NewProcessCollector(prometheus.ProcessCollectorOpts{}))
	requests := prometheus.NewCounterVec(prometheus.CounterOpts{Name: "gateway_requests_total", Help: "Requests by route and HTTP status."}, []string{"route", "code"})
	duration := prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "gateway_request_duration_seconds", Help: "Request latency by route."}, []string{"route"})
	inFlight := prometheus.NewGauge(prometheus.GaugeOpts{Name: "gateway_in_flight_requests", Help: "Currently active requests."})
	registry.MustRegister(requests, duration, inFlight)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, "ok")
	})
	limit := newLimiter(rate, burst)
	for _, route := range routes {
		if !strings.HasPrefix(route.Prefix, "/") || !strings.HasSuffix(route.Prefix, "/") || len(route.Upstreams) == 0 {
			return nil, fmt.Errorf("invalid route %q", route.Prefix)
		}
		proxies, err := makeProxies(route)
		if err != nil {
			return nil, err
		}
		var next atomic.Uint64
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			subject, err := authenticate(secret, r.Header.Get("Authorization"))
			if err != nil {
				w.Header().Set("WWW-Authenticate", "Bearer")
				writeJSON(w, http.StatusUnauthorized, "authentication required")
				return
			}
			if !limit.allow(subject, time.Now()) {
				w.Header().Set("Retry-After", "1")
				writeJSON(w, http.StatusTooManyRequests, "rate limit exceeded")
				return
			}
			index := (next.Add(1) - 1) % uint64(len(proxies))
			r = r.WithContext(context.WithValue(r.Context(), subjectKey{}, subject))
			proxies[index].ServeHTTP(w, r)
		})
		instrumented := promhttp.InstrumentHandlerInFlight(inFlight,
			promhttp.InstrumentHandlerDuration(duration.MustCurryWith(prometheus.Labels{"route": route.Prefix}),
				promhttp.InstrumentHandlerCounter(requests.MustCurryWith(prometheus.Labels{"route": route.Prefix}), handler)))
		mux.Handle(route.Prefix, instrumented)
	}
	return &Gateway{Handler: mux, Metrics: promhttp.HandlerFor(registry, promhttp.HandlerOpts{})}, nil
}

func makeProxies(route Route) ([]*httputil.ReverseProxy, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = 10 * time.Second
	transport.MaxIdleConnsPerHost = 64
	transport.Proxy = nil
	if route.GRPC {
		protocols := new(http.Protocols)
		protocols.SetHTTP2(true)
		protocols.SetUnencryptedHTTP2(true)
		transport.Protocols = protocols
	}
	var proxies []*httputil.ReverseProxy
	for _, raw := range route.Upstreams {
		target, err := url.Parse(strings.TrimSpace(raw))
		if err != nil || target.Host == "" || (target.Scheme != "http" && target.Scheme != "https") ||
			target.User != nil || target.RawQuery != "" || target.Fragment != "" || target.Path != "" {
			return nil, fmt.Errorf("invalid upstream for %s", route.Prefix)
		}
		proxies = append(proxies, &httputil.ReverseProxy{
			Transport: transport,
			Rewrite: func(req *httputil.ProxyRequest) {
				req.SetURL(target)
				req.SetXForwarded()
				req.Out.Header.Del("Authorization")
				req.Out.Header.Del("Cookie")
				req.Out.Header.Set("X-Authenticated-Subject", req.In.Context().Value(subjectKey{}).(string))
			},
			ErrorHandler: func(w http.ResponseWriter, r *http.Request, _ error) {
				slog.Warn("upstream unavailable", "route", route.Prefix, "method", r.Method)
				writeJSON(w, http.StatusBadGateway, "upstream unavailable")
			},
		})
	}
	return proxies, nil
}

func writeJSON(w http.ResponseWriter, code int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"message": message})
}
