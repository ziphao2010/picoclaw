package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/sipeed/picoclaw/pkg/config"
)

const (
	configListMaxLines    = 80
	configDisplayMaxRunes = 80
)

var configDangerousPrefixes = []string{
	"model_list",
	"channel_list",
	"channels",
	"gateway",
	"tools",
	"hooks",
	"isolation",
}

type configEntry struct {
	Path  string
	Value string
}

func configCommand() Definition {
	return Definition{
		Name:        "config",
		Description: "查看或修改设置（危险项需 /confirm 确认）",
		Usage:       "/config <list|get|set|unset> [参数]",
		Handler:     handleConfigCommand,
	}
}

func handleConfigCommand(_ context.Context, req Request, rt *Runtime) error {
	switch normalizeCommandName(nthToken(req.Text, 1)) {
	case "list":
		return handleConfigList(req, rt)
	case "get":
		return handleConfigGet(req, rt)
	case "set":
		return handleConfigSet(req, rt)
	case "unset":
		return handleConfigUnset(req, rt)
	case "":
		return req.Reply(configHelpText())
	default:
		return req.Reply("用法：/config <list|get|set|unset> [参数]")
	}
}

func configHelpText() string {
	return strings.Join([]string{
		"用法：",
		"/config list [前缀] — 列出设置项",
		"/config get <路径> [--show] — 查看设置项（--show 显示密钥明文）",
		"/config set <路径> <值> — 修改设置项",
		"/config unset <路径> — 删除设置项",
		"",
		"路径示例：agents.defaults.model_name、model_list[1].api_base",
		"修改危险项、密钥或删除设置会要求发送 /confirm <码> 确认。",
	}, "\n")
}

func handleConfigList(req Request, rt *Runtime) error {
	if rt == nil || rt.Config == nil {
		return req.Reply("配置不可用。")
	}

	data, err := json.Marshal(rt.Config)
	if err != nil {
		return req.Reply("读取配置失败：" + err.Error())
	}

	var root any
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&root); err != nil {
		return req.Reply("读取配置失败：" + err.Error())
	}

	entries := make([]configEntry, 0, 128)
	flattenConfigValue("", root, &entries)

	prefix := strings.TrimSpace(nthToken(req.Text, 2))
	matched := make([]configEntry, 0, len(entries))
	for _, entry := range entries {
		if prefix != "" && !configPathMatchesPrefix(entry.Path, prefix) {
			continue
		}
		matched = append(matched, entry)
	}
	if len(matched) == 0 {
		return req.Reply("没有匹配的设置项。")
	}

	total := len(matched)
	if len(matched) > configListMaxLines {
		matched = matched[:configListMaxLines]
	}

	lines := make([]string, 0, len(matched)+1)
	for _, entry := range matched {
		lines = append(lines, entry.Path+" = "+entry.Value)
	}
	if total > configListMaxLines {
		lines = append(lines, fmt.Sprintf("还有 %d 项，用前缀缩小范围", total-configListMaxLines))
	}
	return req.Reply(strings.Join(lines, "\n"))
}

func flattenConfigValue(path string, value any, out *[]configEntry) {
	switch typed := value.(type) {
	case map[string]any:
		if len(typed) == 0 {
			*out = append(*out, configEntry{Path: path, Value: "{}"})
			return
		}
		keys := make([]string, 0, len(typed))
		for key := range typed {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			flattenConfigValue(joinConfigPath(path, key), typed[key], out)
		}
	case []any:
		if len(typed) == 0 {
			*out = append(*out, configEntry{Path: path, Value: "[]"})
			return
		}
		for index, item := range typed {
			flattenConfigValue(fmt.Sprintf("%s[%d]", path, index), item, out)
		}
	default:
		*out = append(*out, configEntry{
			Path:  path,
			Value: formatConfigValue(value),
		})
	}
}

func joinConfigPath(parent, key string) string {
	if parent == "" {
		return key
	}
	return parent + "." + key
}

func handleConfigGet(req Request, rt *Runtime) error {
	keyPath := nthToken(req.Text, 2)
	if keyPath == "" {
		return req.Reply("用法：/config get <路径> [--show]")
	}
	showSecret := false
	for _, token := range strings.Fields(req.Text) {
		if token == "--show" {
			showSecret = true
			break
		}
	}

	if rt == nil || rt.ConfigRead == nil {
		return req.Reply("配置读取不可用。")
	}

	value, found, masked, err := rt.ConfigRead(keyPath, showSecret)
	if err != nil {
		return req.Reply("读取失败：" + err.Error())
	}
	if masked {
		return req.Reply(fmt.Sprintf(
			"密钥已配置（明文需 --show）；发 /config get %s --show 查看明文",
			keyPath,
		))
	}
	if !found {
		return req.Reply(fmt.Sprintf("路径不存在：%s（可用 /config list 查看）", keyPath))
	}
	return req.Reply(formatConfigValue(value))
}

func handleConfigSet(req Request, rt *Runtime) error {
	keyPath := nthToken(req.Text, 2)
	rawValue := remainderAfterToken(req.Text, 2)
	if keyPath == "" || rawValue == "" {
		return req.Reply("用法：/config set <路径> <值>")
	}
	if !allowConfigMutation(req.SenderID) {
		return req.Reply("操作太频繁")
	}

	secretPath := config.IsSecretConfigPath(keyPath)
	if secretPath && len(strings.Fields(rawValue)) != 1 {
		return req.Reply("密钥值不能包含空格")
	}

	value := parseConfigValue(rawValue)
	if secretPath {
		secretValue, ok := configSecretString(value)
		if !ok {
			return req.Reply("密钥值必须是字符串")
		}
		if strings.TrimSpace(secretValue) == "" {
			return req.Reply("密钥值不能为空")
		}
		value = secretValue
	}

	if isDangerousConfigPath(keyPath) {
		code := registerPendingAction(pendingAction{
			Kind:    pendingActionConfigSet,
			Sender:  req.SenderID,
			Channel: req.Channel,
			KeyPath: keyPath,
			Value:   value,
		})
		summary := formatConfigValue(value)
		if secretPath {
			summary = "****"
		}
		return req.Reply(fmt.Sprintf(
			"即将修改：%s = %s\n发送 /confirm %s 生效（60 秒内有效）",
			keyPath, summary, code,
		))
	}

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

func handleConfigUnset(req Request, rt *Runtime) error {
	keyPath := nthToken(req.Text, 2)
	if keyPath == "" {
		return req.Reply("用法：/config unset <路径>")
	}
	if !allowConfigMutation(req.SenderID) {
		return req.Reply("操作太频繁")
	}

	code := registerPendingAction(pendingAction{
		Kind:    pendingActionConfigUnset,
		Sender:  req.SenderID,
		Channel: req.Channel,
		KeyPath: keyPath,
	})
	return req.Reply(fmt.Sprintf(
		"即将删除：%s\n发送 /confirm %s 生效（60 秒内有效）",
		keyPath, code,
	))
}

func parseConfigValue(raw string) any {
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()

	var value any
	if err := decoder.Decode(&value); err != nil {
		return raw
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return raw
	}
	return value
}

func configSecretString(value any) (string, bool) {
	switch typed := value.(type) {
	case string:
		return typed, true
	case json.Number:
		return typed.String(), true
	case bool:
		return strconv.FormatBool(typed), true
	default:
		return "", false
	}
}

func formatConfigValue(value any) string {
	switch typed := value.(type) {
	case nil:
		return "null"
	case string:
		return truncateConfigDisplay(typed)
	case json.Number:
		return typed.String()
	case bool:
		return strconv.FormatBool(typed)
	default:
		data, err := json.Marshal(value)
		if err != nil {
			return truncateConfigDisplay(fmt.Sprint(value))
		}
		return truncateConfigDisplay(string(data))
	}
}

func truncateConfigDisplay(text string) string {
	runes := []rune(text)
	if len(runes) <= configDisplayMaxRunes {
		return text
	}
	return string(runes[:configDisplayMaxRunes-1]) + "…"
}

func isDangerousConfigPath(keyPath string) bool {
	if config.IsSecretConfigPath(keyPath) {
		return true
	}
	if keyPath == "agents.defaults.workspace" {
		return true
	}
	for _, prefix := range configDangerousPrefixes {
		if configPathMatchesPrefix(keyPath, prefix) {
			return true
		}
	}
	return false
}

func configPathMatchesPrefix(keyPath, prefix string) bool {
	prefix = strings.TrimSuffix(strings.TrimSpace(prefix), ".")
	if prefix == "" {
		return true
	}
	return keyPath == prefix ||
		strings.HasPrefix(keyPath, prefix+".") ||
		strings.HasPrefix(keyPath, prefix+"[")
}

// remainderAfterToken returns the raw text after the n-th whitespace-delimited
// token, preserving inner spaces so values like "hello world" survive.
func remainderAfterToken(input string, n int) string {
	rest := strings.TrimSpace(input)
	for i := 0; i <= n; i++ {
		end := strings.IndexFunc(rest, unicode.IsSpace)
		if end < 0 {
			return ""
		}
		rest = strings.TrimLeftFunc(rest[end:], unicode.IsSpace)
	}
	return rest
}
