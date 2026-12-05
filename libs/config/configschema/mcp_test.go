package configschema_test

import (
	"strings"
	"testing"

	"github.com/KurtPreston/docent/libs/config/configschema"
)

const mcpConfigDoc = `
ai:
  provider: rule-based
directives:
  - id: notices
    name: Notices
    collector: mcp
    enabled: true
    config:
      command: mcp-call
      server: example-mcp-server
      tool: search_items
      args: '{"since":"{{.SinceDate}}","until":"{{.Until}}"}'
      kind: notice
      source: notices
      items_path: data.items
      id_field: item.id
      title_field: item.title
      summary_field: item.body
      url_field: item.url
      timestamp_field: item.created_at
      author_field: item.author.name
      timeout: 30s
    events:
      lookback: 7d
      poll: { interval: 5m, on_load: true }
`

func TestValidateYAML_MCP(t *testing.T) {
	tests := []struct {
		name   string
		old    string
		new    string
		reject bool
	}{
		{name: "complete config"},
		{name: "missing command", old: "      command: mcp-call\n", reject: true},
		{name: "missing server", old: "      server: example-mcp-server\n", reject: true},
		{name: "missing tool", old: "      tool: search_items\n", reject: true},
		{name: "empty command", old: "command: mcp-call", new: `command: ""`, reject: true},
		{name: "args must be string", old: `args: '{"since":"{{.SinceDate}}","until":"{{.Until}}"}'`, new: "args: {}", reject: true},
		{name: "unknown option", old: "      timeout: 30s", new: "      unknown_option: value", reject: true},
		{name: "state unsupported", old: "    events:", new: "    state:", reject: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc := mcpConfigDoc
			if tt.old != "" {
				doc = strings.Replace(doc, tt.old, tt.new, 1)
				if doc == mcpConfigDoc {
					t.Fatal("fixture replacement did not apply")
				}
			}
			err := configschema.ValidateYAML([]byte(doc))
			if (err != nil) != tt.reject {
				t.Fatalf("validation = %v, reject = %v", err, tt.reject)
			}
		})
	}
}

func TestWizardModelOffersMCP(t *testing.T) {
	model, err := configschema.WizardModel()
	if err != nil {
		t.Fatal(err)
	}
	for _, branch := range model.Collectors {
		if branch.Collector != "mcp" {
			continue
		}
		required := map[string]bool{"command": false, "server": false, "tool": false}
		for _, field := range branch.Fields {
			if _, ok := required[field.Key]; ok && field.Section == configschema.SectionConfig {
				required[field.Key] = field.Required && field.Prompt != ""
			}
		}
		for key, present := range required {
			if !present {
				t.Errorf("missing required MCP prompt: %s", key)
			}
		}
		return
	}
	t.Fatal("wizard has no MCP branch")
}
