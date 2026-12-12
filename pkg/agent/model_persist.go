package agent

import (
	"fmt"
	"strings"

	"github.com/sipeed/picoclaw/pkg/config"
	"github.com/sipeed/picoclaw/pkg/logger"
	"github.com/sipeed/picoclaw/pkg/routing"
)

const (
	modelPersistSavedNote   = "（已保存为默认模型，重启后仍生效）"
	modelPersistRunOnlyNote = "（仅本次运行生效：该 agent 使用独立模型配置，未写入默认模型）"
	modelPersistNoPathNote  = "（仅本次运行生效：未找到配置文件路径，无法写入默认模型）"
)

// persistSwitchedModel saves value as agents.defaults.model_name when the
// switched agent's previous model came from the global default. It never fails
// the switch; the returned note is appended to the command reply.
//
// Only that single key is rewritten on disk. SaveConfig would serialize this
// process's startup snapshot over the whole file and rewrite .security.yml,
// silently reverting edits made by other writers in the meantime.
func (al *AgentLoop) persistSwitchedModel(agent *AgentInstance, previousModel, value string) string {
	if al == nil || agent == nil {
		return modelPersistRunOnlyNote
	}
	cfg := al.GetConfig()
	if cfg == nil {
		return modelPersistNoPathNote
	}
	if !agentUsesDefaultModel(cfg, agent.ID, previousModel) {
		return modelPersistRunOnlyNote
	}
	path := strings.TrimSpace(al.configPath)
	if path == "" {
		return modelPersistNoPathNote
	}

	al.configSaveMu.Lock()
	defer al.configSaveMu.Unlock()

	if err := config.SetDefaultModelNameInFile(path, value); err != nil {
		logger.WarnCF("agent", "Failed to persist switched model as default", map[string]any{
			"agent_id": agent.ID,
			"model":    value,
			"config":   path,
			"error":    err.Error(),
		})
		return fmt.Sprintf("（已切换到新模型，但保存为默认模型失败：%v）", err)
	}
	// Update the in-memory config only after the file write succeeded, so a
	// failed write leaves the running default unchanged.
	cfg.Agents.Defaults.ModelName = value

	logger.InfoCF("agent", "Persisted switched model as default", map[string]any{
		"agent_id": agent.ID,
		"model":    value,
		"config":   path,
	})
	return modelPersistSavedNote
}

// agentUsesDefaultModel reports whether the agent's previous model was the
// global default, i.e. the agent does not define its own agents.list[].model.
func agentUsesDefaultModel(cfg *config.Config, agentID, previousModel string) bool {
	if cfg == nil {
		return false
	}
	if strings.TrimSpace(previousModel) != strings.TrimSpace(cfg.Agents.Defaults.ModelName) {
		return false
	}

	id := routing.NormalizeAgentID(agentID)
	for i := range cfg.Agents.List {
		agentCfg := &cfg.Agents.List[i]
		if routing.NormalizeAgentID(agentCfg.ID) != id {
			continue
		}
		return agentCfg.Model == nil || strings.TrimSpace(agentCfg.Model.Primary) == ""
	}
	// No agents.list entry: the implicit main agent uses the defaults.
	return true
}
