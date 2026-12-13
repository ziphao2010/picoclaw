package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sipeed/picoclaw/pkg/commands"
)

const configCommandTestConfig = `{
  "version": 3,
  "agents": {
    "defaults": {
      "workspace": "~/.picoclaw/workspace",
      "model_name": "old-model",
      "temperature": 0.5
    }
  },
  "model_list": [
    {
      "model_name": "old-model",
      "provider": "openai",
      "model": "gpt-4o-mini"
    }
  ]
}`

func TestBuildCommandsRuntimeConfigCallbacks(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(configPath, []byte(configCommandTestConfig), 0o600); err != nil {
		t.Fatalf("os.WriteFile() error = %v", err)
	}

	al := &AgentLoop{
		configPath:  configPath,
		cmdRegistry: commands.NewRegistry(commands.BuiltinDefinitions()),
	}
	rt := al.buildCommandsRuntime(context.Background(), nil, nil)

	if rt.ConfigRead == nil || rt.ConfigWrite == nil || rt.ConfigUnset == nil || rt.Restart == nil {
		t.Fatalf("config callbacks not fully wired: read=%v write=%v unset=%v restart=%v",
			rt.ConfigRead != nil, rt.ConfigWrite != nil, rt.ConfigUnset != nil, rt.Restart != nil)
	}

	value, found, masked, err := rt.ConfigRead("agents.defaults.model_name", false)
	if err != nil {
		t.Fatalf("ConfigRead() error = %v", err)
	}
	if !found || masked || value != "old-model" {
		t.Fatalf("ConfigRead() = %#v, found=%v, masked=%v; want old-model", value, found, masked)
	}

	note, err := rt.ConfigWrite("agents.defaults.model_name", "new-model")
	if err != nil {
		t.Fatalf("ConfigWrite() error = %v", err)
	}
	if note != "已保存；重启后生效" {
		t.Fatalf("ConfigWrite() note = %q, want restart note", note)
	}

	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("os.ReadFile() error = %v", err)
	}
	var document map[string]any
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatalf("json.Unmarshal() error = %v", err)
	}
	agents := document["agents"].(map[string]any)
	defaults := agents["defaults"].(map[string]any)
	if defaults["model_name"] != "new-model" {
		t.Fatalf("persisted model_name = %#v, want new-model", defaults["model_name"])
	}

	if _, err := rt.ConfigWrite("model_list[0].api_keys[0]", 123); err == nil {
		t.Fatal("ConfigWrite() secret with non-string value error = nil, want rejection")
	}

	if _, err := rt.ConfigUnset("agents.defaults.temperature"); err != nil {
		t.Fatalf("ConfigUnset() error = %v", err)
	}
	if _, found, _, err := rt.ConfigRead("agents.defaults.temperature", false); err != nil || found {
		t.Fatalf("temperature after unset: found=%v, err=%v; want removed", found, err)
	}
}

func TestBuildCommandsRuntimeConfigWriteReloadNotes(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(configPath, []byte(configCommandTestConfig), 0o600); err != nil {
		t.Fatalf("os.WriteFile() error = %v", err)
	}

	reloads := make(chan struct{}, 4)
	al := &AgentLoop{
		configPath:  configPath,
		cmdRegistry: commands.NewRegistry(commands.BuiltinDefinitions()),
		reloadFunc: func() error {
			reloads <- struct{}{}
			return nil
		},
	}
	rt := al.buildCommandsRuntime(context.Background(), nil, nil)

	note, err := rt.ConfigWrite("agents.defaults.model_name", "hot-model")
	if err != nil {
		t.Fatalf("ConfigWrite() error = %v", err)
	}
	if note != "已保存并热重载（稍后生效）" {
		t.Fatalf("ConfigWrite() note = %q, want hot reload note", note)
	}
	select {
	case <-reloads:
	case <-time.After(2 * time.Second):
		t.Fatalf("reloadFunc was not called")
	}

	note, err = rt.ConfigWrite("gateway.port", 9090)
	if err != nil {
		t.Fatalf("ConfigWrite(gateway.port) error = %v", err)
	}
	if note != "已保存；需要发送 /restart 重启后生效" {
		t.Fatalf("gateway note = %q, want restart-required note", note)
	}
	select {
	case <-reloads:
		t.Fatalf("gateway.port change must not trigger a reload")
	case <-time.After(100 * time.Millisecond):
	}
}
