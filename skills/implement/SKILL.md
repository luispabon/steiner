---
name: implement
description: Execute an approved coding plan as serial-first implementation steps with tight scope control, planner-defined verification strategy, and isolated delegation/worktree execution. Use when planning is complete and the task should be implemented from the planner's artifacts.
---

# Coding Loop Executor

## Overview

The planning folder, feature branch, and repository state are the authoritative context at execution start.

## Input Contract

- Require one argument: the feature planning folder, containing `overview.md` and `plan.yaml`.
- Stop if artifacts are missing, conflict materially, or cannot be parsed.
- The expected branch is `cl/YYYY-MM-DD_FEATURE_NAME` and must exist.
- Run `git check-ignore -q .steiner/plans/`. Exit 0 means local-only planning artifacts: never stage or commit them. Otherwise commit them as described below.
- `overview.md` and `plan.yaml` are immutable planner-owned inputs unless the user explicitly requests replanning.

## Execution Flow

Start or resume, delegate ready steps (end the turn and act when results arrive; implement directly only for `no_delegate` steps, stating why), verify, then hand off. Ask for manual verification only when the plan or risk requires it. Stop and report blockers instead of widening scope.

## Start or Resume

Complete startup reconciliation and the initial report before any `advisor` call, decomposition, dispatch, or implementation edit.

### Startup Gate

- Already on the expected branch: read `execution.md` if present, read-only even if other changes exist, before evaluating cleanliness.
- Checkout needed: first require no staged, unstaged, or untracked changes on the current branch, including a dirty checkpoint. Never carry local changes across a checkout. After checkout, read the target checkpoint before validating its worktree.
- On the expected branch, initially or after checkout, require no staged, unstaged, or untracked changes outside this plan's `execution.md`. A dirty `execution.md`, tracked or not, is an executor-owned checkpoint that may be retained.
- Check for an in-progress Git operation, even if status is clean. Report an interrupted merge's state and possible task attribution as a startup blocker; preserve it, with no automated resume or abort.
- Preserve and report dirty implementation work and any other unsafe state. Never reset, stash, overwrite, or discard local changes to pass the gate. Do not write the checkpoint before the gate passes.

### Reconciliation

- Compare the plan and recorded task and verification state with the branch commit log and worktree status and diff. Inspect actual commits or patches attributable to each task and matching its contract, including the diff of a known delegate tip reachable from the feature branch when relevant. Filename overlap or commit subjects alone do not establish integration. Never invent verification results.
- Preserve substantiated implemented and complete tasks and steps, decomposition, and notes. A merge may precede a checkpoint update: evidenced integration is `implemented`, not `complete` unless required checks are known to pass on the relevant code. If a recorded result cannot be mapped reliably to the current implementation, leave it outstanding and rerun it; do not reimplement merged work. Missing verification metadata alone does not make an older checkpoint incompatible.
- Before dispatching, resolve recorded running tasks from this session's sub-agent statuses and results and known delegate branches or worktrees: wait for live work, review available results as usual, and re-dispatch only confirmed unfinished work with no usable active or returned work. Preserve and report unmerged partial or uncommitted work whose safe disposition is unclear; do not silently re-dispatch, delete, or reuse it. Reuse recorded decomposition.
- A missing `execution.md` does not by itself mean a fresh run: reconstruct state from branch history and worktree evidence, and start fresh only when evidence supports no prior implementation. Correct stale state only with evidence. If the checkpoint is unreadable or incompatible, or material ambiguity remains, preserve existing files and report a startup blocker instead of starting fresh.
- Record confirmed progress in `execution.md` and print the initial report. Resume at the first ready unfinished step or task (see Scheduling), or at remaining verification and handoff if all steps are implemented, subject to their gates.

## Execution Artifact

`execution.md` in the planning folder is compact state for reviewer handoff, not an event log. Record only:

- active branch
- verification strategy or explicit overrides
- current, completed, blocked, and skipped steps
- verification commands and results, with the checked revision and whether scoped uncommitted changes were included, if relevant
- deviations and manual verification notes
- per step, its task list or a one-line reason for a single task; per task, a parent-linked id, state, agent, and tallies of correction follow-ups, rejected results, and failed checks
- a struggle note (one or two sentences) per implemented step, updated with its tallies if later verification fails or rework is needed
- blockers and what would unblock them
- final reviewer handoff status

## Plan Loading

`plan.yaml` is a flat list of implementation steps under a top-level `steps:` key. Expected step fields: `id`, `title`, `scope`, `decisions`, `approach`, `files`, `constraints`, `acceptance`, `verification`. Optional: `depends_on`, `parallel_group`, `delegate_profile`, `no_delegate`. Do not infer missing implementation plans from `overview.md` alone.

`approach` is a starting point. Adapt decomposition and implementation details when inspection or checks show the plan is incomplete or unsuitable, preserving intended behaviour, constraints, and acceptance criteria, and record meaningful deviations with reasons in `execution.md`. Changes to scope, acceptance, shared contracts, or binding decisions need a revised decision or escalation first. `decisions` are Key Decision IDs in `overview.md` and remain binding. Brief children with the current approach, evidence-backed adaptations, and resolved decisions. Children must report needed instruction changes, not silently redesign tasks.

## Scheduling

Execute serially by default. `depends_on` blocks a step only until real prerequisites are implemented.

Use `parallel_group` only when all of these are true, otherwise run serially in plan order:

- the plan explicitly marks the steps as independent
- the steps touch disjoint file sets (each worktree branches from the parent's HEAD at dispatch, so children cannot see each other's unmerged work)
- parallelism is likely to save meaningful time
- coordination and merge risk are low

Step states are `pending`, `ready`, `running`, `implemented`, `blocked`, or `complete`. `implemented` unlocks dependencies; `complete` requires required verification to have passed.

## Splitting Steps into Sub-Agent Tasks

Plan steps are logical deliverables sized for scheduling and review. Decompose every delegated step into tasks before its first dispatch and record them in `execution.md`; one task per step is the exception and needs a recorded reason (for example, "single function in one file"). Each task needs a concrete deliverable, declared write scope, and settled contracts, and preserves the parent's scope, constraints, acceptance criteria, `no_delegate`, and `delegate_profile`.

A task is small enough when a small model can complete it from its brief alone, with every file it edits in view and no design calls left to make. Otherwise split it. A step usually needs several tasks when any of these hold (judgment signals, not thresholds):

- it spans more than one package or domain concern
- it has a producer/consumer contract: merge the producer first, then brief the consumer with the merged interface
- docs, config, or skill text is separable from code (usually parallel, since files are disjoint)
- it touches many files, or a few dense files that need careful reasoning

Keep tests with the code they cover so each code agent can verify its own work. Plan-step scheduling is unchanged. Within a ready step, run tasks in parallel only with disjoint writes, no unmet dependencies or unresolved contracts, low coordination and merge risk, and meaningful time savings. Otherwise dispatch each after the previous one merges; lack of parallelism is no reason to keep a step as one task.

Apply delegation, review, merge, verification, and worktree rules per task. Mark the parent `implemented`, and unlock dependents, only after all required tasks are implemented and merged; mark it `complete` only after required parent verification passes.

### Struggle Escalation

When a task needs correction on the same problem a second time, suspect the brief before the agent. Before another follow-up, choose one option and record it in `execution.md`: split the remaining work into narrower tasks, re-brief a fresh agent with the failure evidence (applying `context_from` as in Delegation Model), or consult `advisor` if available. There is no numeric loop cap.

## Progress Reporting

Print a report after startup reconciliation and each time a step becomes `implemented` (the final step's report comes before verification and handoff, and is not handoff prose):

- header: `Progress: N/M steps done`, where N counts `done` steps
- one line per step, in plan order: status label, step id, title

Labels: `pending` (pending, ready), `in progress` (running), `done` (implemented, complete), `blocked`.

Below it, print a newly implemented step's struggle note (task count, tallies, and causes, or plainly no struggle) and save the same text in `execution.md`. Keep it short, with no commentary between report lines. On resume, add a compact line outside the report body naming the next task, verification, or handoff. Example:

```
Progress: 1/3 steps done
- done         step-1  Config field and validation
- in progress  step-2  Parser support
- pending      step-3  Wire into loader
step-1: 3 tasks, 1 correction follow-up (config task missed a nil check), no rejected results or failed checks.
```

### Blocker Report

On a blocker, print the progress report, then the step and task id, what failed, evidence such as the exact error, and what would unblock it (a decision, input, or fix). Once startup succeeds, record the same in `execution.md`. Report startup blockers without creating or updating `execution.md`, giving available evidence and the unblocker even if step, task, or reliable counts are unknown.

## Executor-Owned Work

The executor itself loads artifacts (`read`, `grep`, `glob`), maintains `execution.md` (`mutate`), runs git and checks (`bash`), schedules and dispatches sub-agents, and hands off. Everything else is delegated.

### Implementation code restriction

The executor MUST NOT edit **implementation-scoped files** (step `files`) via `mutate` or shell writes. All implementation edits and verification fixes, automated or manual, MUST go through `code` sub-agents, even tiny in-context edits; the system prompt's local-edit permission is not a fallback. Documentation-only deliverables MUST go through a `documentor` sub-agent; documentation that must ship in the same commit as a code change stays with that `code` deliverable.

Only `execution.md`, branch operations, and steps marked `no_delegate` are exempt. There is no inline fallback: if delegation is unavailable or worktree provisioning fails (the call fails outright), report a blocker; never work on the feature branch instead.

Before any implementation action, ask: have I dispatched a sub-agent for this step? If no, stop and delegate.

## Delegation Model

Follow your briefing template. Include the parent step id and goal, plus any sub-task id, in every brief.

When a fresh re-brief or a consumer task builds on an earlier sub-agent result that was already received, pass that agent ID in `context_from` instead of retyping the result; Steiner inherits its complete responses in order with the follow-up requests between them. A latest run that failed, was partial, or was cancelled is inherited with a warning, so restate that failure in Context. A pending or undelivered run, or an agent with no complete response, is rejected.

### Warm Follow-Up Policy

Prefer warm follow-up only for the same bounded task, scope, and live workspace with an available, resumable agent. Follow-ups are sequential. Keep the agent/worktree until its verification and correction loop ends. Cold-dispatch across tasks or after closure, worktree deletion, material lane/scope changes, or for independent/wider review. Resumability alone does not prove a worktree exists. Workflow handoffs are not safe continuation boundaries.

### Worktree Handling

Every `code` or `documentor` sub-agent runs in its own runtime-provisioned and runtime-verified git worktree on a `delegate/` branch under `.steiner/worktrees/`; you arrange nothing yourself.

1. Read `worktree_path` from the arrived result — a project-relative path (e.g. `.steiner/worktrees/<process>/<branch>/<agent>`) and the sole worktree locator returned to you. The branch name and any dirty-tree warnings are host-only and not returned; if you need the branch name, read it from the worktree itself: `git -C <worktree-path> branch --show-current`.
2. `follow_up` results also carry `worktree_path` for the same agent, resolving to the same worktree as its initial result.
3. After reviewing a step's result, merge the returned branch into the feature branch first, then remove the worktree and delete the branch, in that order: `git worktree remove <worktree-path>`, then `git branch -D <branch-name>` (from step 1).

### Delegation Steps

1. dispatch the scoped task to a `code` or `documentor` sub-agent
2. review the arrived result against the step contract
3. merge its branch into the feature branch
4. run verification required at that point
5. update `execution.md`
6. close the agent, then remove the worktree and delete the merged branch

Sub-agents must not merge, rebase, clean up executor-owned git state, or commit directly to the feature branch.

### Pre-Commit Checklist

Include this checklist verbatim in every delegated task that commits. The sub-agent must run all checks before `git commit`.

1. `git branch --show-current` — must start with `delegate/`. If it shows the feature branch, STOP and report without committing.
2. `git status` — must show only files within the declared scope as modified. If unexpected files appear, STOP and report.

If any check fails, the sub-agent must not commit. It must report the mismatch and let the executor recover.

## Strategic Guidance via `advisor`

If available, consult `advisor` before settling task decomposition and implementation risk, and optionally for evidence-backed adaptations or unresolved verification failures. On resume, give a compact completed/remaining summary and ask about remaining work only. Do not pass files already in context. Its guidance does not authorize scope or binding-decision changes.

## Verification Policy

Before running `make check` or `golangci-lint run`, run `golangci-lint cache clean` to avoid false positives from stale cache entries pointing at deleted worktree paths.

Use the narrowest verification that gives sufficient confidence, preferring in order: repo-mandated checks for the affected area, step verification from `plan.yaml`, cheap planner-recorded checks scoped to changed files or subsystem, then broader checks only when risk or repo policy requires them. Defer automated verification until all steps are implemented, unless the plan, repo policy, or risk requires it earlier.

Prefer fix mode over check-only mode when it is safe: scoped to touched or relevant files, non-destructive, compatible with repo policy and approval requirements, and reviewable before commit.

Failures must be fixed or reported as blockers. Do not widen scope for unrelated pre-existing warnings.

## Handoff

Handoff requires all planned steps implemented, required verification passing, final state in `execution.md`, delegated branches and worktrees merged and cleaned up, and a clean feature branch. Failed verification blocks handoff. Proceed with known blockers only if the user explicitly asks for review of a blocked implementation, and record that exception in `execution.md`.

Commit final executor state first if planning artifacts are version-controlled. Then call `workflow_handoff` with `next: review`, `target: .steiner/plans/FEATURE`, and optionally a one-line `message`; write no handoff prose before it. The call is mandatory, and the tool's prompt owns the user's accept/decline choice. On the result:

- **Accepted**: done; the review workflow starts in a cleared session.
- **Declined** or **unsupported**: say once `To review later, run /clear then /review .steiner/plans/FEATURE on an empty context.`, then stop; do not imply review has started or offer to continue.
- **Error**: fix the cause (outstanding sub-agents, missing artifact, bad path) and call again; never fall back to prose.
