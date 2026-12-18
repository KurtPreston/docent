package collectors

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KurtPreston/docent/libs/config/userdata"
)

// TestCollectStateRunsPlainSearchesInTurn proves the plain `gh search prs`
// calls, open and recently-closed alike, never overlap, while the GraphQL watch
// scan still runs alongside them: it waits for the last plain search to start,
// so running it after them would time out.
func TestCollectStateRunsPlainSearchesInTurn(t *testing.T) {
	gh := newFakeGH(t)
	watched := fixturePR{Number: 7, Author: "teammate", Paths: []string{"services/api/main.go"}}
	gh.on(ghRule{Pattern: "is:pr is:open repo:my-org/my-repo", Out: watchPageJSON(t, watched), WaitFor: "closed-started"})
	gh.on(ghRule{Pattern: "--author my-user --state open", Out: "[]", Exclusive: true})
	gh.on(ghRule{Pattern: "--author my-user --state closed", Out: "[]", Touch: "closed-started", Exclusive: true})
	gh.on(ghRule{Pattern: "--review-requested my-user", Out: "[]", Exclusive: true})
	gh.on(ghRule{Pattern: "--assignee my-user", Out: "[]", Exclusive: true})
	gh.on(ghRule{Pattern: "-F number=7", Out: prDetailJSON("teammate")})

	items, err := GitHubCollector{Clock: time.Now}.CollectState(context.Background(), watchDirective(), stateOpts())
	if err != nil {
		t.Fatalf("CollectState: %v", err)
	}

	// The output is what the one-at-a-time collection produced
	if len(items) != 1 {
		t.Fatalf("want 1 item, got %d: %+v", len(items), items)
	}
	got := items[0]
	if got.Kind != "pr_review_status" || got.URL != watched.url() {
		t.Fatalf("unexpected item: %+v", got)
	}
	if got.Fields["relation"] != "api" || got.Fields["checks"] != "passing" || got.Fields["reviewable"] != "true" {
		t.Fatalf("unexpected fields: %+v", got.Fields)
	}
	// 1 auth token lookup + 6 search/detail calls
	if n := len(gh.calls()); n != 7 {
		t.Fatalf("want 7 gh calls, got %d: %v", n, gh.calls())
	}
	if o := gh.overlaps(); len(o) != 0 {
		t.Fatalf("plain searches overlapped: %q", o)
	}
}

// TestCollectStateReportsFirstFailingSearchInOrder keeps the error a failed
// collection reports the same as when searches ran in turn: the earliest spec's.
func TestCollectStateReportsFirstFailingSearchInOrder(t *testing.T) {
	gh := newFakeGH(t)
	gh.on(ghRule{Pattern: "is:pr is:open repo:my-org/my-repo", Out: "watch broke", Exit: 1, WaitFor: "requested-failed"})
	gh.on(ghRule{Pattern: "--review-requested my-user", Out: "requested broke", Exit: 1, Touch: "requested-failed"})
	gh.on(ghRule{Pattern: "--state", Out: "[]"})

	_, err := GitHubCollector{Clock: time.Now}.CollectState(context.Background(), watchDirective(), stateOpts())
	if err == nil {
		t.Fatal("want an error")
	}
	if want := "search \"is:pr is:open repo:my-org/my-repo"; !strings.Contains(err.Error(), want) {
		t.Fatalf("want the watch search's error first, got: %v", err)
	}
}

// TestRunPRSearchRetriesSecondaryRateLimit verifies runPRSearch retries a
// secondary rate limit and returns the rows once a later attempt succeeds,
// while failing immediately on non-transient 403 errors.
func TestRunPRSearchRetriesSecondaryRateLimit(t *testing.T) {
	dir := t.TempDir()
	counter := filepath.Join(dir, "count")
	script := `#!/bin/sh
n=0
if [ -f "$COUNT_FILE" ]; then n=$(cat "$COUNT_FILE"); fi
n=$((n + 1))
echo "$n" > "$COUNT_FILE"
if [ "$n" -eq 1 ]; then
  echo "$FIRST_ERR" >&2
  exit 1
fi
echo '[{"title":"Fix bug","url":"https://github.com/my-org/my-repo/pull/9"}]'
`
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("COUNT_FILE", counter)

	// Secondary rate limit is retried and succeeds on the second attempt
	t.Setenv("FIRST_ERR", "HTTP 403: You have exceeded a secondary rate limit. Please wait a few minutes before you try again.")
	ctx := withSearchGate(context.Background())
	collector := GitHubCollector{}
	rows, err := collector.runPRSearch(ctx, os.Environ(), userdata.Directive{ID: "github"}, &CollectOpts{}, []string{"search", "prs"})
	if err != nil {
		t.Fatalf("runPRSearch: %v", err)
	}
	if len(rows) != 1 || rows[0].URL != "https://github.com/my-org/my-repo/pull/9" {
		t.Fatalf("unexpected rows: %+v", rows)
	}
	raw, _ := os.ReadFile(counter)
	if got := strings.TrimSpace(string(raw)); got != "2" {
		t.Fatalf("attempts = %q, want 2", got)
	}

	// Non-transient 403 fails on the first attempt without retrying
	_ = os.Remove(counter)
	t.Setenv("FIRST_ERR", "HTTP 403: Resource not accessible by integration")
	if _, err := collector.runPRSearch(ctx, os.Environ(), userdata.Directive{ID: "github"}, &CollectOpts{}, []string{"search", "prs"}); err == nil {
		t.Fatal("want error for non-transient 403")
	}
	raw, _ = os.ReadFile(counter)
	if got := strings.TrimSpace(string(raw)); got != "1" {
		t.Fatalf("attempts = %q, want 1", got)
	}
}

// TestSearchGateSpacesConsecutiveCalls verifies the search gate waits
// searchGateGap between consecutive searches and stops waiting if ctx cancels.
func TestSearchGateSpacesConsecutiveCalls(t *testing.T) {
	prev := searchGateGap
	searchGateGap = 30 * time.Millisecond
	t.Cleanup(func() { searchGateGap = prev })

	ctx := withSearchGate(context.Background())
	release, err := acquireSearchGate(ctx)
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}
	release()

	start := time.Now()
	release, err = acquireSearchGate(ctx)
	if err != nil {
		t.Fatalf("second acquire: %v", err)
	}
	elapsed := time.Since(start)
	release()
	if elapsed < 20*time.Millisecond {
		t.Fatalf("second acquire waited %v, want at least ~30ms", elapsed)
	}

	// A canceled context aborts the wait immediately
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := acquireSearchGate(canceled); err != context.Canceled {
		t.Fatalf("canceled acquire = %v, want context.Canceled", err)
	}
}
