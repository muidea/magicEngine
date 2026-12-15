package http

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"
)

type RouteHandleFunc func(context.Context, http.ResponseWriter, *http.Request)
type MiddleWareHandleFunc = func(RequestContext, http.ResponseWriter, *http.Request)

// MiddleWareHandler 中间件处理器
type MiddleWareHandler interface {
	MiddleWareHandle(ctx RequestContext, res http.ResponseWriter, req *http.Request)
}

type anonymousMiddleWareHandler struct {
	handleFunc MiddleWareHandleFunc
}

func (s *anonymousMiddleWareHandler) MiddleWareHandle(ctx RequestContext, res http.ResponseWriter, req *http.Request) {
	s.handleFunc(ctx, res, req)
}

// MiddleWareChains 处理器链
type MiddleWareChains interface {
	Append(handler MiddleWareHandler)

	// GetHandlers returns a read-only shared snapshot of the registered
	// middleware slice. Callers must not mutate elements of the returned slice.
	GetHandlers() []MiddleWareHandleFunc
}

type chainsImpl struct {
	handlers    []MiddleWareHandleFunc
	snapshot    atomic.Pointer[[]MiddleWareHandleFunc]
	handlesLock sync.Mutex
}

// NewMiddleWareChains 新建MiddleWareChains
func NewMiddleWareChains() MiddleWareChains {
	c := &chainsImpl{handlers: []MiddleWareHandleFunc{}}
	empty := []MiddleWareHandleFunc{}
	c.snapshot.Store(&empty)
	return c
}

func (s *chainsImpl) GetHandlers() []MiddleWareHandleFunc {
	snap := s.snapshot.Load()
	if snap == nil {
		return nil
	}
	return *snap
}

func (s *chainsImpl) Append(handler MiddleWareHandler) {
	s.handlesLock.Lock()
	defer s.handlesLock.Unlock()

	next := make([]MiddleWareHandleFunc, len(s.handlers)+1)
	copy(next, s.handlers)
	next[len(s.handlers)] = handler.MiddleWareHandle
	s.handlers = next
	s.snapshot.Store(&next)
}
