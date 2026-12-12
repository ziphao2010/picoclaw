// PicoClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

package providers

import (
	"context"
	"errors"
	"net"
	"syscall"
)

// IsConnectivityError reports whether err was caused by failing to reach the
// provider endpoint before any HTTP exchange happened: dial timeouts, refused
// connections, unreachable networks or hosts, and DNS resolution failures.
//
// Timeouts that happen after the connection is established (HTTP 408/5xx or a
// response read timeout) are intentionally not connectivity errors so their
// existing retry behavior is preserved.
func IsConnectivityError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}

	if connectivityByType(err) {
		return true
	}

	// FallbackExhaustedError does not unwrap its attempts, so inspect them
	// directly instead of relying on the aggregate message.
	var exhausted *FallbackExhaustedError
	if errors.As(err, &exhausted) && exhausted != nil {
		failed := 0
		for _, attempt := range exhausted.Attempts {
			if attempt.Skipped {
				continue
			}
			failed++
			if !IsConnectivityError(attempt.Error) {
				return false
			}
		}
		return failed > 0
	}

	// A non-dial timeout means we already reached the endpoint; keep the
	// upstream timeout handling for it.
	if errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return false
	}

	// Fall back to message-based classification for errors that lost their
	// concrete type while being wrapped.
	failErr := ClassifyError(err, "", "")
	if failErr == nil {
		return false
	}
	switch failErr.Reason {
	case FailoverNetwork:
		return true
	case FailoverTimeout:
		return failErr.Status == 0
	}
	return false
}

// connectivityByType matches concrete transport-layer errors produced while
// dialing the endpoint. It walks the full error chain, so provider wrappers
// such as fmt.Errorf("failed to send request: %w", err) still match.
func connectivityByType(err error) bool {
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return true
	}

	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Op == "dial" {
		return true
	}

	for _, target := range []error{
		syscall.ECONNREFUSED,
		syscall.EHOSTUNREACH,
		syscall.ENETUNREACH,
		syscall.ENETDOWN,
	} {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}
