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

func TestLoggerSkipsTraceForOperationalProbePaths(t *testing.T) {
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

	mw := &logger{}
	runReq := func(path string, sleep time.Duration) {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		rw := NewResponseWriter(rec)
		rctx := NewRequestContext([]MiddleWareHandleFunc{
			mw.MiddleWareHandle,
			func(_ RequestContext, res http.ResponseWriter, _ *http.Request) {
				if sleep > 0 {
					time.Sleep(sleep)
				}
				res.WriteHeader(http.StatusOK)
			},
		}, nil, context.Background(), rw, req)
		rctx.Run()
	}

	runReq("/health/ready", 0)
	runReq("/health/live", 0)
	runReq("/metrics", 0)
	runReq("/metrics/json", 0)
	if strings.Contains(buf.String(), "request started") || strings.Contains(buf.String(), "request completed") {
		t.Fatalf("probe paths emitted trace access logs: %s", buf.String())
	}

	buf.Reset()
	runReq("/api/v1/test", 0)
	out := buf.String()
	if !strings.Contains(out, "request started") || !strings.Contains(out, "request completed") {
		t.Fatalf("normal path did not emit trace access logs: %s", out)
	}

	buf.Reset()
	elapseThreshold = time.Millisecond
	runReq("/health/ready", 5*time.Millisecond)
	out = buf.String()
	if strings.Contains(out, "request started") || strings.Contains(out, "request completed") {
		t.Fatalf("slow probe path should not emit trace info logs: %s", out)
	}
	if !strings.Contains(out, "slow request") {
		t.Fatalf("slow probe path did not emit slow request warning: %s", out)
	}
}
