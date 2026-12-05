package collectors

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os/exec"
	"strconv"
	"strings"
	"text/template"
	"time"

	"github.com/KurtPreston/docent/libs/config/userdata"
)

// MCPCollector polls a tool through a CLI accepting server, tool, and JSON args.
type MCPCollector struct {
	Clock func() time.Time
}

func mcpTimeout(config map[string]string) (time.Duration, error) {
	if raw := strings.TrimSpace(config["timeout"]); raw != "" {
		timeout, err := time.ParseDuration(raw)
		if err != nil || timeout <= 0 {
			return 0, fmt.Errorf("config.timeout must be a positive duration")
		}
		return timeout, nil
	}
	return 30 * time.Second, nil
}

func mcpRequiredConfig(config map[string]string) error {
	for _, key := range []string{"command", "server", "tool"} {
		if strings.TrimSpace(config[key]) == "" {
			return fmt.Errorf("config.%s is required for mcp collector", key)
		}
	}
	return nil
}

// ValidateDirective checks configuration without invoking a potentially mutating tool.
func (c MCPCollector) ValidateDirective(_ context.Context, directive userdata.Directive, _ *ValidateOpts) []ValidationIssue {
	var issues []ValidationIssue
	add := func(field string, err error, remediation string) {
		issues = append(issues, ValidationIssue{
			DirectiveID: directive.ID, Field: "config." + field,
			Message: err.Error(), Remediation: remediation,
		})
	}
	for _, key := range []string{"command", "server", "tool"} {
		if strings.TrimSpace(directive.Config[key]) == "" {
			add(key, fmt.Errorf("config.%s is required for mcp collector", key), "Set the CLI command, server name, and tool name.")
		}
	}
	if command := strings.TrimSpace(directive.Config["command"]); command != "" {
		if _, err := exec.LookPath(command); err != nil {
			add("command", err, "Install the wrapper on PATH or specify its executable path; do not include arguments.")
		}
	}
	if _, err := mcpTimeout(directive.Config); err != nil {
		add("timeout", err, "Use a positive duration such as 30s.")
	}
	now := time.Now()
	if _, err := mcpArgs(directive.Config["args"], now.Add(-time.Hour), now); err != nil {
		add("args", err, "Use a JSON object with optional {{.Since}}, {{.SinceDate}}, and {{.Until}} placeholders.")
	}
	return issues
}

func mcpArgs(raw string, since, until time.Time) (string, error) {
	if strings.TrimSpace(raw) == "" {
		raw = "{}"
	}
	tmpl, err := template.New("mcp args").Option("missingkey=error").Parse(raw)
	if err != nil {
		return "", fmt.Errorf("config.args template: %w", err)
	}
	var rendered bytes.Buffer
	err = tmpl.Execute(&rendered, map[string]string{
		"Since": since.UTC().Format(time.RFC3339), "SinceDate": since.UTC().Format(time.DateOnly),
		"Until": until.UTC().Format(time.RFC3339),
	})
	if err != nil {
		return "", fmt.Errorf("config.args template: %w", err)
	}
	value, err := decodeMCPJSON(rendered.Bytes())
	if err != nil {
		return "", fmt.Errorf("config.args JSON: %w", err)
	} else if _, ok := value.(map[string]any); !ok {
		return "", fmt.Errorf("config.args must be a JSON object")
	}
	return rendered.String(), nil
}

func (c MCPCollector) CollectEvents(ctx context.Context, directive userdata.Directive, opts *CollectOpts) ([]StatusItem, error) {
	if err := mcpRequiredConfig(directive.Config); err != nil {
		return nil, err
	}
	timeout, err := mcpTimeout(directive.Config)
	if err != nil {
		return nil, err
	}
	until := opts.windowEnd(c.Clock)
	since := time.Time{}
	if opts != nil {
		since = opts.Since
	}
	args, err := mcpArgs(directive.Config["args"], since, until)
	if err != nil {
		return nil, err
	}

	// Keep arguments separate from the executable; never invoke a shell.
	commandCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(commandCtx, strings.TrimSpace(directive.Config["command"]),
		strings.TrimSpace(directive.Config["server"]), strings.TrimSpace(directive.Config["tool"]), args)
	configureMCPProcess(cmd)
	cmd.WaitDelay = time.Second
	output, err := runAndLogExec(cmd, opts, directive.ID)
	if commandCtx.Err() != nil {
		return nil, fmt.Errorf("mcp command: %w", commandCtx.Err())
	} else if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && len(exitErr.Stderr) > 0 {
			return nil, fmt.Errorf("mcp command: %w: %s", err, strings.TrimSpace(string(exitErr.Stderr)))
		}
		return nil, fmt.Errorf("mcp command: %w", err)
	}

	rows, err := mcpOutputItems(output, directive.Config["items_path"])
	if err != nil {
		return nil, fmt.Errorf("mcp output: %w", err)
	}
	items := make([]StatusItem, 0, len(rows))
	for i, row := range rows {
		item, err := mcpSignal(row, directive, until)
		if err != nil {
			return nil, fmt.Errorf("mcp item %d: %w", i, err)
		}
		if (!since.IsZero() && item.ObservedAt.Before(since)) || item.ObservedAt.After(until) {
			continue
		}
		items = append(items, item)
	}
	return items, nil
}

func decodeMCPJSON(data []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("expected one JSON value")
	}
	return value, nil
}

func mcpOutputItems(data []byte, path string) ([]map[string]any, error) {
	value, err := decodeMCPJSON(data)
	if err != nil {
		return nil, err
	}
	if object, ok := value.(map[string]any); ok {
		if object["isError"] == true {
			return nil, fmt.Errorf("tool returned isError: %s", data)
		}
		if content, exists := object["content"]; exists {
			blocks, ok := content.([]any)
			if !ok {
				return nil, fmt.Errorf("content must be an array")
			}
			var items []map[string]any
			textBlocks := 0
			for _, block := range blocks {
				entry, ok := block.(map[string]any)
				if !ok {
					return nil, fmt.Errorf("content entry must be an object")
				} else if entry["type"] != "text" {
					continue
				}
				text, ok := entry["text"].(string)
				if !ok {
					return nil, fmt.Errorf("text content must contain a string")
				}
				decoded, err := decodeMCPJSON([]byte(text))
				if err != nil {
					return nil, fmt.Errorf("text content JSON: %w", err)
				}
				rows, err := mcpItemsAt(decoded, path)
				if err != nil {
					return nil, err
				}
				items = append(items, rows...)
				textBlocks++
			}
			if textBlocks == 0 {
				return nil, fmt.Errorf("content contains no JSON text blocks")
			}
			return items, nil
		}
	}
	return mcpItemsAt(value, path)
}

func mcpValueAt(value any, path string) any {
	for _, key := range strings.Split(path, ".") {
		object, ok := value.(map[string]any)
		if !ok {
			return nil
		}
		value = object[key]
	}
	return value
}

func mcpItemsAt(value any, path string) ([]map[string]any, error) {
	if path = strings.TrimSpace(path); path != "" {
		value = mcpValueAt(value, path)
	} else if _, ok := value.([]any); !ok {
		for _, candidate := range []string{"messages.matches", "items", "results"} {
			if rows, ok := mcpValueAt(value, candidate).([]any); ok {
				value = rows
				break
			}
		}
	}
	rows, ok := value.([]any)
	if !ok {
		return nil, fmt.Errorf("expected an item array; configure items_path for nested output")
	}
	items := make([]map[string]any, 0, len(rows))
	for i, row := range rows {
		object, ok := row.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("item %d must be an object", i)
		}
		items = append(items, object)
	}
	return items, nil
}

func mcpScalar(value any) string {
	switch value := value.(type) {
	case string:
		return value
	case json.Number:
		return value.String()
	case bool:
		return strconv.FormatBool(value)
	default:
		return ""
	}
}

func mcpField(row map[string]any, configured string, fallbacks []string) string {
	if configured != "" {
		return mcpScalar(mcpValueAt(row, configured))
	}
	for _, path := range fallbacks {
		if value := mcpScalar(mcpValueAt(row, path)); value != "" {
			return value
		}
	}
	return ""
}

func mcpFields(row map[string]any, prefix string, fields map[string]string) {
	for key, value := range row {
		path := prefix + key
		if object, ok := value.(map[string]any); ok {
			mcpFields(object, path+".", fields)
		} else if value != nil {
			switch value.(type) {
			case string, json.Number, bool:
				fields[path] = mcpScalar(value)
			}
		}
	}
}

func mcpTimestamp(raw string) (time.Time, error) {
	for _, layout := range []string{time.RFC3339Nano, time.DateOnly} {
		if stamp, err := time.Parse(layout, raw); err == nil {
			return stamp, nil
		}
	}
	// Keep Unix timestamps within the range JSON can serialize as RFC3339.
	if seconds, err := strconv.ParseFloat(raw, 64); err == nil && seconds >= -62167219200 && seconds < 253402300800 {
		whole, fraction := math.Modf(seconds)
		return time.Unix(int64(whole), int64(fraction*1e9)).UTC(), nil
	}
	return time.Time{}, fmt.Errorf("invalid timestamp %q: expected RFC3339, YYYY-MM-DD, or Unix seconds", raw)
}

func mcpSignal(row map[string]any, directive userdata.Directive, until time.Time) (StatusItem, error) {
	config := directive.Config
	id := mcpField(row, config["id_field"], []string{"id", "uid", "ts", "url", "permalink"})
	if id == "" {
		data, err := json.Marshal(row)
		if err != nil {
			return StatusItem{}, err
		}
		id = fmt.Sprintf("%x", sha256.Sum256(data))
	}
	source := config["source"]
	if source == "" {
		source = strings.TrimSpace(config["server"])
	}
	kind := config["kind"]
	if kind == "" {
		kind = "mcp_item"
	}
	title := mcpField(row, config["title_field"], []string{"title", "name", "text", "summary"})
	if title == "" {
		title = id
	}
	observed := until
	if raw := mcpField(row, config["timestamp_field"], []string{"observed_at", "timestamp", "ts", "created_at", "updated_at"}); raw != "" {
		var err error
		observed, err = mcpTimestamp(raw)
		if err != nil {
			return StatusItem{}, err
		}
	}
	fields := map[string]string{}
	mcpFields(row, "", fields)
	author := mcpField(row, config["author_field"], []string{"author.name", "author", "user.name", "user", "username"})
	if author != "" {
		fields["author"] = author
	}
	return StatusItem{
		DirectiveID: directive.ID, Source: source, Kind: kind,
		StableID: "mcp:" + directive.ID + ":" + id, Title: title,
		Summary:    mcpField(row, config["summary_field"], []string{"summary", "text", "description"}),
		URL:        mcpField(row, config["url_field"], []string{"url", "permalink", "html_url"}),
		ObservedAt: observed, Author: author, Fields: fields,
	}, nil
}
