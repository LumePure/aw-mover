---
name: agent-workspace-migrate
description: Safely migrate a local workspace to a new absolute path together with Claude Code, Codex, and KimiCode session state using the awm transactional CLI. Use when moving or renaming a project directory, preserving resumable agent sessions, auditing absolute-path conflicts, planning exclusions, verifying a migration, or undoing a prior awm transaction.
---

# Agent Workspace Migrate

Use `awm` as the deterministic execution layer. Analyze ambiguous references, but do not manually move workspace files or edit agent databases.

## Preconditions

- Confirm the exact source, target, and exclusion list with the user.
- Treat exclusions as exact source-relative paths. Never infer cache exclusions.
- Require the target directory to be absent.
- Locate the CLI with `awm version`. Inside this repository, use `go run ./cmd/awm` when no installed binary exists.
- Do not run `apply`, `undo --force`, or `--skip-process-check` without explicit user approval.

## Workflow

1. Run a read-only scan:

```powershell
awm scan --source <source> --target <target> --exclude <relative-path>
```

Repeat `--exclude`, `--claude-home`, `--codex-home`, or `--kimi-home` as needed. Supplying any home flag replaces that agent's defaults.

2. Read the emitted scan JSON. Report file/byte counts, detected sessions, exclusions, and every blocking finding.

3. Resolve only blocking workspace references whose `agent` is empty. Inspect each referenced file and choose:

- `rewrite`: the live file must point at the target workspace.
- `historical`: the occurrence is archival and must remain unchanged.
- `external`: the occurrence intentionally refers to the retained source or another external location.

Never resolve unknown Claude, Codex, or KimiCode state fields by override; update the adapter or handle them manually.

4. Freeze a plan, passing every reviewed reference explicitly:

```powershell
awm plan --scan <scan.json> --resolve <reference-id>=rewrite
```

5. Summarize the exact operations and ask the user to approve execution. Do not treat earlier approval to scan or design the tool as approval to migrate live data.

6. Ask the user to close Claude Code, Codex/Orca, and KimiCode. Then apply:

```powershell
awm apply --plan <plan.json>
```

Record the emitted journal path.

7. Verify immediately:

```powershell
awm verify --journal <journal.json>
```

8. If verification fails, preserve the journal and explain the mismatch. Run undo only after approval:

```powershell
awm undo --journal <journal.json>
```

## Safety Rules

- The workspace is copied through a target-volume staging directory; the source workspace remains in place.
- Agent session assets are relocated or rewritten according to the frozen plan.
- Codex rollout hardlinks are updated in place as one physical asset.
- `apply` rechecks workspace and agent-state digests before mutation and rolls back on failure.
- `undo` refuses to overwrite post-migration changes unless the user explicitly authorizes `--force`.
- Never delete the source workspace as part of this workflow.
