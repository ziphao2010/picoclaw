package commands

import (
	"context"

	"github.com/sipeed/picoclaw/pkg/config"
)

type MCPServerInfo struct {
	Name      string
	Enabled   bool
	Deferred  bool
	Connected bool
	ToolCount int
}

type MCPToolParameterInfo struct {
	Name        string
	Type        string
	Description string
	Required    bool
}

type MCPToolInfo struct {
	Name        string
	Description string
	Parameters  []MCPToolParameterInfo
}

// ContextStats describes current session context window usage.
type ContextStats struct {
	UsedTokens        int
	TotalTokens       int // model context window
	HistoryTokens     int // history-only tokens (what maybeSummarize checks)
	CompressAtTokens  int // hard budget compression threshold
	SummarizeAtTokens int // soft summarization trigger
	UsedPercent       int // 0-100
	MessageCount      int
}

// StopResult describes the outcome of a stop request for the current session.
type StopResult struct {
	Stopped  bool
	TaskName string
}

// Runtime provides runtime dependencies to command handlers. It is constructed
// per-request by the agent loop so that per-request state (like session scope)
// can coexist with long-lived callbacks (like GetModelInfo).
type Runtime struct {
	Config             *config.Config
	GetModelInfo       func() (name, provider string)
	AskSideQuestion    func(ctx context.Context, question string) (string, error)
	ListAgentIDs       func() []string
	ListDefinitions    func() []Definition
	ListSkillNames     func() []string
	ListMCPServers     func(ctx context.Context) []MCPServerInfo
	ListMCPTools       func(ctx context.Context, serverName string) ([]MCPToolInfo, error)
	GetEnabledChannels func() []string
	GetActiveTurn      func() any // Returning any to avoid circular dependency with agent package
	GetContextStats    func() *ContextStats
	SwitchModel        func(value string) (oldModel string, err error)
	// PersistModel saves the switched model as the default model and returns a
	// note appended to the switch confirmation. Nil disables persistence.
	// ListModels returns every model alias from model_list and the one that is
	// currently active. Nil (or an empty list) falls back to showing only the
	// current model.
	ListModels     func() (current string, names []string)
	PersistModel   func(value, previousModel string) string
	SwitchChannel  func(value string) error
	ClearHistory   func() error
	ReloadConfig   func() error
	StopActiveTurn func() (StopResult, error)

	// ConfigRead reads one config path. Secret paths are reported as masked
	// unless showSecret is true.
	ConfigRead func(keyPath string, showSecret bool) (value any, found bool, masked bool, err error)
	// ConfigWrite writes one config value and returns a user-facing note about
	// when the change takes effect.
	ConfigWrite func(keyPath string, value any) (note string, err error)
	// ConfigUnset removes one config value and returns a user-facing note.
	ConfigUnset func(keyPath string) (note string, err error)
	// Restart schedules a delayed restart decoupled from the current process.
	Restart func() error
}
