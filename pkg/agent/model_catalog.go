package agent

import (
	"strings"

	"github.com/sipeed/picoclaw/pkg/config"
)

// configuredModelAliases lists the user-facing model aliases from the active
// configuration in declaration order, skipping nil or unnamed entries and
// duplicates. /list models and the failure hints share this enumeration.
func configuredModelAliases(cfg *config.Config) []string {
	return collectModelAliases(cfg, nil)
}

// switchableModelAliases lists the aliases a user can switch to from the model
// that just failed. Virtual entries expanded from multi-key configs are hidden
// because users switch between models, not API keys.
func switchableModelAliases(cfg *config.Config, current string) []string {
	current = strings.TrimSpace(current)
	return collectModelAliases(cfg, func(modelCfg *config.ModelConfig) bool {
		if modelCfg.IsVirtual() {
			return false
		}
		return current == "" || modelCfg.ModelName != current
	})
}

func collectModelAliases(cfg *config.Config, keep func(*config.ModelConfig) bool) []string {
	if cfg == nil {
		return nil
	}
	names := make([]string, 0, len(cfg.ModelList))
	seen := make(map[string]struct{}, len(cfg.ModelList))
	for _, modelCfg := range cfg.ModelList {
		if modelCfg == nil || modelCfg.ModelName == "" {
			continue
		}
		if keep != nil && !keep(modelCfg) {
			continue
		}
		if _, ok := seen[modelCfg.ModelName]; ok {
			continue
		}
		seen[modelCfg.ModelName] = struct{}{}
		names = append(names, modelCfg.ModelName)
	}
	return names
}
