package collectors

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// ghAuthTokenTimeout bounds a single `gh auth token` lookup so a hung keyring
// cannot stall a whole collection.
const ghAuthTokenTimeout = 10 * time.Second

// ghTokenEnvKey returns the highest-precedence token environment variable `gh`
// honors for host. Per `gh help environment`, github.com and *.ghe.com read
// GH_TOKEN, while GitHub Enterprise Server hosts read GH_ENTERPRISE_TOKEN.
func ghTokenEnvKey(host string) string {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "" || h == "github.com" || strings.HasSuffix(h, ".ghe.com") {
		return "GH_TOKEN"
	}
	return "GH_ENTERPRISE_TOKEN"
}

// withGHEnv returns a copy of base configured for host and token. When token
// is non-empty, any inherited token variables for that host class are removed
// before setting the highest-precedence variable so an ambient shell token
// cannot override the directive's account.
func withGHEnv(base []string, host, token string) []string {
	tokenKey := ghTokenEnvKey(host)
	isEnterpriseHost := host != "" && !strings.EqualFold(host, "github.com")

	// Copy base while dropping variables we are about to replace
	out := make([]string, 0, len(base)+2)
	for _, entry := range base {
		k, _, _ := strings.Cut(entry, "=")
		if token != "" && isGHTokenVarForKey(k, tokenKey) {
			continue
		}
		if isEnterpriseHost && k == "GH_HOST" {
			continue
		}
		out = append(out, entry)
	}

	if token != "" {
		out = append(out, tokenKey+"="+token)
	}
	// `gh search` (and most other `gh` commands) target the host indicated by
	// the GH_HOST environment variable; the `--hostname` flag is only honored
	// by a handful of commands like `gh auth` and `gh api`.
	if isEnterpriseHost {
		out = append(out, "GH_HOST="+host)
	}
	return out
}

// isGHTokenVarForKey reports whether envName is one of the token variables `gh`
// consults for the host class identified by tokenKey.
func isGHTokenVarForKey(envName, tokenKey string) bool {
	if tokenKey == "GH_ENTERPRISE_TOKEN" {
		return envName == "GH_ENTERPRISE_TOKEN" || envName == "GITHUB_ENTERPRISE_TOKEN"
	}
	return envName == "GH_TOKEN" || envName == "GITHUB_TOKEN"
}

// resolveGHUserToken looks up the stored `gh` token for user on host without
// mutating `gh`'s global active account. Stdout is never sent to run logs
// because it contains the raw token.
func resolveGHUserToken(ctx context.Context, host, user string) (string, error) {
	tctx, cancel := context.WithTimeout(ctx, ghAuthTokenTimeout)
	defer cancel()

	// Ask gh for the account's token directly; --user ignores the active account
	args := []string{"auth", "token", "--hostname", host, "--user", user}
	cmd := exec.CommandContext(tctx, "gh", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return "", fmt.Errorf("gh %s: %w: %s", strings.Join(args, " "), err, msg)
		}
		return "", fmt.Errorf("gh %s: %w", strings.Join(args, " "), err)
	}

	token := strings.TrimSpace(string(out))
	if token == "" {
		return "", fmt.Errorf("gh %s returned an empty token", strings.Join(args, " "))
	}
	return token, nil
}
