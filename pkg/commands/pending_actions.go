package commands

import (
	"crypto/rand"
	"strings"
	"sync"
	"time"
)

// now is injectable so confirmation expiry and rate limits stay testable.
var now = time.Now

type pendingActionKind string

const (
	pendingActionConfigSet   pendingActionKind = "config_set"
	pendingActionConfigUnset pendingActionKind = "config_unset"
	pendingActionRestart     pendingActionKind = "restart"
)

const (
	pendingActionTTL = 60 * time.Second
	restartCooldown  = 60 * time.Second

	confirmationCodeLength = 6
	maxPendingActions      = 256
	maxMutationsPerMinute  = 10
)

// Ambiguous characters (0/O, 1/I) are left out so codes are easy to retype.
const confirmationCodeAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"

type pendingAction struct {
	Kind      pendingActionKind
	Sender    string
	Channel   string
	KeyPath   string
	Value     any
	ExpiresAt time.Time
}

type pendingActionStatus int

const (
	pendingActionMissing pendingActionStatus = iota
	pendingActionExpired
	pendingActionNotYours
	pendingActionOK
)

var (
	pendingActionsMu sync.Mutex
	pendingActions   = make(map[string]pendingAction)

	restartStateMu     sync.Mutex
	restartLastApplied time.Time

	mutationRateMu sync.Mutex
	mutationRate   = make(map[string]*mutationRateWindow)
)

type mutationRateWindow struct {
	start time.Time
	count int
}

func newConfirmationCode() string {
	buf := make([]byte, confirmationCodeLength)
	if _, err := rand.Read(buf); err != nil {
		// A clock-derived code is only a fallback; it still satisfies the
		// 6-character uppercase alphanumeric contract.
		n := uint64(now().UnixNano())
		for i := range buf {
			buf[i] = byte(n >> (8 * i))
		}
	}

	code := make([]byte, confirmationCodeLength)
	for i, b := range buf {
		code[i] = confirmationCodeAlphabet[int(b)%len(confirmationCodeAlphabet)]
	}
	return string(code)
}

func pruneExpiredPendingActionsLocked(at time.Time) {
	for code, action := range pendingActions {
		if !at.Before(action.ExpiresAt) {
			delete(pendingActions, code)
		}
	}
}

// registerPendingAction stores a pending operation and returns its code.
func registerPendingAction(action pendingAction) string {
	pendingActionsMu.Lock()
	defer pendingActionsMu.Unlock()

	at := now()
	pruneExpiredPendingActionsLocked(at)
	action.ExpiresAt = at.Add(pendingActionTTL)

	for len(pendingActions) >= maxPendingActions {
		// Evict the entry that expires first; all entries came from a bounded
		// set of live senders, so this only drops the oldest requests.
		oldestCode := ""
		var oldest time.Time
		for code, candidate := range pendingActions {
			if oldestCode == "" || candidate.ExpiresAt.Before(oldest) {
				oldestCode, oldest = code, candidate.ExpiresAt
			}
		}
		delete(pendingActions, oldestCode)
	}

	for {
		code := newConfirmationCode()
		if _, exists := pendingActions[code]; exists {
			continue
		}
		pendingActions[code] = action
		return code
	}
}

// consumePendingAction validates and removes a pending action for the caller.
func consumePendingAction(code, sender, channel string) (pendingAction, pendingActionStatus) {
	code = strings.ToUpper(strings.TrimSpace(code))
	if code == "" {
		return pendingAction{}, pendingActionMissing
	}

	pendingActionsMu.Lock()
	defer pendingActionsMu.Unlock()

	action, ok := pendingActions[code]
	if !ok {
		return pendingAction{}, pendingActionMissing
	}

	at := now()
	if !at.Before(action.ExpiresAt) {
		delete(pendingActions, code)
		return pendingAction{}, pendingActionExpired
	}
	if action.Sender != sender || action.Channel != channel {
		return pendingAction{}, pendingActionNotYours
	}

	delete(pendingActions, code)
	return action, pendingActionOK
}

// allowConfigMutation enforces the per-sender set/unset rate limit.
func allowConfigMutation(sender string) bool {
	mutationRateMu.Lock()
	defer mutationRateMu.Unlock()

	at := now()
	window := mutationRate[sender]
	if window == nil || at.Sub(window.start) >= time.Minute {
		mutationRate[sender] = &mutationRateWindow{start: at, count: 1}
		return true
	}
	if window.count >= maxMutationsPerMinute {
		return false
	}
	window.count++
	return true
}

// restartAllowed reports whether the global restart cooldown has elapsed.
func restartAllowed() bool {
	restartStateMu.Lock()
	defer restartStateMu.Unlock()

	return restartLastApplied.IsZero() || now().Sub(restartLastApplied) >= restartCooldown
}

// beginRestart atomically checks the cooldown and reserves the window so two
// concurrent confirmations cannot schedule two restarts.
func beginRestart() bool {
	restartStateMu.Lock()
	defer restartStateMu.Unlock()

	at := now()
	if !restartLastApplied.IsZero() && at.Sub(restartLastApplied) < restartCooldown {
		return false
	}
	restartLastApplied = at
	return true
}

// cancelRestart releases the reserved window after a failed restart attempt.
func cancelRestart() {
	restartStateMu.Lock()
	defer restartStateMu.Unlock()

	restartLastApplied = time.Time{}
}

// resetCommandStateForTests clears global command state between tests.
func resetCommandStateForTests() {
	pendingActionsMu.Lock()
	pendingActions = make(map[string]pendingAction)
	pendingActionsMu.Unlock()

	restartStateMu.Lock()
	restartLastApplied = time.Time{}
	restartStateMu.Unlock()

	mutationRateMu.Lock()
	mutationRate = make(map[string]*mutationRateWindow)
	mutationRateMu.Unlock()
}
