# Plan: mcp-collector

## Goal

Poll generic MCP tools through a configured CLI wrapper and emit ordinary
signals for the dashboard and automations.

## Scope

Events-only collection, JSON normalization, deterministic IDs, command
timeouts, setup validation, schema registration, and generic documentation.
Authentication and pagination remain the configured wrapper/tool's responsibility.

## Execution rules

- All work happens on the `mcp-collector` branch. One plan, one branch, one commit per phase.
- Prefix every commit message with `mcp-collector: `.
- For each phase: implement its scope, validate, fix failures, and commit.
- Use the supplied implementation plan as approval to proceed autonomously.
- Record obstacles and related bugs here; avoid unrelated changes.
- After implementation, remove this plan and open a draft pull request.

## Validation

`go build ./apps/... && go vet ./... && go test ./...`

## Phases

### Phase 1: Command-backed event collection

Implement the collector and focused table-driven tests for output formats,
mapping, templates, IDs, errors, cancellation, and timeouts.

### Phase 2: Integration and documentation

Register the collector, add non-mutating setup validation, keep both schemas
identical, and document configuration and automation behavior.

## Obstacles

The environment had no Go executable. Installed Go 1.23.12 in the session
workspace and used it for formatting, builds, vet, and tests.

## Found bugs

Events units sent the entire batch to automations, even for IDs that seeded the
startup baseline. Items without source timestamps therefore replayed on their
second poll. This is part of the effort: extract collection from the oversized
engine module in a pure-move commit, then filter explicit stable event IDs
before automation evaluation, preserving legacy timestamp-based activity.
