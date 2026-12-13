package commands

import (
	"context"
	"strings"
)

func confirmCommand() Definition {
	return Definition{
		Name:        "confirm",
		Description: "确认待执行的设置修改或重启",
		Usage:       "/confirm <码>",
		Handler:     handleConfirmCommand,
	}
}

func handleConfirmCommand(_ context.Context, req Request, rt *Runtime) error {
	code := strings.ToUpper(nthToken(req.Text, 1))
	if code == "" {
		return req.Reply("用法：/confirm <码>")
	}

	action, status := consumePendingAction(code, req.SenderID, req.Channel)
	switch status {
	case pendingActionMissing, pendingActionExpired:
		return req.Reply("确认码无效或已过期")
	case pendingActionNotYours:
		return req.Reply("确认码不属于你")
	}

	switch action.Kind {
	case pendingActionConfigSet:
		return replyConfigWrite(req, rt, action.KeyPath, action.Value)
	case pendingActionConfigUnset:
		return replyConfigUnset(req, rt, action.KeyPath)
	case pendingActionRestart:
		if rt == nil || rt.Restart == nil {
			return req.Reply("重启不可用。")
		}
		if !beginRestart() {
			return req.Reply("重启太频繁，请稍后再试")
		}
		if err := rt.Restart(); err != nil {
			cancelRestart()
			return req.Reply("重启失败：" + err.Error())
		}
		return req.Reply("已安排重启：约 2 秒后开始，届时会短暂离线。")
	default:
		return req.Reply("确认码无效或已过期")
	}
}

func replyConfigWrite(req Request, rt *Runtime, keyPath string, value any) error {
	if rt == nil || rt.ConfigWrite == nil {
		return req.Reply("配置写入不可用。")
	}
	note, err := rt.ConfigWrite(keyPath, value)
	if err != nil {
		return req.Reply("保存失败：" + err.Error())
	}
	if strings.TrimSpace(note) == "" {
		note = "已保存"
	}
	return req.Reply(note)
}

func replyConfigUnset(req Request, rt *Runtime, keyPath string) error {
	if rt == nil || rt.ConfigUnset == nil {
		return req.Reply("配置删除不可用。")
	}
	note, err := rt.ConfigUnset(keyPath)
	if err != nil {
		return req.Reply("删除失败：" + err.Error())
	}
	if strings.TrimSpace(note) == "" {
		note = "已保存"
	}
	return req.Reply(note)
}
