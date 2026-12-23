package llm

import (
	"context"
	"errors"
	"sync"
	"testing"
)

func requireTurnGateOpen(t *testing.T, drained <-chan struct{}) {
	t.Helper()
	select {
	case <-drained:
		t.Fatal("drain channel closed while a call was still active")
	default:
	}
}

func requireTurnGateClosed(t *testing.T, drained <-chan struct{}) {
	t.Helper()
	select {
	case <-drained:
	default:
		t.Fatal("drain channel still open after every call left")
	}
}

func TestMCPTurnGateContextRoundTrip(t *testing.T) {
	gate := NewMCPTurnGate()
	if got := MCPTurnGateFrom(context.Background()); got != nil {
		t.Fatalf("gate from bare context = %p, want nil", got)
	}
	if got := MCPTurnGateFrom(WithMCPTurnGate(context.Background(), gate)); got != gate {
		t.Fatalf("gate from context = %p, want %p", got, gate)
	}
}

func TestMCPTurnGateStopCancelsActiveCallsAndDrainsAfterLastLeave(t *testing.T) {
	gate := NewMCPTurnGate()
	ctxA, leaveA, err := gate.Enter(context.Background())
	if err != nil {
		t.Fatalf("enter A: %v", err)
	}
	ctxB, leaveB, err := gate.Enter(context.Background())
	if err != nil {
		t.Fatalf("enter B: %v", err)
	}

	drained := gate.Stop()
	if ctxA.Err() == nil || ctxB.Err() == nil {
		t.Fatal("Stop did not cancel the active calls")
	}
	requireTurnGateOpen(t, drained)

	leaveA()
	requireTurnGateOpen(t, drained)

	leaveB()
	requireTurnGateClosed(t, drained)

	leaveA()
	leaveB()
	requireTurnGateClosed(t, drained)
}

func TestMCPTurnGateEnterRejectedAfterStopUntilResume(t *testing.T) {
	gate := NewMCPTurnGate()
	requireTurnGateClosed(t, gate.Stop())

	if _, _, err := gate.Enter(context.Background()); !errors.Is(err, ErrMCPTurnStopped) {
		t.Fatalf("Enter after Stop error = %v, want ErrMCPTurnStopped", err)
	}

	gate.Resume()
	ctx, leave, err := gate.Enter(context.Background())
	if err != nil {
		t.Fatalf("Enter after Resume: %v", err)
	}
	if ctx.Err() != nil {
		t.Fatalf("resumed call context already canceled: %v", ctx.Err())
	}
	drained := gate.Stop()
	requireTurnGateOpen(t, drained)
	leave()
	requireTurnGateClosed(t, drained)
}

func TestMCPTurnGateStopWithoutCallsReturnsClosedChannel(t *testing.T) {
	requireTurnGateClosed(t, NewMCPTurnGate().Stop())

	gate := NewMCPTurnGate()
	_, leave, err := gate.Enter(context.Background())
	if err != nil {
		t.Fatalf("enter before Stop: %v", err)
	}
	leave()
	requireTurnGateClosed(t, gate.Stop())
}

func TestMCPTurnGateStopDrainsConcurrentCalls(t *testing.T) {
	const callers = 16
	gate := NewMCPTurnGate()
	entered := make(chan struct{}, callers)
	var wg sync.WaitGroup
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, leave, err := gate.Enter(context.Background())
			if err != nil {
				t.Errorf("enter before Stop: %v", err)
				return
			}
			entered <- struct{}{}
			<-ctx.Done()
			leave()
		}()
	}
	for range callers {
		<-entered
	}

	drained := gate.Stop()
	wg.Wait()
	requireTurnGateClosed(t, drained)
}
