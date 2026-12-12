package agent

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sipeed/picoclaw/pkg/providers"
	"github.com/sipeed/picoclaw/pkg/providers/common"
)

type retryDialTimeoutError struct{}

func (retryDialTimeoutError) Error() string   { return "i/o timeout" }
func (retryDialTimeoutError) Timeout() bool   { return true }
func (retryDialTimeoutError) Temporary() bool { return true }

func retryDialFailure(inner error) error {
	return fmt.Errorf("failed to send request: %w", &net.OpError{
		Op:   "dial",
		Net:  "tcp",
		Addr: &net.TCPAddr{IP: net.IPv4(10, 172, 80, 114), Port: 8082},
		Err:  inner,
	})
}

func TestPlanLLMRetry_ConnectivityUsesShortBudget(t *testing.T) {
	err := retryDialFailure(retryDialTimeoutError{})

	plan := planLLMRetry(err, 0, 5, 15)
	if !plan.Retry {
		t.Fatal("first connectivity failure should retry once")
	}
	if plan.Backoff != 2*time.Second {
		t.Fatalf("backoff = %v, want 2s", plan.Backoff)
	}
	if plan.MaxRetries != 1 || !plan.Connectivity {
		t.Fatalf("plan = %+v, want connectivity retry with max 1", plan)
	}

	plan = planLLMRetry(err, 1, 5, 15)
	if plan.Retry {
		t.Fatalf("connectivity failure retried more than once: %+v", plan)
	}
}

func TestPlanLLMRetry_ConnectionRefusedOneRetry(t *testing.T) {
	err := retryDialFailure(&os.SyscallError{Syscall: "connect", Err: syscall.ECONNREFUSED})

	plan := planLLMRetry(err, 0, 9, 30)
	if !plan.Retry || plan.Backoff != 2*time.Second || plan.MaxRetries != 1 {
		t.Fatalf("plan = %+v, want one 2s retry", plan)
	}
}

func TestPlanLLMRetry_NonConnectivityTimeoutsKeepUpstreamBehavior(t *testing.T) {
	tests := []struct {
		name string
		err  error
	}{
		{name: "http 503", err: &common.HTTPError{StatusCode: 503}},
		{name: "http 408", err: &common.HTTPError{StatusCode: 408}},
		{name: "context deadline", err: context.DeadlineExceeded},
		{name: "response timeout", err: fmt.Errorf("request timed out: %w", context.DeadlineExceeded)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			plan := planLLMRetry(tt.err, 0, 1, 15)
			if !plan.Retry {
				t.Fatalf("expected retry for %v: %+v", tt.err, plan)
			}
			if plan.Backoff != 15*time.Second {
				t.Fatalf("backoff = %v, want configured 15s", plan.Backoff)
			}
			if plan.MaxRetries != 1 || plan.Connectivity {
				t.Fatalf("plan = %+v, want non-connectivity retry with max 1", plan)
			}

			plan = planLLMRetry(tt.err, 1, 1, 15)
			if plan.Retry {
				t.Fatalf("expected no retry after max retries: %+v", plan)
			}
		})
	}
}

func TestPlanLLMRetry_NonTransientErrorDoesNotRetry(t *testing.T) {
	plan := planLLMRetry(fmt.Errorf("invalid request format"), 0, 2, 15)
	if plan.Retry || plan.Transient {
		t.Fatalf("plan = %+v, want no retry", plan)
	}
}

func TestPlanLLMRetry_ContextCanceledDoesNotRetry(t *testing.T) {
	plan := planLLMRetry(fmt.Errorf("request canceled: %w", context.Canceled), 0, 2, 15)
	if plan.Retry || plan.Transient {
		t.Fatalf("plan = %+v, want no retry", plan)
	}
}

type connectivityErrorProvider struct{}

func (p *connectivityErrorProvider) Chat(
	context.Context,
	[]providers.Message,
	[]providers.ToolDefinition,
	string,
	map[string]any,
) (*providers.LLMResponse, error) {
	return nil, retryDialFailure(&os.SyscallError{Syscall: "connect", Err: syscall.ECONNREFUSED})
}

func (p *connectivityErrorProvider) GetDefaultModel() string { return "test-model" }

func TestCallLLM_ConnectivityErrorProducesOfflineHint(t *testing.T) {
	al, agent, cleanup := newTurnCoordTestLoop(t, &connectivityErrorProvider{})
	defer cleanup()

	pipeline := NewPipeline(al)
	ts := newTurnState(agent, makeTestProcessOpts("test-offline"), turnEventScope{
		turnID:  "turn-1",
		context: newTurnContext(nil, nil, nil),
	})
	exec, err := pipeline.SetupTurn(context.Background(), ts)
	if err != nil {
		t.Fatalf("SetupTurn failed: %v", err)
	}

	_, err = pipeline.CallLLM(context.Background(), context.Background(), ts, exec, 1)
	if err == nil {
		t.Fatal("expected connectivity error")
	}

	var unreachable *modelUnreachableError
	if !errors.As(err, &unreachable) {
		t.Fatalf("error = %T %v, want *modelUnreachableError", err, err)
	}

	got := formatProcessingError(err)
	for _, want := range []string{
		"模型「test-model」连不上",
		"连接被拒绝",
		"/list models",
		"/switch model to <名称>",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("offline hint missing %q: %q", want, got)
		}
	}
}
