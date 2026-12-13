package commands

import (
	"strings"
	"testing"
)

func TestConfirmCommand_UsageAndInvalidCode(t *testing.T) {
	setupCommandTest(t)
	rt := &Runtime{}

	reply, _ := runCommand(t, rt, Request{Text: "/confirm"})
	if reply != "用法：/confirm <码>" {
		t.Fatalf("missing code reply=%q", reply)
	}

	reply, _ = runCommand(t, rt, Request{Text: "/confirm ZZZZZZ", SenderID: "alice"})
	if reply != "确认码无效或已过期" {
		t.Fatalf("invalid code reply=%q", reply)
	}
}

func TestConfirmCommand_IsOneTimeUse(t *testing.T) {
	setupCommandTest(t)
	var writes int
	rt := &Runtime{
		ConfigWrite: func(string, any) (string, error) {
			writes++
			return "已保存", nil
		},
	}

	reply, _ := runCommand(t, rt, Request{
		Text:     "/config set gateway.port 9090",
		SenderID: "alice",
		Channel:  "qq",
	})
	code := extractConfirmationCode(t, reply)

	_, _ = runCommand(t, rt, Request{Text: "/confirm " + code, SenderID: "alice", Channel: "qq"})
	if writes != 1 {
		t.Fatalf("first confirmation writes=%d, want 1", writes)
	}

	secondReply, _ := runCommand(t, rt, Request{Text: "/confirm " + code, SenderID: "alice", Channel: "qq"})
	if secondReply != "确认码无效或已过期" {
		t.Fatalf("second confirmation reply=%q, want invalid", secondReply)
	}
	if writes != 1 {
		t.Fatalf("writes after second confirmation=%d, want 1", writes)
	}
}

func TestConfirmCommand_ExpiresAfterSixtySeconds(t *testing.T) {
	setupCommandTest(t)
	rt := &Runtime{
		ConfigWrite: func(string, any) (string, error) {
			t.Fatal("expired confirmation must not write")
			return "", nil
		},
	}

	reply, _ := runCommand(t, rt, Request{
		Text:     "/config set gateway.port 9090",
		SenderID: "alice",
	})
	code := extractConfirmationCode(t, reply)

	commandTestClock = commandTestClock.Add(61 * secondsForTest())
	expiredReply, _ := runCommand(t, rt, Request{Text: "/confirm " + code, SenderID: "alice"})
	if expiredReply != "确认码无效或已过期" {
		t.Fatalf("expired confirmation reply=%q", expiredReply)
	}
}

func TestConfirmCommand_RejectsOtherSenders(t *testing.T) {
	setupCommandTest(t)
	var writes int
	rt := &Runtime{
		ConfigWrite: func(string, any) (string, error) {
			writes++
			return "已保存", nil
		},
	}

	reply, _ := runCommand(t, rt, Request{
		Text:     "/config set gateway.port 9090",
		SenderID: "alice",
		Channel:  "qq",
	})
	code := extractConfirmationCode(t, reply)

	otherReply, _ := runCommand(t, rt, Request{Text: "/confirm " + code, SenderID: "bob", Channel: "qq"})
	if otherReply != "确认码不属于你" {
		t.Fatalf("other sender reply=%q", otherReply)
	}
	if writes != 0 {
		t.Fatalf("writes by other sender=%d, want 0", writes)
	}

	ownerReply, _ := runCommand(t, rt, Request{Text: "/confirm " + code, SenderID: "alice", Channel: "qq"})
	if ownerReply != "已保存" {
		t.Fatalf("owner confirmation reply=%q, want success", ownerReply)
	}
	if writes != 1 {
		t.Fatalf("writes by owner=%d, want 1", writes)
	}
}

func TestConfirmCommand_ReportsWriteError(t *testing.T) {
	setupCommandTest(t)
	rt := &Runtime{
		ConfigWrite: func(string, any) (string, error) {
			return "", errForTest("磁盘只读")
		},
	}

	reply, _ := runCommand(t, rt, Request{
		Text:     "/config set gateway.port 9090",
		SenderID: "alice",
	})
	code := extractConfirmationCode(t, reply)

	confirmReply, _ := runCommand(t, rt, Request{Text: "/confirm " + code, SenderID: "alice"})
	if !strings.Contains(confirmReply, "保存失败") || !strings.Contains(confirmReply, "磁盘只读") {
		t.Fatalf("confirm reply=%q, want write error", confirmReply)
	}
}
