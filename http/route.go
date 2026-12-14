package http

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
)

// 基本HTTP行为定义
const (
	HEAD    = "HEAD"
	GET     = "GET"
	POST    = "POST"
	PUT     = "PUT"
	DELETE  = "DELETE"
	OPTIONS = "OPTIONS"
)

const (
	DynamicTag           = "X-Mp-Engine-Dynamic-Tag"
	DynamicValue         = "X-Mp-Engine-Dynamic-Value"
	DynamicRawUriPattern = "X-Mp-Engine-Dynamic-Raw-Uri-Pattern"
)

type RawUriPattern struct{}

// Route 路由接口
type Route interface {
	// Method 路由行为GET/PUT/POST/DELETE
	Method() string
	// Pattern uri路由规则, 以'/'开始
	Pattern() string
	// Handler 路由处理器
	Handler() RouteHandleFunc
}

// RouteRegistry 路由器对象
type RouteRegistry interface {
	// SetApiVersion 设置ApiVersion
	SetApiVersion(version string)
	// GetApiVersion 查询ApiVersion
	GetApiVersion() string
	// AddRoute 增加路由
	AddRoute(rt Route, filters ...MiddleWareHandler)
	// RemoveRoute 清除路由
	RemoveRoute(rt Route)
	// AddHandler 增加Handler
	AddHandler(uriPattern, method string, handler RouteHandleFunc, filters ...MiddleWareHandleFunc)
	// RemoveHandler 清除Handler
	RemoveHandler(uriPattern, method string)
	// Handle 分发一条请求
	Handle(ctx context.Context, res http.ResponseWriter, req *http.Request)
	// ExistRoute 路由是否存在
	ExistRoute(rt Route) bool
	// ExistHandler Handler是否存在
	ExistHandler(uriPattern, method string) bool
}

type rtItem struct {
	uriPattern string
	method     string
	handler    RouteHandleFunc
}

func (s *rtItem) Pattern() string {
	return s.uriPattern
}

func (s *rtItem) Method() string {
	return s.method
}

func (s *rtItem) Handler() RouteHandleFunc {
	return s.handler
}

// CreateRoute create Route
func CreateRoute(uriPattern, method string, handler func(context.Context, http.ResponseWriter, *http.Request)) Route {
	return &rtItem{uriPattern: uriPattern, method: method, handler: handler}
}

// PatternFilter route filter
type PatternFilter struct {
	regex *regexp.Regexp
}

var routeReg1 = regexp.MustCompile(`:[^/#?()\.\\]+`)
var routeReg2 = regexp.MustCompile(`\*\*`)

// NewPatternFilter matches the decoded URL.Path, which never contains the
// query or fragment. Literal escaped ?/# are data, including in file names.
func NewPatternFilter(routeUriPattern string) *PatternFilter {
	filter := &PatternFilter{}
	pattern := routeReg1.ReplaceAllStringFunc(routeUriPattern, func(m string) string {
		return fmt.Sprintf(`(?P<%s>[^/]+)`, m[1:])
	})
	var index int
	pattern = routeReg2.ReplaceAllStringFunc(pattern, func(m string) string {
		index++
		return fmt.Sprintf(`(?P<_%d>.*)`, index)
	})
	pattern += `\/?`
	filter.regex = regexp.MustCompile(pattern)

	return filter
}

func (s *PatternFilter) Match(uriPath string) bool {
	matches := s.regex.FindStringSubmatch(uriPath)
	if len(matches) > 0 && matches[0] == uriPath {
		return true
	}

	return false
}

// 路由对象
type routeItem struct {
	versionPrefix  string
	fullPattern    string
	isLiteral      bool
	route          Route
	middlewareList []MiddleWareHandler
	patternFilter  *PatternFilter
}

func isLiteralRoutePattern(pattern string) bool {
	return pattern != "" && !strings.ContainsAny(pattern, ":*?+()[]{}^$|\\.")
}

func (s *routeItem) equalRoute(versionPrefix string, rt Route) bool {
	if s.versionPrefix != versionPrefix {
		return false
	}

	return s.route.Pattern() == rt.Pattern()
}

func (s *routeItem) equalPattern(versionPrefix string, uriPattern string) bool {
	if s.versionPrefix != versionPrefix {
		return false
	}

	return s.route.Pattern() == uriPattern
}

func (s *routeItem) match(uriPath string) bool {
	return s.patternFilter.Match(uriPath)
}

func newRouteItem(versionPrefix string, rt Route, filters ...MiddleWareHandler) *routeItem {
	item := &routeItem{versionPrefix: versionPrefix, route: rt}
	item.middlewareList = append(item.middlewareList, filters...)
	rtPattern := rt.Pattern()
	if versionPrefix != "" {
		rtPattern = fmt.Sprintf("%s%s", versionPrefix, rtPattern)
	}
	item.fullPattern = rtPattern
	item.isLiteral = isLiteralRoutePattern(rtPattern)
	item.patternFilter = NewPatternFilter(rtPattern)

	// log.Infof("[%s]:%s", rt.Method(), rtPattern)

	return item
}

type routeItemSlice []*routeItem

type methodRouteTable struct {
	exact map[string]*routeItem
	items routeItemSlice
}

type routeRegistry struct {
	currentApiVersion string
	routes            map[string]*routeItemSlice
	snapshot          atomic.Pointer[map[string]*methodRouteTable]
	routesLock        sync.RWMutex
}

// NewRouteRegistry 新建Route registry
func NewRouteRegistry() RouteRegistry {
	reg := &routeRegistry{routes: make(map[string]*routeItemSlice)}
	empty := make(map[string]*methodRouteTable)
	reg.snapshot.Store(&empty)
	return reg
}

func matchedByEarlierRoute(earlier routeItemSlice, path string) bool {
	for _, item := range earlier {
		if item.match(path) {
			return true
		}
	}
	return false
}

func isASCIIUpper(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 'A' || s[i] > 'Z' {
			return false
		}
	}
	return true
}

func (s *routeRegistry) rebuildMethodSnapshotLocked(method string) {
	prevSnap := s.snapshot.Load()
	snap := make(map[string]*methodRouteTable, len(s.routes)+1)
	if prevSnap != nil {
		for k, v := range *prevSnap {
			snap[k] = v
		}
	}
	routeSlice := s.routes[method]
	if routeSlice == nil || len(*routeSlice) == 0 {
		delete(snap, method)
		s.snapshot.Store(&snap)
		return
	}
	items := append(routeItemSlice(nil), *routeSlice...)
	exact := make(map[string]*routeItem, len(items)*2)
	nonLiterals := make(routeItemSlice, 0, len(items))
	var trailingSlashLiterals routeItemSlice
	for _, item := range items {
		if !item.isLiteral {
			nonLiterals = append(nonLiterals, item)
			continue
		}
		candidates := [2]string{item.fullPattern, ""}
		count := 1
		if !strings.HasSuffix(item.fullPattern, "/") {
			candidates[1] = item.fullPattern + "/"
			count = 2
		}
		for _, cand := range candidates[:count] {
			if _, exists := exact[cand]; exists {
				continue
			}
			if matchedByEarlierRoute(nonLiterals, cand) {
				continue
			}
			if strings.HasSuffix(cand, "//") && matchedByEarlierRoute(trailingSlashLiterals, cand) {
				continue
			}
			if item.match(cand) {
				exact[cand] = item
			}
		}
		if strings.HasSuffix(item.fullPattern, "/") {
			trailingSlashLiterals = append(trailingSlashLiterals, item)
		}
	}
	snap[method] = &methodRouteTable{
		exact: exact,
		items: items,
	}
	s.snapshot.Store(&snap)
}

func (s *routeRegistry) SetApiVersion(version string) {
	s.routesLock.Lock()
	defer s.routesLock.Unlock()
	s.currentApiVersion = version
}

func (s *routeRegistry) GetApiVersion() string {
	s.routesLock.RLock()
	defer s.routesLock.RUnlock()
	return s.currentApiVersion
}

func (s *routeRegistry) AddRoute(rt Route, filters ...MiddleWareHandler) {
	s.routesLock.Lock()
	defer s.routesLock.Unlock()
	curApiVersion := s.currentApiVersion

	slog.Info("addRoute", "apiVersion", curApiVersion, "pattern", rt.Pattern(), "method", rt.Method())

	routeSlice, ok := s.routes[rt.Method()]
	if ok {
		s.checkDuplicateRoute(routeSlice, curApiVersion, rt)
		item := newRouteItem(curApiVersion, rt, filters...)
		*routeSlice = append(*routeSlice, item)
		s.rebuildMethodSnapshotLocked(rt.Method())
		return
	}

	item := newRouteItem(curApiVersion, rt, filters...)
	routeSlice = &routeItemSlice{}
	*routeSlice = append(*routeSlice, item)
	s.routes[rt.Method()] = routeSlice
	s.rebuildMethodSnapshotLocked(rt.Method())
}

func (s *routeRegistry) checkDuplicateRoute(routeSlice *routeItemSlice, curApiVersion string, rt Route) {
	for _, val := range *routeSlice {
		if val.equalRoute(curApiVersion, rt) {
			msg := fmt.Sprintf("duplicate route!, apiVersion:%s, pattern:%s, method:%s", curApiVersion, rt.Pattern(), rt.Method())
			panicInfo(msg)
		}
	}
}

func (s *routeRegistry) RemoveRoute(rt Route) {
	s.removeRouteImpl(rt.Pattern(), rt.Method())
}

func (s *routeRegistry) AddHandler(uriPattern, method string,
	handler RouteHandleFunc,
	filters ...MiddleWareHandleFunc) {
	rt := CreateRoute(uriPattern, method, handler)

	middleWareList := make([]MiddleWareHandler, len(filters))
	for idx := range filters {
		middleWareList[idx] = &anonymousMiddleWareHandler{
			handleFunc: filters[idx],
		}
	}

	s.AddRoute(rt, middleWareList...)
}

func (s *routeRegistry) RemoveHandler(uriPattern, method string) {
	s.removeRouteImpl(uriPattern, method)
}

func (s *routeRegistry) removeRouteImpl(uriPattern, method string) {
	s.routesLock.Lock()
	defer s.routesLock.Unlock()
	curApiVersion := s.currentApiVersion
	slog.Info("removeRoute", "apiVersion", curApiVersion, "pattern", uriPattern, "method", method)

	routeSlice, ok := s.routes[method]
	if !ok {
		msg := fmt.Sprintf("no found route!, pattern:%s, method:%s", uriPattern, method)
		panicInfo(msg)
	}

	removeIndex := -1
	for idx, val := range *routeSlice {
		if val.equalPattern(curApiVersion, uriPattern) {
			removeIndex = idx
			break
		}
	}
	if removeIndex < 0 {
		return
	}

	newRoutes := append(routeItemSlice(nil), (*routeSlice)[:removeIndex]...)
	newRoutes = append(newRoutes, (*routeSlice)[removeIndex+1:]...)
	s.routes[method] = &newRoutes
	s.rebuildMethodSnapshotLocked(method)
}

func (s *routeRegistry) Handle(ctx context.Context, res http.ResponseWriter, req *http.Request) {
	method := req.Method
	if !isASCIIUpper(method) {
		method = strings.ToUpper(method)
	}
	var table *methodRouteTable
	if snap := s.snapshot.Load(); snap != nil {
		table = (*snap)[method]
	}

	if table != nil {
		if val := table.exact[req.URL.Path]; val != nil {
			NewRouteContext(ctx, val.middlewareList, val.route, res, req).Run()
			return
		}
		for _, val := range table.items {
			if val.match(req.URL.Path) {
				NewRouteContext(ctx, val.middlewareList, val.route, res, req).Run()
				return
			}
		}
	}

	http.NotFound(res, req)
	//http.Redirect(res, req, "/404.html", http.StatusMovedPermanently)
}

func (s *routeRegistry) ExistRoute(rt Route) bool {
	return s.ExistHandler(rt.Pattern(), rt.Method())
}

func (s *routeRegistry) ExistHandler(uriPattern, method string) bool {
	s.routesLock.RLock()
	defer s.routesLock.RUnlock()

	routeSlice, ok := s.routes[method]
	if !ok {
		return false
	}

	return s.findRoute(routeSlice, s.currentApiVersion, uriPattern) != nil
}

func (s *routeRegistry) findRoute(routeSlice *routeItemSlice, curApiVersion string, uriPattern string) *routeItem {
	for _, val := range *routeSlice {
		if val.equalPattern(curApiVersion, uriPattern) {
			return val
		}
	}
	return nil
}
