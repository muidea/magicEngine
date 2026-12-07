package http

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestLoggerTraceSkipPathsOptionAndDefaultBehavior(t *testing.T) {
	origLogger := slog.Default()
	origTrace := enableTrace
	origThreshold := elapseThreshold
	defer func() {
		slog.SetDefault(origLogger)
		enableTrace = origTrace
		elapseThreshold = origThreshold
	}()

	var buf bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})))
	enableTrace = true
	elapseThreshold = 10 * time.Second

	var handlerSleep time.Duration
	router := NewRouteRegistry()
	for _, p := range []string{"/health/live", "/health/ready", "/metrics", "/metrics/json", "/api/v1/test"} {
		router.AddHandler(p, GET, func(_ context.Context, res http.ResponseWriter, _ *http.Request) {
			if handlerSleep > 0 {
				time.Sleep(handlerSleep)
			}
			res.WriteHeader(http.StatusOK)
		})
	}

	runReq := func(srv *httpServer, path string, sleep time.Duration) {
		handlerSleep = sleep
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
	}

	// Default server does not hardcode application/platform probe paths.
	defaultSrv := NewHTTPServer().(*httpServer)
	defaultSrv.Bind(router)
	runReq(defaultSrv, "/health/ready", 0)
	if !strings.Contains(buf.String(), "request started") || !strings.Contains(buf.String(), "request completed") {
		t.Fatalf("default server should log trace access for unregistered skip path: %s", buf.String())
	}

	// Configured skip paths suppress Info trace logs while keeping slow request warnings.
	buf.Reset()
	configuredSrv := NewHTTPServer(WithTraceSkipPaths("/health/live", "/health/ready", "/metrics", "/metrics/json")).(*httpServer)
	configuredSrv.Bind(router)
	runReq(configuredSrv, "/health/ready", 0)
	runReq(configuredSrv, "/health/live", 0)
	runReq(configuredSrv, "/metrics", 0)
	runReq(configuredSrv, "/metrics/json", 0)
	if strings.Contains(buf.String(), "request started") || strings.Contains(buf.String(), "request completed") {
		t.Fatalf("configured skip paths emitted trace access logs: %s", buf.String())
	}

	buf.Reset()
	runReq(configuredSrv, "/api/v1/test", 0)
	out := buf.String()
	if !strings.Contains(out, "request started") || !strings.Contains(out, "request completed") {
		t.Fatalf("normal path did not emit trace access logs: %s", out)
	}

	buf.Reset()
	elapseThreshold = time.Millisecond
	runReq(configuredSrv, "/health/ready", 5*time.Millisecond)
	out = buf.String()
	if strings.Contains(out, "request started") || strings.Contains(out, "request completed") {
		t.Fatalf("slow skip path should not emit trace info logs: %s", out)
	}
	if !strings.Contains(out, "slow request") {
		t.Fatalf("slow skip path did not emit slow request warning: %s", out)
	}
}
