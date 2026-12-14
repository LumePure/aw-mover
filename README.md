# Agent Workspace Mover

`awm` copies a local workspace to a new absolute path and migrates resumable session state for Claude Code, Codex, and KimiCode. It also creates a portable, credential-free full agent-state backup for machine reinstalls. It separates read-only discovery from explicit, journaled transactions.

Status: early development. Use a backup for important workspaces and inspect the generated plan before applying it.

## Local Migration Reference

The repository's local historical migration package is available at:

```text
docs/_local-reference/migration-20260821/
```

See [docs/迁移材料参考索引-20260821.md](docs/迁移材料参考索引-20260821.md) for its contents and how to use it during development. This directory is intentionally ignored by Git because it contains large backups, agent sessions, databases, and sensitive configuration snapshots. It is reference evidence only; create sanitized fixtures before adding tests or publishing examples.

## Why

Copying a project directory is not only a filesystem operation. Agent clients persist absolute working directories in JSONL files, registries, and SQLite databases. Copying the workspace without updating those records can hide sessions or reopen them in the old path.

`awm` handles that state without adding a model API or gateway. An agent can review ambiguous project references through the bundled Skill, while the CLI performs deterministic copying, rewriting, verification, and rollback.

## Supported State

- Claude Code project JSONL, per-session sidecars, and unambiguous project memory.
- Codex rollout JSONL, hardlinked Orca aliases, `.codex-global-state.json`, and `state_5.sqlite` `threads.cwd`.
- KimiCode legacy MD5 workspace buckets and `kimi.json.work_dirs`.
- KimiCode v2 `wd_<slug>_<hash>` buckets, `state.json`, `session_index.jsonl`, and `workspaces.json`.
- Workspace files, empty directories, internal hardlinks, relative symlinks, and mapped absolute internal symlinks.

## Build

Requirements: Go 1.25 or newer.

```powershell
go test ./...
go build -o bin/awm.exe ./cmd/awm
```

The SQLite integration uses `github.com/ncruces/go-sqlite3`, which does not require CGO.

## Workflow

Run a read-only scan. Exclusions are exact source-relative paths and may be repeated:

```powershell
awm scan `
  --source 'C:\path\old-project' `
  --target 'E:\projects\old-project' `
  --exclude 'app\target'
```

The command writes a versioned scan report and prints its path. Inspect blocking findings. For ambiguous project-file references, provide an explicit review decision while creating the plan:

```powershell
awm plan --scan '<scan.json>' `
  --resolve 'workspace-text-1=rewrite'
```

Accepted decisions are `rewrite`, `historical`, and `external`. The decisions are persisted in the plan, so `apply` reuses the reviewed result after its source-state recheck. Unknown agent-state fields cannot be bypassed this way.

Close Claude Code, Codex/Orca, and KimiCode before applying:

```powershell
awm apply --plan '<plan.json>'
awm verify --journal '<journal.json>'
```

Undo with the journal if needed:

```powershell
awm undo --journal '<journal.json>'
```

`undo` checks post-migration digests and refuses to overwrite later changes. `--force` and `--skip-process-check` are explicit escape hatches and should only be used after reviewing the affected paths.

## Full Agent-State Backup

Create a backup of all supported Claude Code, Codex/Orca, and KimiCode sessions, including sessions without a workspace under the migrated directory:

```powershell
awm backup --out 'E:\YC-Migration-Backups\agent-state.zip' `
  --map 'C:\Users\Administrator\Desktop\YC=E:\YC'
```

The backup contains session files, sidecars, Claude memory, KimiCode events and registries, Codex indexes, and relevant SQLite files with their `-wal`/`-shm` companions. It deliberately excludes provider configuration, API keys, MCP configuration, hooks, and authentication files.

Restore it after reinstalling the clients:

```powershell
awm restore --bundle 'E:\YC-Migration-Backups\agent-state.zip' `
  --map 'C:\Users\Administrator\Desktop\YC=E:\YC' `
  --mode keep-local
```

`--map` may be repeated. Without a mapping, workspace paths are preserved. The restore uses a journal and rolls back on failure; close all agent clients before either command.

## Defaults

`scan` checks these homes when no overrides are supplied:

- Claude Code: `~/.claude`
- Codex: `~/.codex`, `CODEX_HOME`, and `%APPDATA%/orca/codex-runtime-home/home`
- KimiCode: `~/.kimi-code` and historical `~/.kimi`

Use repeatable `--claude-home`, `--codex-home`, or `--kimi-home` flags to replace a client's defaults.

Artifacts and transaction backups are stored under:

- Windows: `%LOCALAPPDATA%/agent-workspace-mover`
- Other platforms: `$XDG_STATE_HOME/agent-workspace-mover` or `~/.local/state/agent-workspace-mover`

Set `AWM_STATE_HOME` to override this location.

## Copy and Retry Semantics

- The workspace copy never deletes the source. A failed transaction rolls back its completed writes, so the source remains available for a retry.
- Claude session files, sidecars, memory, and KimiCode session directories are copied to their target locations; their source copies remain in place.
- Codex rollouts, Codex SQLite `threads.cwd`, and KimiCode registries belong to agent homes. They are backed up transactionally and rewritten in place because there is one shared home-level record, not a second workspace copy.
- On Windows, atomic plan/journal JSON commits retry the final rename briefly because antivirus or endpoint-protection scans can temporarily hold the temporary file.
- If a retry sees a changed source or conflicting target, stop and create a new scan and plan instead of bypassing the digest checks.

## Safety Model

- Existing targets require `--merge-existing`; source entries are merged without deleting target-only files.
- Copying occurs in a staging directory on the target volume and is verified before publication.
- The source workspace remains in place and is not deleted by `apply` or `undo`.
- Every mutable agent asset is backed up before modification.
- Operation dependencies and source digests are frozen in the plan.
- A failed apply automatically rolls completed work back in reverse order.
- Build caches are excluded only when explicitly requested.

## Agent Skill

The repository includes `skills/agent-workspace-migrate`. After publishing or cloning the repository, install it with Agent Skills CLI and target Claude Code and Codex:

```powershell
skills add https://github.com/LumePure/aw-mover.git -g --skill agent-workspace-migrate --agent claude-code codex -y
```

The Skill requires explicit user confirmation before live `apply` or destructive recovery options.

## Attribution

The design is inspired by [`codex-claude-transfer`](https://github.com/ahmojo/codex-claude-transfer). See [NOTICE](NOTICE) for attribution details.

Licensed under the MIT License.
