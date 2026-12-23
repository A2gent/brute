package llm

import (
	"context"
	"errors"
	"sync"
)

var ErrMCPTurnStopped = errors.New("MCP call rejected: the turn was stopped")

type MCPTurnGate struct {
	mu      sync.Mutex
	stopped bool
	calls   map[*mcpTurnCall]struct{}
	drained chan struct{}
}

type mcpTurnCall struct {
	cancel context.CancelFunc
}

type mcpTurnGateKey struct{}

func NewMCPTurnGate() *MCPTurnGate {
	drained := make(chan struct{})
	close(drained)
	return &MCPTurnGate{calls: make(map[*mcpTurnCall]struct{}), drained: drained}
}

func WithMCPTurnGate(ctx context.Context, gate *MCPTurnGate) context.Context {
	return context.WithValue(ctx, mcpTurnGateKey{}, gate)
}

func MCPTurnGateFrom(ctx context.Context) *MCPTurnGate {
	gate, _ := ctx.Value(mcpTurnGateKey{}).(*MCPTurnGate)
	return gate
}

func (g *MCPTurnGate) Enter(parent context.Context) (context.Context, func(), error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.stopped {
		return nil, nil, ErrMCPTurnStopped
	}
	ctx, cancel := context.WithCancel(parent)
	call := &mcpTurnCall{cancel: cancel}
	if len(g.calls) == 0 {
		g.drained = make(chan struct{})
	}
	g.calls[call] = struct{}{}
	return ctx, func() { g.leave(call) }, nil
}

func (g *MCPTurnGate) leave(call *mcpTurnCall) {
	call.cancel()
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, active := g.calls[call]; !active {
		return
	}
	delete(g.calls, call)
	if len(g.calls) == 0 {
		close(g.drained)
	}
}

func (g *MCPTurnGate) Stop() <-chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.stopped = true
	for call := range g.calls {
		call.cancel()
	}
	return g.drained
}

func (g *MCPTurnGate) Resume() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.stopped = false
}
