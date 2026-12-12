package providers

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/sipeed/picoclaw/pkg/providers/common"
)

type connectivityTimeoutError struct{}

func (connectivityTimeoutError) Error() string   { return "i/o timeout" }
func (connectivityTimeoutError) Timeout() bool   { return true }
func (connectivityTimeoutError) Temporary() bool { return true }

// providerWrapped mirrors the error shape returned by openai_compat.Chat:
// fmt.Errorf("failed to send request: %w", err).
func providerWrapped(err error) error {
	return fmt.Errorf("failed to send request: %w", err)
}

func dialError(inner error) error {
	return &net.OpError{
		Op:  "dial",
		Net: "tcp",
		Addr: &net.TCPAddr{
			IP:   net.IPv4(10, 172, 80, 114),
			Port: 8082,
		},
		Err: inner,
	}
}

func TestIsConnectivityError(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "nil",
			err:  nil,
			want: false,
		},
		{
			name: "dial timeout wrapped by provider",
			err:  providerWrapped(dialError(connectivityTimeoutError{})),
			want: true,
		},
		{
			name: "connection refused wrapped by provider",
			err:  providerWrapped(dialError(&os.SyscallError{Syscall: "connect", Err: syscall.ECONNREFUSED})),
			want: true,
		},
		{
			name: "dns failure",
			err: providerWrapped(&net.OpError{
				Op:  "dial",
				Net: "tcp",
				Err: &net.DNSError{Err: "no such host", Name: "home.example", IsNotFound: true},
			}),
			want: true,
		},
		{
			name: "host unreachable",
			err:  providerWrapped(dialError(&os.SyscallError{Syscall: "connect", Err: syscall.EHOSTUNREACH})),
			want: true,
		},
		{
			name: "network unreachable",
			err:  providerWrapped(dialError(syscall.ENETUNREACH)),
			want: true,
		},
		{
			name: "bare connection refused sentinel",
			err:  fmt.Errorf("connect failed: %w", syscall.ECONNREFUSED),
			want: true,
		},
		{
			name: "message-only dial failure",
			err:  errors.New(`Post "http://10.172.80.114:8082/v1/chat/completions": dial tcp: network is unreachable`),
			want: true,
		},
		{
			name: "http 503",
			err:  providerWrapped(&common.HTTPError{StatusCode: 503}),
			want: false,
		},
		{
			name: "http 408",
			err:  providerWrapped(&common.HTTPError{StatusCode: 408}),
			want: false,
		},
		{
			name: "http 401",
			err:  providerWrapped(&common.HTTPError{StatusCode: 401}),
			want: false,
		},
		{
			name: "response timeout after connect",
			err: providerWrapped(&url.Error{
				Op:  "Post",
				URL: "http://10.172.80.114:8082/v1/chat/completions",
				Err: context.DeadlineExceeded,
			}),
			want: false,
		},
		{
			name: "client timeout after connect",
			err: providerWrapped(&url.Error{
				Op:  "Post",
				URL: "http://10.172.80.114:8082/v1/chat/completions",
				Err: connectivityTimeoutError{},
			}),
			want: false,
		},
		{
			name: "context deadline exceeded",
			err:  context.DeadlineExceeded,
			want: false,
		},
		{
			name: "context canceled",
			err:  fmt.Errorf("request canceled: %w", context.Canceled),
			want: false,
		},
		{
			name: "plain application error",
			err:  errors.New("invalid tool schema"),
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsConnectivityError(tt.err); got != tt.want {
				t.Fatalf("IsConnectivityError() = %v, want %v (err=%v)", got, tt.want, tt.err)
			}
		})
	}
}

func TestIsConnectivityError_FailoverErrorChain(t *testing.T) {
	cause := providerWrapped(dialError(connectivityTimeoutError{}))
	failover := &FailoverError{
		Reason:  FailoverNetwork,
		Wrapped: cause,
	}
	if !IsConnectivityError(fmt.Errorf("outer: %w", failover)) {
		t.Fatal("expected connectivity error through FailoverError chain")
	}
}

func TestIsConnectivityError_FallbackExhausted(t *testing.T) {
	allConnectivity := &FallbackExhaustedError{Attempts: []FallbackAttempt{
		{Provider: "openai", Model: "a", Error: providerWrapped(dialError(connectivityTimeoutError{}))},
		{Provider: "openai", Model: "b", Error: providerWrapped(dialError(&os.SyscallError{
			Syscall: "connect",
			Err:     syscall.ECONNREFUSED,
		}))},
	}}
	if !IsConnectivityError(allConnectivity) {
		t.Fatal("expected all-connectivity fallback exhaustion to be a connectivity error")
	}

	mixed := &FallbackExhaustedError{Attempts: []FallbackAttempt{
		{Provider: "openai", Model: "a", Error: providerWrapped(dialError(connectivityTimeoutError{}))},
		{Provider: "openai", Model: "b", Error: &FailoverError{Reason: FailoverTimeout, Status: 503}},
	}}
	if IsConnectivityError(mixed) {
		t.Fatal("mixed fallback exhaustion should not be labeled connectivity")
	}

	allSkipped := &FallbackExhaustedError{Attempts: []FallbackAttempt{
		{Provider: "openai", Model: "a", Skipped: true, Error: errors.New("cooldown")},
	}}
	if IsConnectivityError(allSkipped) {
		t.Fatal("fallback exhaustion with no actual attempt should not be connectivity")
	}
}

func TestIsConnectivityError_TimeoutBudget(t *testing.T) {
	// Sanity check that the simulated dial timeout is well below the 8s default;
	// this keeps the tests themselves fast and documents the intended budget.
	if common.DefaultDialTimeout > 30*time.Second {
		t.Fatalf("DefaultDialTimeout = %v, want a short dial budget", common.DefaultDialTimeout)
	}
}
