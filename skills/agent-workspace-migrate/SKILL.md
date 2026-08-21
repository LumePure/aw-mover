---
name: agent-workspace-migrate
description: Safely copy a local workspace to a new absolute path together with Claude Code, Codex, and KimiCode session state using the awm transactional CLI. Use when copying or renaming a project directory, preserving resumable agent sessions, auditing absolute-path conflicts, planning exclusions, verifying a migration, or undoing a prior awm transaction.
---

# Agent Workspace Migrate

Use `awm` as the deterministic execution layer. Analyze ambiguous references, but do not manually copy workspace files or edit agent databases.

## Preconditions

- Confirm the exact source, target, and exclusion list with the user.
- Treat exclusions as exact source-relative paths. Never infer cache exclusions.
- If the target exists, require `--merge-existing` and review target-only preservation and conflicts.
- Locate the CLI with `awm version`. Inside this repository, use `go run ./cmd/awm` when no installed binary exists.
- Do not run `apply`, `undo --force`, or `--skip-process-check` without explicit user approval.

For a machine reinstall or full home-directory recovery, create a credential-free state bundle first:

```powershell
awm backup --out <backup.zip> --map <old-root>=<new-root>
```

Restore it after the clients are installed and closed:

```powershell
awm restore --bundle <backup.zip> --map <old-root>=<new-root> --mode keep-local
```

Full bundles include session state, indexes, relevant SQLite files, Claude sidecars/memory, and KimiCode events. They exclude provider credentials, MCP configuration, hooks, and authentication files.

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

4. Freeze a plan, passing every reviewed reference explicitly. The decisions are stored in the plan and are reused by `apply`:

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
- Claude session files, sidecars, memory, and KimiCode session directories are copied to the target and their source copies remain in place.
- Codex rollouts, Codex SQLite `threads.cwd`, and KimiCode registries are backed up and rewritten in place in the agent homes.
- A failed apply rolls back completed writes. After the cause is fixed, the same plan can be retried while its source and target digests still match; otherwise create a new scan and plan.
- Codex rollout hardlinks are updated in place as one physical asset.
- `apply` rechecks workspace and agent-state digests before mutation and rolls back on failure.
- `undo` refuses to overwrite post-migration changes unless the user explicitly authorizes `--force`.
- Never delete the source workspace as part of this workflow.
