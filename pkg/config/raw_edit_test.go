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
	"strings"
	"testing"
	"time"
)

// rawEditTestConfig is a schema-valid version-3 config. Every Set/Unset test
// starts from this content so the real loader (including its unknown-field
// diagnostics) can validate the edited document.
const rawEditTestConfig = `{
  "version": 3,
  "agents": {
    "defaults": {
      "workspace": "~/.picoclaw/workspace",
      "provider": "openai",
      "model_name": "default-alias",
      "image_model": "image-alias",
      "max_tokens": 8192,
      "temperature": 0.7,
      "model_fallbacks": [
        "fallback-one",
        "fallback-two"
      ],
      "routing": {
        "enabled": true,
        "light_model": "routing-alias",
        "threshold": 0.5
      }
    },
    "list": [
      {
        "id": "main",
        "model": "list-primary"
      },
      {
        "id": "coder",
        "model": {
          "primary": "list-alias"
        }
      }
    ]
  },
  "model_list": [
    {
      "model_name": "model-entry-alias",
      "provider": "openai",
      "model": "gpt-4o-mini",
      "api_base": "https://api.example.com/v1",
      "enabled": true
    },
    {
      "model_name": "model-entry-two",
      "provider": "openai",
      "model": "gpt-4o",
      "api_base": "https://api2.example.com/v1"
    }
  ],
  "channel_list": {
    "telegram": {
      "enabled": true
    }
  },
  "tools": {
    "web": {
      "provider": "brave",
      "brave": {
        "enabled": true
      }
    }
  }
}
`

// rawEditCreateTestConfig intentionally lacks agents.defaults.routing so the
// fallback path (decode with UseNumber, create objects, re-encode) is exercised.
// max_tokens is above 2^53, so losing json.Number precision would be visible.
const rawEditCreateTestConfig = `{
  "version": 3,
  "agents": {
    "defaults": {
      "workspace": "~/.picoclaw/workspace",
      "model_name": "default-alias",
      "max_tokens": 9007199254740993
    }
  },
  "model_list": [
    {
      "model_name": "model-entry-alias",
      "model": "gpt-4o-mini"
    }
  ]
}
`

var rawEditTestTime = time.Date(2002, 3, 4, 5, 6, 7, 0, time.UTC)

func newRawEditTestFile(t *testing.T, content string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("os.WriteFile(%s) error = %v", path, err)
	}
	return path
}

func readRawEditTestFile(t *testing.T, path string) []byte {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("os.ReadFile(%s) error = %v", path, err)
	}
	return data
}

func setRawEditTestModTime(t *testing.T, path string) {
	t.Helper()

	if err := os.Chtimes(path, rawEditTestTime, rawEditTestTime); err != nil {
		t.Fatalf("os.Chtimes(%s) error = %v", path, err)
	}
}

func requireRawEditTestModTime(t *testing.T, path string) {
	t.Helper()

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("os.Stat(%s) error = %v", path, err)
	}
	if !info.ModTime().Equal(rawEditTestTime) {
		t.Fatalf("file was rewritten: ModTime = %v, want %v", info.ModTime(), rawEditTestTime)
	}
}

func requireRawEditTestBackup(t *testing.T, path string, want []byte) {
	t.Helper()

	got, err := os.ReadFile(path + ".bak")
	if err != nil {
		t.Fatalf("os.ReadFile(%s.bak) error = %v", path, err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("backup content = %q, want %q", got, want)
	}
}

func decodeRawEditTestFile(t *testing.T, data []byte) map[string]any {
	t.Helper()

	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var root map[string]any
	if err := dec.Decode(&root); err != nil {
		t.Fatalf("json.Decode(config) error = %v\n%s", err, data)
	}
	return root
}

func TestRawEditParseConfigPath(t *testing.T) {
	valid := []struct {
		path string
		want []configPathSegment
	}{
		{
			path: "agents.defaults.model_name",
			want: []configPathSegment{
				{key: "agents"},
				{key: "defaults"},
				{key: "model_name"},
			},
		},
		{
			path: "model_list[1].api_base",
			want: []configPathSegment{
				{key: "model_list"},
				{index: 1, isIndex: true},
				{key: "api_base"},
			},
		},
		{
			path: "a[0][1].b",
			want: []configPathSegment{
				{key: "a"},
				{index: 0, isIndex: true},
				{index: 1, isIndex: true},
				{key: "b"},
			},
		},
		{
			path: "a[12]",
			want: []configPathSegment{
				{key: "a"},
				{index: 12, isIndex: true},
			},
		},
		{
			path: "0.name",
			want: []configPathSegment{
				{key: "0"},
				{key: "name"},
			},
		},
	}

	for _, tc := range valid {
		t.Run(tc.path, func(t *testing.T) {
			got, err := parseConfigPath(tc.path)
			if err != nil {
				t.Fatalf("parseConfigPath(%q) error = %v", tc.path, err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("parseConfigPath(%q) = %#v, want %#v", tc.path, got, tc.want)
			}
		})
	}

	invalid := []string{
		"",
		".",
		".a",
		"a.",
		"a..b",
		"a[-1]",
		"a[abc]",
		"a[]",
		"a[0",
		"a]",
		"[0]",
		"a[0]b",
		"a[0]]",
		"a.[0]",
	}

	for _, path := range invalid {
		t.Run("invalid "+path, func(t *testing.T) {
			if _, err := parseConfigPath(path); err == nil {
				t.Fatalf("parseConfigPath(%q) error = nil, want a path syntax error", path)
			}
		})
	}
}

func TestRawEditGetValueFromFile(t *testing.T) {
	path := newRawEditTestFile(t, rawEditTestConfig)

	cases := []struct {
		name     string
		keyPath  string
		want     any
		wantFind bool
	}{
		{"nested string", "agents.defaults.model_name", "default-alias", true},
		{"nested number", "agents.defaults.max_tokens", json.Number("8192"), true},
		{"nested float", "agents.defaults.temperature", json.Number("0.7"), true},
		{"nested bool", "agents.defaults.routing.enabled", true, true},
		{"array element", "model_list[1].api_base", "https://api2.example.com/v1", true},
		{"array inside array", "agents.list[1].model.primary", "list-alias", true},
		{"array index out of range", "agents.list[5]", nil, false},
		{"missing object key", "agents.defaults.missing", nil, false},
		{"scalar has no children", "agents.defaults.model_name.deeper", nil, false},
		{"missing root", "missing.value", nil, false},
		{"missing array root", "missing[0]", nil, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, found, err := GetValueFromFile(path, tc.keyPath)
			if err != nil {
				t.Fatalf("GetValueFromFile(%q) error = %v", tc.keyPath, err)
			}
			if found != tc.wantFind {
				t.Fatalf("GetValueFromFile(%q) found = %v, want %v", tc.keyPath, found, tc.wantFind)
			}
			if !tc.wantFind {
				return
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("GetValueFromFile(%q) = %#v, want %#v", tc.keyPath, got, tc.want)
			}
		})
	}
}

func TestRawEditGetValueFromFile_InvalidPath(t *testing.T) {
	path := newRawEditTestFile(t, rawEditTestConfig)

	for _, keyPath := range []string{"", "agents..defaults", "model_list[-1]", "model_list[0"} {
		if _, _, err := GetValueFromFile(path, keyPath); err == nil {
			t.Fatalf("GetValueFromFile(%q) error = nil, want a path syntax error", keyPath)
		}
	}
}

func TestRawEditGetValueFromFile_MissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.json")

	if _, _, err := GetValueFromFile(path, "agents.defaults.model_name"); err == nil {
		t.Fatal("GetValueFromFile() error = nil, want a missing file error")
	}
}

func TestValueInFile_SetReplacesOnlyTargetSpan(t *testing.T) {
	orig := []byte(rawEditTestConfig)
	path := newRawEditTestFile(t, rawEditTestConfig)

	oldValue := []byte(`"default-alias"`)
	idx := bytes.Index(orig, oldValue)
	if idx < 0 {
		t.Fatalf("test config does not contain %s", oldValue)
	}
	if got := bytes.Count(orig, oldValue); got != 1 {
		t.Fatalf("test config must contain %s exactly once, got %d", oldValue, got)
	}

	if err := SetValueInFile(path, "agents.defaults.model_name", "switched-model"); err != nil {
		t.Fatalf("SetValueInFile() error = %v", err)
	}

	got := readRawEditTestFile(t, path)
	want := make([]byte, 0, len(orig))
	want = append(want, orig[:idx]...)
	want = append(want, []byte(`"switched-model"`)...)
	want = append(want, orig[idx+len(oldValue):]...)
	if !bytes.Equal(got, want) {
		t.Fatalf("file changed outside the target value\n got: %s\nwant: %s", got, want)
	}
	if !json.Valid(got) {
		t.Fatalf("rewritten config is not valid JSON: %s", got)
	}
	requireRawEditTestBackup(t, path, orig)

	// A second edit must replace the previous backup (only the most recent
	// pre-edit content is kept).
	firstEdit := got
	if err := SetValueInFile(path, "agents.defaults.model_name", "switched-again"); err != nil {
		t.Fatalf("second SetValueInFile() error = %v", err)
	}
	requireRawEditTestBackup(t, path, firstEdit)

	value, found, err := GetValueFromFile(path, "agents.defaults.model_name")
	if err != nil || !found || value != "switched-again" {
		t.Fatalf("GetValueFromFile() = %#v, %v, %v; want switched-again", value, found, err)
	}
}

func TestValueInFile_SetArrayElementReplacesOnlyTargetSpan(t *testing.T) {
	orig := []byte(rawEditTestConfig)
	path := newRawEditTestFile(t, rawEditTestConfig)

	oldValue := []byte(`"https://api2.example.com/v1"`)
	idx := bytes.Index(orig, oldValue)
	if idx < 0 {
		t.Fatalf("test config does not contain %s", oldValue)
	}
	if got := bytes.Count(orig, oldValue); got != 1 {
		t.Fatalf("test config must contain %s exactly once, got %d", oldValue, got)
	}

	if err := SetValueInFile(path, "model_list[1].api_base", "https://api3.example.com/v1"); err != nil {
		t.Fatalf("SetValueInFile() error = %v", err)
	}

	got := readRawEditTestFile(t, path)
	want := make([]byte, 0, len(orig))
	want = append(want, orig[:idx]...)
	want = append(want, []byte(`"https://api3.example.com/v1"`)...)
	want = append(want, orig[idx+len(oldValue):]...)
	if !bytes.Equal(got, want) {
		t.Fatalf("file changed outside the array element\n got: %s\nwant: %s", got, want)
	}
	requireRawEditTestBackup(t, path, orig)
}

func TestValueInFile_SetEscapesString(t *testing.T) {
	path := newRawEditTestFile(t, rawEditTestConfig)
	value := `he said "hi" \ 中文 <>&`

	if err := SetValueInFile(path, "agents.defaults.workspace", value); err != nil {
		t.Fatalf("SetValueInFile() error = %v", err)
	}

	got := readRawEditTestFile(t, path)
	if !json.Valid(got) {
		t.Fatalf("rewritten config is not valid JSON: %s", got)
	}
	if !bytes.Contains(got, []byte("中文")) {
		t.Fatalf("non-ASCII value was mangled: %s", got)
	}
	if bytes.Contains(got, []byte(`\u003c`)) {
		t.Fatalf("value was HTML-escaped: %s", got)
	}
	decoded, found, err := GetValueFromFile(path, "agents.defaults.workspace")
	if err != nil || !found || decoded != value {
		t.Fatalf("GetValueFromFile() = %#v, %v, %v; want %#v", decoded, found, err, value)
	}
}

func TestValueInFile_SetTypes(t *testing.T) {
	cases := []struct {
		name    string
		keyPath string
		value   any
		want    any
	}{
		{"integer", "agents.defaults.max_tokens", json.Number("16384"), json.Number("16384")},
		{"float", "agents.defaults.temperature", 0.25, json.Number("0.25")},
		{"bool", "agents.defaults.restrict_to_workspace", true, true},
		{"null", "agents.defaults.image_model", nil, nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := newRawEditTestFile(t, rawEditTestConfig)

			if err := SetValueInFile(path, tc.keyPath, tc.value); err != nil {
				t.Fatalf("SetValueInFile(%q) error = %v", tc.keyPath, err)
			}

			got, found, err := GetValueFromFile(path, tc.keyPath)
			if err != nil {
				t.Fatalf("GetValueFromFile(%q) error = %v", tc.keyPath, err)
			}
			if !found {
				t.Fatalf("GetValueFromFile(%q) found = false, want true", tc.keyPath)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("GetValueFromFile(%q) = %#v, want %#v", tc.keyPath, got, tc.want)
			}
		})
	}
}

func TestValueInFile_SetTypeMismatchDoesNotWrite(t *testing.T) {
	path := newRawEditTestFile(t, rawEditTestConfig)
	setRawEditTestModTime(t, path)

	err := SetValueInFile(path, "agents.defaults.max_tokens", "not-a-number")
	if err == nil {
		t.Fatal("SetValueInFile() error = nil, want a type mismatch error")
	}
	if !strings.Contains(err.Error(), "值类型不匹配") {
		t.Fatalf("error = %v, want it to mention 值类型不匹配", err)
	}
	if got := readRawEditTestFile(t, path); string(got) != rawEditTestConfig {
		t.Fatalf("file changed on error: %s", got)
	}
	requireRawEditTestModTime(t, path)
	if _, statErr := os.Stat(path + ".bak"); !os.IsNotExist(statErr) {
		t.Fatalf("backup should not be created when validation fails: %v", statErr)
	}
}

func TestValueInFile_SetCreatesMissingKeyPath(t *testing.T) {
	path := newRawEditTestFile(t, rawEditCreateTestConfig)

	if err := SetValueInFile(path, "agents.defaults.routing.enabled", true); err != nil {
		t.Fatalf("SetValueInFile() error = %v", err)
	}

	got := readRawEditTestFile(t, path)
	if !json.Valid(got) {
		t.Fatalf("rewritten config is not valid JSON: %s", got)
	}

	root := decodeRawEditTestFile(t, got)
	agents, ok := root["agents"].(map[string]any)
	if !ok {
		t.Fatalf("agents = %#v, want an object", root["agents"])
	}
	defaults := agents["defaults"].(map[string]any)
	if value := defaults["max_tokens"]; value != json.Number("9007199254740993") {
		t.Fatalf("max_tokens = %#v, want 9007199254740993", value)
	}
	routing, ok := defaults["routing"].(map[string]any)
	if !ok {
		t.Fatalf("agents.defaults.routing = %#v, want an object", defaults["routing"])
	}
	if routing["enabled"] != true {
		t.Fatalf("agents.defaults.routing.enabled = %#v, want true", routing["enabled"])
	}
	if _, ok := root["model_list"]; !ok {
		t.Fatalf("model_list disappeared from rewritten config: %s", got)
	}
}

func TestValueInFile_SetCreatesArrayElement(t *testing.T) {
	path := newRawEditTestFile(t, rawEditCreateTestConfig)

	entry := map[string]any{
		"model_name": "model-entry-two",
		"model":      "gpt-4o",
	}
	if err := SetValueInFile(path, "model_list[1]", entry); err != nil {
		t.Fatalf("SetValueInFile() error = %v", err)
	}

	value, found, err := GetValueFromFile(path, "model_list[1].model")
	if err != nil || !found || value != "gpt-4o" {
		t.Fatalf("GetValueFromFile(model_list[1].model) = %#v, %v, %v", value, found, err)
	}
}

func TestValueInFile_Unset(t *testing.T) {
	t.Run("object key", func(t *testing.T) {
		orig := []byte(rawEditTestConfig)
		path := newRawEditTestFile(t, rawEditTestConfig)

		if err := UnsetValueInFile(path, "agents.defaults.image_model"); err != nil {
			t.Fatalf("UnsetValueInFile() error = %v", err)
		}

		got := readRawEditTestFile(t, path)
		if !json.Valid(got) {
			t.Fatalf("rewritten config is not valid JSON: %s", got)
		}
		if _, found, err := GetValueFromFile(path, "agents.defaults.image_model"); err != nil || found {
			t.Fatalf("image_model still present: found=%v err=%v", found, err)
		}
		requireRawEditTestBackup(t, path, orig)
	})

	t.Run("array element", func(t *testing.T) {
		path := newRawEditTestFile(t, rawEditTestConfig)

		if err := UnsetValueInFile(path, "agents.defaults.model_fallbacks[0]"); err != nil {
			t.Fatalf("UnsetValueInFile() error = %v", err)
		}

		value, found, err := GetValueFromFile(path, "agents.defaults.model_fallbacks")
		if err != nil || !found {
			t.Fatalf("GetValueFromFile(model_fallbacks) = %#v, %v, %v", value, found, err)
		}
		list, ok := value.([]any)
		if !ok || len(list) != 1 || list[0] != "fallback-two" {
			t.Fatalf("model_fallbacks = %#v, want [fallback-two]", value)
		}
	})

	t.Run("object key inside array element", func(t *testing.T) {
		path := newRawEditTestFile(t, rawEditTestConfig)

		if err := UnsetValueInFile(path, "model_list[1].api_base"); err != nil {
			t.Fatalf("UnsetValueInFile() error = %v", err)
		}

		if _, found, err := GetValueFromFile(path, "model_list[1].api_base"); err != nil || found {
			t.Fatalf("api_base still present: found=%v err=%v", found, err)
		}
	})

	t.Run("missing path", func(t *testing.T) {
		path := newRawEditTestFile(t, rawEditTestConfig)
		setRawEditTestModTime(t, path)

		err := UnsetValueInFile(path, "agents.defaults.missing")
		if err == nil {
			t.Fatal("UnsetValueInFile() error = nil, want a missing path error")
		}
		if !strings.Contains(err.Error(), "路径不存在") {
			t.Fatalf("error = %v, want it to mention 路径不存在", err)
		}
		if got := readRawEditTestFile(t, path); string(got) != rawEditTestConfig {
			t.Fatalf("file changed on error: %s", got)
		}
		requireRawEditTestModTime(t, path)
	})

	t.Run("required field fails validation", func(t *testing.T) {
		path := newRawEditTestFile(t, rawEditTestConfig)
		setRawEditTestModTime(t, path)

		err := UnsetValueInFile(path, "model_list[0].model")
		if err == nil {
			t.Fatal("UnsetValueInFile() error = nil, want a validation error")
		}
		if !strings.Contains(err.Error(), "校验失败") {
			t.Fatalf("error = %v, want it to mention 校验失败", err)
		}
		if got := readRawEditTestFile(t, path); string(got) != rawEditTestConfig {
			t.Fatalf("file changed on validation failure: %s", got)
		}
		requireRawEditTestModTime(t, path)
	})
}

func TestValueInFile_ValidationFailureDoesNotWrite(t *testing.T) {
	path := newRawEditTestFile(t, rawEditTestConfig)
	setRawEditTestModTime(t, path)

	// The loader rejects unknown JSON fields, so this edit must never reach the
	// file even though the JSON itself would be valid.
	err := SetValueInFile(path, "model_list[0].unknown_field", "value")
	if err == nil {
		t.Fatal("SetValueInFile() error = nil, want a validation error")
	}
	if !strings.Contains(err.Error(), "校验失败") {
		t.Fatalf("error = %v, want it to mention 校验失败", err)
	}
	if !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("error = %v, want the loader diagnostic to be preserved", err)
	}
	if got := readRawEditTestFile(t, path); string(got) != rawEditTestConfig {
		t.Fatalf("file changed when validation failed: %s", got)
	}
	requireRawEditTestModTime(t, path)
	if _, statErr := os.Stat(path + ".bak"); !os.IsNotExist(statErr) {
		t.Fatalf("backup should not be created when validation fails: %v", statErr)
	}
}

func TestValueInFile_SetNoWriteWhenUnchanged(t *testing.T) {
	path := newRawEditTestFile(t, rawEditTestConfig)
	setRawEditTestModTime(t, path)

	if err := SetValueInFile(path, "agents.defaults.model_name", "default-alias"); err != nil {
		t.Fatalf("SetValueInFile() error = %v", err)
	}

	if got := readRawEditTestFile(t, path); string(got) != rawEditTestConfig {
		t.Fatalf("file changed although the value did not: %s", got)
	}
	requireRawEditTestModTime(t, path)
	if _, statErr := os.Stat(path + ".bak"); !os.IsNotExist(statErr) {
		t.Fatalf("backup should not be created for a no-op edit: %v", statErr)
	}
}

func TestValueInFile_SetMissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.json")

	if err := SetValueInFile(path, "agents.defaults.model_name", "x"); err == nil {
		t.Fatal("SetValueInFile() error = nil, want a missing file error")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("os.Stat(%s) error = %v, want the file to remain absent", path, err)
	}
}

func TestValueInFile_SetUnencodableValue(t *testing.T) {
	path := newRawEditTestFile(t, rawEditTestConfig)

	if err := SetValueInFile(path, "agents.defaults.workspace", make(chan int)); err == nil {
		t.Fatal("SetValueInFile() error = nil, want an encoding error")
	}
}

func TestValidateConfigFiles(t *testing.T) {
	t.Run("valid config", func(t *testing.T) {
		path := newRawEditTestFile(t, rawEditTestConfig)
		orig := readRawEditTestFile(t, path)

		if err := ValidateConfigFiles(path); err != nil {
			t.Fatalf("ValidateConfigFiles() error = %v", err)
		}
		if got := readRawEditTestFile(t, path); !bytes.Equal(got, orig) {
			t.Fatalf("ValidateConfigFiles() modified the config: %s", got)
		}
	})

	t.Run("unknown field", func(t *testing.T) {
		path := newRawEditTestFile(t, `{
  "version": 3,
  "model_list": [],
  "unexpected_section": {"enabled": true}
}
`)

		err := ValidateConfigFiles(path)
		if err == nil {
			t.Fatal("ValidateConfigFiles() error = nil, want an unknown field error")
		}
		if !strings.Contains(err.Error(), "校验失败") || !strings.Contains(err.Error(), "unknown field") {
			t.Fatalf("error = %v, want a wrapped unknown-field diagnostic", err)
		}
	})

	t.Run("invalid JSON", func(t *testing.T) {
		path := newRawEditTestFile(t, `{"version": 3, `)

		if err := ValidateConfigFiles(path); err == nil {
			t.Fatal("ValidateConfigFiles() error = nil, want a JSON syntax error")
		}
	})

	t.Run("missing config file", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "missing.json")

		if err := ValidateConfigFiles(path); err == nil {
			t.Fatal("ValidateConfigFiles() error = nil, want a missing file error")
		}
	})

	t.Run("missing security file is allowed", func(t *testing.T) {
		path := newRawEditTestFile(t, rawEditTestConfig)

		if err := ValidateConfigFiles(path); err != nil {
			t.Fatalf("ValidateConfigFiles() error = %v, want nil without .security.yml", err)
		}
	})

	t.Run("invalid security file", func(t *testing.T) {
		path := newRawEditTestFile(t, rawEditTestConfig)
		if err := os.WriteFile(securityPath(path), []byte("model_list: [\n"), 0o600); err != nil {
			t.Fatalf("os.WriteFile(.security.yml) error = %v", err)
		}

		err := ValidateConfigFiles(path)
		if err == nil {
			t.Fatal("ValidateConfigFiles() error = nil, want a security parse error")
		}
		if !strings.Contains(err.Error(), "校验失败") {
			t.Fatalf("error = %v, want it to mention 校验失败", err)
		}
	})

	t.Run("null model entry does not panic", func(t *testing.T) {
		path := newRawEditTestFile(t, `{"version": 3, "model_list": [null]}`)

		if err := ValidateConfigFiles(path); err == nil {
			t.Fatal("ValidateConfigFiles() error = nil, want a validation error")
		}
	})
}
