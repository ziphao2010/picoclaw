// PicoClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

package config

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// secretEditTestConfig is a schema-valid config whose model names, channel
// settings, and tool sections match the fixtures in secretEditTestSecurity.
const secretEditTestConfig = `{
  "version": 3,
  "agents": {
    "defaults": {
      "workspace": "~/.picoclaw/workspace",
      "model_name": "alpha"
    }
  },
  "model_list": [
    {
      "model_name": "alpha",
      "provider": "openai",
      "model": "gpt-4o-mini",
      "enabled": true
    },
    {
      "model_name": "beta",
      "provider": "openai",
      "model": "gpt-4o",
      "enabled": true
    }
  ],
  "channel_list": {
    "qq": {
      "enabled": true,
      "settings": {
        "app_id": "app-id"
      }
    }
  },
  "tools": {
    "web": {
      "brave": {
        "enabled": true
      }
    },
    "skills": {
      "github": {
        "base_url": "https://api.github.com"
      }
    }
  }
}
`

const secretEditTestSecurity = `# hand-written secret store
model_list:
  alpha:0:
    api_keys:
      - "sk-alpha"
  beta:0:
    api_keys:
      - "sk-beta-1"
      - "sk-beta-2"
channel_list:
  qq:
    settings:
      app_secret: "qq-old-secret"
      aaa_keep: "keep-me"
skills:
  github:
    token: "ghp-old"
custom_marker: keep-me
`

func newSecretEditTestFile(t *testing.T, content string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("os.WriteFile(%s) error = %v", path, err)
	}
	return path
}

func writeSecretEditTestSecurity(t *testing.T, configPath, content string) string {
	t.Helper()

	path := securityPath(configPath)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("os.WriteFile(%s) error = %v", path, err)
	}
	return path
}

func readSecretEditTestFile(t *testing.T, path string) []byte {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("os.ReadFile(%s) error = %v", path, err)
	}
	return data
}

// requireSecretEditTestMode checks the 0600 intent portably. Windows has no
// POSIX permission bits, so the best observable property there is that the
// owner can read the file and no group/world bits are advertised.
func requireSecretEditTestMode(t *testing.T, path string) {
	t.Helper()

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("os.Stat(%s) error = %v", path, err)
	}
	if runtime.GOOS == "windows" {
		if info.Mode().Perm()&0o400 == 0 {
			t.Fatalf("permissions = %v, want the owner-readable 0600 mode", info.Mode().Perm())
		}
		return
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("permissions = %o, want 600", got)
	}
}

func decodeSecretEditTestYAML(t *testing.T, path string) map[string]any {
	t.Helper()

	var raw any
	if err := yaml.Unmarshal(readSecretEditTestFile(t, path), &raw); err != nil {
		t.Fatalf("yaml.Unmarshal(%s) error = %v", path, err)
	}
	return secretEditTestMap(t, raw)
}

func secretEditTestMap(t *testing.T, value any) map[string]any {
	t.Helper()

	switch m := value.(type) {
	case map[string]any:
		return m
	case map[any]any:
		out := make(map[string]any, len(m))
		for key, item := range m {
			out[strings.TrimSpace(toStringForSecretTest(key))] = item
		}
		return out
	default:
		t.Fatalf("value %#v is not a mapping", value)
		return nil
	}
}

func secretEditTestChild(t *testing.T, parent map[string]any, key string) map[string]any {
	t.Helper()

	value, ok := parent[key]
	if !ok {
		t.Fatalf("key %q missing from %#v", key, parent)
	}
	return secretEditTestMap(t, value)
}

func secretEditTestList(t *testing.T, value any) []any {
	t.Helper()

	list, ok := value.([]any)
	if !ok {
		t.Fatalf("value %#v is not a sequence", value)
	}
	return list
}

func toStringForSecretTest(v any) string {
	switch value := v.(type) {
	case string:
		return value
	case nil:
		return ""
	default:
		b, err := json.Marshal(value)
		if err != nil {
			return ""
		}
		return string(b)
	}
}

func secretEditTestLoadedKey(t *testing.T, cfg *Config, modelName string) string {
	t.Helper()

	for _, model := range cfg.ModelList {
		if model.ModelName == modelName {
			return model.APIKey()
		}
	}
	t.Fatalf("model %q not found in loaded config", modelName)
	return ""
}

func TestSecretIsSecretConfigPath(t *testing.T) {
	secretPaths := []string{
		"model_list[0].api_keys",
		"model_list[1].api_keys[2]",
		"channel_list.qq.settings.app_secret",
		"channels.telegram.settings.token",
		"tools.web.brave.api_key",
		"tools.web.brave.api_keys",
		"tools.web.brave.api_keys[0]",
		"tools.skills.github.token",
		"tools.skills.registries[0].auth_token",
		"tools.skills.registries[0].token",
		"tools.skills.registries.clawhub.auth_token",
	}
	for _, path := range secretPaths {
		if !IsSecretConfigPath(path) {
			t.Fatalf("IsSecretConfigPath(%q) = false, want true", path)
		}
	}

	nonSecretPaths := []string{
		"",
		"agents.defaults.model_name",
		"model_list[0].model_name",
		"model_list[0].api_keys_extra",
		"channel_list.qq.enabled",
		"channel_list.qq.settings_extra",
		"tools.web.brave.enabled",
		"tools.skills.github.base_url",
		"tools.skills.registries[0].name",
		"model_list[-1].api_keys",
	}
	for _, path := range nonSecretPaths {
		if IsSecretConfigPath(path) {
			t.Fatalf("IsSecretConfigPath(%q) = true, want false", path)
		}
	}
}

func TestSecretGetValueFromSecurityFile(t *testing.T) {
	configPath := newSecretEditTestFile(t, secretEditTestConfig)
	writeSecretEditTestSecurity(t, configPath, secretEditTestSecurity)

	t.Run("model api keys list", func(t *testing.T) {
		value, found, err := GetSecretValue(configPath, "model_list[1].api_keys")
		if err != nil || !found {
			t.Fatalf("GetSecretValue() = %q, %v, %v", value, found, err)
		}
		var keys []string
		if err := json.Unmarshal([]byte(value), &keys); err != nil {
			t.Fatalf("value %q is not a JSON key list: %v", value, err)
		}
		if !reflect.DeepEqual(keys, []string{"sk-beta-1", "sk-beta-2"}) {
			t.Fatalf("keys = %#v, want [sk-beta-1 sk-beta-2]", keys)
		}
	})

	t.Run("model api key element", func(t *testing.T) {
		value, found, err := GetSecretValue(configPath, "model_list[1].api_keys[1]")
		if err != nil || !found || value != "sk-beta-2" {
			t.Fatalf("GetSecretValue() = %q, %v, %v; want sk-beta-2", value, found, err)
		}
	})

	t.Run("model api key out of range", func(t *testing.T) {
		if _, found, err := GetSecretValue(configPath, "model_list[1].api_keys[9]"); err != nil || found {
			t.Fatalf("found = %v err = %v, want not found", found, err)
		}
	})

	t.Run("channel setting", func(t *testing.T) {
		value, found, err := GetSecretValue(configPath, "channel_list.qq.settings.app_secret")
		if err != nil || !found || value != "qq-old-secret" {
			t.Fatalf("GetSecretValue() = %q, %v, %v; want qq-old-secret", value, found, err)
		}
	})

	t.Run("skills token", func(t *testing.T) {
		value, found, err := GetSecretValue(configPath, "tools.skills.github.token")
		if err != nil || !found || value != "ghp-old" {
			t.Fatalf("GetSecretValue() = %q, %v, %v; want ghp-old", value, found, err)
		}
	})

	t.Run("absent tool key", func(t *testing.T) {
		if _, found, err := GetSecretValue(configPath, "tools.web.brave.api_keys"); err != nil || found {
			t.Fatalf("found = %v err = %v, want not found", found, err)
		}
	})

	t.Run("non-secret path", func(t *testing.T) {
		if _, _, err := GetSecretValue(configPath, "agents.defaults.model_name"); err == nil {
			t.Fatal("GetSecretValue() error = nil, want a non-secret path error")
		}
	})

	t.Run("invalid path", func(t *testing.T) {
		if _, _, err := GetSecretValue(configPath, "model_list[-1].api_keys"); err == nil {
			t.Fatal("GetSecretValue() error = nil, want a path syntax error")
		}
	})

	t.Run("missing security file", func(t *testing.T) {
		missingConfig := newSecretEditTestFile(t, secretEditTestConfig)

		value, found, err := GetSecretValue(missingConfig, "model_list[0].api_keys")
		if err != nil || found || value != "" {
			t.Fatalf("GetSecretValue() = %q, %v, %v; want empty/not found", value, found, err)
		}
	})
}

func TestSecretGetValue_ModelNameFallbacks(t *testing.T) {
	t.Run("base name without index", func(t *testing.T) {
		configPath := newSecretEditTestFile(t, secretEditTestConfig)
		writeSecretEditTestSecurity(t, configPath, `model_list:
  alpha:
    api_keys:
      - "sk-alpha-base"
`)

		value, found, err := GetSecretValue(configPath, "model_list[0].api_keys[0]")
		if err != nil || !found || value != "sk-alpha-base" {
			t.Fatalf("GetSecretValue() = %q, %v, %v; want sk-alpha-base", value, found, err)
		}
	})

	t.Run("duplicate model names use occurrence index", func(t *testing.T) {
		config := `{
  "version": 3,
  "model_list": [
    {"model_name": "twin", "model": "gpt-4o-mini"},
    {"model_name": "twin", "model": "gpt-4o"}
  ]
}
`
		configPath := newSecretEditTestFile(t, config)
		writeSecretEditTestSecurity(t, configPath, `model_list:
  twin:0:
    api_keys: ["first-key"]
  twin:1:
    api_keys: ["second-key"]
`)

		value, found, err := GetSecretValue(configPath, "model_list[1].api_keys[0]")
		if err != nil || !found || value != "second-key" {
			t.Fatalf("GetSecretValue() = %q, %v, %v; want second-key", value, found, err)
		}
	})

	t.Run("exact empty entry shadows base name", func(t *testing.T) {
		configPath := newSecretEditTestFile(t, secretEditTestConfig)
		writeSecretEditTestSecurity(t, configPath, `model_list:
  alpha:0: {}
  alpha:
    api_keys:
      - "sk-alpha-base"
`)

		// The loader picks alpha:0 (which has no keys) and never consults the
		// base name, so the reader must agree instead of returning base keys.
		if _, found, err := GetSecretValue(configPath, "model_list[0].api_keys"); err != nil || found {
			t.Fatalf("found = %v err = %v, want not found", found, err)
		}
	})

	t.Run("legacy channels key", func(t *testing.T) {
		configPath := newSecretEditTestFile(t, secretEditTestConfig)
		writeSecretEditTestSecurity(t, configPath, `channels:
  qq:
    settings:
      app_secret: "legacy-secret"
`)

		value, found, err := GetSecretValue(configPath, "channel_list.qq.settings.app_secret")
		if err != nil || !found || value != "legacy-secret" {
			t.Fatalf("GetSecretValue() = %q, %v, %v; want legacy-secret", value, found, err)
		}
	})
}

func TestSecretSetModelAPIKey(t *testing.T) {
	configPath := newSecretEditTestFile(t, secretEditTestConfig)
	configBefore := readSecretEditTestFile(t, configPath)
	securityFile := securityPath(configPath)

	if err := SetSecretValue(configPath, "model_list[0].api_keys", "sk-new"); err != nil {
		t.Fatalf("SetSecretValue() error = %v", err)
	}
	requireSecretEditTestMode(t, securityFile)

	if got := readSecretEditTestFile(t, configPath); !bytes.Equal(got, configBefore) {
		t.Fatalf("SetSecretValue() modified config.json: %s", got)
	}

	root := decodeSecretEditTestYAML(t, securityFile)
	modelList := secretEditTestChild(t, root, "model_list")
	alpha := secretEditTestChild(t, modelList, "alpha:0")
	keys := secretEditTestList(t, alpha["api_keys"])
	if !reflect.DeepEqual(keys, []any{"sk-new"}) {
		t.Fatalf("alpha:0 api_keys = %#v, want [sk-new]", keys)
	}

	value, found, err := GetSecretValue(configPath, "model_list[0].api_keys")
	if err != nil || !found || value != `["sk-new"]` {
		t.Fatalf("GetSecretValue() = %q, %v, %v; want [\"sk-new\"]", value, found, err)
	}

	cfg, err := LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	if got := cfg.ModelList[0].APIKey(); got != "sk-new" {
		t.Fatalf("loaded api key = %q, want sk-new", got)
	}

	firstSecurity := readSecretEditTestFile(t, securityFile)
	if err = SetSecretValue(configPath, "model_list[0].api_keys", "sk-second"); err != nil {
		t.Fatalf("second SetSecretValue() error = %v", err)
	}
	backup := readSecretEditTestFile(t, securityFile+".bak")
	if !bytes.Equal(backup, firstSecurity) {
		t.Fatalf(".security.yml.bak = %q, want the first edit", backup)
	}

	cfg, err = LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	if got := cfg.ModelList[0].APIKey(); got != "sk-second" {
		t.Fatalf("loaded api key = %q, want sk-second", got)
	}
}

func TestSecretSetModelAPIKey_SecondModel(t *testing.T) {
	configPath := newSecretEditTestFile(t, secretEditTestConfig)

	if err := SetSecretValue(configPath, "model_list[1].api_keys[0]", "sk-beta-new"); err != nil {
		t.Fatalf("SetSecretValue() error = %v", err)
	}

	root := decodeSecretEditTestYAML(t, securityPath(configPath))
	modelList := secretEditTestChild(t, root, "model_list")
	beta := secretEditTestChild(t, modelList, "beta:0")
	keys := secretEditTestList(t, beta["api_keys"])
	if !reflect.DeepEqual(keys, []any{"sk-beta-new"}) {
		t.Fatalf("beta:0 api_keys = %#v, want [sk-beta-new]", keys)
	}
}

func TestSecretSetChannelSettingsPreservesOtherContent(t *testing.T) {
	configPath := newSecretEditTestFile(t, secretEditTestConfig)
	securityFile := writeSecretEditTestSecurity(t, configPath, secretEditTestSecurity)
	origSecurity := readSecretEditTestFile(t, securityFile)

	if err := SetSecretValue(configPath, "channel_list.qq.settings.app_secret", "qq-new-secret"); err != nil {
		t.Fatalf("SetSecretValue() error = %v", err)
	}
	requireSecretEditTestMode(t, securityFile)

	value, found, err := GetSecretValue(configPath, "channel_list.qq.settings.app_secret")
	if err != nil || !found || value != "qq-new-secret" {
		t.Fatalf("GetSecretValue() = %q, %v, %v; want qq-new-secret", value, found, err)
	}

	root := decodeSecretEditTestYAML(t, securityFile)
	channelList := secretEditTestChild(t, root, "channel_list")
	qq := secretEditTestChild(t, channelList, "qq")
	settings := secretEditTestChild(t, qq, "settings")
	if settings["aaa_keep"] != "keep-me" {
		t.Fatalf("unrelated channel setting was lost: %#v", settings)
	}
	if _, ok := secretEditTestChild(t, root, "model_list")["alpha:0"]; !ok {
		t.Fatalf("unrelated model_list entry was lost: %#v", root["model_list"])
	}
	if root["custom_marker"] != "keep-me" {
		t.Fatalf("unrelated top-level key was lost: %#v", root)
	}
	if !bytes.Contains(readSecretEditTestFile(t, securityFile), []byte("# hand-written secret store")) {
		t.Fatal("hand-written comment was lost")
	}
	if backup := readSecretEditTestFile(t, securityFile+".bak"); !bytes.Equal(backup, origSecurity) {
		t.Fatalf(".security.yml.bak = %q, want the original content", backup)
	}

	cfg, err := LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	decoded, err := cfg.Channels.Get("qq").GetDecoded()
	if err != nil {
		t.Fatalf("GetDecoded() error = %v", err)
	}
	qqSettings, ok := decoded.(*QQSettings)
	if !ok {
		t.Fatalf("decoded settings = %T, want *QQSettings", decoded)
	}
	if got := qqSettings.AppSecret.String(); got != "qq-new-secret" {
		t.Fatalf("loaded app_secret = %q, want qq-new-secret", got)
	}
}

func TestSecretSetToolsKeys(t *testing.T) {
	configPath := newSecretEditTestFile(t, secretEditTestConfig)
	securityFile := writeSecretEditTestSecurity(t, configPath, secretEditTestSecurity)

	if err := SetSecretValue(configPath, "tools.web.brave.api_keys", "BSA-new"); err != nil {
		t.Fatalf("SetSecretValue(web) error = %v", err)
	}
	if err := SetSecretValue(configPath, "tools.skills.github.token", "ghp-new"); err != nil {
		t.Fatalf("SetSecretValue(skills) error = %v", err)
	}

	root := decodeSecretEditTestYAML(t, securityFile)
	if _, ok := root["tools"]; ok {
		t.Fatalf(".security.yml must not grow a nested tools section: %#v", root)
	}
	web := secretEditTestChild(t, root, "web")
	brave := secretEditTestChild(t, web, "brave")
	if keys := secretEditTestList(t, brave["api_keys"]); !reflect.DeepEqual(keys, []any{"BSA-new"}) {
		t.Fatalf("web.brave.api_keys = %#v, want [BSA-new]", keys)
	}
	skills := secretEditTestChild(t, root, "skills")
	github := secretEditTestChild(t, skills, "github")
	if github["token"] != "ghp-new" {
		t.Fatalf("skills.github.token = %#v, want ghp-new", github["token"])
	}

	cfg, err := LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	if got := cfg.Tools.Web.Brave.APIKey(); got != "BSA-new" {
		t.Fatalf("loaded brave key = %q, want BSA-new", got)
	}
	if got := cfg.Tools.Skills.Github.Token.String(); got != "ghp-new" {
		t.Fatalf("loaded github token = %q, want ghp-new", got)
	}
}

func TestSecretUnsetValue(t *testing.T) {
	t.Run("model api keys", func(t *testing.T) {
		configPath := newSecretEditTestFile(t, secretEditTestConfig)
		securityFile := writeSecretEditTestSecurity(t, configPath, secretEditTestSecurity)
		origSecurity := readSecretEditTestFile(t, securityFile)

		if err := UnsetSecretValue(configPath, "model_list[0].api_keys"); err != nil {
			t.Fatalf("UnsetSecretValue() error = %v", err)
		}

		root := decodeSecretEditTestYAML(t, securityFile)
		modelList := secretEditTestChild(t, root, "model_list")
		if _, ok := modelList["alpha:0"]; ok {
			t.Fatalf("alpha:0 should be removed: %#v", modelList)
		}
		if _, ok := modelList["beta:0"]; !ok {
			t.Fatalf("beta:0 should be preserved: %#v", modelList)
		}
		if _, found, err := GetSecretValue(configPath, "model_list[0].api_keys"); err != nil || found {
			t.Fatalf("found = %v err = %v, want not found", found, err)
		}
		if backup := readSecretEditTestFile(t, securityFile+".bak"); !bytes.Equal(backup, origSecurity) {
			t.Fatalf(".security.yml.bak = %q, want the original content", backup)
		}

		cfg, err := LoadConfig(configPath)
		if err != nil {
			t.Fatalf("LoadConfig() error = %v", err)
		}
		if got := secretEditTestLoadedKey(t, cfg, "beta"); got != "sk-beta-1" {
			t.Fatalf("beta key = %q, want sk-beta-1", got)
		}
	})

	t.Run("model api key element", func(t *testing.T) {
		configPath := newSecretEditTestFile(t, secretEditTestConfig)
		writeSecretEditTestSecurity(t, configPath, secretEditTestSecurity)

		if err := UnsetSecretValue(configPath, "model_list[1].api_keys[0]"); err != nil {
			t.Fatalf("UnsetSecretValue() error = %v", err)
		}

		value, found, err := GetSecretValue(configPath, "model_list[1].api_keys")
		if err != nil || !found || value != `["sk-beta-2"]` {
			t.Fatalf("GetSecretValue() = %q, %v, %v; want [\"sk-beta-2\"]", value, found, err)
		}
	})

	t.Run("channel setting", func(t *testing.T) {
		configPath := newSecretEditTestFile(t, secretEditTestConfig)
		securityFile := writeSecretEditTestSecurity(t, configPath, secretEditTestSecurity)

		if err := UnsetSecretValue(configPath, "channel_list.qq.settings.app_secret"); err != nil {
			t.Fatalf("UnsetSecretValue() error = %v", err)
		}

		root := decodeSecretEditTestYAML(t, securityFile)
		settings := secretEditTestChild(
			t,
			secretEditTestChild(t, secretEditTestChild(t, root, "channel_list"), "qq"),
			"settings",
		)
		if _, ok := settings["app_secret"]; ok {
			t.Fatalf("app_secret should be removed: %#v", settings)
		}
		if settings["aaa_keep"] != "keep-me" {
			t.Fatalf("aaa_keep should be preserved: %#v", settings)
		}
	})

	t.Run("missing path", func(t *testing.T) {
		configPath := newSecretEditTestFile(t, secretEditTestConfig)
		writeSecretEditTestSecurity(t, configPath, secretEditTestSecurity)

		err := UnsetSecretValue(configPath, "channel_list.qq.settings.missing_secret")
		if err == nil {
			t.Fatal("UnsetSecretValue() error = nil, want a missing path error")
		}
		if !strings.Contains(err.Error(), "路径不存在") {
			t.Fatalf("error = %v, want it to mention 路径不存在", err)
		}
	})
}

func TestSecretSetValue_Errors(t *testing.T) {
	t.Run("non-secret path", func(t *testing.T) {
		configPath := newSecretEditTestFile(t, secretEditTestConfig)

		if err := SetSecretValue(configPath, "agents.defaults.model_name", "x"); err == nil {
			t.Fatal("SetSecretValue() error = nil, want a non-secret path error")
		}
	})

	t.Run("missing model", func(t *testing.T) {
		configPath := newSecretEditTestFile(t, secretEditTestConfig)

		if err := SetSecretValue(configPath, "model_list[9].api_keys", "sk"); err == nil {
			t.Fatal("SetSecretValue() error = nil, want a missing model error")
		}
	})

	t.Run("empty value", func(t *testing.T) {
		configPath := newSecretEditTestFile(t, secretEditTestConfig)

		if err := SetSecretValue(configPath, "model_list[0].api_keys", "  "); err == nil {
			t.Fatal("SetSecretValue() error = nil, want an empty secret error")
		}
	})

	t.Run("missing config file", func(t *testing.T) {
		configPath := filepath.Join(t.TempDir(), "missing.json")

		if err := SetSecretValue(configPath, "channel_list.qq.settings.app_secret", "secret"); err == nil {
			t.Fatal("SetSecretValue() error = nil, want a missing config error")
		}
	})
}
