package commands

import (
	"context"
	"strings"
	"testing"
)

func runListModels(t *testing.T, rt *Runtime) string {
	t.Helper()
	ex := NewExecutor(NewRegistry(BuiltinDefinitions()), rt)
	var reply string
	res := ex.Execute(context.Background(), Request{
		Channel: "whatsapp",
		Text:    "/list models",
		Reply: func(text string) error {
			reply = text
			return nil
		},
	})
	if res.Outcome != OutcomeHandled {
		t.Fatalf("/list models outcome=%v, want=%v", res.Outcome, OutcomeHandled)
	}
	return reply
}

func TestListModels_ListsEveryConfiguredModel(t *testing.T) {
	rt := &Runtime{
		GetModelInfo: func() (string, string) {
			return "home", "openai"
		},
		ListModels: func() (string, []string) {
			return "home", []string{"home", "school"}
		},
	}

	reply := runListModels(t, rt)
	want := "Models:\n- home (current)\n- school\n\nSwitch with: /switch model to <name>"
	if reply != want {
		t.Fatalf("/list models reply=%q, want=%q", reply, want)
	}
}

func TestListModels_FallsBackToCurrentModel(t *testing.T) {
	rt := &Runtime{
		GetModelInfo: func() (string, string) {
			return "home", "openai"
		},
	}

	reply := runListModels(t, rt)
	if !strings.Contains(reply, "Configured Model: home") {
		t.Fatalf("/list models reply=%q, expected the current model fallback", reply)
	}
}

func TestListModels_EmptyListFallsBack(t *testing.T) {
	rt := &Runtime{
		GetModelInfo: func() (string, string) {
			return "home", "openai"
		},
		ListModels: func() (string, []string) {
			return "home", nil
		},
	}

	reply := runListModels(t, rt)
	if !strings.Contains(reply, "Configured Model: home") {
		t.Fatalf("/list models reply=%q, expected the current model fallback", reply)
	}
}
