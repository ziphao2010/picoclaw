package commands

import (
	"strings"
	"testing"
	"time"
)

func TestRestartCommand_RequiresConfirmation(t *testing.T) {
	setupCommandTest(t)
	var restarts int
	rt := &Runtime{
		Restart: func() error {
			restarts++
			return nil
		},
	}

	reply, _ := runCommand(t, rt, Request{Text: "/restart", SenderID: "alice", Channel: "qq"})
	if restarts != 0 {
		t.Fatalf("restart ran before confirmation")
	}
	if !strings.Contains(reply, "即将重启网关") || !strings.Contains(reply, "/confirm") {
		t.Fatalf("reply=%q, want restart confirmation", reply)
	}
	code := extractConfirmationCode(t, reply)

	confirmReply, _ := runCommand(t, rt, Request{Text: "/confirm " + code, SenderID: "alice", Channel: "qq"})
	if restarts != 1 {
		t.Fatalf("restarts=%d, want 1", restarts)
	}
	if confirmReply != "已安排重启：约 2 秒后开始，届时会短暂离线。" {
		t.Fatalf("confirm reply=%q", confirmReply)
	}
}

func TestRestartCommand_Cooldown(t *testing.T) {
	setupCommandTest(t)
	rt := &Runtime{
		Restart: func() error { return nil },
	}

	reply, _ := runCommand(t, rt, Request{Text: "/restart", SenderID: "alice"})
	code := extractConfirmationCode(t, reply)
	_, _ = runCommand(t, rt, Request{Text: "/confirm " + code, SenderID: "alice"})

	tooFrequentReply, _ := runCommand(t, rt, Request{Text: "/restart", SenderID: "alice"})
	if !strings.Contains(tooFrequentReply, "重启太频繁，请稍后再试") {
		t.Fatalf("second restart reply=%q, want cooldown message", tooFrequentReply)
	}

	commandTestClock = commandTestClock.Add(61 * secondsForTest())
	allowedReply, _ := runCommand(t, rt, Request{Text: "/restart", SenderID: "alice"})
	if !strings.Contains(allowedReply, "/confirm") {
		t.Fatalf("restart after cooldown reply=%q, want a new confirmation", allowedReply)
	}
}

func TestRestartCommand_ReportsRestartError(t *testing.T) {
	setupCommandTest(t)
	rt := &Runtime{
		Restart: func() error { return errForTest("systemd-run 不可用") },
	}

	reply, _ := runCommand(t, rt, Request{Text: "/restart", SenderID: "alice"})
	code := extractConfirmationCode(t, reply)

	confirmReply, _ := runCommand(t, rt, Request{Text: "/confirm " + code, SenderID: "alice"})
	if !strings.Contains(confirmReply, "重启失败") || !strings.Contains(confirmReply, "systemd-run 不可用") {
		t.Fatalf("confirm reply=%q, want restart error", confirmReply)
	}

	// A failed restart must not start the cooldown window.
	retryReply, _ := runCommand(t, rt, Request{Text: "/restart", SenderID: "alice"})
	if !strings.Contains(retryReply, "/confirm") {
		t.Fatalf("retry after failure reply=%q, want a new confirmation", retryReply)
	}
}

func TestRestartCommand_Unavailable(t *testing.T) {
	setupCommandTest(t)
	reply, _ := runCommand(t, &Runtime{}, Request{Text: "/restart"})
	if reply != "重启不可用。" {
		t.Fatalf("reply=%q, want unavailable message", reply)
	}
}

func secondsForTest() time.Duration {
	return time.Second
}
