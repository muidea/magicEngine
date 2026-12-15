package http

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"
)

const proxyCopyBufferSize = 32 * 1024

type proxyByteBufferPool struct {
	pool sync.Pool
}

var proxyBufferPool = &proxyByteBufferPool{
	pool: sync.Pool{
		New: func() any {
			buf := make([]byte, proxyCopyBufferSize)
			return &buf
		},
	},
}

func (p *proxyByteBufferPool) Get() []byte {
	bufPtr, ok := p.pool.Get().(*[]byte)
	if !ok || bufPtr == nil || len(*bufPtr) < proxyCopyBufferSize {
		return make([]byte, proxyCopyBufferSize)
	}
	return (*bufPtr)[:proxyCopyBufferSize]
}

func (p *proxyByteBufferPool) Put(buf []byte) {
	if cap(buf) < proxyCopyBufferSize {
		return
	}
	pooled := buf[:proxyCopyBufferSize]
	p.pool.Put(&pooled)
}

var (
	initialDefaultTransport = http.DefaultTransport
	defaultProxyTransport   = newHighConcurrencyProxyTransport()
)

func newHighConcurrencyProxyTransport() *http.Transport {
	if base, ok := http.DefaultTransport.(*http.Transport); ok && base != nil {
		cloned := base.Clone()
		cloned.MaxIdleConns = 512
		cloned.MaxIdleConnsPerHost = 256
		cloned.IdleConnTimeout = 90 * time.Second
		cloned.ForceAttemptHTTP2 = true
		return cloned
	}
	return &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          512,
		MaxIdleConnsPerHost:   256,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
}

type proxyTargetContextKey struct{}

type proxyCallState struct {
	target       *url.URL
	errorHandler ProxyErrorHandler
}

var sharedDynamicProxy = &httputil.ReverseProxy{
	Transport:  defaultProxyTransport,
	BufferPool: proxyBufferPool,
	Director: func(proxyReq *http.Request) {
		state, ok := proxyReq.Context().Value(proxyTargetContextKey{}).(proxyCallState)
		if !ok || state.target == nil {
			return
		}
		proxyReq.URL.Scheme = state.target.Scheme
		proxyReq.URL.Host = state.target.Host
		proxyReq.Host = state.target.Host
		proxyReq.URL.Path = state.target.Path
		proxyReq.URL.RawQuery = state.target.RawQuery
	},
	ErrorHandler: func(res http.ResponseWriter, req *http.Request, err error) {
		if state, ok := req.Context().Value(proxyTargetContextKey{}).(proxyCallState); ok && state.errorHandler != nil {
			state.errorHandler(res, req, err)
			return
		}
		proxyErrorHandler(res, req, err)
	},
}

func sharedProxyTransport() http.RoundTripper {
	if http.DefaultTransport != initialDefaultTransport && http.DefaultTransport != nil {
		return http.DefaultTransport
	}
	return defaultProxyTransport
}

type ProxyErrorHandler func(http.ResponseWriter, *http.Request, error)

// newReverseProxy 创建一个新的反向代理，将请求转发到指定的目标URL
// 它会合并目标URL和传入请求中的查询参数
func newReverseProxy(target *url.URL) *httputil.ReverseProxy {
	targetQuery, _ := url.ParseQuery(target.RawQuery)
	director := func(req *http.Request) {
		req.URL.Scheme = target.Scheme
		req.URL.Host = target.Host
		req.URL.Path = target.Path
		reqQuery, _ := url.ParseQuery(req.URL.RawQuery)
		for k, v := range targetQuery {
			reqQuery.Set(k, v[0])
		}
		req.URL.RawQuery = reqQuery.Encode()
	}
	return &httputil.ReverseProxy{
		Director:   director,
		Transport:  sharedProxyTransport(),
		BufferPool: proxyBufferPool,
	}
}

// proxyRoute 表示一个代理路由，用于将请求转发到目标URL
type proxyRoute struct {
	uriPattern string
	method     string
	targetURL  string
	rewriteURL bool
	targetURI  *url.URL
	proxy      *httputil.ReverseProxy
	parseErr   error
}

// Pattern 返回此代理路由的URI模式
func (s *proxyRoute) Pattern() string {
	return s.uriPattern
}

// Method 返回此代理路由的HTTP方法
func (s *proxyRoute) Method() string {
	return s.method
}

// Handler 返回路由处理函数
func (s *proxyRoute) Handler() RouteHandleFunc {
	return s.proxyFun
}

func applyProxyTarget(targetURI *url.URL, req *http.Request) *url.URL {
	target := &url.URL{}
	if targetURI != nil {
		*target = *targetURI
	}

	dynamicTAG := req.Header.Get(DynamicTag)
	dynamicValue := req.Header.Get(DynamicValue)
	if dynamicTAG != "" && dynamicValue != "" {
		target.Path = strings.ReplaceAll(target.Path, dynamicTAG, dynamicValue)
	}

	switch {
	case target.RawQuery == "":
		target.RawQuery = req.URL.RawQuery
	case req.URL.RawQuery == "":
		// Preserve target.RawQuery as-is without parsing or re-encoding.
	default:
		targetQuery := target.Query()
		for k, v := range req.URL.Query() {
			targetQuery[k] = append([]string(nil), v...)
		}
		target.RawQuery = targetQuery.Encode()
	}
	return target
}

func proxyErrorHandler(res http.ResponseWriter, req *http.Request, err error) {
	slog.Error("proxy request failed", "method", req.Method, "url", req.URL.String(), "err", err)
	http.Error(res, http.StatusText(http.StatusBadGateway), http.StatusBadGateway)
}

func (s *proxyRoute) applyTarget(req *http.Request) *url.URL {
	return applyProxyTarget(s.targetURI, req)
}

// ProxyHTTP proxies the current request to a dynamically resolved target URL.
func ProxyHTTP(res http.ResponseWriter, req *http.Request, targetURL string, errorHandler ProxyErrorHandler) error {
	targetURI, err := url.Parse(targetURL)
	if err != nil {
		return err
	}

	target := applyProxyTarget(targetURI, req)
	if target.Hostname() == "" {
		http.Redirect(res, req, target.String(), http.StatusSeeOther)
		return nil
	}

	if http.DefaultTransport == initialDefaultTransport {
		proxyReq := req.WithContext(context.WithValue(req.Context(), proxyTargetContextKey{}, proxyCallState{
			target:       target,
			errorHandler: errorHandler,
		}))
		sharedDynamicProxy.ServeHTTP(res, proxyReq)
		return nil
	}

	proxy := &httputil.ReverseProxy{
		Transport:  sharedProxyTransport(),
		BufferPool: proxyBufferPool,
		Director: func(proxyReq *http.Request) {
			proxyReq.URL.Scheme = target.Scheme
			proxyReq.URL.Host = target.Host
			proxyReq.Host = target.Host
			proxyReq.URL.Path = target.Path
			proxyReq.URL.RawQuery = target.RawQuery
		},
	}
	proxy.ErrorHandler = func(res http.ResponseWriter, req *http.Request, err error) {
		if errorHandler != nil {
			errorHandler(res, req, err)
			return
		}
		proxyErrorHandler(res, req, err)
	}
	proxy.ServeHTTP(res, req)
	return nil
}

// proxyFun 是实际处理请求转发的函数
func (s *proxyRoute) proxyFun(_ context.Context, res http.ResponseWriter, req *http.Request) {
	if s.parseErr != nil {
		slog.Error("illegal proxy target URL", "url", s.targetURL, "err", ErrInvalidProxyTarget)
		return
	}

	targetUri := s.applyTarget(req)

	// 如果目标URL没有主机名，则执行重定向
	if targetUri.Hostname() == "" {
		http.Redirect(res, req, targetUri.String(), http.StatusSeeOther)
		return
	}

	if s.proxy == nil {
		res.WriteHeader(http.StatusInternalServerError)
		return
	}
	s.proxy.ServeHTTP(res, req)
}

// CreateProxyRoute 创建代理路由
func CreateProxyRoute(uriPattern, method, targetURL string, rewriteURL bool) Route {
	route := &proxyRoute{uriPattern: uriPattern, method: method, targetURL: targetURL, rewriteURL: rewriteURL}
	targetURI, err := url.Parse(targetURL)
	if err != nil {
		route.parseErr = err
		return route
	}
	route.targetURI = targetURI
	if targetURI.Hostname() == "" {
		return route
	}

	if rewriteURL {
		route.proxy = &httputil.ReverseProxy{
			Transport:  sharedProxyTransport(),
			BufferPool: proxyBufferPool,
			Director: func(req *http.Request) {
				target := route.applyTarget(req)
				req.URL.Scheme = target.Scheme
				req.URL.Host = target.Host
				req.URL.Path = target.Path
				req.URL.RawQuery = target.RawQuery
			},
			ErrorHandler: proxyErrorHandler,
		}
		return route
	}

	route.proxy = &httputil.ReverseProxy{
		Transport:  sharedProxyTransport(),
		BufferPool: proxyBufferPool,
		Director: func(req *http.Request) {
			target := *targetURI
			dynamicTAG := req.Header.Get(DynamicTag)
			dynamicValue := req.Header.Get(DynamicValue)
			if dynamicTAG != "" && dynamicValue != "" {
				target.Path = strings.ReplaceAll(target.Path, dynamicTAG, dynamicValue)
			}
			httputil.NewSingleHostReverseProxy(&target).Director(req)
		},
	}
	route.proxy.ErrorHandler = proxyErrorHandler
	return route
}
