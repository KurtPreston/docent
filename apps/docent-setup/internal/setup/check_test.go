package setup

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestRunCheckMCP(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses a POSIX shell")
	}
	dir := t.TempDir()
	command := filepath.Join(dir, "wrapper")
	if err := os.WriteFile(command, []byte("#!/bin/sh\n# Fail if setup invokes a tool.\nexit 99\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.yaml")
	doc := fmt.Sprintf(`ai:
  provider: rule-based
directives:
  - id: notices
    name: Notices
    collector: mcp
    enabled: true
    config:
      command: %q
      server: example-server
      tool: search_items
`, command)
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	opts := CheckOptions{ConfigDir: dir, ConfigPath: path, Stdout: &output}
	if err := RunCheck(context.Background(), opts); err != nil {
		t.Fatalf("valid wrapper rejected: %v\n%s", err, output.String())
	}
	if err := os.Chmod(command, 0o600); err != nil {
		t.Fatal(err)
	}
	output.Reset()
	if err := RunCheck(context.Background(), opts); err == nil || !strings.Contains(output.String(), "config.command") {
		t.Fatalf("non-executable wrapper accepted: %v\n%s", err, output.String())
	}
}
