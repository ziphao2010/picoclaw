package commands

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sipeed/picoclaw/pkg/config"
)

func errForTest(message string) error {
	return errors.New(message)
}

var commandTestClock = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func setupCommandTest(t *testing.T) {
	t.Helper()
	resetCommandStateForTests()
	commandTestClock = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	now = func() time.Time { return commandTestClock }
	t.Cleanup(func() {
		now = time.Now
		resetCommandStateForTests()
	})
}

func runCommand(t *testing.T, rt *Runtime, req Request) (string, ExecuteResult) {
	t.Helper()
	ex := NewExecutor(NewRegistry(BuiltinDefinitions()), rt)
	var reply string
	req.Reply = func(text string) error {
		reply = text
		return nil
	}
	res := ex.Execute(context.Background(), req)
	return reply, res
}

var confirmCodePattern = regexp.MustCompile(`\b[A-Z0-9]{6}\b`)

func extractConfirmationCode(t *testing.T, reply string) string {
	t.Helper()
	fields := strings.Fields(reply)
	for i, field := range fields {
		if field == "/confirm" && i+1 < len(fields) {
			code := strings.TrimSpace(fields[i+1])
			if !confirmCodePattern.MatchString(code) {
				t.Fatalf("confirmation code %q in reply %q is not 6 uppercase alphanumerics", code, reply)
			}
			return code
		}
	}
	t.Fatalf("reply %q does not contain a /confirm code", reply)
	return ""
}

func testListConfig() *config.Config {
	return &config.Config{
		Agents: config.AgentsConfig{
			Defaults: config.AgentDefaults{ModelName: "test-model"},
		},
		Channels: config.ChannelsConfig{
			"telegram": {
				Enabled: true,
				Type:    "telegram",
				// The real Config marshaler emits a placeholder for secret
				// fields; this raw settings node exercises that display path.
				Settings: config.RawNode(`{"token":"[NOT_HERE]"}`),
			},
		},
	}
}

func TestConfigCommand_HelpListsAllSubcommands(t *testing.T) {
	setupCommandTest(t)
	rt := &Runtime{Config: testListConfig()}

	reply, res := runCommand(t, rt, Request{Text: "/config"})
	if res.Outcome != OutcomeHandled {
		t.Fatalf("/config outcome=%v, want=%v", res.Outcome, OutcomeHandled)
	}
	for _, want := range []string{
		"/config list",
		"/config get",
		"/config set",
		"/config unset",
		"--show",
		"agents.defaults.model_name",
		"model_list[1].api_base",
		"/confirm",
	} {
		if !strings.Contains(reply, want) {
			t.Fatalf("/config help reply=%q, want it to contain %q", reply, want)
		}
	}
}

func TestConfigCommand_ListFlattensConfigAndFiltersPrefix(t *testing.T) {
	setupCommandTest(t)
	rt := &Runtime{Config: testListConfig()}

	reply, res := runCommand(t, rt, Request{Text: "/config list"})
	if res.Outcome != OutcomeHandled {
		t.Fatalf("list outcome=%v, want=%v", res.Outcome, OutcomeHandled)
	}
	if !strings.Contains(reply, "agents.defaults.model_name = test-model") {
		t.Fatalf("list reply=%q, want model_name line", reply)
	}
	if !strings.Contains(reply, "channel_list.telegram.settings.token = [NOT_HERE]") {
		t.Fatalf("list reply=%q, want masked secret line", reply)
	}

	reply, _ = runCommand(t, rt, Request{Text: "/config list agents.defaults.model_name"})
	if reply != "agents.defaults.model_name = test-model" {
		t.Fatalf("filtered list reply=%q, want only the matching line", reply)
	}

	reply, _ = runCommand(t, rt, Request{Text: "/config list model_list"})
	if strings.Contains(reply, "agents.defaults.model_name") {
		t.Fatalf("filtered list reply=%q, must not contain unrelated paths", reply)
	}
}

func TestConfigCommand_ListCapsAtEightyLines(t *testing.T) {
	setupCommandTest(t)
	cfg := &config.Config{}
	for i := 0; i < 40; i++ {
		cfg.ModelList = append(cfg.ModelList, &config.ModelConfig{
			ModelName: "model-" + string(rune('a'+i%26)),
			Provider:  "openai",
			Model:     "gpt-4o-mini",
		})
	}
	rt := &Runtime{Config: cfg}

	reply, _ := runCommand(t, rt, Request{Text: "/config list"})
	if !strings.Contains(reply, "还有") || !strings.Contains(reply, "用前缀缩小范围") {
		t.Fatalf("list reply=%q, want truncation hint", reply)
	}
	lines := strings.Split(reply, "\n")
	dataLines := 0
	for _, line := range lines {
		if strings.Contains(line, " = ") {
			dataLines++
		}
	}
	if dataLines != 80 {
		t.Fatalf("list returned %d data lines, want 80", dataLines)
	}
}

func TestConfigCommand_ListUnavailableWithoutConfig(t *testing.T) {
	setupCommandTest(t)
	reply, _ := runCommand(t, &Runtime{}, Request{Text: "/config list"})
	if reply != "配置不可用。" {
		t.Fatalf("list reply=%q, want unavailable message", reply)
	}
}

func TestConfigCommand_GetPlainValue(t *testing.T) {
	setupCommandTest(t)
	rt := &Runtime{
		ConfigRead: func(keyPath string, showSecret bool) (any, bool, bool, error) {
			if keyPath != "agents.defaults.model_name" || showSecret {
				t.Fatalf("ConfigRead(%q, %v), want plain read", keyPath, showSecret)
			}
			return "gpt-4o", true, false, nil
		},
	}

	reply, _ := runCommand(t, rt, Request{Text: "/config get agents.defaults.model_name"})
	if reply != "gpt-4o" {
		t.Fatalf("get reply=%q, want gpt-4o", reply)
	}
}

func TestConfigCommand_GetMissingPath(t *testing.T) {
	setupCommandTest(t)
	rt := &Runtime{
		ConfigRead: func(string, bool) (any, bool, bool, error) {
			return nil, false, false, nil
		},
	}

	reply, _ := runCommand(t, rt, Request{Text: "/config get agents.defaults.nope"})
	want := "路径不存在：agents.defaults.nope（可用 /config list 查看）"
	if reply != want {
		t.Fatalf("get reply=%q, want %q", reply, want)
	}
}

func TestConfigCommand_GetMaskedSecret(t *testing.T) {
	setupCommandTest(t)
	rt := &Runtime{
		ConfigRead: func(keyPath string, showSecret bool) (any, bool, bool, error) {
			if showSecret {
				t.Fatal("masked read must not request the plaintext")
			}
			return nil, true, true, nil
		},
	}

	reply, _ := runCommand(t, rt, Request{Text: "/config get tools.web.brave.api_keys[0]"})
	if !strings.Contains(reply, "密钥已配置") {
		t.Fatalf("get reply=%q, want masked secret hint", reply)
	}
	if !strings.Contains(reply, "--show") {
		t.Fatalf("get reply=%q, want --show hint", reply)
	}
}

func TestConfigCommand_GetSecretWithShow(t *testing.T) {
	setupCommandTest(t)
	rt := &Runtime{
		ConfigRead: func(keyPath string, showSecret bool) (any, bool, bool, error) {
			if keyPath != "tools.web.brave.api_keys[0]" || !showSecret {
				t.Fatalf("ConfigRead(%q, %v), want plaintext secret read", keyPath, showSecret)
			}
			return "sk-live-123", true, false, nil
		},
	}

	reply, _ := runCommand(t, rt, Request{Text: "/config get tools.web.brave.api_keys[0] --show"})
	if reply != "sk-live-123" {
		t.Fatalf("get --show reply=%q, want plaintext", reply)
	}
}

func TestConfigCommand_SetSafeValueCallsWrite(t *testing.T) {
	setupCommandTest(t)
	var gotPath string
	var gotValue any
	rt := &Runtime{
		ConfigWrite: func(keyPath string, value any) (string, error) {
			gotPath, gotValue = keyPath, value
			return "已保存并热重载", nil
		},
	}

	reply, _ := runCommand(t, rt, Request{Text: "/config set agents.defaults.temperature 0.5"})
	if gotPath != "agents.defaults.temperature" {
		t.Fatalf("ConfigWrite path=%q", gotPath)
	}
	if gotValue != json.Number("0.5") {
		t.Fatalf("ConfigWrite value=%#v, want json.Number(0.5)", gotValue)
	}
	if reply != "已保存并热重载" {
		t.Fatalf("set reply=%q, want callback note", reply)
	}
}

func TestConfigCommand_SetValueParsing(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want any
	}{
		{name: "bool", raw: "true", want: true},
		{name: "number", raw: "3", want: json.Number("3")},
		{name: "json string", raw: `"文本"`, want: "文本"},
		{name: "array", raw: "[1,2]", want: []any{json.Number("1"), json.Number("2")}},
		{name: "object", raw: `{"a":1}`, want: map[string]any{"a": json.Number("1")}},
		{name: "bare string", raw: "hello world", want: "hello world"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setupCommandTest(t)
			var got any
			rt := &Runtime{
				ConfigWrite: func(_ string, value any) (string, error) {
					got = value
					return "已保存", nil
				},
			}

			_, _ = runCommand(t, rt, Request{Text: "/config set agents.defaults.model_name " + tc.raw})
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ConfigWrite value=%#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestConfigCommand_SetDangerousRequiresConfirmation(t *testing.T) {
	cases := []struct {
		name  string
		text  string
		path  string
		value any
	}{
		{
			name:  "model list",
			text:  "/config set model_list[0].api_base https://api.example.com/v1",
			path:  "model_list[0].api_base",
			value: "https://api.example.com/v1",
		},
		{name: "gateway", text: "/config set gateway.port 9090", path: "gateway.port", value: json.Number("9090")},
		{
			name:  "secret",
			text:  "/config set tools.web.brave.api_keys[0] sk-live-1",
			path:  "tools.web.brave.api_keys[0]",
			value: "sk-live-1",
		},
		{
			name:  "workspace",
			text:  "/config set agents.defaults.workspace /tmp/ws",
			path:  "agents.defaults.workspace",
			value: "/tmp/ws",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setupCommandTest(t)
			var writes int
			rt := &Runtime{
				ConfigWrite: func(_ string, _ any) (string, error) {
					writes++
					return "已保存", nil
				},
			}

			reply, _ := runCommand(t, rt, Request{Text: tc.text, SenderID: "alice", Channel: "qq"})
			if writes != 0 {
				t.Fatalf("dangerous set wrote %d times before confirmation", writes)
			}
			if !strings.Contains(reply, "/confirm") {
				t.Fatalf("dangerous set reply=%q, want confirmation request", reply)
			}
			code := extractConfirmationCode(t, reply)

			confirmReply, _ := runCommand(t, rt, Request{Text: "/confirm " + code, SenderID: "alice", Channel: "qq"})
			if writes != 1 {
				t.Fatalf("writes after confirmation=%d, want 1 (reply=%q)", writes, confirmReply)
			}
			if confirmReply == "" {
				t.Fatal("confirm reply is empty")
			}
		})
	}
}

func TestConfigCommand_SetSecretValueWithSpacesRejected(t *testing.T) {
	setupCommandTest(t)
	rt := &Runtime{
		ConfigWrite: func(string, any) (string, error) {
			t.Fatal("ConfigWrite must not be called for an invalid secret value")
			return "", nil
		},
	}

	reply, _ := runCommand(t, rt, Request{
		Text:     "/config set tools.web.brave.api_keys[0] abc def",
		SenderID: "alice",
	})
	if !strings.Contains(reply, "密钥值不能包含空格") {
		t.Fatalf("reply=%q, want secret whitespace rejection", reply)
	}
	if strings.Contains(reply, "/confirm") {
		t.Fatalf("reply=%q, must not create a confirmation code", reply)
	}
}

func TestConfigCommand_UnsetAlwaysRequiresConfirmation(t *testing.T) {
	setupCommandTest(t)
	var unsetPath string
	rt := &Runtime{
		ConfigUnset: func(keyPath string) (string, error) {
			unsetPath = keyPath
			return "已保存并热重载", nil
		},
	}

	reply, _ := runCommand(t, rt, Request{Text: "/config unset agents.defaults.temperature", SenderID: "alice"})
	if unsetPath != "" {
		t.Fatalf("unset ran before confirmation: path=%q", unsetPath)
	}
	if !strings.Contains(reply, "即将删除：agents.defaults.temperature") {
		t.Fatalf("reply=%q, want deletion confirmation text", reply)
	}
	code := extractConfirmationCode(t, reply)

	confirmReply, _ := runCommand(t, rt, Request{Text: "/confirm " + code, SenderID: "alice"})
	if unsetPath != "agents.defaults.temperature" {
		t.Fatalf("unset path=%q, want agents.defaults.temperature", unsetPath)
	}
	if confirmReply != "已保存并热重载" {
		t.Fatalf("confirm reply=%q, want unset note", confirmReply)
	}
}

func TestConfigCommand_UnknownAndMissingArgsShowUsage(t *testing.T) {
	setupCommandTest(t)
	cases := []struct {
		text string
		want string
	}{
		{"/config nope", "用法：/config <list|get|set|unset> [参数]"},
		{"/config get", "用法：/config get <路径> [--show]"},
		{"/config set agents.defaults.model_name", "用法：/config set <路径> <值>"},
		{"/config unset", "用法：/config unset <路径>"},
	}

	for _, tc := range cases {
		reply, _ := runCommand(t, &Runtime{}, Request{Text: tc.text})
		if !strings.Contains(reply, tc.want) {
			t.Fatalf("%q reply=%q, want %q", tc.text, reply, tc.want)
		}
	}
}

func TestConfigCommand_RateLimitPerSender(t *testing.T) {
	setupCommandTest(t)
	var writes int
	rt := &Runtime{
		ConfigWrite: func(string, any) (string, error) {
			writes++
			return "已保存", nil
		},
	}

	for i := 0; i < 10; i++ {
		reply, _ := runCommand(t, rt, Request{
			Text:     "/config set agents.defaults.temperature 1",
			SenderID: "alice",
		})
		if reply != "已保存" {
			t.Fatalf("write %d reply=%q, want success", i+1, reply)
		}
	}

	reply, _ := runCommand(t, rt, Request{
		Text:     "/config set agents.defaults.temperature 1",
		SenderID: "alice",
	})
	if !strings.Contains(reply, "操作太频繁") {
		t.Fatalf("11th write reply=%q, want rate limit message", reply)
	}
	if writes != 10 {
		t.Fatalf("writes=%d, want 10", writes)
	}

	// A different sender keeps its own budget.
	reply, _ = runCommand(t, rt, Request{
		Text:     "/config set agents.defaults.temperature 1",
		SenderID: "bob",
	})
	if reply != "已保存" {
		t.Fatalf("other sender reply=%q, want success", reply)
	}
}

func TestConfigCommand_ReadUnavailable(t *testing.T) {
	setupCommandTest(t)
	reply, _ := runCommand(t, &Runtime{}, Request{Text: "/config get agents.defaults.model_name"})
	if reply != "配置读取不可用。" {
		t.Fatalf("reply=%q, want unavailable message", reply)
	}
}
