package commands

import (
	"context"
	"fmt"
)

func restartCommand() Definition {
	return Definition{
		Name:        "restart",
		Description: "重启网关（需 /confirm 确认）",
		Usage:       "/restart",
		Handler:     handleRestartCommand,
	}
}

func handleRestartCommand(_ context.Context, req Request, rt *Runtime) error {
	if rt == nil || rt.Restart == nil {
		return req.Reply("重启不可用。")
	}
	if !restartAllowed() {
		return req.Reply("重启太频繁，请稍后再试")
	}

	code := registerPendingAction(pendingAction{
		Kind:    pendingActionRestart,
		Sender:  req.SenderID,
		Channel: req.Channel,
	})
	return req.Reply(fmt.Sprintf(
		"即将重启网关（约 2 秒后开始，期间短暂不可用）；发送 /confirm %s 生效（60 秒内有效）",
		code,
	))
}
