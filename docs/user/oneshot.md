# Oneshot mode

Oneshot runs a task autonomously in three phases: plan, implement, review. Each phase is a fresh agent run with an empty conversation, working in a dedicated git worktree. The result is committed to a feature branch and can be opened as a pull request.

## Requirements

- **Sub-agents enabled** (`sub_agent.enabled: true`). The phase prompts require delegation, so the CLI and the TUI refuse to start or resume a run without it.
- **A model for every phase and the advisor.** Each phase uses its profile assignment or the profile's `default_model`. If one does not resolve, the run stops with a `no model configured` error before any run state is created. The active interactive model is never used as a fallback.
- **Any provider, including `claude_subscription`.** Phases, the advisor, sub-agents, and the compaction fallback can use a `claude_subscription` model. The CLI version and sign-in checks run lazily when a phase runtime first needs the CLI, so a missing or signed-out CLI fails that phase and resume retries it after you fix the login. See [Claude subscription](claude-subscription.md).
- **A git repository.**

## Running

From the command line:

```bash
steiner oneshot "<task>"
steiner --profile careful oneshot "<task>"
steiner oneshot --resume <run-id>
steiner oneshot --list
steiner oneshot --resolve <run-id> --url <url>
steiner oneshot --resolve <run-id> --retry
```

`--list`, `--resume`, `--resolve`, and a task are mutually exclusive. `--url` and `--retry` require `--resolve`, exclude each other, and exactly one of them is required.

From an interactive session:

```text
/oneshot <task>
/oneshot --resume <run-id>
/oneshot-resume
```

`/oneshot-resume` opens a picker of resumable runs.

## What a run does

- **Worktree and branch.** The run works in `.steiner/worktrees/oneshot-<run-id>` on branch `oneshot/<slug>-<run-id>`. It starts from `origin/main` when that ref exists, otherwise from the repository's local `HEAD`. While the sandbox is active, subprocess writes to the main checkout are contained as described in [Sandbox and Git limits](#sandbox-and-git-limits).
- **Run state.** The manifest and lock live in `.steiner/oneshot/<run-id>/`. Planning artifacts and the final report (`final-report.json`) are written inside the worktree under `.steiner/plans/oneshot-<run-id>/`. Phases commit planning artifacts only when `.steiner/plans/` is not gitignored; when it is gitignored, only implementation changes are committed. The engine never deletes planning artifacts. The manifest also carries finalization progress: `finalization_version`, `report_state`, and `closeout_intent`. State for completed runs older than 30 days is removed when an interactive or oneshot runtime starts, unless a session holds the run's lock or the run still has resumable work; failed and incomplete runs are kept. An interrupted removal finishes at the next startup.
- **Approvals.** Oneshot never prompts and never approves. Edits inside the run worktree need no approval, and every approval request is denied: a `mutate` or `bash` path outside the worktree is refused instead of approved, and a sandbox denial is returned to the model without an unsandboxed retry. `paths.project_root_only` defaults to `true`; setting it to `false` turns off this path refusal. It is not a substitute for the subprocess sandbox. MCP tools that require approval are denied.
- **Advisor.** The advisor is always available to oneshot phases, using the profile's `advisor` model or `default_model`.
- **Sub-agents.** Children run in the background while the phase continues. A phase finishes only after every child it started has finished and its result is recorded.
- **Phase sessions.** Each phase saves its conversation, and the outputs of sub-agents it delegated, to its own session. Outputs and `follow_up` are phase-local: `follow_up` resumes only a child the same phase started, so a later phase, or a resumed attempt of the same phase, must delegate a fresh sub-agent. `context_from` is phase-local in the same way: it can reference only results the same phase delivered, so pass needed earlier results in `context`. No phase imports another phase's child context.
- **Budget.** Each phase has the same completion-token budget as a normal run (`limits.max_tokens`), counted across all its turns. If it runs out with children still running, they are cancelled and the phase fails.

When the run finishes, the CLI prints the report path and the manifest as JSON.

## Sandbox and Git limits

Oneshot reports sandbox status as `active`, `bypassed` or `unavailable`. An explicit `sandbox.enabled: false` or `--unsafe` is `bypassed`. An unsupported OS, missing `bwrap` or failed sandbox probe is `unavailable`, with the cause. In either case, oneshot warns before phases even if `sandbox.warning_on_unsupported_platform` is false, then runs unsandboxed from the oneshot worktree. An active Windows sandbox instead prints [the active notice](sandboxing.md#windows) once before the phases, including the MXC diagnostic notice. It also includes the Docker limit when `permissions.docker` is `false`. The final report records the status and any unavailable cause. No additional configuration is needed. On Windows, a phase that inherited `active` reruns the full sandbox startup and fails rather than running unsandboxed if it cannot reproduce active; a phase that inherited `unavailable` still validates the sandbox configuration.

When active, the sandbox contains subprocess writes to the main checkout, with the worktree and shared Git metadata exceptions described in [Sandboxing and approvals](sandboxing.md#oneshot-write-scope). An invalid scope or overlapping writable host mount fails the active runtime rather than silently disabling the scope. The shared sandbox home, temporary directory, cache and permitted external host mounts are separate writable exceptions. This is not a trust boundary for shared Git metadata or universal protection for host Git commands.

After each successfully persisted phase in an active sandbox, the host best-effort removes only delegated branches provisioned and recorded during this invocation whose tips are merged into the oneshot branch and are not checked out in any worktree. Failed or interrupted phases do not trigger cleanup, and branches from older invocations or resumed runs are not covered. In scoped mode, `git branch -D` is unsupported on the usual files backend because subprocess writes cannot update shared refs; do not use it for cleanup.

Oneshot host Git commands disable hooks and fsmonitor and pin the common Git directory. The per-worktree Git directory, including `HEAD`, index and `config.worktree`, remains untrusted. Writable `config.worktree` and Git `include.path` or `includeIf` configuration can still influence host Git. Repository contents and `objects/info/alternates` are also untrusted. Interactive Git behavior is unchanged.

## Steering input

While a run started with `/oneshot` is active, the composer sends your input to the current phase as a steering message instead of starting a new turn. A pasted image in a steer is copied into the phase's image store, and the marker for that attachment is rewritten to the phase copy's ID. Images are copied all-or-nothing: if any pasted image cannot be copied, none of the steer's images are delivered, a visible warning reports the failure, and the steer still reaches the phase with its text. A steer carrying a submission ID, such as one sent by an ACP editor, that is left with no text is delivered as `[image attachment could not be imported]` so the phase still receives it and the submission is acknowledged; an untracked steer left with no text is dropped. The composer never sends an image-only steer. Other image references in the text are left unchanged; image IDs are phase-local. Only exact `/exit`, `/thinking`, `/accent`, and `/accent <preset>` run as commands; any other input, including other slash commands, is steering.

## Pull request closeout

With `oneshot.auto_pr: true` and a completed review phase, regardless of the review verdict, Steiner pushes the branch and opens a pull or merge request on GitHub, GitLab, or Azure DevOps, using your existing git credentials. GitHub needs the `gh` CLI and Azure DevOps needs `az`. It is off by default. See [Configuration](configuration.md#oneshot-block).

GitHub closeout explicitly pushes first, checks `gh auth status`, then uses `gh pr create` or `gh pr view` for an existing request. Although `gh pr create` can publish an unpublished branch, oneshot publishes it first. GitLab uses Git push options, not `glab`. Azure explicitly pushes first, then `az repos pr create` submits against the published ref. Provider commands inherit the hooks and fsmonitor overrides, not the pinned common directory. No separate push prevention flags are added.

The title is the first line of `overview.md` when that line is an H1 heading; otherwise the task summary, then the run slug, then `oneshot closeout`. The body is `overview.md` without its H1, followed by the review outcome after a `---` separator when there is one.

## Models

Per-phase models live in the selected profile's `oneshot` map; unset phases use the profile's `default_model`. Select a profile with `--profile <name>`.

```yaml
models:
  profiles:
    default:
      default_model: local/<model-id>
      oneshot:
        plan: local/<planner-model-id>
        implement: local/<implementer-model-id>
        review: local/<reviewer-model-id>
```

See [Provider and model setup](provider-and-model-setup.md).

## Listing and resuming

`steiner oneshot --list` shows resumable runs, newest first:

```text
#    Run ID           Phase                Status             Lock         Updated            Task
```

A run is listed when its manifest is readable, its lock is absent or stale (no update for 15 minutes), and work remains: a phase is incomplete, the final report still has to be written, the closeout outcome is unknown, or you authorised one more closeout attempt. **Status** reads one of:

- `resume at <phase>`: a phase is incomplete.
- `finish report`: every phase is done and `final-report.json` still has to be written.
- `resolve closeout`: the closeout outcome is unknown and needs [manual resolution](#resolving-an-unknown-closeout).
- `retry closeout`: you authorised one closeout attempt, which the next resume runs.

`(stale lock)` is appended when a stale lock will be reclaimed. Runs held by a live process are not listed, and neither are runs with a recorded closeout result and a written report.

The **Phase** column shows the incomplete phase, or one of the finalization labels: `report` when the final report still has to be written, `resolve` when the closeout outcome needs manual resolution, and `closeout` when you authorised a retry.

`--resume <run-id>` continues from the first incomplete phase without re-running finished ones. When every phase is done, resume only finalizes: it writes the final report, and it runs closeout again only for a run you authorised with `--resolve <run-id> --retry`. An unknown closeout outcome is never retried automatically; resume returns an error naming the run and points at resolution instead.

### Resolving an unknown closeout

A run reaches this state when a closeout request was interrupted or failed after it may have reached the provider, so Steiner cannot tell whether a pull or merge request exists. A run recorded before Steiner tracked finalization progress counts the same way only when it holds no closeout result or a failed one; one that recorded a closeout outcome, such as a skipped closeout or a created request, counts as finished. Steiner never checks the provider for an existing request.

Check the provider first, then record the outcome:

- `steiner oneshot --resolve <run-id> --url <url>` records a pull or merge request you found, whether the outcome is unknown or you already authorised a retry. The URL must be `http` or `https` with a host.
- `steiner oneshot --resolve <run-id> --retry` authorises one more closeout attempt, for when you confirmed that no request exists. It applies only to an unknown outcome.

Resolution takes the same exclusive run lock as `--resume`, refuses a run that is unfinished or whose closeout outcome is already recorded, and never contacts the provider itself. If you already authorised a retry and then find the request, record it with `--url`: the URL supersedes the retry, and the run counts as complete without another closeout attempt. `final-report.json` in the worktree stays valid either way.

## Failures and interruptions

- A final report that cannot be persisted, an unknown closeout outcome, or a failed closeout call makes the command exit with an error. An unknown outcome stays unknown until you resolve it explicitly with `--resolve`; nothing retries it automatically.
- A failed phase is recorded in the manifest with a timestamp. Inspect the worktree, fix what you need, then resume.
- SIGINT stops the run; resume picks up at the interrupted phase.
- If a phase is interrupted while children are running, resume restarts the phase and does not recover their results. It lists the worktree of each `code` or `documentor` child that was still running so you can salvage uncommitted work.
- A resumed phase starts a new session. The earlier attempt's session stays on disk.
