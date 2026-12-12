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
	"strings"
	"testing"
	"time"
)

// defaultModelNameFileTestConfig is a realistic pretty-printed config. The
// string "default-alias" appears exactly once, so tests can assert that only
// its byte range changed. model_name also appears in agents.list[],
// agents.defaults.routing, model_list[], and a nested agents.defaults object;
// none of those may be touched.
const defaultModelNameFileTestConfig = `{
  "version": 3,
  "agents": {
    "defaults": {
      "workspace": "~/.picoclaw/workspace",
      "provider": "openai",
      "model_name": "default-alias",
      "max_tokens": 8192,
      "model_fallbacks": [
        "fallback-one",
        "fallback-two"
      ],
      "routing": {
        "model_name": "routing-alias"
      }
    },
    "list": [
      {
        "id": "main",
        "model": "list-primary"
      },
      {
        "id": "coder",
        "model_name": "list-alias"
      }
    ]
  },
  "model_list": [
    {
      "model_name": "model-entry-alias",
      "provider": "openai",
      "model": "gpt-4o-mini",
      "api_base": "https://api.example.com/v1"
    }
  ],
  "channel_list": {
    "telegram": {
      "enabled": true
    }
  },
  "other": {
    "agents": {
      "defaults": {
        "model_name": "nested-alias"
      }
    }
  },
  "tools": {
    "web": {
      "search": {
        "provider": "brave"
      }
    }
  }
}
`

var defaultModelNameTestTime = time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)

func newDefaultModelNameTestFile(t *testing.T, content string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("os.WriteFile(%s) error = %v", path, err)
	}
	return path
}

func readDefaultModelNameTestFile(t *testing.T, path string) []byte {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("os.ReadFile(%s) error = %v", path, err)
	}
	return data
}

func setDefaultModelNameTestModTime(t *testing.T, path string) {
	t.Helper()

	if err := os.Chtimes(path, defaultModelNameTestTime, defaultModelNameTestTime); err != nil {
		t.Fatalf("os.Chtimes(%s) error = %v", path, err)
	}
}

func requireDefaultModelNameTestModTime(t *testing.T, path string) {
	t.Helper()

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("os.Stat(%s) error = %v", path, err)
	}
	if !info.ModTime().Equal(defaultModelNameTestTime) {
		t.Fatalf("file was rewritten: ModTime = %v, want %v", info.ModTime(), defaultModelNameTestTime)
	}
}

func requireDefaultModelNameTestObject(t *testing.T, parent map[string]any, key string) map[string]any {
	t.Helper()

	child, ok := parent[key].(map[string]any)
	if !ok {
		t.Fatalf("%q is not a JSON object: %#v", key, parent[key])
	}
	return child
}

func decodeDefaultModelNameTestFile(t *testing.T, data []byte) map[string]any {
	t.Helper()

	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		t.Fatalf("json.Unmarshal(config) error = %v\n%s", err, data)
	}
	return root
}

func writeDefaultModelNameSecurityFile(t *testing.T, configPath, content string) string {
	t.Helper()

	path := securityPath(configPath)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("os.WriteFile(%s) error = %v", path, err)
	}
	return path
}

func TestSetDefaultModelNameInFile_ReplacesOnlyTargetValue(t *testing.T) {
	orig := []byte(defaultModelNameFileTestConfig)
	path := newDefaultModelNameTestFile(t, defaultModelNameFileTestConfig)

	oldValue := []byte(`"default-alias"`)
	idx := bytes.Index(orig, oldValue)
	if idx < 0 {
		t.Fatalf("test config does not contain %s", oldValue)
	}
	if got := bytes.Count(orig, oldValue); got != 1 {
		t.Fatalf("test config must contain %s exactly once, got %d", oldValue, got)
	}

	if err := SetDefaultModelNameInFile(path, "switched-model"); err != nil {
		t.Fatalf("SetDefaultModelNameInFile() error = %v", err)
	}

	got := readDefaultModelNameTestFile(t, path)
	want := make([]byte, 0, len(orig))
	want = append(want, orig[:idx]...)
	want = append(want, []byte(`"switched-model"`)...)
	want = append(want, orig[idx+len(oldValue):]...)
	if !bytes.Equal(got, want) {
		t.Fatalf("file changed outside the model_name value\n got: %s\nwant: %s", got, want)
	}
	if !json.Valid(got) {
		t.Fatalf("rewritten config is not valid JSON: %s", got)
	}
	// Restate the same guarantee as explicit prefix/suffix equality.
	if !bytes.HasPrefix(got, orig[:idx]) {
		t.Fatalf("prefix before model_name changed")
	}
	if !bytes.HasSuffix(got, orig[idx+len(oldValue):]) {
		t.Fatalf("suffix after model_name changed")
	}

	root := decodeDefaultModelNameTestFile(t, got)
	agents := requireDefaultModelNameTestObject(t, root, "agents")
	defaults := requireDefaultModelNameTestObject(t, agents, "defaults")
	if defaults["model_name"] != "switched-model" {
		t.Fatalf("agents.defaults.model_name = %#v, want switched-model", defaults["model_name"])
	}
	if defaults["provider"] != "openai" || defaults["max_tokens"] != float64(8192) {
		t.Fatalf("other defaults fields changed: %#v", defaults)
	}
	routing := requireDefaultModelNameTestObject(t, defaults, "routing")
	if routing["model_name"] != "routing-alias" {
		t.Fatalf("agents.defaults.routing.model_name = %#v, want routing-alias", routing["model_name"])
	}

	list, ok := agents["list"].([]any)
	if !ok || len(list) != 2 {
		t.Fatalf("agents.list = %#v, want two entries", agents["list"])
	}
	if list[1].(map[string]any)["model_name"] != "list-alias" {
		t.Fatalf("agents.list[1].model_name = %#v, want list-alias", list[1].(map[string]any)["model_name"])
	}

	other := requireDefaultModelNameTestObject(t, root, "other")
	nestedAgents := requireDefaultModelNameTestObject(t, other, "agents")
	nestedDefaults := requireDefaultModelNameTestObject(t, nestedAgents, "defaults")
	if nestedDefaults["model_name"] != "nested-alias" {
		t.Fatalf("nested agents.defaults.model_name = %#v, want nested-alias", nestedDefaults["model_name"])
	}

	modelList, ok := root["model_list"].([]any)
	if !ok || len(modelList) != 1 {
		t.Fatalf("model_list = %#v, want one entry", root["model_list"])
	}
	if modelList[0].(map[string]any)["model_name"] != "model-entry-alias" {
		t.Fatalf("model_list[0].model_name changed: %#v", modelList[0])
	}
}

func TestSetDefaultModelNameInFile_MatchesEscapedKey(t *testing.T) {
	content := `{
  "agents": {
    "defaults": {
      "model\u005fname": "old-model"
    }
  }
}
`
	path := newDefaultModelNameTestFile(t, content)

	if err := SetDefaultModelNameInFile(path, "new-model"); err != nil {
		t.Fatalf("SetDefaultModelNameInFile() error = %v", err)
	}

	got := readDefaultModelNameTestFile(t, path)
	want := strings.Replace(content, `"old-model"`, `"new-model"`, 1)
	if string(got) != want {
		t.Fatalf("file = %q, want %q (escaped key must be preserved)", got, want)
	}

	root := decodeDefaultModelNameTestFile(t, got)
	agents := requireDefaultModelNameTestObject(t, root, "agents")
	defaults := requireDefaultModelNameTestObject(t, agents, "defaults")
	if defaults["model_name"] != "new-model" {
		t.Fatalf("agents.defaults.model_name = %#v, want new-model", defaults["model_name"])
	}
}

func TestSetDefaultModelNameInFile_EscapesSpecialCharacters(t *testing.T) {
	path := newDefaultModelNameTestFile(t, `{"agents":{"defaults":{"model_name":"old-model"}}}`)
	modelName := "he said \"hi\" \\ 中文 <>&"

	if err := SetDefaultModelNameInFile(path, modelName); err != nil {
		t.Fatalf("SetDefaultModelNameInFile() error = %v", err)
	}

	got := readDefaultModelNameTestFile(t, path)
	if !json.Valid(got) {
		t.Fatalf("rewritten config is not valid JSON: %s", got)
	}
	root := decodeDefaultModelNameTestFile(t, got)
	agents := requireDefaultModelNameTestObject(t, root, "agents")
	defaults := requireDefaultModelNameTestObject(t, agents, "defaults")
	if defaults["model_name"] != modelName {
		t.Fatalf("agents.defaults.model_name = %#v, want %#v", defaults["model_name"], modelName)
	}
	if !bytes.Contains(got, []byte("中文")) {
		t.Fatalf("non-ASCII model name was mangled: %s", got)
	}
}

func TestSetDefaultModelNameInFile_ReplacesNullValue(t *testing.T) {
	path := newDefaultModelNameTestFile(t, `{"agents":{"defaults":{"model_name":null}}}`)

	if err := SetDefaultModelNameInFile(path, "replacement"); err != nil {
		t.Fatalf("SetDefaultModelNameInFile() error = %v", err)
	}

	got := readDefaultModelNameTestFile(t, path)
	if string(got) != `{"agents":{"defaults":{"model_name":"replacement"}}}` {
		t.Fatalf("file = %s, want null replaced by the new name", got)
	}
}

func TestSetDefaultModelNameInFile_RejectsNonStringValue(t *testing.T) {
	cases := []struct {
		name    string
		content string
	}{
		{"number", `{"agents":{"defaults":{"model_name":42}}}`},
		{"object", `{"agents":{"defaults":{"model_name":{"primary":"x"}}}}`},
		{"boolean", `{"agents":{"defaults":{"model_name":true}}}`},
		{"array", `{"agents":{"defaults":{"model_name":["x"]}}}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := newDefaultModelNameTestFile(t, tc.content)
			setDefaultModelNameTestModTime(t, path)

			if err := SetDefaultModelNameInFile(path, "new-model"); err == nil {
				t.Fatal("SetDefaultModelNameInFile() error = nil, want non-string value error")
			}

			if got := readDefaultModelNameTestFile(t, path); string(got) != tc.content {
				t.Fatalf("file changed on error: %s", got)
			}
			requireDefaultModelNameTestModTime(t, path)
		})
	}
}

func TestSetDefaultModelNameInFile_RejectsNonObjectPathSegment(t *testing.T) {
	cases := []struct {
		name    string
		content string
	}{
		{"agents array", `{"agents":[]}`},
		{"agents string", `{"agents":"text"}`},
		{"agents null", `{"agents":null}`},
		{"defaults array", `{"agents":{"defaults":[]}}`},
		{"defaults string", `{"agents":{"defaults":"text"}}`},
		{"defaults null", `{"agents":{"defaults":null}}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := newDefaultModelNameTestFile(t, tc.content)
			setDefaultModelNameTestModTime(t, path)

			if err := SetDefaultModelNameInFile(path, "new-model"); err == nil {
				t.Fatal("SetDefaultModelNameInFile() error = nil, want non-object path segment error")
			}

			if got := readDefaultModelNameTestFile(t, path); string(got) != tc.content {
				t.Fatalf("file changed on error: %s", got)
			}
			requireDefaultModelNameTestModTime(t, path)
		})
	}
}

func TestSetDefaultModelNameInFile_CreatesMissingKeyPath(t *testing.T) {
	cases := []struct {
		name    string
		content string
	}{
		{
			name: "missing agents",
			content: `{
  "version": 3,
  "big_number": 9007199254740993,
  "model_list": [
    {
      "model_name": "entry-model",
      "provider": "openai",
      "model": "entry-coder"
    }
  ],
  "tools": {
    "web": {
      "search": {
        "provider": "brave"
      }
    }
  }
}
`,
		},
		{
			name: "missing defaults",
			content: `{
  "version": 3,
  "big_number": 9007199254740993,
  "agents": {
    "list": [
      {
        "id": "main"
      }
    ]
  }
}
`,
		},
		{
			name: "missing model_name",
			content: `{
  "version": 3,
  "big_number": 9007199254740993,
  "agents": {
    "defaults": {
      "provider": "openai",
      "max_tokens": 4096
    }
  }
}
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := newDefaultModelNameTestFile(t, tc.content)

			if err := SetDefaultModelNameInFile(path, "model-name-added"); err != nil {
				t.Fatalf("SetDefaultModelNameInFile() error = %v", err)
			}

			got := readDefaultModelNameTestFile(t, path)
			if !json.Valid(got) {
				t.Fatalf("rewritten config is not valid JSON: %s", got)
			}

			// Decode with UseNumber so a large integer survives the check intact.
			dec := json.NewDecoder(bytes.NewReader(got))
			dec.UseNumber()
			var root map[string]any
			if err := dec.Decode(&root); err != nil {
				t.Fatalf("json.Decode(config) error = %v", err)
			}
			if value := root["big_number"]; value != json.Number("9007199254740993") {
				t.Fatalf("big_number = %#v, want 9007199254740993", value)
			}
			if value := root["version"]; value != json.Number("3") {
				t.Fatalf("version = %#v, want 3", value)
			}
			agents := requireDefaultModelNameTestObject(t, root, "agents")
			defaults := requireDefaultModelNameTestObject(t, agents, "defaults")
			if defaults["model_name"] != "model-name-added" {
				t.Fatalf("agents.defaults.model_name = %#v, want model-name-added", defaults["model_name"])
			}

			switch tc.name {
			case "missing agents":
				if _, ok := root["model_list"]; !ok {
					t.Fatalf("model_list disappeared from rewritten config: %s", got)
				}
				if _, ok := root["tools"]; !ok {
					t.Fatalf("tools disappeared from rewritten config: %s", got)
				}
			case "missing defaults":
				if _, ok := agents["list"]; !ok {
					t.Fatalf("agents.list disappeared from rewritten config: %s", got)
				}
			case "missing model_name":
				if defaults["provider"] != "openai" || defaults["max_tokens"] != json.Number("4096") {
					t.Fatalf("untouched defaults fields lost: %#v", defaults)
				}
			}
		})
	}
}

func TestSetDefaultModelNameInFile_RejectsInvalidJSON(t *testing.T) {
	cases := []struct {
		name    string
		content string
	}{
		{"truncated", `{"agents": {`},
		{"truncated value", `{"agents":{"defaults":{"model_name":`},
		{"trailing comma after target", `{"agents":{"defaults":{"model_name":"a"}},}`},
		{"trailing garbage after target", `{"agents":{"defaults":{"model_name":"a"}}} trailing`},
		{"top-level array", `[{"agents":{"defaults":{"model_name":"a"}}}]`},
		{"top-level string", `"agents"`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := newDefaultModelNameTestFile(t, tc.content)
			setDefaultModelNameTestModTime(t, path)

			if err := SetDefaultModelNameInFile(path, "new-model"); err == nil {
				t.Fatal("SetDefaultModelNameInFile() error = nil, want invalid JSON error")
			}

			if got := readDefaultModelNameTestFile(t, path); string(got) != tc.content {
				t.Fatalf("file changed on error: %s", got)
			}
			requireDefaultModelNameTestModTime(t, path)
		})
	}
}

func TestSetDefaultModelNameInFile_NoWriteWhenUnchanged(t *testing.T) {
	content := `{
  "agents": {
    "defaults": {
      "model_name": "same-model"
    }
  }
}
`
	path := newDefaultModelNameTestFile(t, content)
	setDefaultModelNameTestModTime(t, path)

	if err := SetDefaultModelNameInFile(path, "same-model"); err != nil {
		t.Fatalf("SetDefaultModelNameInFile() error = %v", err)
	}

	if got := readDefaultModelNameTestFile(t, path); string(got) != content {
		t.Fatalf("file changed although the value did not: %s", got)
	}
	requireDefaultModelNameTestModTime(t, path)
}

func TestSetDefaultModelNameInFile_LeavesSecurityFileUntouched(t *testing.T) {
	// Contents a full SaveConfig would destroy or rewrite: an unknown key and a
	// hand-written comment.
	securityContent := "# hand-written by another process\ncustom_marker: keep-me\n"

	t.Run("value replacement", func(t *testing.T) {
		path := newDefaultModelNameTestFile(t, `{"agents":{"defaults":{"model_name":"old-model"}}}`)
		secPath := writeDefaultModelNameSecurityFile(t, path, securityContent)

		if err := SetDefaultModelNameInFile(path, "new-model"); err != nil {
			t.Fatalf("SetDefaultModelNameInFile() error = %v", err)
		}

		if got := readDefaultModelNameTestFile(t, secPath); string(got) != securityContent {
			t.Fatalf(".security.yml was rewritten: %s", got)
		}
	})

	t.Run("key path creation", func(t *testing.T) {
		path := newDefaultModelNameTestFile(t, `{"version":3}`)
		secPath := writeDefaultModelNameSecurityFile(t, path, securityContent)

		if err := SetDefaultModelNameInFile(path, "new-model"); err != nil {
			t.Fatalf("SetDefaultModelNameInFile() error = %v", err)
		}

		if got := readDefaultModelNameTestFile(t, secPath); string(got) != securityContent {
			t.Fatalf(".security.yml was rewritten: %s", got)
		}
	})
}

func TestSetDefaultModelNameInFile_MissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.json")

	if err := SetDefaultModelNameInFile(path, "new-model"); err == nil {
		t.Fatal("SetDefaultModelNameInFile() error = nil, want missing file error")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("os.Stat(%s) error = %v, want the file to remain absent", path, err)
	}
}

func TestSetDefaultModelNameInFile_EmptyModelName(t *testing.T) {
	content := `{"agents":{"defaults":{"model_name":"old-model"}}}`
	path := newDefaultModelNameTestFile(t, content)
	setDefaultModelNameTestModTime(t, path)

	for _, name := range []string{"", "   ", "\t\n"} {
		if err := SetDefaultModelNameInFile(path, name); err == nil {
			t.Fatalf("SetDefaultModelNameInFile(%q) error = nil, want empty model name error", name)
		}
	}

	if got := readDefaultModelNameTestFile(t, path); string(got) != content {
		t.Fatalf("file changed on error: %s", got)
	}
	requireDefaultModelNameTestModTime(t, path)
}
