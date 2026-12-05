---
name: implement
description: Execute an approved coding plan as serial-first implementation steps with tight scope control, planner-defined verification strategy, and isolated delegation/worktree execution. Use when planning is complete and the task should be implemented from the planner's artifacts.
---

# Coding Loop Executor

## Overview

Use this skill after the planner has produced an approved planning bundle. Read `overview.md` and the flat `plan.yaml`, execute the implementation steps, and keep changes aligned to the approved plan.

Treat the planning folder, feature branch, and repository state as the authoritative context at execution start.

## Input Contract

- Require one argument: the feature planning folder.
- Require `overview.md` and `plan.yaml`.
- Stop if artifacts are missing, conflict materially, or cannot be parsed.
- Derive the expected branch as `cl/YYYY-MM-DD_FEATURE_NAME`.
- Require the expected branch to exist. On that branch, require no staged, unstaged, or untracked changes outside this plan's `execution.md`; a dirty tracked or untracked `execution.md` is an executor-owned checkpoint that may be retained.
- Read `execution.md` on startup if present. Its absence alone does not mean a fresh run.
- Never carry `execution.md` or any other local changes across a branch checkout. Preserve and report dirty implementation work or a checkout that would need to carry local changes; do not reset, stash, or overwrite them to pass the gate.
- Run `git check-ignore -q .steiner/plans/`. Exit 0 means local-only planning artifacts: never stage or commit them. Otherwise commit them as described below.
- Treat `overview.md` and `plan.yaml` as immutable planner-owned inputs unless the user explicitly requests replanning.

## Execution Flow

Follow this sequence:

1. Load and validate the required inputs and verification strategy, then safely select the expected feature branch.
2. Read any existing checkpoint, reconcile state, record confirmed progress, and print the initial report (see Start or Resume).
3. Execute ready steps through delegation, decomposing each into tasks first (see Splitting Steps into Sub-Agent Tasks); end the turn and act when results arrive. Implement directly only for `no_delegate` steps, stating why. Report progress as described in Progress Reporting.
4. Run planned verification and fix failures.
5. Ask for manual verification only when the plan or risk requires it.
6. If planning artifacts are version-controlled, commit final executor state. Hand off to review.

Stop and report blockers instead of widening scope (see Blocker Report).

## Start or Resume

Complete startup reconciliation and the initial report before any strategic guidance call, decomposition, dispatch, or implementation edit.

- If already on the expected branch, read `execution.md` if present, read-only even if other changes exist, before evaluating cleanliness. If checkout is needed, first require no staged, unstaged, or untracked changes on the current branch, including any dirty checkpoint; after checkout, read the target checkpoint before validating its worktree. Never overwrite, stash, or discard local changes to pass the gate.
- Check for an in-progress Git operation as well as changes during cleanliness checks, even if status is clean. Report an interrupted merge's state and possible task attribution as a startup blocker; preserve it without automated resume or abort. Preserve and report other unsafe state too. Do not write the checkpoint before the gate passes.
- Compare the plan and recorded task and verification state with the feature branch commit log and worktree status and diff. Inspect actual commits or patches attributable to the task and matching its plan or task contract, including the actual diff of a known delegate tip reachable from the feature branch when relevant. Filename overlap or commit subjects alone do not establish integration; do not invent verification results.
- Preserve substantiated implemented and complete tasks and steps, decomposition, and recorded notes. A merge may precede a checkpoint update: treat evidenced integration as implemented, not complete unless required checks are known to pass on the relevant code. If a recorded result cannot be mapped reliably to the current implementation, leave it outstanding and rerun it rather than reimplement merged work. Missing verification metadata alone does not make an older checkpoint incompatible.
- Resolve recorded running tasks using sub-agent statuses and results available in this session and known delegate branches or worktrees before dispatching again. Wait for live work, review available results through the existing flow, and re-dispatch only confirmed unfinished work with no usable active or returned task work. Preserve and report unmerged partial or uncommitted work whose safe disposition is unclear; do not silently redispatch, delete, or reuse it. Reuse recorded decomposition for unfinished steps.
- If the checkpoint is missing, reconstruct state from feature branch history and worktree evidence; create fresh state only when evidence supports no prior implementation. Correct stale state only with evidence. If the checkpoint is unreadable or incompatible, or material ambiguity remains, preserve existing files and report a startup blocker instead of starting fresh.
- Record confirmed progress in `execution.md` and print the initial progress report. Resume at the first ready unfinished step or task under Scheduling, or proceed to remaining verification and handoff if all steps are implemented, subject to their existing gates.

## Execution Artifact

`execution.md` is a compact state file under the planning folder. It should record only:

- active branch
- loaded verification strategy or explicit overrides
- current, completed, blocked, and skipped steps
- verification commands and results, with the checked revision and whether scoped uncommitted changes were included, if relevant
- deviations and manual verification notes
- task list per step (or a one-line reason for a single task), and each task's parent-linked id, state, agent, correction follow-ups, rejected results, and failed checks
- a short struggle note (one or two sentences) per implemented step, updated with its tallies when later verification fails or rework is needed for that step
- blockers and what is needed to unblock them
- final reviewer handoff status

Do not maintain a verbose event log. Keep it sufficient for reviewer handoff.

## Plan Loading

Parse `plan.yaml` as a flat list of implementation steps.

The top level must be:

```yaml
steps:
  - id: step-1
    title: ...
```

Expected step fields:

- `id`
- `title`
- `scope`
- `decisions`
- `approach`
- `files`
- `constraints`
- `acceptance`
- `verification`

Use `approach` as a starting point. The executor may adapt decomposition and implementation details when inspection or checks show the plan is incomplete or unsuitable, preserving intended behaviour, constraints, and acceptance criteria. Record meaningful deviations and reasons in `execution.md`. Scope, acceptance, shared-contract, or binding-decision changes require a revised decision or escalation before proceeding. Resolve `decisions` from Key Decision IDs in `overview.md`; they remain binding. Brief children with the current approach, evidence-backed adaptations, and resolved decisions. Children must report needed instruction changes, not silently redesign tasks.

Optional fields:

- `depends_on`
- `parallel_group`
- `delegate_profile`
- `no_delegate`

Do not infer missing implementation plans from `overview.md` alone.

## Scheduling

Execute serially by default.

Use `depends_on` only to block a step until real prerequisites are implemented.

Use `parallel_group` only when all of these are true:

- the plan explicitly marks the steps as independent
- the steps touch disjoint file sets — every worktree branches from the parent's HEAD at dispatch time, so children cannot see each other's uncommitted work
- parallelism is likely to save meaningful time
- coordination and merge risk are low

If any condition is not met, run the steps serially in plan order.

Track step states as `pending`, `ready`, `running`, `implemented`, `blocked`, or `complete`.

Use `implemented` to unlock dependencies. Use `complete` only after required verification has passed.

## Splitting Steps into Sub-Agent Tasks

Plan-step scheduling is unchanged. Decompose every delegated step into tasks before its first dispatch; one task per step is the exception. Plan steps are logical deliverables sized for scheduling and review, and are expected to decompose into several tasks at execution time. Smaller models benefit from narrow tasks: each sub-task needs a concrete deliverable, declared write scope, and settled contracts. Preserve parent scope, constraints, acceptance criteria, `no_delegate`, and `delegate_profile`.

A task is small enough when a small model can complete it from its brief alone, with every file it edits in view and no design calls left to make. Otherwise split it.

A step usually needs several tasks when any of these hold (judgment signals, not thresholds):

- it spans more than one package or domain concern
- it has a producer/consumer contract: the producer merges first, and the consumer is briefed with the merged interface
- docs, config, or skill text is separable from code (usually parallel, since files are disjoint)
- it touches many files, or a few dense files that need careful reasoning

Keep tests with the code they cover so each code agent can verify its own work.

Within a ready step, prefer parallel tasks only with disjoint writes, no unmet dependencies or unresolved contracts, low coordination/merge risk, and meaningful time savings. Otherwise run serially. Children cannot see each other's unmerged work.

Serial tasks are normal. Dispatch the next task after the previous one merges so its worktree includes that work. Lack of parallelism is not a reason to keep a step as one task.

Before the first dispatch, record the step's task list in `execution.md`, or a one-line reason if it stays one task (for example, "single function in one file").

Track each task's parent-linked id, state, agent, and tallies of correction follow-ups, rejected results, and failed checks in `execution.md`. Apply delegation, review, merge, verification, and worktree rules per task. Mark the parent `implemented` only after all required tasks are implemented and merged; unlock dependents then, not earlier. Mark it `complete` only after required parent verification passes.

### Struggle Escalation

When a task needs correction on the same problem a second time, suspect the brief before the agent. Before another follow-up, choose one option and record it in `execution.md`: narrow the task by splitting the remaining work, re-brief a fresh agent with the failure evidence, or consult `advisor` if available. A fresh re-brief follows the `context_from` rule in Delegation Model: reference an already received agent with complete responses, and restate a failed, partial, or cancelled latest run in Context. There is no numeric loop cap.

## Progress Reporting

Print a report after startup reconciliation and each time a step becomes `implemented`:

- header: `Progress: N/M steps done`, where N counts `done` steps
- one line per plan step, in plan order: status label, step id, title

Labels: `pending` for pending and ready; `in progress` for running; `done` for implemented and complete; `blocked`.

On resume, print a compact line outside the report body identifying the next task, verification, or handoff.

After a step becomes `implemented`, print its short struggle note (one or two sentences) below the report as the per-step summary: task count, correction follow-ups, rejected results, failed checks, and their causes, or state plainly that there was no struggle. Save the same text as that step's struggle note in `execution.md`. Print no commentary between report lines, and keep the report short. The progress report is not handoff prose: the final step's report prints when that step is implemented, before verification and handoff. Example:

```
Progress: 1/3 steps done
- done         step-1  Config field and validation
- in progress  step-2  Parser support
- pending      step-3  Wire into loader
step-1: 3 tasks, 1 correction follow-up (config task missed a nil check), no rejected results or failed checks.
```

### Blocker Report

On a blocker, print the progress report, then the step and task id, what failed, evidence such as the exact error, and what is needed to unblock (a decision, input, or fix). Once startup succeeds, record the same in `execution.md`. Report startup blockers without creating or updating `execution.md`; if the step, task, or reliable counts are unknown, report the available evidence and what is needed without those details.

## Executor-Owned Work

The executor performs these actions directly using the native tool for each:

- artifact loading: `read` to load plan files and existing `execution.md`; `grep` and `glob` to locate files
- `execution.md` creation and updates — `mutate`
- branch checkout, merge/conflict handling, cleanup — `bash` for git operations
- step scheduling and sub-agent dispatch
- verification orchestration — `bash` for running checks; `read` to inspect results
- reviewer handoff

Everything else is delegated.

### Implementation code restriction

The executor MUST NOT mutate **implementation-scoped files** (step `files`) via `mutate` or shell writes. All implementation edits and automated/manual verification fixes MUST go through `code` sub-agents, even tiny in-context edits. Direct edits violate this skill; the system prompt's local-edit permission is not a fallback.

Documentation-only deliverables MUST go through a `documentor` sub-agent. Documentation that must ship in the same commit as a code change stays with that `code` deliverable.

This restriction does not apply to executor-owned artifacts (`execution.md`, branch operations). Steps marked `no_delegate` in the plan are also exempt.

Before any implementation action, ask: have I dispatched a sub-agent for this step? If no — stop, delegate.

## Delegation Model

Follow the system prompt's briefing template. Include the parent step id and goal, plus any sub-task id, in every delegated brief.

When a fresh re-brief or a consumer task builds on an earlier sub-agent result that was already received, pass that agent ID in `context_from` instead of retyping the result; Steiner inherits its complete responses in order with the follow-up requests between them. A latest run that failed, was partial, or was cancelled is inherited with a warning, so restate that failure in Context. A pending or undelivered run, or an agent with no complete response, is rejected.

The feature branch is owned by the executor. Implementation-scoped code must be changed only by delegated sub-agents (see Implementation code restriction above). Every `code` or `documentor` sub-agent is automatically placed in a runtime-provisioned, runtime-verified worktree on a `delegate/` branch — the executor arranges nothing.

There is no inline fallback if delegation is unavailable: report a blocker. Only planned `no_delegate` steps may be applied inline.

If provisioning fails, the `code` or `documentor` call fails outright — that is a blocker to report, not a cue to work on the feature branch directly.

### Warm Follow-Up Policy

Prefer warm follow-up only for the same bounded task, scope, and live workspace with an available, resumable agent. Follow-ups are sequential. Keep the agent/worktree until its verification and correction loop ends. Cold-dispatch across tasks or after closure, worktree deletion, material lane/scope changes, or for independent/wider review. Resumability alone does not prove a worktree exists. Workflow handoffs are not safe continuation boundaries.

### Worktree Handling

Every `code` or `documentor` sub-agent runs in its own runtime-provisioned and runtime-verified git worktree on a `delegate/` branch under `.steiner/worktrees/`; you arrange nothing yourself.

1. Read `worktree_path` from the arrived result — a project-relative path (e.g. `.steiner/worktrees/<process>/<branch>/<agent>`) and the sole worktree locator returned to you. The branch name and any dirty-tree warnings are host-only and not returned; if you need the branch name, read it from the worktree itself: `git -C <worktree-path> branch --show-current`.
2. `follow_up` results also carry `worktree_path` for the same agent, resolving to the same worktree as its initial result.
3. After reviewing a step's result, merge the returned branch into the feature branch first, then remove the worktree and delete the branch, in that order: `git worktree remove <worktree-path>`, then `git branch -D <branch-name>` (from step 1).

### Delegation Steps

1. dispatch the scoped task to a `code` or `documentor` sub-agent
2. read the arrived result: `worktree_path`
3. review the result against the step contract
4. merge the returned branch into the feature branch
5. run required verification for that point in the flow
6. update `execution.md`
7. close the delegated agent
8. remove the worktree and delete the merged branch (see Worktree Handling above)

Sub-agents must not merge, rebase, clean up executor-owned git state, or commit directly to the feature branch.

### Pre-Commit Checklist

Include this checklist verbatim in every delegated task that commits. The sub-agent must run all checks before `git commit`.

1. `git branch --show-current` — must start with `delegate/`. If it shows the feature branch, STOP and report without committing.
2. `git status` — must show only files within the declared scope as modified. If unexpected files appear, STOP and report.

If any check fails, the sub-agent must not commit. It must report the mismatch and let the executor recover.

## Strategic Guidance via `advisor`

Do not call `advisor` before the startup checkpoint and initial report. If available, consult it before settling remaining task decomposition and implementation risk. On resume, use reconciled state, include a compact completed/remaining summary, and ask about remaining work only; do not pass files already read in context. You may also consult it for evidence-backed adaptations and after unresolved verification failures before choosing a fix. Its guidance does not authorize scope or binding-decision changes.

## Verification Policy

Before running `make check` or `golangci-lint run`, run `golangci-lint cache clean` to avoid false positives from stale cache entries pointing at deleted worktree paths.

Use the narrowest meaningful verification that gives sufficient confidence.

Prefer:

1. repo-mandated checks for the affected area
2. step-specific verification from `plan.yaml`
3. cheap planner-recorded checks scoped to changed files or subsystem
4. broader checks only when risk or repo policy requires them

By default, defer automated verification until all implementation steps are implemented. Run earlier verification only when the plan, repo policy, or risk requires it.

When safe fix mode is available and appropriate, prefer fix mode over check-only mode.

Fix mode is safe only when it is scoped to touched or relevant files, non-destructive, compatible with repo policy and approval requirements, and its changes can be reviewed before commit.

Failures must be fixed or reported as blockers. Do not widen scope for unrelated pre-existing warnings.

## Handoff

Reviewer handoff requires:

- all planned steps are implemented
- required verification is passing
- `execution.md` is updated with compact final state
- `delegate/` branches and worktrees returned by delegated steps are merged and cleaned up
- feature branch working tree is clean

Failed verification blocks reviewer handoff by default. Proceed to review with known blockers only if the user explicitly asks for review of a blocked implementation, and record that exception in `execution.md`.

If planning artifacts are version-controlled, commit the final executor state before handing off to review.

Then call `workflow_handoff` with `next: review`, `target: .steiner/plans/FEATURE`, and optionally a one-line `message`; write no handoff prose before it. The call is mandatory, and the tool's prompt owns the user's accept/decline choice. On the result:

- **Accepted** — done; the review workflow starts in a cleared session.
- **Declined** or **unsupported** — say once `To review later, run /clear then /review .steiner/plans/FEATURE on an empty context.`, then stop; do not imply review has started or offer to continue.
- **Error** — fix the cause (outstanding sub-agents, missing artifact, bad path) and call again; never fall back to prose.
