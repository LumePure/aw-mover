# Agent Workspace Mover

`awm` moves a local workspace to a new absolute path and migrates resumable session state for Claude Code, Codex, and KimiCode. It separates read-only discovery from an explicit, journaled transaction.

Status: early development. Use a backup for important workspaces and inspect the generated plan before applying it.

## Why

Moving a project directory is not only a filesystem operation. Agent clients persist absolute working directories in JSONL files, registries, and SQLite databases. Renaming or moving the workspace without updating those records can hide sessions or reopen them in the old path.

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

Accepted decisions are `rewrite`, `historical`, and `external`. Unknown agent-state fields cannot be bypassed this way.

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

## Defaults

`scan` checks these homes when no overrides are supplied:

- Claude Code: `~/.claude`
- Codex: `~/.codex`, `CODEX_HOME`, and `%APPDATA%/orca/codex-runtime-home/home`
- KimiCode: `~/.kimi`

Use repeatable `--claude-home`, `--codex-home`, or `--kimi-home` flags to replace a client's defaults.

Artifacts and transaction backups are stored under:

- Windows: `%LOCALAPPDATA%/agent-workspace-mover`
- Other platforms: `$XDG_STATE_HOME/agent-workspace-mover` or `~/.local/state/agent-workspace-mover`

Set `AWM_STATE_HOME` to override this location.

## Safety Model

- The target must not exist; directory merging is intentionally unsupported.
- Copying occurs in a staging directory on the target volume and is verified before publication.
- The source workspace remains untouched and is not deleted by `apply` or `undo`.
- Every mutable agent asset is backed up before modification.
- Operation dependencies and source digests are frozen in the plan.
- A failed apply automatically rolls completed work back in reverse order.
- Build caches are excluded only when explicitly requested.

## Agent Skill

The repository includes `skills/agent-workspace-migrate`. After publishing or cloning the repository, install it with Agent Skills CLI and target Claude Code and Codex:

```powershell
skills add https://github.com/Q561608501/aw-mover.git -g --skill agent-workspace-migrate --agent claude-code codex -y
```

The Skill requires explicit user confirmation before live `apply` or destructive recovery options.

## Attribution

The design is inspired by [`codex-claude-transfer`](https://github.com/ahmojo/codex-claude-transfer). See [NOTICE](NOTICE) for attribution details.

Licensed under the MIT License.
