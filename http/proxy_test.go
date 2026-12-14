package http

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (s roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return s(req)
}

func TestCreateProxyRouteCachesProxyAndRewritesDynamicPath(t *testing.T) {
	route := CreateProxyRoute("/demo/:id", http.MethodGet, "https://backend.example/target/:id?fixed=1", true)
	proxyRoutePtr, ok := route.(*proxyRoute)
	if !ok {
		t.Fatalf("route type = %T, want *proxyRoute", route)
	}
	if proxyRoutePtr.proxy == nil {
		t.Fatal("expected proxy to be prebuilt at route creation")
	}

	req, err := http.NewRequest(http.MethodGet, "http://example.com/demo/42?runtime=2&runtime=3", nil)
	if err != nil {
		t.Fatalf("http.NewRequest failed: %v", err)
	}
	req.Header.Set(DynamicTag, ":id")
	req.Header.Set(DynamicValue, "42")

	proxyRoutePtr.proxy.Director(req)

	if req.URL.Scheme != "https" {
		t.Fatalf("scheme = %q, want %q", req.URL.Scheme, "https")
	}
	if req.URL.Host != "backend.example" {
		t.Fatalf("host = %q, want %q", req.URL.Host, "backend.example")
	}
	if req.URL.Path != "/target/42" {
		t.Fatalf("path = %q, want %q", req.URL.Path, "/target/42")
	}
	if got := req.URL.Query()["runtime"]; len(got) != 2 || got[0] != "2" || got[1] != "3" {
		t.Fatalf("runtime query = %#v, want repeated values preserved", got)
	}
}

func TestCreateProxyRouteWithoutRewritePreservesRequestPath(t *testing.T) {
	route := CreateProxyRoute("/demo/:id", http.MethodGet, "https://backend.example/base/:id?fixed=1", false)
	proxyRoutePtr := route.(*proxyRoute)
	req := httptest.NewRequest(http.MethodGet, "http://example.com/demo/42?runtime=2&runtime=3", nil)
	req.Header.Set(DynamicTag, ":id")
	req.Header.Set(DynamicValue, "42")

	proxyRoutePtr.proxy.Director(req)

	if req.URL.Path != "/base/42/demo/42" {
		t.Fatalf("path = %q, want target base path joined with request path", req.URL.Path)
	}
	if got := req.URL.Query()["runtime"]; len(got) != 2 || got[0] != "2" || got[1] != "3" {
		t.Fatalf("runtime query = %#v, want repeated values preserved", got)
	}
}

func TestProxyRouteBackendFailureReturnsBadGateway(t *testing.T) {
	route := CreateProxyRoute("/proxy", http.MethodGet, "https://backend.example/target", true).(*proxyRoute)
	route.proxy.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("backend secret")
	})
	res := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "http://example.com/proxy", nil)

	route.proxyFun(req.Context(), res, req)

	if res.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want %d", res.Code, http.StatusBadGateway)
	}
	if strings.Contains(res.Body.String(), "backend secret") {
		t.Fatalf("response exposed backend error: %q", res.Body.String())
	}
}

func TestProxyRouteConcurrentRequests(t *testing.T) {
	route := CreateProxyRoute("/proxy", http.MethodGet, "https://backend.example/target", true).(*proxyRoute)
	route.proxy.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("unavailable")
	})

	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "http://example.com/proxy", nil)
			route.proxyFun(req.Context(), res, req)
		}()
	}
	wg.Wait()
}

func TestProxyHTTPForwardsRequestToDynamicTarget(t *testing.T) {
	var (
		gotMethod string
		gotPath   string
		gotQuery  string
		gotBody   string
	)
	oldTransport := http.DefaultTransport
	http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(req.Body)
		gotMethod = req.Method
		gotPath = req.URL.Path
		gotQuery = req.URL.RawQuery
		gotBody = string(body)
		return &http.Response{
			StatusCode: http.StatusAccepted,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader("proxied")),
		}, nil
	})
	defer func() {
		http.DefaultTransport = oldTransport
	}()

	req := httptest.NewRequest(http.MethodPost, "http://example.com/gateway?runtime=2", strings.NewReader("payload"))
	req.Header.Set("Content-Type", "text/plain")
	res := httptest.NewRecorder()

	err := ProxyHTTP(res, req, "https://backend.example/target?fixed=1", nil)
	if err != nil {
		t.Fatalf("ProxyHTTP failed: %v", err)
	}

	if gotMethod != http.MethodPost {
		t.Fatalf("method = %q, want %q", gotMethod, http.MethodPost)
	}
	if gotPath != "/target" {
		t.Fatalf("path = %q, want %q", gotPath, "/target")
	}
	if gotQuery != "fixed=1&runtime=2" && gotQuery != "runtime=2&fixed=1" {
		t.Fatalf("query = %q, want merged fixed/runtime params", gotQuery)
	}
	if gotBody != "payload" {
		t.Fatalf("body = %q, want %q", gotBody, "payload")
	}
	if res.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want %d", res.Code, http.StatusAccepted)
	}
	if res.Body.String() != "proxied" {
		t.Fatalf("response = %q, want %q", res.Body.String(), "proxied")
	}
}

func TestProxyHTTPRejectsIllegalTarget(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "http://example.com/gateway", nil)
	res := httptest.NewRecorder()

	err := ProxyHTTP(res, req, "://bad-target", nil)
	if err == nil {
		t.Fatal("expected parse error")
	}
}

func TestSharedProxyTransportHasHighIdlePerHostLimit(t *testing.T) {
	if defaultProxyTransport == nil || defaultProxyTransport.MaxIdleConnsPerHost < 64 || defaultProxyTransport.MaxIdleConns < 256 {
		t.Fatalf("unexpected defaultProxyTransport limits: %+v", defaultProxyTransport)
	}
	route := CreateProxyRoute("/proxy", http.MethodGet, "https://backend.example/target", true).(*proxyRoute)
	if route.proxy == nil || route.proxy.Transport != defaultProxyTransport {
		t.Fatalf("expected CreateProxyRoute to attach defaultProxyTransport, got %T", route.proxy.Transport)
	}
	if route.proxy.BufferPool != proxyBufferPool {
		t.Fatalf("expected CreateProxyRoute to attach proxyBufferPool, got %T", route.proxy.BufferPool)
	}
}

func TestApplyProxyTargetQueryFastPathsAndBufferPool(t *testing.T) {
	buf := proxyBufferPool.Get()
	if len(buf) != proxyCopyBufferSize {
		t.Fatalf("buffer len = %d, want %d", len(buf), proxyCopyBufferSize)
	}
	proxyBufferPool.Put(buf)
	proxyBufferPool.Put(make([]byte, 16)) // undersized buffer must be ignored safely

	reqWithQuery := httptest.NewRequest(http.MethodGet, "http://example.com/proxy?runtime=2&shared=req", nil)
	reqWithoutQuery := httptest.NewRequest(http.MethodGet, "http://example.com/proxy", nil)

	routeNoTargetQuery := CreateProxyRoute("/proxy", http.MethodGet, "https://backend.example/target", true).(*proxyRoute)
	if got := routeNoTargetQuery.applyTarget(reqWithQuery).RawQuery; got != "runtime=2&shared=req" {
		t.Fatalf("target-empty raw query = %q, want %q", got, "runtime=2&shared=req")
	}
	if got := routeNoTargetQuery.applyTarget(reqWithoutQuery).RawQuery; got != "" {
		t.Fatalf("both-empty raw query = %q, want empty", got)
	}

	routeWithTargetQuery := CreateProxyRoute("/proxy", http.MethodGet, "https://backend.example/target?fixed=1&shared=tgt", true).(*proxyRoute)
	if got := routeWithTargetQuery.applyTarget(reqWithoutQuery).RawQuery; got != "fixed=1&shared=tgt" {
		t.Fatalf("req-empty raw query = %q, want %q", got, "fixed=1&shared=tgt")
	}
	merged := routeWithTargetQuery.applyTarget(reqWithQuery).Query()
	if merged.Get("fixed") != "1" || merged.Get("runtime") != "2" || merged.Get("shared") != "req" {
		t.Fatalf("merged query = %v, want request param override", merged)
	}
}
