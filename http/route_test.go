package http

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestRouteRegistry_AddRoute(t *testing.T) {
	registry := NewRouteRegistry()

	route := CreateRoute("/test", GET, func(ctx context.Context, w http.ResponseWriter, r *http.Request) {})
	registry.AddRoute(route)

	if !registry.ExistRoute(route) {
		t.Error("expected route to exist")
	}
}

func TestRouteRegistry_RemoveRoute(t *testing.T) {
	registry := NewRouteRegistry()

	route := CreateRoute("/test", GET, func(ctx context.Context, w http.ResponseWriter, r *http.Request) {})
	registry.AddRoute(route)
	registry.RemoveRoute(route)

	if registry.ExistRoute(route) {
		t.Error("expected route to be removed")
	}
}

func TestRouteRegistry_RemoveMissingRoutePreservesMethodRoutes(t *testing.T) {
	registry := NewRouteRegistry()
	first := CreateRoute("/first", GET, func(context.Context, http.ResponseWriter, *http.Request) {})
	second := CreateRoute("/second", GET, func(context.Context, http.ResponseWriter, *http.Request) {})
	registry.AddRoute(first)
	registry.AddRoute(second)

	registry.RemoveHandler("/missing", GET)

	if !registry.ExistRoute(first) || !registry.ExistRoute(second) {
		t.Fatal("removing a missing route removed existing routes")
	}
}

func TestRouteRegistry_ApiVersionConcurrentAccess(t *testing.T) {
	registry := NewRouteRegistry()
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			registry.SetApiVersion("v1")
		}()
		go func() {
			defer wg.Done()
			_ = registry.GetApiVersion()
		}()
	}
	wg.Wait()
}

func TestRouteRegistry_AddHandler(t *testing.T) {
	registry := NewRouteRegistry()

	handler := func(ctx context.Context, w http.ResponseWriter, r *http.Request) {}
	registry.AddHandler("/api/test", GET, handler)

	if !registry.ExistHandler("/api/test", GET) {
		t.Error("expected handler to exist")
	}
}

func TestRouteRegistry_ApiVersion(t *testing.T) {
	registry := NewRouteRegistry()

	registry.SetApiVersion("v1")
	if registry.GetApiVersion() != "v1" {
		t.Errorf("expected v1, got %s", registry.GetApiVersion())
	}

	registry.SetApiVersion("v2")
	if registry.GetApiVersion() != "v2" {
		t.Errorf("expected v2, got %s", registry.GetApiVersion())
	}
}

func TestRouteRegistry_MultipleMethods(t *testing.T) {
	registry := NewRouteRegistry()

	getRoute := CreateRoute("/test", GET, func(ctx context.Context, w http.ResponseWriter, r *http.Request) {})
	postRoute := CreateRoute("/test", POST, func(ctx context.Context, w http.ResponseWriter, r *http.Request) {})

	registry.AddRoute(getRoute)
	registry.AddRoute(postRoute)

	if !registry.ExistHandler("/test", GET) {
		t.Error("expected GET route to exist")
	}
	if !registry.ExistHandler("/test", POST) {
		t.Error("expected POST route to exist")
	}
}

func TestRouteRegistry_Handle(t *testing.T) {
	registry := NewRouteRegistry()

	handlerCalled := false
	handler := func(ctx context.Context, w http.ResponseWriter, r *http.Request) {
		handlerCalled = true
	}
	registry.AddHandler("/test", GET, handler)

	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	w := httptest.NewRecorder()

	registry.Handle(context.Background(), NewResponseWriter(w), req)

	if !handlerCalled {
		t.Error("expected handler to be called")
	}
}

func TestPatternFilter_SimplePath(t *testing.T) {
	filter := NewPatternFilter("/api/v1/users")

	tests := []struct {
		path     string
		expected bool
	}{
		{"/api/v1/users", true},
		{"/api/v1/users/", true},
		{"/api/v1/users/123", false},
		{"/api/v2/users", false},
	}

	for _, tt := range tests {
		result := filter.Match(tt.path)
		if result != tt.expected {
			t.Errorf("expected %v for path %s, got %v", tt.expected, tt.path, result)
		}
	}
}

func TestPatternFilter_Wildcard(t *testing.T) {
	filter := NewPatternFilter("/api/v1/**")

	tests := []struct {
		path     string
		expected bool
	}{
		{"/api/v1/", true},
		{"/api/v1/users", true},
		{"/api/v1/users/123", true},
		{"/api/v1/users/123/profile", true},
		{"/api/v2/users", false},
	}

	for _, tt := range tests {
		result := filter.Match(tt.path)
		if result != tt.expected {
			t.Errorf("expected %v for path %s, got %v", tt.expected, tt.path, result)
		}
	}
}

func TestPatternFilter_Param(t *testing.T) {
	filter := NewPatternFilter("/api/users/:id")

	tests := []struct {
		path     string
		expected bool
	}{
		{"/api/users/123", true},
		{"/api/users/abc", true},
		{"/api/users/", false},
		{"/api/users", false},
	}

	for _, tt := range tests {
		result := filter.Match(tt.path)
		if result != tt.expected {
			t.Errorf("expected %v for path %s, got %v", tt.expected, tt.path, result)
		}
	}
}

func TestRouteRegistry_StaticExactLookupAndTrailingSlash(t *testing.T) {
	registry := NewRouteRegistry()
	var called string
	registry.AddHandler("/api/v1/apps/entity/value/filter", GET, func(_ context.Context, w http.ResponseWriter, _ *http.Request) {
		called = "no-slash"
		w.WriteHeader(http.StatusOK)
	})
	registry.AddHandler("/api/v1/namespace/ingress/verify/", GET, func(_ context.Context, w http.ResponseWriter, _ *http.Request) {
		called = "with-slash"
		w.WriteHeader(http.StatusNoContent)
	})

	for _, tc := range []struct {
		path   string
		status int
		want   string
	}{
		{"/api/v1/apps/entity/value/filter", http.StatusOK, "no-slash"},
		{"/api/v1/apps/entity/value/filter/", http.StatusOK, "no-slash"},
		{"/api/v1/namespace/ingress/verify/", http.StatusNoContent, "with-slash"},
		{"/api/v1/namespace/ingress/verify", http.StatusNotFound, ""},
	} {
		called = ""
		req := httptest.NewRequest("get", tc.path, nil)
		w := httptest.NewRecorder()
		registry.Handle(context.Background(), NewResponseWriter(w), req)
		if w.Code != tc.status || called != tc.want {
			t.Fatalf("path %s: got status=%d called=%q, want status=%d called=%q", tc.path, w.Code, called, tc.status, tc.want)
		}
	}
}

func TestRouteRegistry_WildcardBeforeStaticPreservesPrecedence(t *testing.T) {
	registry := NewRouteRegistry()
	var winner string
	registry.AddHandler("/api/v1/apps/:app", GET, func(_ context.Context, w http.ResponseWriter, _ *http.Request) {
		winner = "param"
		w.WriteHeader(http.StatusOK)
	})
	registry.AddHandler("/api/v1/apps/status", GET, func(_ context.Context, w http.ResponseWriter, _ *http.Request) {
		winner = "static"
		w.WriteHeader(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/apps/status", nil)
	w := httptest.NewRecorder()
	registry.Handle(context.Background(), NewResponseWriter(w), req)
	if winner != "param" {
		t.Fatalf("got %q winner, want param precedence", winner)
	}

	reqSlash := httptest.NewRequest(http.MethodGet, "/api/v1/apps/status/", nil)
	wSlash := httptest.NewRecorder()
	registry.Handle(context.Background(), NewResponseWriter(wSlash), reqSlash)
	if winner != "param" {
		t.Fatalf("got %q winner for trailing slash, want param precedence", winner)
	}

	registry.AddHandler("/api/v1/apps/status/detail", GET, func(_ context.Context, w http.ResponseWriter, _ *http.Request) {
		winner = "detail-static"
		w.WriteHeader(http.StatusOK)
	})
	wDetail := httptest.NewRecorder()
	registry.Handle(context.Background(), NewResponseWriter(wDetail), httptest.NewRequest(http.MethodGet, "/api/v1/apps/status/detail", nil))
	if winner != "detail-static" {
		t.Fatalf("got %q winner for static detail, want detail-static", winner)
	}
}

func TestRouteRegistry_DynamicRemoveAndConcurrentHandle(t *testing.T) {
	registry := NewRouteRegistry()
	registry.AddHandler("/api/v1/hot", GET, func(_ context.Context, w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	registry.RemoveHandler("/api/v1/hot", GET)

	w := httptest.NewRecorder()
	registry.Handle(context.Background(), NewResponseWriter(w), httptest.NewRequest(http.MethodGet, "/api/v1/hot", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("removed static route returned %d, want 404", w.Code)
	}

	registry.AddHandler("/api/v1/steady", GET, func(_ context.Context, w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				rec := httptest.NewRecorder()
				registry.Handle(context.Background(), NewResponseWriter(rec), httptest.NewRequest(http.MethodGet, "/api/v1/steady", nil))
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			registry.AddHandler("/api/v1/ephemeral", GET, func(_ context.Context, w http.ResponseWriter, _ *http.Request) {})
			registry.RemoveHandler("/api/v1/ephemeral", GET)
		}
	}()
	wg.Wait()
}

func TestRouteRegistry_LowercaseMethodLookupAfterLowercaseRemove(t *testing.T) {
	registry := NewRouteRegistry()
	var hitUpper bool
	registry.AddHandler("/api/v1/target", GET, func(_ context.Context, w http.ResponseWriter, _ *http.Request) {
		hitUpper = true
		w.WriteHeader(http.StatusOK)
	})
	registry.AddHandler("/api/v1/temp", "get", func(_ context.Context, w http.ResponseWriter, _ *http.Request) {})
	registry.RemoveHandler("/api/v1/temp", "get")

	w := httptest.NewRecorder()
	registry.Handle(context.Background(), NewResponseWriter(w), httptest.NewRequest("get", "/api/v1/target", nil))
	if w.Code != http.StatusOK || !hitUpper {
		t.Fatalf("lowercase request failed to hit GET route after lowercase remove: status=%d hit=%v", w.Code, hitUpper)
	}
}
