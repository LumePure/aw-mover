---
name: agent-workspace-migrate
description: Use when moving or renaming a local workspace, preserving Claude Code, Codex, or KimiCode sessions, auditing absolute-path conflicts, preparing reinstall or cross-machine recovery, creating or restoring credential-free state bundles, or undoing a migration. Use the awm CLI for deterministic scan, plan, apply, verify, backup, and restore; follow this Skill's primary-session handoff rules before recovery.
license: MIT
compatibility: Requires the awm CLI; live operations require target agent clients to be closed. Supported paths and state formats depend on the installed operating system and client versions.
---

# Agent Workspace Migrate

Use `awm` as the deterministic execution layer. Analyze ambiguous references, but do not manually copy workspace files or edit agent databases.

## Preconditions

- Confirm the exact source, target, and exclusion list with the user.
- Treat exclusions as exact source-relative paths. Never infer cache exclusions.
- If the target exists, require `--merge-existing` and review target-only preservation and conflicts.
- Locate the CLI with `awm version`. Inside this repository, use `go run ./cmd/awm` when no installed binary exists.
- Do not run `apply`, `undo --force`, or `--skip-process-check` without explicit user approval.

## Local historical reference

When extending or diagnosing `awm` in the author's working copy, historical material from the completed 2026-08-21 migration is available under:

```text
docs/_local-reference/migration-20260821/
```

Read `docs/迁移材料参考索引-20260821.md` first. The package is local evidence, not a required runtime dependency or a test fixture. It contains sensitive configuration, sessions, databases, and large backup artifacts; do not print, commit, upload, or execute its recovery commands without a separate user request. Copy only sanitized, minimal fixtures into tests.

## Agent role boundary for reinstall and full backup

Before a reinstall or full backup, explicitly record two sets:

- `targetAgents`: the agent clients whose workspaces, sessions, or home state will be migrated or backed up.
- `currentAgent`: the client hosting the session that invoked this Skill.

The effective target set is the union of every client that will be stopped, migrated, or backed up. Do not infer it from the fact that this Skill is installed. For example, if the user names Claude Code, Codex, and KimiCode, all three are target agents for this run.

Choose the execution role from those sets:

- If `currentAgent` is in `targetAgents`, this session has the **migration-agent** role: inspect assets, resolve ambiguous references, write the plan and handoff, and explain the final commands. It must not be the only live executor because it will be stopped or included in the backup. Recommend an available agent outside `targetAgents` to run the final backup/apply/verify sequence; examples include WorkBuild, pi, or Qianwen Office when the user has them installed and has not included them in the target set.
- If `currentAgent` is not in `targetAgents`, this session has the **primary-executor** role and may lead the complete workflow, subject to the normal user approval and process-stop checks. It still must not modify an agent that the user did not include in scope.
- If the current client cannot be identified, ask the user to confirm it before choosing a role. Never assume that an unrecognized client is safe to remain open.

The migration-agent may run read-only discovery and prepare a handoff while the target agents are still open. The primary executor, or the user following the handoff, must close all target clients before creating the final backup or running live `apply`, `restore`, `verify`, or `undo`. If no non-target agent is available, stop at the handoff and state that the user must run the final commands from an external terminal after closing the target clients; do not claim that the current target session can safely preserve itself while it is being shut down.

This role rule is about execution ownership, not supported-state scope. A non-target agent such as WorkBuild may orchestrate `awm` for Claude Code, Codex, and KimiCode; it does not need to be one of the clients whose state is being migrated.

## Recovery handoff for reinstall and cross-machine restore

The recovery phase must work even when no Skill, plugin, MCP server, or target agent has been restored yet. Therefore the pre-reinstall Skill must leave a standalone recovery document that a newly installed, otherwise unconfigured agent can read. The document must contain the bundle path, CLI path or portable `awm` binary, mappings, exact commands, manual fallback steps, `primarySession`, and the final acceptance checklist.

The agent that coordinated the migration is a recoverable asset. Before creating the backup, record its client, session ID, workspace path, and the recovery document that explains how to resume it. Call this `primarySession`. Do not guess the primary session from the newest file or a short title; use the handoff metadata or ask the user to confirm it.

After reinstalling or moving to another machine, use this order:

1. The user installs any available agent or opens an external terminal. Do not assume that the old Skills are available. The helper agent may be WorkBuild, pi, Qianwen Office, or another available agent, but it must not be the client that owns `primarySession` unless the restore is performed from an external terminal first.
2. Give the standalone recovery document and bundle location to that helper. Its role is `recovery-bootstrap`: read the instructions, locate or install the CLI, check the mapping, and restore the recorded primary state. It does not replace `primarySession` with its own conversation and it does not require this Skill to be installed.
3. Keep all target clients closed until the restore executor is chosen. If a terminal or helper agent is available, it runs the supported CLI restore command and reports the journal/result:

```powershell
awm restore --bundle <backup.zip> --map <old-root>=<new-root> --mode keep-local
```

   The current CLI validates the bundle during restore, applies the mappings, and rolls back a failed restore. Do not describe this as a dry run; inspect the generated plan/report before live restore when the recovery package provides one.
4. If the CLI cannot be used, follow the manual commands and file-copy order in the standalone recovery document. The helper must report which steps were completed and must not claim a session was restored without opening the native session store or client to confirm it.
5. After the restore succeeds, tell the user to open the client that owns `primarySession` and resume that exact session. Confirm that its workspace resolves to the mapped target path. Only after this confirmation does the session become the `recovery-coordinator`.
6. The user then gives the full recovery document to the resumed primary session. It coordinates the remaining environment work: non-sensitive config, Skills, plugins, MCP/hooks, package installation, user reauthorization, and client smoke tests. The user, not the bootstrap helper, performs the final post-reinstall acceptance.

If the current session owns `primarySession` but has not been restored yet, it cannot be the recovery executor for its own missing state. Tell the user to open an agent outside the target set, or use an external terminal, and give that executor the recovery document. The executor must explicitly say that its first duty is to restore and resume `primarySession`; it must not silently replace the primary session with its own conversation.

If no helper agent is available, the pre-reinstall migration agent must have left a manual recovery guide that the user can execute from an external terminal. The guide must tell the user to restore the primary state first, reopen the primary client, and only then continue full configuration recovery. A post-reinstall helper is optional; the standalone guide is not.

For cross-machine recovery, require mappings and compatibility confirmation before step 2. Report paths that cannot be mapped, client/schema incompatibilities, skipped conflicts, credentials requiring reauthorization, and indexes or caches that must be rebuilt. A successful file restore alone is not proof that the primary conversation can resume.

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
