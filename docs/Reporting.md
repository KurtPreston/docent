# docent-reporter

`docent-reporter` is the stateless CLI half of docent: collectors gather your
recent activity, an AI provider (or the deterministic `rule-based` formatter)
turns it into prose, and the result is saved as Markdown. This page is the
full reference for its configuration, execution modes, scope semantics, and
CLI flags. See the [README](../README.md) for how it fits into the rest of
the monorepo.

## Quick start

```sh
go test ./...
go run ./apps/docent-reporter --help
# First run creates ~/.config/docent/config.yaml if missing
go run ./apps/docent-reporter --mode recent-activity --days 3
```

Or use [`scripts/docent-reporter`](../scripts/docent-reporter) from the repo root.

Run `./scripts/setup` (or `docent-setup`) first if you haven't yet — see
[README › Setup](../README.md#setup).

## Configuration (`~/.config/docent/config.yaml`)

Single file: `ai`, `directives`, optional `execution_modes`, optional
`automations` (see [docs/Automations.md](Automations.md)), and optional
`output_dir`.

- **`directives`**: Collector, target, config, `credential_refs` for secrets in `~/.config/docent/.env`.
- **`local-git`**: Use **`paths`** for explicit repo roots, or **`code_home`** to scan that directory's immediate children that contain `.git`. Set **`config.scan_depth: "2"`** to also look one level further in — see [Nested repos](#nested-repos-configscan_depth).
- **`output_dir`** (optional): where `docent-reporter` writes generated markdown (supports a leading `~`). Defaults to `~/docent`; override per-run with `--out-dir`.

Config shape is validated at runtime against [`jsonschema/config.schema.json`](../jsonschema/config.schema.json) (kept in sync with the embedded copy at [`libs/config/configschema/config.schema.json`](../libs/config/configschema/config.schema.json); tests enforce this). See [README › Setup](../README.md#setup) for how `docent-setup` populates the file.

### Activity formatter (`ai.activity_formatter`)

Optional field on **`ai`**. It chooses how raw collector rows are turned into the **activity text** that is injected into model prompts and into **`rule-based`** markdown—the same shaping runs for every provider.

| Value | What you get |
|-------|----------------|
| **`repo-chronological`** (default) | Markdown grouped by `repository`: a heading per repo (repos sorted alphabetically), signals in time order within each repo, one compact line per signal (RFC3339 time, source, kind-specific summary). Rows without a repository go under a **`(no repository)`** section. **`collector_error`** rows are listed last under **`Collector errors`**. In **`daily-plan`** and **`custom-prompt`**, repo headings use `###` so they nest under the outer `##` sections; **`recent-activity`** uses `##` for repos at the top level. |
| **`json-signal-list`** | The full collected status list as indented JSON (every field on each item). Heavier prompts; useful for debugging or when you want structured input. |

If you omit **`activity_formatter`**, it defaults to **`repo-chronological`**. Values are compared case-insensitively; underscores are treated like hyphens (for example `repo_chronological` works).

Example:

```yaml
# yaml-language-server: $schema=../jsonschema/config.schema.json
ai:
  provider: ollama   # or cursor, claude, copilot, rule-based
  activity_formatter: repo-chronological  # optional; or json-signal-list
  ollama:
    base_url: http://127.0.0.1:11434
    model: llama3

directives:
  - id: local-git
    name: Local repos
    collector: local-git
    enabled: true
    code_home: /Users/me/Code
  - id: github
    name: GitHub
    collector: github
    enabled: true
    # target.username is optional; omit to track the authenticated `gh` user (@me).
    credential_refs:
      token: DOCENT_GITHUB_TOKEN
```

## MCP tools (`collector: mcp`)

Poll a read-only MCP tool through a CLI wrapper, without adding a service-specific
collector. The wrapper must accept three positional arguments:
`COMMAND SERVER TOOL JSON_ARGS`, write JSON to stdout, and exit non-zero on
failure. Docent invokes it directly, not through a shell, and inherits the
daemon's environment. The wrapper owns authentication and pagination; make sure
it returns every item needed for the window. Choose a **read-only** tool:
scheduled collection really invokes it.

```yaml
directives:
  - id: notices
    name: Tool notices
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
      id_field: id
      title_field: title
      summary_field: text
      url_field: url
      timestamp_field: created_at
      author_field: author.name
      timeout: 30s
    events:
      lookback: 7d
      poll: { interval: 5m, on_load: true }
```

`command`, `server`, and `tool` are required. Everything else under `config` is
optional and string-valued; `args` must be a **JSON object string**, not a YAML
map. Its Go template placeholders are `{{.Since}}` and `{{.Until}}` (UTC
RFC3339) and `{{.SinceDate}}` (UTC `YYYY-MM-DD`). The engine supplies the events
window; returned timestamps outside it are excluded.

| Option | Default / behavior |
|--------|--------------------|
| `args` | `{}` |
| `kind`, `source` | `mcp_item`, configured server name |
| `items_path` | Root array, then `messages.matches`, `items`, or `results`. Explicit dot paths must resolve to an array of objects. |
| `id_field` | `id`, `uid`, `ts`, `url`, then `permalink`; absent IDs use a deterministic content hash. |
| `title_field` | `title`, `name`, `text`, `summary`, then item ID. |
| `summary_field` | `summary`, `text`, then `description`. |
| `url_field` | `url`, `permalink`, then `html_url`. |
| `timestamp_field` | `observed_at`, `timestamp`, `ts`, `created_at`, then `updated_at`. Accepts RFC3339, `YYYY-MM-DD`, or Unix seconds (including fractions); missing values use the poll window end. Invalid timestamps fail the collect. |
| `author_field` | `author.name`, `author`, `user.name`, `user`, then `username`; sets the signal author and `fields.author`. |
| `timeout` | `30s`, a positive per-command duration, also bounded by the events unit's `poll.timeout`. |

All extraction fields accept dot paths. Explicit paths replace the corresponding
fallback search. JSON string, number, and boolean values are preserved in signal
`fields`; nested objects are flattened to dotted keys for `match.fields` and
action templates. Arrays and nulls are not included in fields. MCP collection
does not infer personal ownership or change its query for different scopes;
the configured tool arguments choose what is relevant.

Both raw JSON and MCP `{"content":[{"type":"text","text":"..."}]}` results work.
Each text block must contain JSON with the same item-array shape; their items
are combined. Stable IDs are `mcp:<directive-id>:<item-id>`, so repeated polls
dedupe and restarts seed the existing automation baseline. Prefer `id_field`
when available: a hash-only item whose content changes has a new ID.

`docent-setup check` verifies the executable and configuration **without calling
the tool**; it does not verify authentication. Command failures (including
stderr), timeouts, invalid JSON, and MCP `isError` results fail collection so
the existing [`collector_error` automations](Automations.md#triggers) can alert.
The collector supports `events` only, not `state`.

## Modes

Modes are declarative: every run is described by an `ExecutionMode` value that bundles a **lookback window**, an optional **formatter** override, an **LLM prompt**, a **scope**, and an optional **collector allow-list**. Built-in modes ship with the binary; users can declare additional modes in `~/.config/docent/config.yaml` under `execution_modes:`.

| Mode | Lookback | Scope | Behavior |
|------|----------|-------|----------|
| `daily-plan` | Morning: previous workday 00:00 → today 00:00 (Mon/weekends → last Fri). After the noon cutoff: today 00:00 → now. | `involved` | A Slack-mrkdwn standup: `*Yesterday*` and `*Today*`, then `Reviewed:` and `PRs ready for review:`. Rendered deterministically — the AI provider is not consulted (see *The standup line* below). Pulls your own activity plus PRs/issues you reviewed, were assigned, or were mentioned in (see *Scope semantics* below). |
| `recent-activity` | `--days N` (default 7, or prompt) | prompt (default `involved`) | Summarize activity; grouped markdown. The scope picker lets you broaden to `all` or narrow to `self` per run. |
| `prs` (Pull request status) | n/a (lists currently-open PRs) | `self` | Lists your open GitHub PRs split into **Ready for review:** (not a draft, all checks passing) and **Work in progress:** (everything else). Each bullet links the Jira ticket key (parsed from the title) to the PR, followed by the title with the ticket stripped. **Only runs the `github` / `github-enterprise` collectors** (see *Restricting collectors* below). Rendered deterministically — the AI provider is not consulted. |
| `custom-prompt` | `--days N` (default 7, or prompt) | `involved` | `--prompt` / `--prompt-file` / interactive prompt; model follows your instructions over the same `involved` set. Override with `scope: all` on a user-declared mode if you want everything. |

Run without `--mode` on a TTY to pick interactively.

### The standup line

`daily-plan` is rendered in Go rather than by the model, so its wording is fixed.
Each work item earns at most one line, and the verb says what actually happened to
it inside the window. PR verbs are decided per PR and the most advanced one wins,
so on a ticket carrying several of your PRs the verb and the link always describe
the same one.

A terminal event keeps the opening verb instead of replacing it. That is what
separates an old PR finally landing from one you opened and merged the same
morning.

| What happened in the window | Line | Section |
|-----------------------------|------|---------|
| Commits on disk, no PR of yours | `Started` | Yesterday + Today |
| A Jira ticket moved into the started tier, backed by branch activity or a fresh PR | `Started` | Yesterday + Today |
| PR opened as a draft, still open | `Opened draft PR for` | Yesterday + Today |
| PR opened, still open | `Opened PR for` | Yesterday + Today |
| Pushed to a PR that predates the window, still open | `Updated PR for` | Yesterday + Today |
| A PR that predates the window, merely "updated" | dropped | — |
| A PR that predates the window merged | `Merged PR for` | Yesterday |
| Pushed to a PR that predates the window, then merged it | `Updated/Merged PR for` | Yesterday |
| PR opened and merged in the same window | `Landed PR for` | Yesterday |
| A PR that predates the window closed unmerged | `Closed PR for` | Yesterday |
| Pushed to a PR that predates the window, then closed it unmerged | `Closed PR for` | Yesterday |
| PR opened and closed unmerged in the same window | `Abandoned PR for` | Yesterday |
| A PR you reviewed | `Reviewed` | Reviewed: |

"Yesterday + Today" means the line also becomes a `Continue on …` entry under
*Today*. Anything carrying a terminal verb is finished and appears under the
previous day only.

Two asymmetries are deliberate. Closing without merging never takes the
`Updated/` prefix, because work you threw away does not earn credit for the push
that preceded it. And a draft opened and abandoned inside one window is just
`Abandoned PR for` — once a PR has a terminal verb, the draft qualifier has
stopped telling you anything.

`Updated/Merged` requires a commit on the PR's own head branch, which is why the
recently-closed rows carry `head_branch` (see [Recently-closed PRs](#recently-closed-prs)).
A squash merge lands on the base branch still authored by you, so crediting any
commit of yours would make every merge read as updated.

A line needs something to link. Normally that is the Jira key parsed from the work
item; failing that, the PR's own title and URL, which is how PRs in repos with no
Jira project still show up. Unticketed work with no PR behind it — a bare local
commit, a branch you merely visited — is dropped.

### Restricting collectors

A mode may declare a `collectors:` allow-list of collector types. When set, only directives whose `collector` matches an entry participate in that run; all other enabled directives are skipped. The built-in `prs` mode uses this to run GitHub-only:

```yaml
execution_modes:
  - id: github-only
    name: GitHub only
    lookback: { kind: days, days: 7 }
    prompt:
      instruction: "Summarize my GitHub activity."
    collectors: [github, github-enterprise]
```

Leaving `collectors:` unset (the default) collects from every enabled directive, as before.

### Declaring your own modes

Add `execution_modes:` to `~/.config/docent/config.yaml`. Any property you omit is asked at runtime (or filled from CLI flags) — including `scope`, which becomes an interactive picker (defaulting to `involved`) when left unset. Set the ones you want to lock in:

```yaml
execution_modes:
  - id: repo-activity
    name: Repo activity (everyone)
    lookback: { kind: days, days: 14 }
    prompt:
      instruction: "Summarize recent activity across all contributors on the configured repos."
    scope: all
```

A user-declared mode whose `id` matches a built-in (`daily-plan`, etc.) overrides the built-in for that run. Scope `all` only broadens the collection in collectors that have a `followed_*` directive config to anchor on (see *Scope semantics* below).

### Scope semantics

Each collector honors `scope` directly — there is no post-collection filter. `collector_error` rows always pass through so collection failures stay visible.

| Collector | `self` | `involved` (default) | `all` |
|-----------|--------|----------------------|-------|
| `local-git` | Commits whose author matches your `git config user.email` / `$USER`. Reflog rows always emitted. | Self commits **plus** commits on local branches (branches you've created or checked out). | Every commit on every ref in the window. |
| `github` / `github-enterprise` | `gh search prs --author <you>` and commits authored by you. | Self plus PRs reviewed by you, issues you're involved with, comments you left on either, PRs awaiting your review, any [`pr_queries`](#extra-open-pr-searches) declared on the directive, and the [review candidates](#prs-you-could-review). | `involved` plus per-repo `gh search prs/issues/commits --repo <r>` for each entry in `config.followed_repos`. |
| `gitea` | Repos you own; issues + PRs created by you. | Self plus issues/PRs assigned to you or mentioning you (deduped). | `involved` plus per-repo issue + PR listings for each entry in `config.followed_repos`. Bare-`owner` entries fan out across all repos under that owner. |
| `jira` | `(assignee = currentUser() OR reporter = currentUser()) AND updated >= …` | Adds `OR watcher = currentUser()`. Today's default JQL. | Wraps with `project in (…) OR …` using `config.followed_projects` (falls back to `involved` when no projects are configured). |
| `azure-pipelines` | Nothing; CI runs aren't personal activity. | Every completed run of `config.definitions` in the window. | Same as `involved`. |
| `google-calendar` | All scopes return all events on the secret iCal feed (the feed is your personal calendar by definition). | Same as `self`. | Same as `self`. |

How each collector decides whether a row is **yours** (`is_self: true`):

- **`local-git`**: author email matches per-repo/global `user.email`, or `$USER` appears (case-insensitive) in the author name. Reflog rows are always yours.
- **`github` / `github-enterprise`**: user-anchored queries (`--author`, `--reviewed-by`, `--commenter`, `--involves`) yield `is_self=true`. Repo-scoped queries used in `scope: all` yield `is_self=false` unless the result author matches your username, and the [review candidates](#prs-you-could-review) are always `is_self=false`.
- **`gitea`**: user-anchored queries (created/assigned/mentioned) yield `is_self=true`. Repo-scoped queries used in `scope: all` set `is_self=true` only when the issue/PR author matches your login.
- **`jira`**: `self` / `involved` rows are `is_self=true` (the JQL guarantees it). `all` rows are `is_self=true` only when the issue's assignee or reporter email matches `config.email` (Basic auth); otherwise `is_self=false`.
- **`google-calendar`**: every event is `is_self=true` today.

### Following repos / projects

`followed_repos` does two jobs. It is what `scope: all` broadens on for the forge
collectors, and — for `github` / `github-enterprise` only — it is also the pool
the cockpit's [PRs to review](#prs-you-could-review) list is drawn from, which
needs no `scope: all`. Declare what you'd like to follow:

```yaml
directives:
  - id: github
    collector: github
    enabled: true
    config:
      followed_repos: "rust-lang/rust, golang/go"   # comma-, space-, or newline-separated; owner/repo only
  - id: gitea
    collector: gitea
    enabled: true
    config:
      base_url: https://gitea.example
      followed_repos: "some-org, some-org/some-repo" # bare owner fans out across all that owner's repos
    credential_refs:
      token: DOCENT_GITEA_TOKEN
  - id: jira
    collector: jira
    enabled: true
    config:
      base_url: https://jira.example
      followed_projects: "PROJ, OTHER"
    credential_refs:
      pat: DOCENT_JIRA_PAT
```

Without these fields, `scope: all` collects the same set as `scope: involved` (the collectors have nothing extra to broaden on), and the cockpit's review queue holds only PRs assigned to you.

### PRs you could review

Docent's other PR searches all answer "who asked for me": you authored it, a bot
authored it for you, someone requested your review. The review queue answers the
question before that one — what is there to pick up — so it searches for open
PRs nobody has pointed at you at all:

- every open, non-draft PR in each `followed_repos` entry (`owner/repo`; bare
  owners are skipped, since `gh search prs --repo` rejects them);
- every open PR assigned to you, draft or not, wherever it lives. A draft handed
  to you personally is still yours to look at.

Anything an earlier search already claimed stays what that search called it, so
your own PRs never turn up here. What is left is emitted as `pr_review_status`
rows with `relation: reviewable`, `reviewable: "true"`, and — this part matters —
`is_self: false`. They are somebody else's work, and `conditions.self` is what
keeps an automation like `autofix-pr` from pushing commits at a teammate's PR.

Each candidate is resolved as fully as one of your own, because the
[bucket](#how-an-open-pr-is-classified) is the whole reason a candidate is worth
listing: it says whether anyone is still waiting on a reviewer. That costs a
detail lookup each, so the pool is capped at the 50 most recently updated. Detail
lookups for open PRs go out in GraphQL batches of up to 10 PRs, a few batches at
a time; a PR a batch can't answer is looked up on its own. A repo with hundreds
of open PRs will show you the newest 50 rather than spending a collection on the
rest.

The plain `gh search prs` calls — your own PRs, review requests, assignments,
`pr_queries`, and the recently-closed search below — run one at a time within a
collect, because GitHub's secondary rate limit trips on bursts of concurrent
searches. Path-filtered `watch` scans don't use `gh search prs` and still run
alongside them.

Like `pr_queries`, these searches run at `involved` and `all` only: `scope: self`
is your own work by definition, and other people's PRs are the opposite of that.

### Recently-closed PRs

Alongside the open-PR searches, the state pass looks for your own PRs closed no
earlier than the window start — the last 7 days when the caller sets no window,
as `docentd` does. These arrive as `pr_closed_status` rows carrying `state`
(`merged` or `closed`), `created_at`, `closed_at`, and `head_branch`.

They exist for that head branch. A merged PR is otherwise visible only as the
events-side `authored_pr` row, and `gh search prs --json` cannot return a head
branch; without one there is no telling a commit you pushed to the PR from the
squash-merge commit GitHub attributes to you on the base branch. It also lets
correlation anchor a merged PR to its branch unit rather than floating it on the
ticket.

Fetching that head branch costs a lookup per PR, so docent caches each closed
PR's head branch and final state under `<state dir>/cache/github-closed/` and
looks up only PRs it hasn't seen closed before. A closed PR's head branch doesn't
change, and PRs that fall out of the window are dropped from the cache.

The separate kind is a safety boundary rather than a naming choice. Everything
that reads `pr_review_status` takes "open" as given: the automation matcher's
`sourceKinds`, the cockpit's bucket classification, the `prs` mode, and the
standup's ready-for-review list. A `checks: failing` rule that could see a merged
PR would have `autofix-pr` pushing commits at a finished branch. `pr_closed_status`
is deliberately absent from `sourceKinds`, so **no automation can trigger on it** —
including through the friendly `kind: pr` alias.

A failed closed-PR search is reported as a `collector_error` row instead of
failing the whole state collect, since the open-PR rows it would otherwise take
down are what the cockpit and every automation run on.

### Extra open-PR searches

The `github` / `github-enterprise` collectors look for open PRs you authored and
PRs awaiting your review. Neither finds work a bot opens **on your behalf** — a
backport bot cherry-picking your commit onto a release branch authors the PR
itself, so the PR is yours in every sense that matters but invisible to docent.

Declare extra searches with `pr_queries` to close that gap:

```yaml
directives:
  - id: github-enterprise
    collector: github-enterprise
    enabled: true
    config:
      base_url: https://git.example.com/
    pr_queries:
      - relation: backport
        qualifiers: author:app/ci-bot assignee:@me
```

`qualifiers` is [GitHub search syntax](https://docs.github.com/search-github/searching-on-github/searching-issues-and-pull-requests),
split on whitespace and passed to `gh search prs` (docent adds `--state open`).
Pick qualifiers precise enough that only your own work matches — `assignee:@me`
on its own usually means "a teammate asked me to review this", which is why the
example pairs it with the bot's login.

Matches are treated exactly like PRs you authored: docent resolves their checks,
review decision, and merge state, counts them in the dashboard's
action-required tally, and lists them in the standup. `relation` labels the rows
so automations can single them out via `match.fields`; it may be any lowercase
identifier other than the built-in `authored`, `review_requested`, and
`reviewable`. Several entries may share a relation, and their matches are
merged into one set.

Because a PR opened on your behalf is adjacent context rather than something you
wrote, these searches run at `involved` and `all` only. `scope: self` — which
the `prs` mode pins — stays limited to PRs you authored.

#### Watching a set of PRs

Set `watch: true` to follow a set of PRs no matter who wrote them — every PR
that changes one part of a repository, say, or every PR that asks your team
for review. This is what an automation needs to act on a team's PRs rather
than only your own:

```yaml
    pr_queries:
      - relation: api
        watch: true
        qualifiers: repo:my-org/my-repo draft:false
        paths: [services/api/]
      - relation: api
        watch: true
        qualifiers: repo:my-org/my-repo draft:false team-review-requested:my-org/api-owners
```

The two entries share the `api` relation, so a rule matching
`relation: api` sees the union: PRs that change `services/api/` plus PRs
that ask `my-org/api-owners` for review.

- **Ownership is settled per PR.** Your own PRs in the set stay yours
  (`mine: "true"`, `is_self: true`); anyone else's are review candidates
  (`reviewable: "true"`, `is_self: false`), so rules guarded by
  `conditions.self` still keep their hands off teammates' branches. Both
  carry the watch relation: watch queries are searched before everything
  else, so they win the [dedupe](#prs-you-could-review) when a PR also
  matches another search.
- **`paths`** keeps only PRs that change a file at or under one of the listed
  paths, matched by whole path segment (`services/api` does not match
  `services/api-gateway/`). GitHub search cannot filter by path, so these
  queries run as one paginated GraphQL search that also returns each PR's
  first 100 files. A larger PR with no match there has its full file list
  fetched. Each search page and file listing that fails the way an
  overloaded GitHub does, with a 5xx status or a reply cut off mid-body, is
  retried twice after a short pause before the collect gives up. Keep the qualifiers narrow — at least a `repo:` — since every
  open PR they match is paged through. GitHub search stops at 1000 results,
  so when a search is cut short the scan searches again, newest created
  first, starting from the oldest creation time it reached, until it has
  every match. Queries that set their own `sort:`, `updated:`, or `created:`
  can't be searched this way: they ask for the most recently updated PRs
  first (unless they set their own `sort:`), and anything past the cap is
  left unchecked. A scan that leaves PRs unchecked says so with a
  `collector_error` row alongside the PRs it did find: a `warning` when
  such a query matched more PRs than search returned, giving both counts,
  and an `error` naming each larger PR whose full file list couldn't be
  fetched.
  Those PRs are left out rather than guessed at. Each row's title is stable
  for its query, so a rule on `collector_error` fires when the gap first
  appears, not on every poll. In a busy repository the first scan can take
  minutes, longer than the 60-second default for a scheduled collect; raise
  the directive's [`state.poll.timeout`](Automations.md#triggers) to fit it. `paths` is
  only valid with `watch`.
- **Path scans are incremental.** After a full scan, docent caches each
  PR's verdict, keyed by its head and base, under
  `<state dir>/cache/github-watch/` (the CLI uses a `cache` directory beside
  its logs). Later collects search only PRs updated since the last scan and
  reuse verdicts whose head and base are unchanged. A failed or undecided file
  lookup is retried rather than cached. Each collect also re-checks a slice of
  older PRs, newest first, to drop ones that left the query without an update;
  a full lap ends when the slice reaches the oldest match. A slice that
  fails is retried on the next collect without moving the lap forward; only
  when it fails on two collects in a row does it add a `watch "…"
  reconciliation failed` warning, and a slice that succeeds starts the count
  again. The cache is
  replaced by a full scan when it is more than 24 hours old, unreadable, or
  when the update search itself is truncated. Queries that set their own
  `sort:`, `updated:`, or `created:` always scan in full. Deleting the
  directory is always safe.
- **Not capped.** The 50-PR limit on the [review pool](#prs-you-could-review)
  does not apply: you asked for this set by name, so all of it is resolved.
- **Open PRs only.** Watch queries are skipped by the
  [recently-closed](#recently-closed-prs) search, since a teammate's merged
  PR is not your work. Like other `pr_queries`, they run at `involved` and
  `all` only.

Every fully resolved PR row — your own, and review candidates including
watched ones — carries `head_sha`, the PR's current head commit
(`review_requested` rows resolve only their head branch). It changes on every push, so a
`transition` rule on `head_sha` fires once per new revision, which is the
natural trigger for a reviewer. See
[Review a team's PRs for docs drift and complexity](Automation-recipes.md#review-a-teams-prs-for-docs-drift-and-complexity).

### How an open PR is classified

Every open PR docent resolves — yours, and the ones you could review — is put
into exactly one of six buckets, reported on the `pr_review_status` signal as
the `bucket` field (so automations can match it via `match.fields`) and shown as
a pill in the cockpit:

| Bucket | Meaning |
|--------|---------|
| `draft` | It is a draft. Wins over every other state — a draft is nobody's to review or merge. |
| `failing_validation` | The head commit's check rollup is failing. |
| `pending_validation` | Checks are still running. |
| `ready_to_merge` | Checks green (or absent) and approved. |
| `awaiting_author` | Checks green, not approved, and a **reviewer** acted last: the author's move. |
| `awaiting_review` | Checks green, not approved, and the **author** acted last: a reviewer's move. |

The last two are written from the PR's own point of view because they read from
both sides: `awaiting_author` is your move on a PR of yours and somebody else's
on a PR you could review, which is why the cockpit labels the same bucket
"awaiting you" in your lanes and "awaiting its author" in the review queue.

Two details are worth knowing because they are easy to get wrong:

- **A PR with no checks configured counts as green**, not as pending. There is
  nothing to wait for, so it can reach `ready_to_merge`.
- **Approval falls back to the raw review verdicts** when GitHub leaves
  `reviewDecision` empty, which it does on any repo without a review policy.
  Without the fallback nothing in such a repo would ever look mergeable.

The `awaiting_author` / `awaiting_review` split comes from walking the PR's
timeline **and** its reviews, merged by timestamp. Both are needed: GitHub omits
from the timeline any review that only replies inside an existing review thread,
so on a PR whose discussion has moved into its threads the timeline alone freezes
and an author who has answered everything still looks like the one being waited
on. Pushes always count as author-side; bot chatter and docent's own autofix
comments are skipped so an autofixed PR does not look like it is waiting on you.
The side is also reported on its own as `last_action` (`author` / `reviewer`),
with `last_action_at` as the timestamp — which is a better sort key than GitHub's
`updatedAt`, since that moves on label edits and other non-actions.

The rules are shared with [`pr-status-monitor`](https://git.drwholdings.com/kpreston/pr-status-monitor),
which publishes the team digest; docent has its own copy in `libs/prstatus` so
the two can be read and tested independently.

### Common flags

Paths follow the XDG base-directory layout by default:

- `--config-dir DIR` — config.yaml + .env (default `~/.config/docent`, i.e. `$XDG_CONFIG_HOME/docent`)
- `--config PATH`, `-c PATH` (default `<config-dir>/config.yaml`)
- `--state-dir DIR` — run logs under `<state-dir>/logs/` (default `~/.local/state/docent`, i.e. `$XDG_STATE_HOME/docent`)
- `--out-dir DIR` — generated markdown (default config `output_dir`, then `~/docent`)
- `--out PATH` — explicit output file (default `<out-dir>/<date>-<mode>.md`)
- `--userdata DIR` — legacy: put config.yaml/.env/logs/output all under one dir (overrides the three above)
- `--no-save` — stdout only
- `--date YYYY-MM-DD` — label for default output filename only
- `--mode ID` — execution mode (built-in or from `execution_modes:`); prompts interactively when omitted on a TTY
- `--days N` — overrides the mode's lookback for this run (always forces a days-based window)
- `--prompt TEXT` / `--prompt-file PATH` — overrides the mode's instruction for this run

## AI providers

- **`rule-based`**: Deterministic markdown (no network); uses the same `activity_formatter` shaping as cloud providers.
- **`ollama`**: HTTP chat to Ollama; streams to stderr when connected to a TTY.
- **`cursor`**: Shells out to `cursor-agent` (override with `ai.cursor.command` / `args`). Each call runs from a fresh temp directory in read-only `--mode=ask`, so the agent cannot edit files or run shell commands. `--sandbox=enabled` is intentionally not part of the defaults (it's host-dependent on Linux and `--mode=ask` already blocks the behaviors it would constrain); opt in via `ai.cursor.args` if you want it. Stderr is streamed to the terminal and any non-zero exit is surfaced with the captured stderr.
- **`claude`**: Shells out to the Claude Code CLI `claude` (override with `ai.claude.command` / `args`). Each call runs from a fresh temp directory in non-interactive `--print` mode with the file-mutating and shell tools disabled (`--disallowedTools=Bash,Edit,Write,MultiEdit,NotebookEdit`), so the agent cannot edit files or run shell commands; override the whole flag set via `ai.claude.args` if you need different behavior. Stderr is streamed to the terminal and any non-zero exit is surfaced with the captured stderr.
- **`copilot`**: Shells out to the GitHub Copilot CLI `copilot` (override with `ai.copilot.command` / `args`). Each call runs from a fresh temp directory in non-interactive `-p` mode with the shell and file-write tools denied (`--deny-tool=shell,write`), repo custom instructions, `ask_user`, and the built-in MCP servers disabled, so the agent cannot edit files or run shell commands. Override the whole flag set via `ai.copilot.args` if you need different behavior (for example to add `--model`); `-p <prompt>` is always appended last, so don't include it. Run `copilot login` once beforehand. Stderr is streamed to the terminal and any non-zero exit is surfaced with the captured stderr.

These same providers back the dashboard's [Report page](Dashboard.md#report-page) and the automations [`report` action](Automations.md#action-types) — configure `ai:` once and every surface uses it.

### Aborting slow collection

On an interactive terminal, docent-reporter prints `Press 'c' to abort pending collection…` while collectors run. Pressing **`c`** stops any in-flight and not-yet-started collector work and immediately proceeds to run the prompt against whatever was gathered so far (partial data is kept rather than discarded). This is handy when a broad-scope Slack run is taking longer than you want to wait. `Ctrl-C` still terminates the whole process as usual.

## Collectors

All collectors run in **date range** mode (`since` → `until`), except
`backlog`, which reports a board's current state. Implemented:

- `local-git` — commits + reflog under `code_home` or explicit `paths`. Scope picks commits by author, by local-branch membership, or every commit on every ref. See [Nested repos](#nested-repos-configscan_depth) if your working trees sit a level deeper.
- `github` / `github-enterprise` — PRs authored / reviewed, issues you're involved with, comments, and commits for `target.username` (or the authenticated `gh` user when `target.username` is empty). When `target.username` is set without `credential_refs.token`, docent resolves that account's token via `gh auth token --user` so switching `gh`'s active account does not affect collection. Open-PR status also covers anything matched by [`pr_queries`](#extra-open-pr-searches) and the [PRs you could review](#prs-you-could-review). With `scope: all`, also pulls cross-repo activity from `config.followed_repos`.
- `gitea` — repos updated under `target.owner` plus issues + PRs you created, are assigned to, or are mentioned in (defaults to the authenticated user via `/api/v1/user` when `target.owner` is empty). With `scope: all`, also pulls activity from each entry in `config.followed_repos`.
- `jira` — issues you assign / report / watch by default (override actor coverage via `scope`, or scope to specific projects via `config.followed_projects` when `scope: all`).
- `google-calendar` — events from a secret iCal URL.
- `azure-pipelines` — completed Azure DevOps runs of `config.definitions`: a `build_failure` signal per failed run and, with a [log parser](#log-parsers), a `test_failure` signal per test file that failed **or flaked** (passed only on retry). Built to trigger automations; see [Azure Pipelines](#azure-pipelines).
- `slack` — DMs, `@`-mentions, and your sent messages by default; thread replies + a 3-message context window per self-message at `involved`; explicit channels via `config.followed_channels` at `all`. Requires a User OAuth token (`xoxp-...`). See [Slack.md](Slack.md) for token setup and required scopes.
- `backlog` — current tasks on a [Backlog.md](https://github.com/MrLesk/Backlog.md) board, plus optional Git-backed activity events. State supports daily plans and automations such as a [work queue](Automation-recipes.md#work-queue-from-a-backlogmd-board); enable `config.git_events: "true"` for activity reports. See [Backlog.md boards](#backlogmd-boards).

### Azure Pipelines

`azure-pipelines` watches completed runs of Azure DevOps pipelines. On its own it reports failed runs. With a log parser it also reports failed and **flaky** tests. CI retries make a flaky run pass, so the build result and its GitHub check both say success; only the test log shows that a test needed a retry.

```yaml
directives:
  - id: web-e2e
    collector: azure-pipelines
    enabled: true
    config:
      organization: my-org        # dev.azure.com/<organization>
      project: my-project
      definitions: "45"           # pipeline definition ids (definitionId= in the URL)
      log_parser: playwright      # optional; see Log parsers below
      log_task: "Run Playwright"  # optional regex over task names; default every task
      repo: my-org/web            # optional; defaults to the run's GitHub repo
    events:
      poll: { interval: 5m }
      lookback: 1d
```

Auth uses your Azure CLI login by default. Run `az login` as the user docentd runs as; the collector calls `az account get-access-token` and caches the token until it nears expiry. To use a PAT with **Build (Read)** scope instead, set `credential_refs.token` to the name of the env var that holds it.

#### Log parsers

`config.log_parser` names a built-in parser for the logs of the tasks matching `config.log_task`. Set `log_task` to your test step's name so the collector doesn't download every task's log. Docent strips Azure's timestamps before parsing.

| Parser | Reads |
|--------|-------|
| `playwright` | Playwright's `list` reporter output, the default outside CI. Add the `github` reporter too (e.g. `reporter: [["list"], ["github"]]`) to fill the `errors` field. |

Parsers live in `libs/logparsers`. Adding one means adding a function and registering its name there.

#### Signals

Every signal has `source: azure-pipelines` and carries these run fields:

| Field | Meaning |
|-------|---------|
| `build_id`, `build_number`, `build_url`, `pipeline`, `definition_id`, `result`, `reason` | The run. `result` stays `succeeded` for a run whose only problems are flakes. |
| `source_branch`, `commit`, `requested_by` | What ran. For PR runs `commit` is the PR head commit, not the merge commit. |
| `failed_tasks` | Names of the run's failed tasks, newline-separated. |
| `pr_number`, `pr_url`, `pr_title`, `pr_head_branch`, `pr_author` | Set only for PR runs. |
| `repo`, `base_branch` | The repository, and the run's branch (or `config.base_branch`, default `main`, for PR runs). |

**`kind: test_failure`** (needs `log_parser`) covers one test file in one run, with severity `error` when a test failed and `warning` when it only flaked. It adds:

| Field | Meaning |
|-------|---------|
| `outcome` | `failed` if any test in the file failed every attempt, otherwise `flaky`. |
| `test_file`, `failed_tests`, `flaky_tests` | The file and its tests (newline-separated, as the runner names them). |
| `errors` | The first error per test, when the parser finds one. |
| `test_log_urls`, `log_parser`, `parse_complete` | Where the results came from. `parse_complete` is `false` when a log lacked the runner's final summary, e.g. after a job timeout. |
| `branch` | A suggested fix branch, `<branch_prefix><file>-<yyyymmdd>` (prefix default `test-fix-`), meant to be created from `base_branch`. |

**`kind: build_failure`** covers a failed or partially succeeded run with no test findings, such as a failing build step or a run without a parser. Its `branch` is the branch that ran (the PR head branch for PR runs).

See the [flaky E2E test recipe](Automation-recipes.md#fix-flaky-e2e-tests-from-azure-pipelines) for an automation built on these signals.

### Backlog.md boards

`backlog` lists a [Backlog.md](https://github.com/MrLesk/Backlog.md) board's
tasks so automations can react to them. It runs the `backlog` CLI (install it
with `npm i -g backlog.md`) with `BACKLOG_CWD` set to the board, and never
writes to the board itself.

```yaml
directives:
  - id: tasks
    name: Task board
    collector: backlog
    enabled: true
    config:
      board: ~/tasks              # directory holding the board's backlog/ (required)
      command: backlog            # optional, default backlog
      git_events: "true"          # optional, default "false"; requires local Git history
      pull_command: ~/bin/sync-tasks  # optional, run in the board before each collect
      statuses: To Do, In Progress    # optional, default every status
      queue_label: agent          # optional; enables the queued field
      queue_status: To Do         # optional, default To Do
      branch_prefix: agent/       # optional; starts branch names docent picks
    state:
      poll: { interval: 5m, on_load: true }
```

State collection uses a `state:` poll. Each state
collect runs `backlog task list --json`, then `backlog task view <id> --json`
for each task carrying `queue_label` in `queue_status`, to read its plan.
Archived tasks are skipped. When `pull_command` fails, the collect fails, so a
stale board never looks current.

Every task becomes one item with `source: backlog`, `kind: task`, the task's
title, and these fields:

| Field | Meaning |
|-------|---------|
| `id`, `status`, `priority`, `project` | As on the board, e.g. `TASK-12` and `To Do`. |
| `labels` | Comma-separated labels. |
| `due_date` | The due date, when set. |
| `ready` | Backlog.md's `isReady` for the task (it accounts for the task's dependencies). |
| `queued` | `true` when the task has `queue_label`, is in `queue_status`, and is ready; otherwise `false`. Always `false` without `queue_label`. |

Tasks carrying `queue_label` in `queue_status` also get:

| Field | Meaning |
|-------|---------|
| `file` | Absolute path of the task's Markdown file. |
| `plan` | The task's Implementation Plan text. |
| header fields | Each `Key: value` line at the top of the plan, before the first other line, as a lower-cased field (spaces and dashes become `_`). A plan starting `Repo: my-org/my-repo` and `Branch: fix-login` sets `repo` and `branch`, which is what `workdir: worktree` uses to pick the checkout. Headers never replace the fields above. |
| `branch` (picked) | When the plan has no `Branch:` header, docent picks one: `branch_prefix` followed by the task title in lower case with dashes between words (cut to about 48 characters), or by the task ID if the title has no letters or digits. It depends only on the task, so a retry continues the same branch. If a branch with that name already exists on the remote, docent checks it out, so write `Branch:` when the name must be unique. Change the title and the next run starts a new branch. |
| `branch_elected` | `true` when docent picked `branch`; unset when the plan named it. |
| `plan_valid` | `false` when a header can't be used, otherwise `true`. Today that means a `Branch:` value git would refuse as a branch name, such as one with a note after it (`Branch: fix-login (existing PR)`). The bad `branch` field is dropped and `queued` is `false`, so no agent starts on the task. |
| `plan_error` | Why `plan_valid` is `false`, such as ``Branch header: branch name "fix-login (existing PR)" contains ' '``. Empty otherwise. |

`docent doctor` checks that `board` is a directory and that the command is on
`PATH`.

#### Optional Git activity

`git_events` defaults to `"false"`. Enabling it lets recent-activity,
custom-prompt, and daily-plan reports read committed task changes directly;
no background `events:` poll is required. A daily plan also receives current
Backlog state (subject to `statuses`), separately labeled as planning context
and not evidence of work in its historical window. GitHub-only PR reports
remain GitHub-only. Collector allow-lists apply to both report passes.

The history collector reads the board checkout's HEAD first-parent history
and compares each in-window commit with its first parent, using the commit's
recording time. A merged snapshot appears once; intermediate side-branch
changes or edits made between commits cannot be recovered. Task creation and
latest-update timestamps are not used as a fallback or completion date.
Imports and the initial commit are labeled as first-recorded/baseline data,
not new accomplishments. The sync commit author is provenance, not proof of
who did the work; configured personal-board events are included in all scopes.

Each task changed in a commit produces one `task_activity` event with `id`,
historical `status`, `commit`, `commit_author`, `time_basis: git_commit`, and
`changes` (a JSON object of before/after values). Changes include status,
title, and meaningful Markdown section edits. Unchanged surrounding note
lines are omitted. Metadata-only changes (timestamps, labels, ordering),
whitespace-only changes, pure moves, and deletions do not count as work.
Events never carry `queued` or `ready` fields and cannot match a `kind: task`
work-queue trigger.

Tasks are matched by stored ID, including renamed files and tasks now in
`archive/tasks` or legacy `completed` directories. The default `backlog/`,
hidden `.backlog/`, and root `backlog.config.yml`'s `backlog_directory` layouts
are resolved at each historical revision. A board may be nested inside a
Git repository. Current-state `statuses` filters do not hide historical
completions or archived tasks. Uncommitted edits are not historical events.

Both Markdown and JSON report inputs retain task details and commit evidence.
Backlog tasks are grouped by board and task ID, not confused with similarly
named issue-tracker tickets. Commit timestamps describe when a change was
recorded, not the exact time work happened.

For optional daemon caching, add an `events:` block alongside the existing
`state:` block:

```yaml
events:
  lookback: 7d
  poll: { interval: 15m, on_load: true }
```

With neither block, polling still defaults to state only. Disabling
`git_events` performs no event-side Git or sync commands. An enabled read
runs `pull_command` first when configured; failed syncs, invalid task data,
non-Git boards, and unavailable comparison objects produce explicit errors.
An empty Git repository has no history. If a shallow checkout lacks a needed
parent, obtain that history yourself before retrying; Docent never implicitly
fetches it. `docent doctor` checks Git access when the feature is enabled.

To roll out support on an existing installation, first update to a published
release with `docent update`, then enable `git_events` on the existing board
directive. Preserve its state poll and queue settings. Restart the daemon
when its jobs are idle so it loads the changed configuration, and verify a
recent-activity report against known board commits. If jobs are running, use
`docent update --restart never` and defer the restart. CLI-only machines need
no daemon restart.

### Nested repos (`config.scan_depth`)

By default `local-git` looks exactly one level in: the immediate children of `code_home`, or the `paths` entries themselves. That misses layouts where a project directory is a container rather than a checkout — most commonly a **worktree project**, where `~/Code/salsa` holds a bare clone plus one worktree directory per branch, so the working trees live at `~/Code/salsa/<branch>`.

Set **`config.scan_depth`** to `"2"` to check one level further in whenever a candidate directory is not itself a git working tree:

```yaml
directives:
  - id: local-git
    name: Local repos
    collector: local-git
    enabled: true
    code_home: ~/Code
    config:
      scan_depth: "2"   # 1 (default) through 3
```

A directory that **is** a working tree ends the descent, so this never walks into a repo's own source tree or picks up vendored clones, and dot-directories (including the bare clone, conventionally `.base`) are skipped. The same depth applies to `paths`, so you can list `~/Code/salsa` directly and get its worktrees.

Scanning deeper multiplies the number of directories visited — a worktree project can hold a dozen worktrees. Commit history is only walked once per repository even so (sibling worktrees share one object store), but each worktree still gets its own reflog read, which is why the option is opt-in.
