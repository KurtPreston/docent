package collectors

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/KurtPreston/docent/libs/config/userdata"
)

// listOpenPRs runs `gh search prs <relationArgs> --state open` and returns
// the parsed rows. relationArgs is a flag/value pair such as
// {"--author", user} or {"--review-requested", user}.
func (c GitHubCollector) listOpenPRs(ctx context.Context, env []string, directive userdata.Directive, opts *CollectOpts, relationArgs ...string) ([]ghSearchActivityRow, error) {
	args := append([]string{"search", "prs"}, relationArgs...)
	args = append(args, "--state", "open", "--limit", "100", "--json", "title,url,isDraft,createdAt,repository,updatedAt,author,assignees")
	return c.runPRSearch(ctx, env, directive, opts, args)
}

// runPRSearch executes a prepared `gh search prs` invocation and parses its
// rows, retrying transient failures such as secondary rate limits.
func (c GitHubCollector) runPRSearch(ctx context.Context, env []string, directive userdata.Directive, opts *CollectOpts, args []string) ([]ghSearchActivityRow, error) {
	release, err := acquireSearchGate(ctx)
	if err != nil {
		return nil, err
	}
	defer release()

	// Retry transient failures while holding the gate so other searches don't
	// fire during a secondary-rate-limit cooldown.
	var rows []ghSearchActivityRow
	run := ghRun{env: env, directive: directive, opts: opts}
	err = retryGH(ctx, run, func() error {
		cmd := exec.CommandContext(ctx, "gh", args...)
		cmd.Env = env
		out, err := runAndLogExec(cmd, opts, directive.ID)
		if err != nil {
			if exit, ok := err.(*exec.ExitError); ok {
				return fmt.Errorf("gh %s: %w\n%s", strings.Join(args, " "), err, strings.TrimSpace(string(exit.Stderr)))
			}
			return fmt.Errorf("gh %s: %w", strings.Join(args, " "), err)
		}
		if err := json.Unmarshal(out, &rows); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// searchGateGap is the minimum pause between consecutive plain `gh search prs`
// calls on the same search gate, to avoid tripping GitHub's secondary rate limit.
var searchGateGap = time.Second

// searchGate serializes plain `gh search prs` calls and spaces them apart.
type searchGate struct {
	mu       sync.Mutex
	lastDone time.Time
}

// searchGateKey marks the context value holding a collect's search gate.
type searchGateKey struct{}

// withSearchGate returns a context whose plain `gh search prs` calls run one
// at a time. GitHub's secondary rate limit trips on bursts of concurrent
// searches, so a collect sends them in turn; GraphQL watch scans don't go
// through runPRSearch and keep running alongside.
func withSearchGate(ctx context.Context) context.Context {
	return context.WithValue(ctx, searchGateKey{}, &searchGate{})
}

// acquireSearchGate waits for the context's search gate, if it has one, and
// returns the function that releases it.
func acquireSearchGate(ctx context.Context) (func(), error) {
	gate, ok := ctx.Value(searchGateKey{}).(*searchGate)
	if !ok {
		return func() {}, nil
	}
	gate.mu.Lock()
	if !gate.lastDone.IsZero() && searchGateGap > 0 {
		if wait := time.Until(gate.lastDone.Add(searchGateGap)); wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				gate.mu.Unlock()
				return nil, ctx.Err()
			case <-timer.C:
			}
		}
	}
	return func() {
		gate.lastDone = time.Now()
		gate.mu.Unlock()
	}, nil
}
