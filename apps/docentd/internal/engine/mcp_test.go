package engine

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/KurtPreston/docent/libs/automation"
	"github.com/KurtPreston/docent/libs/collectors"
	"github.com/KurtPreston/docent/libs/config/userdata"
	"github.com/KurtPreston/docent/libs/model"
)

func TestMCPSignalsSeedDedupeAndAlert(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses a POSIX shell")
	}
	dir := t.TempDir()
	outputPath := filepath.Join(dir, "output.json")
	command := filepath.Join(dir, "wrapper")
	body := "#!/bin/sh\n# Return fixture JSON or simulate an authentication failure.\n" +
		"if test -f \"" + outputPath + "\"; then\ncat \"" + outputPath + "\"\nelse\necho 'expired token' >&2\nexit 7\nfi\n"
	if err := os.WriteFile(command, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	e := newTestEngine(t)
	directive := userdata.Directive{ID: "notices", Name: "Notices", Collector: "mcp", Enabled: true,
		Config: map[string]string{"command": command, "server": "example-server", "tool": "search", "source": "notices"}}
	unit := e.newUnit(directive, collectors.ModeEvents, &userdata.ModeConfig{Lookback: "1h"}, time.Now())
	fired := make(chan collectors.StatusItem, 8)
	e.automations = automation.NewDispatcher([]automation.Rule{
		{ID: "notice", Enabled: true, Trigger: automation.Trigger{Type: "signal", Source: "notices", Kind: []string{"mcp_item"}},
			Conditions: automation.Conditions{Cooldown: "1ns"},
			Actions:    []automation.Action{{Type: "shell", Command: "true"}}},
		{ID: "error", Enabled: true, Trigger: automation.Trigger{Type: "signal", Source: "mcp", Kind: []string{"collector_error"}},
			Actions: []automation.Action{{Type: "shell", Command: "true"}}},
	})
	e.automations.Registry.Register("shell", automation.RunnerFunc(func(_ context.Context, _ automation.Action, event automation.Event) error {
		fired <- *event.Signal
		return nil
	}))

	// Existing items seed silently; a new ID fires once despite repeated polls.
	for _, output := range []string{
		`[{"id":"existing","title":"Existing"}]`,
		`[{"id":"existing","title":"Existing"},{"id":"new","title":"New"}]`,
		`[{"id":"existing","title":"Existing"},{"id":"new","title":"New"}]`,
	} {
		if err := os.WriteFile(outputPath, []byte(output), 0o600); err != nil {
			t.Fatal(err)
		}
		e.collectUnit(context.Background(), unit)
	}
	if len(unit.signals) != 2 {
		t.Fatalf("cached signals = %+v", unit.signals)
	}
	if err := os.Remove(outputPath); err != nil {
		t.Fatal(err)
	}
	e.collectUnit(context.Background(), unit)
	e.collectUnit(context.Background(), unit)

	seen := map[string]bool{}
	for range 2 {
		select {
		case signal := <-fired:
			if signal.Kind == "collector_error" {
				if signal.Source != "mcp" || !strings.Contains(signal.Summary, "expired token") {
					t.Fatalf("error signal = %+v", signal)
				}
			} else if signal.StableID != "mcp:notices:new" {
				t.Fatalf("baseline fired unexpectedly: %+v", signal)
			}
			if seen[signal.Kind] {
				t.Fatalf("duplicate firing: %+v", signal)
			}
			seen[signal.Kind] = true
		case <-time.After(time.Second):
			t.Fatal("missing MCP automation firing")
		}
	}

	select {
	case extra := <-fired:
		t.Fatalf("extra firing: %+v", extra)
	case <-time.After(30 * time.Millisecond):
	}
}

func TestNewEventSignalsPreserveLegacyActivity(t *testing.T) {
	prev := map[string]struct{}{"source:activity:title": {}, "known": {}}
	incoming := []model.Signal{
		{Source: "source", Kind: "activity", Title: "title", Summary: "another update"},
		{StableID: "known"},
		{StableID: "new"},
		{StableID: "new"},
	}
	got := filterNewEventSignals(incoming, prev)
	if len(got) != 2 || got[0].Summary != "another update" || got[1].StableID != "new" {
		t.Fatalf("new events = %+v", got)
	}
}
