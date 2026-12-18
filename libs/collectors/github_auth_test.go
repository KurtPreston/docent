package collectors

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KurtPreston/docent/libs/config/userdata"
)

func envValue(env []string, key string) (string, bool) {
	prefix := key + "="
	val := ""
	found := false
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			val = strings.TrimPrefix(entry, prefix)
			found = true
		}
	}
	return val, found
}

func TestGHContextResolvesUserTokenAndOverridesAmbientEnv(t *testing.T) {
	gh := newFakeGH(t)
	gh.on(ghRule{Pattern: "auth token --hostname github.com --user my-user", Out: "user-specific-token\n"})

	// Ambient tokens in the process env must not override the resolved account
	t.Setenv("GH_TOKEN", "ambient-gh-token")
	t.Setenv("GITHUB_TOKEN", "ambient-github-token")

	d := userdata.Directive{
		ID:        "gh",
		Name:      "GitHub",
		Collector: "github",
		Enabled:   true,
		Target:    map[string]string{"username": "my-user"},
	}
	user, host, env, err := GitHubCollector{}.ghContext(context.Background(), d, nil)
	if err != nil {
		t.Fatalf("ghContext: %v", err)
	}
	if user != "my-user" || host != "github.com" {
		t.Fatalf("got user=%q host=%q, want my-user / github.com", user, host)
	}
	if got, _ := envValue(env, "GH_TOKEN"); got != "user-specific-token" {
		t.Fatalf("GH_TOKEN = %q, want user-specific-token", got)
	}
	if _, found := envValue(env, "GITHUB_TOKEN"); found {
		t.Fatal("expected ambient GITHUB_TOKEN to be stripped")
	}
}

func TestGHContextEnterpriseUsesEnterpriseTokenEnv(t *testing.T) {
	gh := newFakeGH(t)
	gh.on(ghRule{Pattern: "auth token --hostname git.example.com --user my-user", Out: "ghe-token\n"})

	t.Setenv("GH_ENTERPRISE_TOKEN", "ambient-ghe-token")
	t.Setenv("GITHUB_ENTERPRISE_TOKEN", "ambient-github-ghe-token")

	d := userdata.Directive{
		ID:        "ghe",
		Name:      "GHE",
		Collector: "github-enterprise",
		Enabled:   true,
		Target:    map[string]string{"username": "my-user"},
		Config:    map[string]string{"base_url": "https://git.example.com"},
	}
	_, host, env, err := GitHubCollector{}.ghContext(context.Background(), d, nil)
	if err != nil {
		t.Fatalf("ghContext: %v", err)
	}
	if host != "git.example.com" {
		t.Fatalf("host = %q, want git.example.com", host)
	}
	if got, _ := envValue(env, "GH_ENTERPRISE_TOKEN"); got != "ghe-token" {
		t.Fatalf("GH_ENTERPRISE_TOKEN = %q, want ghe-token", got)
	}
	if _, found := envValue(env, "GITHUB_ENTERPRISE_TOKEN"); found {
		t.Fatal("expected ambient GITHUB_ENTERPRISE_TOKEN to be stripped")
	}
	if got, _ := envValue(env, "GH_HOST"); got != "git.example.com" {
		t.Fatalf("GH_HOST = %q, want git.example.com", got)
	}
}

func TestGHContextExplicitCredentialRefSkipsGHAuthToken(t *testing.T) {
	gh := newFakeGH(t)
	t.Setenv("TEST_DOCENT_GH_TOKEN", "explicit-token")

	d := userdata.Directive{
		ID:             "gh",
		Name:           "GitHub",
		Collector:      "github",
		Enabled:        true,
		Target:         map[string]string{"username": "my-user"},
		CredentialRefs: map[string]string{"token": "TEST_DOCENT_GH_TOKEN"},
	}
	_, _, env, err := GitHubCollector{}.ghContext(context.Background(), d, &CollectOpts{})
	if err != nil {
		t.Fatalf("ghContext: %v", err)
	}
	if got, _ := envValue(env, "GH_TOKEN"); got != "explicit-token" {
		t.Fatalf("GH_TOKEN = %q, want explicit-token", got)
	}
	if len(gh.calls()) != 0 {
		t.Fatalf("expected no gh calls when credential_refs.token is set, got %v", gh.calls())
	}
}

func TestGHContextFailsWhenUserTokenMissing(t *testing.T) {
	gh := newFakeGH(t)
	gh.on(ghRule{
		Pattern: "auth token --hostname github.com --user missing-user",
		Out:     "",
		Exit:    1,
	})

	d := userdata.Directive{
		ID:        "gh",
		Name:      "GitHub",
		Collector: "github",
		Enabled:   true,
		Target:    map[string]string{"username": "missing-user"},
	}
	_, _, _, err := GitHubCollector{}.ghContext(context.Background(), d, nil)
	if err == nil {
		t.Fatal("expected error when gh auth token fails")
	}
	if !strings.Contains(err.Error(), "missing-user") {
		t.Fatalf("expected error to mention user, got: %v", err)
	}
}

func TestValidateDirectiveReportsMissingUserToken(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
echo "no oauth token found for github.com account missing-user" >&2
exit 1
`
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	d := userdata.Directive{
		ID:        "gh",
		Name:      "GitHub",
		Collector: "github",
		Enabled:   true,
		Target:    map[string]string{"username": "missing-user"},
	}
	issues := GitHubCollector{}.ValidateDirective(context.Background(), d, nil)
	if len(issues) != 1 {
		t.Fatalf("want 1 issue, got %d: %+v", len(issues), issues)
	}
	if issues[0].Field != "gh auth" || !strings.Contains(issues[0].Message, "missing-user") {
		t.Fatalf("unexpected issue: %+v", issues[0])
	}
}
