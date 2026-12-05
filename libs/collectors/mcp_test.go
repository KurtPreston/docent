package collectors

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/KurtPreston/docent/libs/config/userdata"
)

func mcpTestCommand(t *testing.T, body string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses a POSIX shell")
	}
	path := filepath.Join(t.TempDir(), "fake mcp")
	script := "#!/bin/sh\n# Serve a fixture and check the collector's CLI arguments.\n" +
		"test \"$1\" = example-server && test \"$2\" = search || exit 9\n" + body + "\n"
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestMCPCollectEvents(t *testing.T) {
	now := time.Date(2026, 1, 3, 12, 0, 0, 0, time.UTC)
	since := now.Add(-24 * time.Hour)
	tests := []struct {
		name   string
		output string
		config map[string]string
		args   string
		want   StatusItem
	}{
		{
			name: "root array",
			output: `[{"id":1234567890123456789,"title":"Notice","text":"Details",
				"url":"https://example.com/items/1","timestamp":"2026-01-03T10:00:00Z",
				"user":"reader","unread":true,"count":2,"empty":"","channel":{"name":"general"}}]`,
			want: StatusItem{StableID: "mcp:inbox:1234567890123456789", Title: "Notice", Summary: "Details",
				URL: "https://example.com/items/1", Author: "reader", ObservedAt: now.Add(-2 * time.Hour),
				Fields: map[string]string{"id": "1234567890123456789", "unread": "true", "count": "2",
					"empty": "", "channel.name": "general", "author": "reader"}},
		},
		{
			name:   "text envelope",
			output: `{"content":[{"type":"text","text":"{\"messages\":{\"matches\":[{\"id\":\"a\",\"text\":\"Hello\"}]}}"}]}`,
			want:   StatusItem{StableID: "mcp:inbox:a", Title: "Hello", Summary: "Hello", ObservedAt: now},
		},
		{
			name:   "multiple text blocks",
			output: `{"content":[{"type":"image","data":"ignored"},{"type":"text","text":"[]"},{"type":"text","text":"[{\"id\":\"a\",\"name\":\"Notice\"}]"}]}`,
			want:   StatusItem{StableID: "mcp:inbox:a", Title: "Notice", ObservedAt: now},
		},
		{
			name:   "nested paths and overrides",
			output: `{"data":{"entries":[{"record":{"key":"a","subject":"Notice","body":"Details","link":"https://example.com/a","when":"2026-01-03","owner":{"name":"reader"}}}]}}`,
			config: map[string]string{"items_path": "data.entries", "id_field": "record.key",
				"title_field": "record.subject", "summary_field": "record.body", "url_field": "record.link",
				"timestamp_field": "record.when", "author_field": "record.owner.name",
				"source": "notices", "kind": "notice"},
			want: StatusItem{StableID: "mcp:inbox:a", Title: "Notice", Summary: "Details",
				URL: "https://example.com/a", Author: "reader", Source: "notices", Kind: "notice",
				ObservedAt: time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC),
				Fields:     map[string]string{"record.key": "a", "record.owner.name": "reader", "author": "reader"}},
		},
		{
			name:   "window templates",
			output: `{"results":[{"id":"a","title":"Notice"}]}`,
			config: map[string]string{"args": `{"since":"{{.Since}}","date":"{{.SinceDate}}","until":"{{.Until}}"}`},
			args:   `{"since":"2026-01-02T12:00:00Z","date":"2026-01-02","until":"2026-01-03T12:00:00Z"}`,
			want:   StatusItem{StableID: "mcp:inbox:a", Title: "Notice", ObservedAt: now},
		},
		{
			name:   "unix timestamp",
			output: `[{"id":"a","title":"Notice","ts":"1767434400.5"}]`,
			want:   StatusItem{StableID: "mcp:inbox:a", Title: "Notice", ObservedAt: now.Add(-2*time.Hour + 500*time.Millisecond)},
		},
		{
			name:   "content hash fallback",
			output: `[{"title":"Notice","priority":2}]`,
			want:   StatusItem{Title: "Notice", ObservedAt: now, Fields: map[string]string{"priority": "2"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args := tt.args
			if args == "" {
				args = "{}"
			}
			body := "test \"$3\" = '" + args + "' || exit 8\ncat <<'JSON'\n" + tt.output + "\nJSON"
			config := map[string]string{"command": mcpTestCommand(t, body), "server": "example-server", "tool": "search"}
			for key, value := range tt.config {
				config[key] = value
			}
			directive := userdata.Directive{ID: "inbox", Config: config}
			collector := MCPCollector{Clock: func() time.Time { return now.Add(time.Hour) }}
			opts := &CollectOpts{Since: since, Until: now}
			items, err := collector.CollectEvents(context.Background(), directive, opts)
			if err != nil || len(items) != 1 {
				t.Fatalf("items = %+v, err = %v", items, err)
			}
			item := items[0]
			want := tt.want
			if want.Source == "" {
				want.Source = "example-server"
			}
			if want.Kind == "" {
				want.Kind = "mcp_item"
			}
			if item.DirectiveID != "inbox" || item.Source != want.Source || item.Kind != want.Kind ||
				item.Title != want.Title || item.Summary != want.Summary || item.URL != want.URL ||
				item.Author != want.Author || !item.ObservedAt.Equal(want.ObservedAt) {
				t.Fatalf("item = %+v, want %+v", item, want)
			}
			if want.StableID != "" && item.StableID != want.StableID {
				t.Fatalf("stable ID = %q, want %q", item.StableID, want.StableID)
			}
			for key, value := range want.Fields {
				if got, exists := item.Fields[key]; !exists || got != value {
					t.Errorf("field %s = %q (exists %v), want %q", key, got, exists, value)
				}
			}
			repeated, err := collector.CollectEvents(context.Background(), directive, opts)
			if err != nil || len(repeated) != 1 || item.StableID == "" || repeated[0].StableID != item.StableID {
				t.Fatalf("unstable ID across polls: %+v, %v", repeated, err)
			}
		})
	}
}

func TestMCPCollectFailures(t *testing.T) {
	tests := []struct {
		name   string
		body   string
		config map[string]string
		want   string
		cause  error
	}{
		{name: "exit status", body: "echo 'expired token' >&2; exit 7", want: "expired token"},
		{name: "timeout", body: "sleep 5 & wait", config: map[string]string{"timeout": "30ms"}, want: "deadline exceeded", cause: context.DeadlineExceeded},
		{name: "invalid JSON", body: "echo not-json", want: "mcp output"},
		{name: "trailing JSON", body: "echo '[] []'", want: "expected one JSON value"},
		{name: "missing array", body: "echo '{}'", want: "expected an item array"},
		{name: "wrong item type", body: "echo '[1]'", want: "must be an object"},
		{name: "missing path", body: "echo '{\"items\":[]}'", config: map[string]string{"items_path": "missing.items"}, want: "expected an item array"},
		{name: "tool error", body: `echo '{"isError":true,"content":[{"type":"text","text":"expired token"}]}'`, want: "expired token"},
		{name: "bad text JSON", body: `echo '{"content":[{"type":"text","text":"not-json"}]}'`, want: "text content JSON"},
		{name: "no text", body: `echo '{"content":[]}'`, want: "no JSON text"},
		{name: "invalid timestamp", body: `echo '[{"timestamp":"yesterday"}]'`, want: "invalid timestamp"},
		{name: "out of range timestamp", body: `echo '[{"timestamp":1e100}]'`, want: "invalid timestamp"},
		{name: "bad timeout", config: map[string]string{"timeout": "0"}, want: "positive duration"},
		{name: "bad template", config: map[string]string{"args": "{{"}, want: "template"},
		{name: "unknown template key", config: map[string]string{"args": `{"date":"{{.Unknown}}"}`}, want: "template"},
		{name: "invalid args", config: map[string]string{"args": "not-json"}, want: "config.args JSON"},
		{name: "array args", config: map[string]string{"args": "[]"}, want: "JSON object"},
		{name: "missing server", config: map[string]string{"server": ""}, want: "config.server"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := map[string]string{"command": mcpTestCommand(t, tt.body), "server": "example-server", "tool": "search"}
			for key, value := range tt.config {
				config[key] = value
			}
			start := time.Now()
			items, err := (MCPCollector{}).CollectEvents(context.Background(), userdata.Directive{ID: "inbox", Config: config}, nil)
			if err == nil || !strings.Contains(err.Error(), tt.want) || len(items) != 0 {
				t.Fatalf("items = %+v, err = %v; want %q", items, err, tt.want)
			}
			if tt.cause != nil && (!errors.Is(err, tt.cause) || time.Since(start) > 2*time.Second) {
				t.Fatalf("timeout not bounded or unwrapped: %v (%s)", err, time.Since(start))
			}
			if tt.name == "exit status" {
				var exitErr *exec.ExitError
				if !errors.As(err, &exitErr) || exitErr.ExitCode() != 7 {
					t.Fatalf("exit error not preserved: %v", err)
				}
			}
		})
	}
}

func TestMCPWindowAndCancellation(t *testing.T) {
	now := time.Date(2026, 1, 3, 12, 0, 0, 0, time.UTC)
	command := mcpTestCommand(t, `echo '[{"id":"old","timestamp":"2026-01-01T00:00:00Z"},{"id":"new","timestamp":"2026-01-04T00:00:00Z"},{"id":"current","timestamp":"2026-01-03T12:00:00Z"}]'`)
	directive := userdata.Directive{ID: "inbox", Config: map[string]string{
		"command": command, "server": "example-server", "tool": "search",
	}}
	collector := MCPCollector{Clock: func() time.Time { return now }}
	items, err := collector.CollectEvents(context.Background(), directive, &CollectOpts{Since: now.Add(-time.Hour)})
	if err != nil || len(items) != 1 || items[0].StableID != "mcp:inbox:current" {
		t.Fatalf("window filter: %+v, %v", items, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := collector.CollectEvents(ctx, directive, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation = %v", err)
	}
}

func TestMCPHashCanonicalAndDirectiveScoped(t *testing.T) {
	directive := userdata.Directive{ID: "one", Config: map[string]string{"server": "example-server"}}
	var ids []string
	for _, data := range []string{`{"title":"Notice","count":2}`, `{"count":2,"title":"Notice"}`} {
		row, err := decodeMCPJSON([]byte(data))
		if err != nil {
			t.Fatal(err)
		}

		item, err := mcpSignal(row.(map[string]any), directive, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, item.StableID)
	}
	if ids[0] != ids[1] {
		t.Fatalf("hash depends on key order: %v", ids)
	}
	directive.ID = "two"
	item, err := mcpSignal(map[string]any{"title": "Notice", "count": json.Number("2")}, directive, time.Now())
	if err != nil || item.StableID == ids[0] {
		t.Fatalf("IDs collide across directives: %+v, %v", item, err)
	}
}

func TestMCPValidateDirective(t *testing.T) {
	command := mcpTestCommand(t, "exit 99")
	notExecutable := filepath.Join(t.TempDir(), "not-executable")
	if err := os.WriteFile(notExecutable, []byte("not executable"), 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name   string
		config map[string]string
		field  string
	}{
		{name: "valid and does not run tool"},
		{name: "missing command", config: map[string]string{"command": ""}, field: "config.command"},
		{name: "missing server", config: map[string]string{"server": ""}, field: "config.server"},
		{name: "missing tool", config: map[string]string{"tool": ""}, field: "config.tool"},
		{name: "absent executable", config: map[string]string{"command": filepath.Join(t.TempDir(), "missing")}, field: "config.command"},
		{name: "not executable", config: map[string]string{"command": notExecutable}, field: "config.command"},
		{name: "directory", config: map[string]string{"command": t.TempDir()}, field: "config.command"},
		{name: "bad timeout", config: map[string]string{"timeout": "-1s"}, field: "config.timeout"},
		{name: "bad args", config: map[string]string{"args": `{"date":"{{.Missing}}"}`}, field: "config.args"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := map[string]string{"command": command, "server": "example-server", "tool": "search"}
			for key, value := range tt.config {
				config[key] = value
			}
			directive := userdata.Directive{ID: "inbox", Name: "Inbox", Collector: "mcp", Enabled: true, Config: config}
			issues := NewRegistry(nil).Validate(context.Background(), []userdata.Directive{directive}, nil)
			if tt.field == "" {
				if len(issues) != 0 {
					t.Fatalf("valid directive: %+v", issues)
				}
			} else if len(issues) != 1 || issues[0].Field != tt.field || issues[0].Collector != "mcp" || issues[0].Remediation == "" {
				t.Fatalf("issues = %+v, want one for %s", issues, tt.field)
			}
		})
	}
}
