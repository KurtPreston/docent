# Automations

Docent Automations are IFTTT-style rules: a **trigger** (a signal, a state
transition, or a schedule), optional **conditions**, and one or more
**actions** (webhook, shell, JIRA comment, Slack post, generate-and-deliver a
report, run a coding agent, or open an editor). `docentd` evaluates rules
continuously and dispatches matching ones; see the [README](../README.md) for
how this fits into the rest of docent. For copy-and-adapt examples, see
[Automation recipes](Automation-recipes.md).

## Where rules live

Rules are declared under `automations:` in `~/.config/docent/config.yaml`
(the same file as `ai:` and `directives:`), validated against
[`jsonschema/config.schema.json`](../jsonschema/config.schema.json) on load.
**Editing is YAML-only** — the dashboard's Automations page is read-only plus
a manual Run button (see [Dashboard](#dashboard-page) below) — and **changes
require a `docentd` restart**; there is no hot reload.

```yaml
automations:
  - id: checks-failing
    enabled: true
    trigger:
      type: transition
      source: github
      kind: pr
      when:
        field: checks
        to: failing
    actions:
      - type: agent
        prompt: "Fix the failing checks on this PR."
        workdir: worktree
        post:
          commit: "true"
          push: "true"

  - id: daily-standup
    enabled: true
    trigger:
      type: schedule
      at: "05:00"
      weekday: friday
    actions:
      - type: report
        mode: recent-activity
        days: 7
        deliver: slack
        channel: "#standup"
```

## Triggers

`trigger.type` is `signal`, `transition`, or `schedule` (empty is treated as
`signal`).

| Type | Fires when | Key fields |
|------|-----------|------------|
| `signal` (default) | A newly-collected signal matches the filters. | `source` (collector, e.g. `github`), `kind` (one or a list; friendly aliases like `pr` match `pr_review_status`/`pr_activity`, `ticket`/`issue` are interchangeable), `match.text` (regex against title+summary), `match.ticket_key` (require a JIRA key to be extractable), `match.fields` (exact field equality). |
| `transition` | An entity's state field changes value between two collects. | `source`, `kind`, `when.field` (required), `when.from` / `when.to` (either can be the sentinel `me`, meaning "belongs to you", e.g. `assignee: me` on an assignment). Empty `from`/`to` matches any value. `when.change: increase` / `decrease` fires only when a numeric field goes up / down (an empty value reads as 0), e.g. `unresolved_mine_latest` (the time of the newest review comment awaiting your reply) increasing means new review feedback. A transition with no `from`, `to` or `change` fires on any change, e.g. `resolved_threads` (a key of which review threads are resolved) changes whenever a thread is resolved or reopened, even when another opens in the same collect. `match.fields` narrows which entities are eligible, as it does for signals — an entity's state carries every field of the signal it came from. `include_existing: true` also fires on the first collect after a restart for entities already in the `when.to` state (see below). |
| `schedule` | A time is reached. | `cron` (5-field `min hour dom month dow`, local time, supports `*`, ranges, lists, `*/N` steps) **or** `at` (`"HH:MM"`, local time) with an optional `weekday` name to restrict to one day. |

Signal and transition rules are evaluated right after each collector run, so
they fire close to real time (subject to that directive's poll interval — see
[the webhook nudge](#webhook-nudge-forcing-a-collect) below to force it).
Schedule rules are checked once a second in the daemon and deduped so a rule
fires at most once per calendar minute.

**An entity missing from the previous snapshot reads as an empty old value**,
so `when.to: <value>` also fires the first time a matching entity is seen —
one rule covers both "this appeared already in the state I care about" and
"this later changed into it". Pin `when.from` when you want only the change.

**A daemon restart doesn't replay history, but it doesn't lose changes
either.** Signal rules only fire from the *second* collect of a unit after
startup; the first only seeds a baseline, so every signal already in the
lookback window doesn't look "new" on every restart. Transition rules keep
their baseline across restarts: each state unit's last snapshot is saved under
`~/.local/state/docent/automation-baselines/`, and the first collect after a
start fires for anything that changed while docentd was down, such as a push
to a watched PR. Only a unit with no saved snapshot, such as a newly added
directive, seeds silently. After a long outage, expect one firing per entity
that changed in the meantime.

Set **`trigger.include_existing: true`** on a `transition` rule to fire for
entities that are already in the target state on that first collect, instead
of only recording them. A work queue needs this: a task queued while docentd
was down should still run. The first collect fires the rule for every entity
whose `when.field` already equals `when.to` (and that passes `match.fields`
and `when.from`), as though it had just appeared, instead of comparing against
the saved snapshot; later collects work as usual. Cooldowns are kept in memory, so each restart fires again for entities
still in that state. Pair it with an action that moves the entity out of the
state, such as claiming a queued task. The option has no effect on other
trigger types, and `docent doctor` warns when it is set on one.

**Collector failures are signals too.** When a directive's collect starts
failing, such as after its credentials expire, docentd offers rules one
`collector_error` signal: `source` is the collector, `title` the directive's
name, `summary` the error. Fields are `directive_id`, `mode`, and `error`. It
fires once per outage, not on every failed poll, and again only after the
directive recovers and fails anew. A failure on the first collect after a
restart counts too. A rate limit, such as GitHub's secondary limit on bursts
of searches, or a passing server failure, such as a 5xx status or a reply cut
off mid-body, usually clears by the next poll, so it fires only when the next
collect fails too. See the [recipe](Automation-recipes.md#get-notified-when-a-collector-needs-attention).

The generic [`mcp` collector](Reporting.md#mcp-tools-collector-mcp) emits ordinary
event signals with configurable `source` and `kind`, and dotted scalar fields
for `match.fields`. Its first successful poll seeds the same baseline as other
event collectors. For failures, match `source: mcp` and `kind: collector_error`:
error signals use the **collector type**, even when item signals use a server
name or a configured source override.

**A collect that outlasts its deadline is a failure too.** Each scheduled
collect of a unit gets 60 seconds by default. One that runs out of time
offers a `collector_error` saying so and logs the failure. It also never
seeds or updates the baseline, so that unit's transition rules can't fire
until a collect finishes in time. Raise the bound per unit with
`poll.timeout`, for example when a GitHub directive's path-filtered
`pr_queries` page through a large repository:

```yaml
directives:
  - id: github
    collector: github
    state:
      poll: { timeout: 5m }
```

## Conditions

Optional gates evaluated after the trigger matches, before any action runs:

- **`self: true|false`** — restrict to signals/entities that are (or aren't) yours.
- **`repos: [...]`** — restrict to listed repos.
- **`cooldown: "30m"`** (or `"7d"`, etc.) — suppress re-firing the same dedupe key within the window.
- **`dedupe_key: "..."`** — override the default dedupe key (`rule ID + signal/entity stable ID`, or `rule ID + from->to` for transitions).
- **`max_concurrent: N`** — run at most N of this rule's jobs at once. Further jobs wait in firing order with status `queued` and start as running ones finish. A cooldown counts from when the job was queued, not when it started. `0` or unset means no limit. Use `1` for a work queue, so agents take tasks one at a time.

## Action types

| Type | Purpose | Notable fields |
|------|---------|-----------------|
| `webhook` | HTTP POST | `url`, `headers`, `body` (Go templates — see [Templating](#templating) below; a JSON payload is sent by default when `body` is empty). |
| `shell` | Run a local command | `command`, `args`, `cwd`; the process gets `DOCENT_*` env vars (see Templating). Times out after 5 minutes. |
| `jira-comment` | Post a JIRA comment | `issue` (defaults to the matched ticket key), `body` (required). Uses the first enabled `jira` directive. |
| `slack-post` | Post a Slack message | `channel`, `body` (required). Uses the first enabled `slack` directive. |
| `report` | Generate and deliver an execution-mode report | `mode` (an [execution mode](Reporting.md#modes) id, or the special `goal-alignment`), `days`, `deliver` (`file` default / `slack` / `webhook`), `out_path`, and the optional prompt controls `prompt` / `context` (see [Report delivery](#report-delivery)). |
| `agent` | Start a hosted agent session in a provisioned workdir | `provider` (`cursor` / `claude`), `model` (optional, see [Pinning a model](#pinning-a-model)), `workdir` (`worktree` default, or `open_path`), `base_ref` (branch point for a brand-new branch), `prompt` (required). Streams to the cockpit and ignores `post` — see [`agent` vs `agent-inline`](#agent-vs-agent-inline). |
| `agent-inline` | Run an agent to completion, then run `post`, all unattended | Same fields as `agent`, including `model`, plus `post` (see below) and `timeout` (see [Time limit](#time-limit)). `provider` may also be `copilot` (run with `--allow-all --no-ask-user --output-format json`; only its last message becomes the output, not progress notes between tool calls). The agent's final output is passed to later actions as `.AgentOutput`. |
| `open` | Open a path in the editor via the configured [open trigger](Dashboard.md#open-trigger--live-window-polling-cursor--wsm--none) | An optional templated `cwd`. Only available when `open_trigger` is configured. |

An action's failure doesn't stop the chain: every action in a rule runs even
if an earlier one failed, and each subsequent action's template/env context
gets an `ActionError` / `DOCENT_ACTION_ERROR` string describing every prior
failure so far (handy for a trailing `shell` or `slack-post` notifier that
reports what actually went wrong). The job as a whole is marked failed if
*any* action failed.

### Agent post-steps

`agent-inline` actions accept a `post:` map run after the agent finishes, in
the provisioned workdir:

- **`validate: "cmd1|cmd2"`** — pipe-separated shell commands (e.g. lint/test); any failure fails the action.
- **`commit: "true"`** and optional `commit_message` — `git add -A && git commit` (a clean tree is not an error).
- **`push: "true"`** — `git push -u origin HEAD:<branch>`.
- **`jira_comment: "true"`** and optional `jira_comment_body` (templated) — posts a comment to the matched ticket; requires an enabled `jira` directive.

### Pinning a model

`model` names the model an `agent` or `agent-inline` action runs, passed to the
provider's CLI as `--model`, e.g. `model: claude-sonnet-4.5`. Without it, the
CLI uses whatever model its own settings on that machine last saved, which an
interactive session can change at any time. Pin it for unattended agents whose
judgment matters, such as reviewers. The value is used as written, not
templated, and must be a name the chosen provider's CLI accepts.

### Time limit

An `agent-inline` run, the agent and its `post` steps together, is killed
after 30 minutes. Set `timeout` to change that for one action, as a duration
such as `90m` or `2h`:

```yaml
- type: agent-inline
  provider: copilot
  timeout: 1h
  prompt: ...
```

A killed run fails with `agent <provider> timed out after <limit>`, and
whatever the agent had printed so far still reaches later actions as
`.AgentOutput`. Anything the agent meant to do at the end, such as recording
its result, never happens, so a later `shell` action that checks
`DOCENT_ACTION_ERROR` is a good place to clean up.

Before raising the limit, check what the agent spends its time on. Waiting for
CI to finish is usually better left to whatever watches the pull request than
to an agent holding a run slot.

### Where an agent runs

`workdir: worktree` (the default) gives the agent a checkout of docent's own,
under `~/.local/state/docent/projects/<repo>`: a bare clone made the first time
the repository is seen, then one worktree per branch off it. An automation fires
unattended, and this is the only placement where it cannot disturb something you
have open — the picker in the cockpit offers the others, but a rule never takes
them.

The clone learns its URL from the `origin` of your own copy, found by walking up
from the work item's local path when it has one and otherwise by matching the
repository against the projects at (or one level below) the `code_home` /
`paths` roots of your enabled `local-git` directives. It references that copy's
objects, so it costs seconds rather than a full network fetch, and then
dissociates from them, so deleting your copy later cannot break docent. A
repository with no local copy anywhere has no URL to learn, and docent says so
rather than guessing one.

Because the checkout is docent's, it is kept in step with yours rather than
drifting from it:

- Before every turn, your git directory and `origin` are fetched. Cleanly behind
  and clean, docent fast-forwards; forked, it refuses the turn with a conflict
  you can override, because merging or rebasing your work unattended is not
  something a daemon should decide.
- After every turn, including a cancelled one, the tree is committed with
  `--no-verify`. A session therefore leaves a chain of `docent: turn N` commits
  to squash before a PR — the alternative is work sitting uncommitted in a
  directory you have never opened, where no `git` command of yours will find it.
- The open button in the dashboard brings the result to you: it creates a
  worktree in *your* project and fetches docent's tip alongside as
  `refs/remotes/docent/<branch>`. Your branch is only ever created at your own
  tip; docent never merges into it, and tells you how far ahead it is instead.

Two things this design does not do:

- **Nothing is cleaned up.** `~/.local/state/docent/projects` grows without
  bound, one clone plus one worktree per branch per repository. It is all
  docent's, so it is safe to delete when a repository is done with.
- **No pushing.** A hosted session does not push its branch anywhere. Say so in
  the prompt if a rule needs it.

`base_ref` (templated) picks the ref a brand-new branch is created from. It is
ignored when the branch already exists locally or on the remote, which is the
usual case for a PR-triggered action; it matters when an automation opens fresh
work, e.g. `base_ref: release/4.1` for a backport.

`workdir: open_path` runs the agent directly in the work item's existing local
path instead. That directory is yours, so none of the above applies to it: no
fetching, no turn-end commit, no divergence check.

Concurrent agent actions targeting the same repo+branch are serialized: two
agents sharing a git index corrupt each other.

### Per-worktree setup

Every directory docent creates — its own and the ones the open button adds to
your project — gets one run of the `worktreeHook` script, from `docentd.yaml` or
`DOCENT_WORKTREE_HOOK`, defaulting to `~/.config/docent/worktree.sh` and skipped
when that file does not exist. This is the only place per-repository setup
lives, because what makes a fresh checkout usable is a property of the
repository and not something docent can infer.

It runs in the new directory with:

| Variable | |
| --- | --- |
| `DOCENT_WORKTREE_DIR` | the directory just created |
| `DOCENT_BRANCH` | the branch checked out in it |
| `DOCENT_REPO` | host-relative repository, e.g. `Chip/salsa` |
| `DOCENT_PROJECT_DIR` | the root it was created under |
| `DOCENT_BASE_REF` | the ref a brand-new branch was based on |
| `DOCENT_REFERENCE_DIR` | an existing checkout of the same repository to copy ignored files from |
| `DOCENT_WORKTREE_OWNED` | `1` in docent's tree, `0` in yours |

`DOCENT_REFERENCE_DIR` is what makes an isolated checkout habitable: docent's
clone is a clone, so `.env` files and anything else git does not track are
simply absent from it. A non-zero exit is reported and not fatal — a checkout
with failed setup is still a checkout, and stranding it is worse. The hook gets
15 minutes and its own process group. See [examples/worktree.sh](../examples/worktree.sh).

In a large repository where automations only touch a few directories, set
`worktreeSparse` in `docentd.yaml` to limit docent's own worktrees to them:

```yaml
worktreeSparse:
  my-org/my-repo: [apps/web, ci, .github]
```

The hook then runs in that sparse checkout, so it should not rely on files
outside those directories, apart from the files at the repository root.

### Report delivery

The `report` action's `deliver` field picks the destination:

- **`file`** (default) — writes Markdown to `out_path` (templated), or `<output_dir>/standup-<date>.md` when unset.
- **`slack`** — posts to `channel` (or the action's default), truncated at 3500 characters with a `_(truncated)_` note; requires an enabled `slack` directive.
- **`webhook`** — POSTs the Markdown as the body to `url`.

`mode: goal-alignment` is a special mode id (not a real [execution
mode](Reporting.md#modes)): it loads active goals from
[`goals.yaml`](../README.md#goals) and asks the AI provider to review recent
`recent-activity`-shaped activity against them, instead of running a
configured mode's own prompt.

Two optional fields tune the prompt for any `report` action (built-in mode or
`goal-alignment`):

- **`context`** — extra guidance appended to the resolved prompt (after a
  blank line) without replacing it. Use this to layer team- or workflow-
  specific notes onto a shared prompt, e.g. telling the model how to interpret
  a particular JIRA status. This keeps such specifics out of the built-in
  prompts, which stay generic.
- **`prompt`** — a full instruction that *replaces* the mode's prompt for this
  run. For `goal-alignment`, supplying `prompt` overrides the generated
  alignment prompt (goals are then not injected automatically); leave it empty
  to keep the goals-driven prompt and only add `context`.

```yaml
      - type: report
        mode: goal-alignment
        days: 7
        deliver: file
        context: |-
          When interpreting JIRA tickets, a ticket that has reached the "Q/A"
          status (or any later status) is complete as far as this developer is
          concerned: their responsibility ends at handing work to the QA team.
          Do not describe such tickets as unfinished or stalled.
```

### Templating

Action strings that accept templates (`webhook.url`/`headers`/`body`,
`shell.command`/`args`/`cwd`, `jira-comment.body`, `slack-post.body`,
`agent.prompt`, `report.out_path`/`channel`) are Go `text/template` strings
rendered against the event: `.RuleID`, `.Source`, `.Kind`, `.Title`,
`.Summary`, `.URL`, `.Repo`, `.Branch`, `.OpenPath`, `.Ticket.Key` /
`.Ticket.Title` / `.Ticket.URL`, `.From`, `.To`, `.Fields` (map), `.IsSelf`,
`.ActionError`, `.AgentOutput` (the final output of the latest earlier
`agent-inline` action in the chain), and more. `shell` actions additionally get
every field as a `DOCENT_*` environment variable (e.g. `DOCENT_ACTION_ERROR`,
`DOCENT_AGENT_OUTPUT`, `DOCENT_TICKET`).

## Webhook nudge (forcing a collect)

Signal/transition rules only see new data once the owning directive collects
again, which normally waits for its poll interval. `POST
/api/hooks/{directive}` (see [Dashboard › HTTP API](Dashboard.md#http-api))
force-collects that directive's `state` and `events` units immediately, so an
external event (e.g. a GitHub webhook relay) can make a rule fire right away.
It accepts the daemon's bearer token, an `X-Docent-Hook-Secret` header, or a
GitHub-style `X-Hub-Signature-256` HMAC against `DOCENT_HOOK_SECRET`.

## Dashboard page

The `/automations` tab lists every configured rule (id, enabled, trigger
summary, action types) and recent job history (status, error/message),
auto-refreshing every 10s. It's **read-only** for the rule definitions
themselves — edit `config.yaml` in Settings and restart docentd — but each
rule has a **Run** button that fires it immediately via `POST
/api/automations/{id}/run`. Manual runs:

- Work on **disabled** rules too (useful for testing a rule before flipping `enabled: true`).
- **Bypass cooldown** entirely.
- Accept an optional JSON body (`title`, `url`, `repo`, `branch`, `ticket`, `openPath`, `from`, `to`, `source`, `kind`, `fields`) that synthesizes an event, so signal/transition rules can be exercised without waiting for a real one.
- Run synchronously (the request waits up to 15 minutes) and return `{ ok, job }`.
- Ignore `max_concurrent`, so they start even while the rule's queue is full.

`GET /api/automations` (`?limit=N`, default 50) returns the rule list plus
job history; `GET /api/automations/{id}` returns one rule's definition. Job
history is **in-memory only** — capped at 256 entries with a 24h TTL, and
lost on restart. Agent sessions are the exception: they persist, because a
conversation you come back to is not a job you forget.

## `agent` vs `agent-inline`

An `agent` action starts a **hosted session**: `docentd` provisions the
worktree, runs the turn in the background, streams the transcript to
[`/api/agents/{id}/events`](Dashboard.md#agent-sessions), and persists both the
record and the transcript under `$XDG_STATE_HOME/docent/agent-sessions/`. The
job itself completes as soon as the session starts, so a thirty-minute agent
run never blocks the collection loop. The result is a lane in the cockpit you
can watch, follow up on, and resume after a restart.

Sessions do **not** run the action's `post:` steps. Tell the agent to commit
and push in the prompt, or use `agent-inline`.

An `agent-inline` action is the older shape: run the agent to completion
in-process and then run `post:` (validate, commit, push, jira_comment) as one
unattended unit. Use it when you want a rule to finish a job end to end with
nobody watching; use `agent` when you want a session you will interact with.

This replaced a queue-to-disk handoff to a separate `docent-automations`
worker. No installer ever installed that worker, so every `agent` action had
been queuing forever with nothing to say so — the failure mode that made
hosting sessions in `docentd` worth doing.

## Gotchas

- **Cron and `at` use local time**, not UTC.
- **Manual Run bypasses cooldown** and works on disabled rules — don't be surprised if a "disabled" rule still fires when you click Run.
- **No hot reload** — edits to `automations:` in `config.yaml` take effect on the next `docentd` restart.
- **Queued jobs don't survive a restart** — jobs waiting on `max_concurrent` are in memory. A `transition` rule with `include_existing: true` picks their entities up again on the next start.
- **Each action gets its own time budget** — a `shell` action times out after 5 minutes, an `agent-inline` run after 30 (or its [`timeout`](#time-limit)), and any other action after 15, counted from when that action starts rather than from the start of the job.
- **Action chains keep going after a failure** — a later action still runs (and can see `.ActionError` / `DOCENT_ACTION_ERROR`), but the job is recorded as failed overall.
- **`agent` actions ignore `post:` steps** — they start a session, which is interactive by nature; see [`agent` vs `agent-inline`](#agent-vs-agent-inline) above.
- **Kind aliases** — e.g. a rule with `kind: pr` also matches the concrete entity kind `pr_review_status`/`pr_activity`; `ticket`/`issue`/`issue_activity` are similarly interchangeable.
- **The `me` sentinel** in `when.to: me` / `when.from: me` means "the field's new/old value belongs to you" (`is_self`), not the literal string `"me"`.
- **PRs a bot opens for you need a `pr_queries` entry** — a `checks`/`mergeable` transition can only fire on a PR the collector actually sees, and by default that means PRs you authored. Backport bots author the PR themselves, so declare a search for them on the directive (see [Extra open-PR searches](Reporting.md#extra-open-pr-searches)). Match just those rows with `match.fields: { relation: <your label> }`. To act on a team's PRs whoever wrote them, use a [watch query](Reporting.md#watching-a-set-of-prs) instead.
- **Prefer `transition` over `signal` for GitHub PRs** — PR signals carry no `StableID`, so every PR a rule matches in one collect shares the dedupe key `<rule id>:`, and all but the first are dropped as duplicates. That silently loses four of five sibling backports of the same change. Transitions key off the entity ID (derived from the PR title) instead, which is distinct per PR.
