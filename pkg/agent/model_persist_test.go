package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sipeed/picoclaw/pkg/config"
)

func persistTestConfig(t *testing.T, agentList []config.AgentConfig) (*config.Config, string) {
	t.Helper()

	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	cfg := &config.Config{
		Version: config.CurrentVersion,
		Agents: config.AgentsConfig{
			Defaults: config.AgentDefaults{
				Provider:  "openai",
				ModelName: "home-model",
			},
			List: agentList,
		},
		ModelList: config.SecureModelList{
			{
				ModelName: "home-model",
				Provider:  "openai",
				Model:     "jackod-9b-coder-q8",
				APIBase:   "http://10.172.80.114:8082/v1",
				APIKeys:   config.SimpleSecureStrings("sk-home-secret"),
			},
			{
				ModelName: "backup-model",
				Provider:  "openai",
				Model:     "backup-coder",
				APIBase:   "http://127.0.0.1:9/v1",
				APIKeys:   config.SimpleSecureStrings("sk-backup-secret"),
			},
		},
	}

	if err := config.SaveConfig(path, cfg); err != nil {
		t.Fatalf("SaveConfig() error = %v", err)
	}
	loaded, err := config.LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	return loaded, path
}

func readConfigModelName(t *testing.T, path string) string {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(%s) error = %v", path, err)
	}
	var raw struct {
		Agents struct {
			Defaults struct {
				ModelName string `json:"model_name"`
			} `json:"defaults"`
		} `json:"agents"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("json.Unmarshal(config) error = %v", err)
	}
	return raw.Agents.Defaults.ModelName
}

func TestPersistSwitchedModel_UpdatesConfigAndFile(t *testing.T) {
	cfg, path := persistTestConfig(t, nil)
	al := &AgentLoop{cfg: cfg, configPath: path}
	agent := &AgentInstance{ID: "main", Model: "backup-model"}

	note := al.persistSwitchedModel(agent, "home-model", "backup-model")
	if note != modelPersistSavedNote {
		t.Fatalf("note = %q, want %q", note, modelPersistSavedNote)
	}
	if cfg.Agents.Defaults.ModelName != "backup-model" {
		t.Fatalf("in-memory model_name = %q, want backup-model", cfg.Agents.Defaults.ModelName)
	}
	if got := readConfigModelName(t, path); got != "backup-model" {
		t.Fatalf("persisted model_name = %q, want backup-model", got)
	}

	reloaded, err := config.LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	if reloaded.Agents.Defaults.ModelName != "backup-model" {
		t.Fatalf("reloaded model_name = %q, want backup-model", reloaded.Agents.Defaults.ModelName)
	}
	if got := reloaded.ModelList[0].APIKey(); got != "sk-home-secret" {
		t.Fatalf("reloaded home api key = %q, want sk-home-secret", got)
	}
}

func TestPersistSwitchedModel_ConfigJSONHasNoPlaintextKeys(t *testing.T) {
	cfg, path := persistTestConfig(t, nil)
	al := &AgentLoop{cfg: cfg, configPath: path}
	agent := &AgentInstance{ID: "main", Model: "backup-model"}

	if note := al.persistSwitchedModel(agent, "home-model", "backup-model"); note != modelPersistSavedNote {
		t.Fatalf("note = %q, want %q", note, modelPersistSavedNote)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	for _, secret := range []string{"sk-home-secret", "sk-backup-secret"} {
		if strings.Contains(string(data), secret) {
			t.Fatalf("config.json leaked plaintext api key %q: %s", secret, data)
		}
	}

	security, err := os.ReadFile(filepath.Join(filepath.Dir(path), config.SecurityConfigFile))
	if err != nil {
		t.Fatalf("ReadFile(.security.yml) error = %v", err)
	}
	if !strings.Contains(string(security), "sk-home-secret") {
		t.Fatalf(".security.yml should retain the api key: %s", security)
	}
}

func TestPersistSwitchedModel_IndependentAgentOnlyAppliesToRun(t *testing.T) {
	cfg, path := persistTestConfig(t, []config.AgentConfig{
		{ID: "main", Model: &config.AgentModelConfig{Primary: "home-model"}},
	})
	al := &AgentLoop{cfg: cfg, configPath: path}
	agent := &AgentInstance{ID: "main", Model: "backup-model"}

	note := al.persistSwitchedModel(agent, "home-model", "backup-model")
	if note != modelPersistRunOnlyNote {
		t.Fatalf("note = %q, want %q", note, modelPersistRunOnlyNote)
	}
	if got := readConfigModelName(t, path); got != "home-model" {
		t.Fatalf("persisted model_name = %q, want unchanged home-model", got)
	}
	if cfg.Agents.Defaults.ModelName != "home-model" {
		t.Fatalf("in-memory model_name = %q, want unchanged home-model", cfg.Agents.Defaults.ModelName)
	}
}

func TestPersistSwitchedModel_SaveFailureKeepsSwitch(t *testing.T) {
	cfg, _ := persistTestConfig(t, nil)
	dir := t.TempDir()
	blockedPath := filepath.Join(dir, "config.json")
	if err := os.Mkdir(blockedPath, 0o755); err != nil {
		t.Fatalf("Mkdir() error = %v", err)
	}

	al := &AgentLoop{cfg: cfg, configPath: blockedPath}
	agent := &AgentInstance{ID: "main", Model: "backup-model"}

	note := al.persistSwitchedModel(agent, "home-model", "backup-model")
	if !strings.Contains(note, "已切换到新模型") || !strings.Contains(note, "保存为默认模型失败") {
		t.Fatalf("note = %q, want save-failure explanation", note)
	}
	if agent.Model != "backup-model" {
		t.Fatalf("agent model = %q, want switched model to remain active", agent.Model)
	}
	if cfg.Agents.Defaults.ModelName != "backup-model" {
		t.Fatalf("in-memory model_name = %q, want backup-model", cfg.Agents.Defaults.ModelName)
	}
}

func TestPersistSwitchedModel_NoConfigPath(t *testing.T) {
	cfg, _ := persistTestConfig(t, nil)
	al := &AgentLoop{cfg: cfg}
	agent := &AgentInstance{ID: "main", Model: "backup-model"}

	if note := al.persistSwitchedModel(agent, "home-model", "backup-model"); note != modelPersistNoPathNote {
		t.Fatalf("note = %q, want %q", note, modelPersistNoPathNote)
	}
}

func TestAgentUsesDefaultModel(t *testing.T) {
	cfg := &config.Config{}
	cfg.Agents.Defaults.ModelName = "home-model"

	if !agentUsesDefaultModel(cfg, "main", "home-model") {
		t.Fatal("implicit main agent should use the default model")
	}
	if agentUsesDefaultModel(cfg, "main", "other-model") {
		t.Fatal("agent whose previous model differs from the default should not persist")
	}

	cfg.Agents.List = []config.AgentConfig{
		{ID: "main", Model: &config.AgentModelConfig{Primary: "home-model"}},
	}
	if agentUsesDefaultModel(cfg, "main", "home-model") {
		t.Fatal("agent with its own model config should not persist the default")
	}
}
