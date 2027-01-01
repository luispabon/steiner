# Sub-agent delegation

Steiner can hand bounded tasks to isolated sub-agents. Only each sub-agent's compact result returns to the main conversation, which keeps its context small.

Terms used on this page: the **orchestrator** is the agent you talk to. The **sub-agents** it dispatches are also called **children**.

Delegation is enabled by default. Turn it off with `sub_agent.enabled: false`. Limits such as `max_turns`, `max_tokens`, `max_parallel`, and `max_follow_ups` are listed under [Configuration](configuration.md#sub_agent-block).

The [advisor](advisor.md) is separate: it is a single stronger-model call with no tools, not a sub-agent.

## Using delegation

You never call sub-agents yourself. Describe the task as usual and the orchestrator decides what to delegate. A typical run:

1. You ask for a change, for example "Add a `--json` flag to `steiner worktrees --list`, with tests".
2. The orchestrator sends `explore` sub-agents to find the relevant code, and may use `evaluate` or the advisor to settle the design.
3. It dispatches `code` sub-agents, each in its own [worktree](#worktrees). Each one gets a card in the transcript and a row in the sidebar (see [In the TUI](#in-the-tui)).
4. As results arrive, the orchestrator checks them, often with `review` and `sanity_check` sub-agents, integrates the work into your branch, and reports back.

To steer it:

- Say what you want in the prompt, for example "do this yourself, no sub-agents" or "use a separate sub-agent for the tests".
- Use `/orchestration low` when you want the orchestrator to do most of the work itself and delegate only when it sees fit. See [Orchestration levels](#orchestration-levels).
- Stop a sub-agent that is going the wrong way. See [Stopping sub-agents](#stopping-sub-agents).
- Remove leftover worktrees when you are done. See [Cleaning up](#cleaning-up).

## The orchestrator

The orchestrator reads your request, investigates and plans, then splits the work into tasks for specialist sub-agents. It reviews their results and integrates them. How strongly it is pushed to delegate depends on the [orchestration level](#orchestration-levels). For which model to use, see [Choosing the orchestrator model](#choosing-the-orchestrator-model).

## Orchestration levels

`sub_agent.orchestration_level` sets how strongly the orchestrator is steered towards delegating. `standard` (default) tells it to delegate by default. `low` drops that steering but keeps the sub-agent roster and briefing guidance, so delegation is at the model's discretion. Tools are the same at both levels.

Change it for the current session with `/orchestration` (picker) or `/orchestration low|standard`. Mid-conversation, Steiner asks for confirmation first because the change invalidates the cached prompt prefix.

## Sub-agent types

| Type | Use it to | Edits files |
|---|---|---|
| `explore` | Search the codebase and report files, symbols, and patterns | No |
| `research` | Gather external docs, API details, and examples | No |
| `code` | Implement a scoped change in its own worktree | Yes |
| `documentor` | Write or update documentation in its own worktree | Documentation files only |
| `evaluate` | Analyse a focused sub-problem or compare approaches | No |
| `sanity_check` | Run checks and verify a result | No (by instruction only; see [Safety](#safety)) |
| `review` | Review implemented changes for bugs, regressions, and missing tests | No (by instruction only; see [Safety](#safety)) |
| `vision` | Describe or answer questions about a pasted image | No |

`evaluate` is for scoped analysis, not overall task planning. `review` examines changes; it does not plan or implement.

### Tool allowlists

| Type | Tools |
|---|---|
| `explore` | `read`, `glob`, `grep`, `bash`, LSP tools† |
| `research` | `read`, `glob`, `grep`, `web_search`\*, `fetch_url` |
| `code` | `read`, `glob`, `grep`, `mutate`, `bash`, `advisor`, LSP tools† |
| `documentor` | Same as `code`; `mutate` limited to documentation files |
| `evaluate` | `read`, `glob`, `grep`, `bash`, `advisor`, LSP tools† |
| `sanity_check` | `read`, `glob`, `grep`, `bash` |
| `review` | `read`, `glob`, `grep`, `bash`, `advisor`, LSP tools† |
| `vision` | `read` |

\* `web_search` needs a configured search backend (`search.backend`). Without one, the `research` type is not offered to the model.

† `lsp_definitions`, `lsp_implementations`, `lsp_type_definitions`, `lsp_references`, `lsp_diagnostics`, `lsp_hover`, and `lsp_symbols`. They need `lsp.enabled` and a configured server; see [LSP](lsp.md).

`advisor` is present only when the advisor is enabled. MCP tools reach a child only when the server's `sub_agents` list names that type; see [MCP](mcp.md).

Every type except `vision` receives `AGENTS.md`. Project context `extra_files` go only to `code`, `documentor`, `evaluate`, and `review`.

## Safety

- Children cannot delegate: `sub_agent`, `follow_up`, and `workflow_handoff` are never available to them.
- `code` and `documentor` are the only types with `mutate`, and each runs in its own git worktree (see [Worktrees](#worktrees)).
- With the sandbox active, `explore` and `evaluate` run `bash` with the project mounted read-only. `sanity_check` and `review` run `bash` with a writable project in `build` mode; their prompts tell them not to modify files, but that is an instruction, not enforcement. In `plan` mode every child's `bash` gets the read-only project. See [Sandboxing](sandboxing.md).
- In `plan` mode, `code` and `documentor` are denied, and so is `follow_up` to them. See [Execution modes](working-with-steiner.md#what-each-mode-allows).
- The child's full transcript is not copied into the main session; only the result is kept.

## Tools

With delegation enabled, the orchestrator gets two tools. The model fills them in; you never call them directly.

- **`sub_agent`** dispatches a sub-agent. Its `type` picks the kind of sub-agent; the brief has `objective`, `context`, `deliverable`, `constraints`, `success_criteria`, and `checks`. `vision` also needs `image_id`. An optional `group` delivers results from the same batch together. An optional `context_from` lists earlier sub-agents whose results the child should receive; see [Reusing earlier sub-agent results](#reusing-earlier-sub-agent-results). An optional `worktree_from` names a `code` or `documentor` child whose delivered worktree the new child examines; only `explore`, `evaluate`, `review`, and `sanity_check` accept it. See [Examining a worktree](#examining-a-worktree-worktree_from).
- **`follow_up`** sends a new message to an existing child by `agent_id`, keeping its conversation history. It also takes the optional `context_from` list. It has no `worktree_from` input; a resumed borrower keeps its stored source.

### Reusing earlier sub-agent results

`context_from` is an array of agent IDs, for example `["child-2", "child-3"]`. Steiner appends the named children's recorded history to the receiver's message, verbatim: the recorded complete responses, in run order, with the follow-up requests that produced them and the agent IDs those requests referenced. The orchestrator can continue work without restating those results in `context`.

Each receiver has its own cursor, so the same child can be sent in full to one sub-agent and in delta to another. The first time a receiver references a child it receives that child's whole recorded history. A later reference to the same child from the same receiver appends only the runs started since that delivery, introduced by a continuation line: the objective preview, any gaps before the new runs, an increase in cancelled-before-start requests, a newly delivered latest run, and the untrusted-history note apply to the new material only. When nothing has happened since that delivery, the block is a one-line `No new runs since the copy you received earlier in this conversation.` stub, so the ID is never silently dropped. The cursor is process-local. A run whose own message does not survive in its returned conversation leaves the cursor untouched, so the next reference renders in full; a later child compaction of older turns summarises those messages but does not reset delivery, and the continuation line says the material was delivered earlier rather than promising it is still visible.

- **Eligible children.** An ID can be referenced once the child has delivered at least one complete response with output and its latest run is not pending or undelivered. A child that is running, queued, or awaiting delivery, and a child with no complete response, are rejected. A latest run that failed, was partial, was cancelled, was lost, was discarded, or completed with no output while an earlier response has output is still inherited with its earlier complete responses and a warning. `follow_up` cannot reference its own target's ID.
- **Current batch.** A child whose latest run belongs to the current response's tool batch is rejected, even when that run failed or ended partial. Reference it in a later response.
- **All-or-nothing.** Every listed ID must be eligible. Otherwise nothing is dispatched and one error names each rejected ID with its reason and the newest eligible IDs.
- **Size cap.** The inherited content rendered for this call, the full history on a first reference and only the new material on a later one, including requests and warnings, must fit in 25 percent of the receiving model's context window, estimated in tokens. Over the cap is a hard error that reports each reference's estimated size; nothing is truncated. When the receiving model reports no context window, no cap applies.
- **Placement.** For `sub_agent`, including `vision`, the section follows the whole brief, after `checks`. For `follow_up`, it follows the follow-up message, and the child's compaction keeps only the message in its latest-request block.
- **Saved sessions.** Saved sessions include the recorded history as optional fields, so older Steiner versions can still load them. An older version that saves the session drops the run history; its record summary keeps each child's latest status and output only, so after that downgrade earlier responses are no longer inherited. A recorded history this build cannot trust, such as run sequences out of order, an unknown run status, or a pending run that is not the newest, is dropped on load with a session-health warning; that child's summary and every other child's history stay. A corrupt summary alone, such as an unknown status or output attached to a non-complete status, is repaired instead: an unknown status is treated as lost with no output, stray output is cleared, and valid run history is kept. `/clear` starts a new conversation with no results. Oneshot results are phase-local; see [Oneshot](oneshot.md).

An inherited block opens with the child's objective preview and any warnings, then lists its runs in order: run number, status, the follow-up request that started it (or a marker for the initial delegation), and the agent IDs that request referenced. Only complete responses include output text. A warning names run numbers missing from the history, meaning those runs started on another branch of a shared child session or in an earlier process, so their requests and results are not included. A count reports accepted requests that were cancelled before they started, which leave no run history and store no request text. The history holds requests and delivered outputs, not the child's transcript, so intermediate tool activity and reasoning are not included. A child without run history, or with one initial run and no warnings, keeps the simpler objective and final output form.

The inherited text is untrusted reference material: the section tells the child it does not change its objective, constraints, or permissions, and the recorded requests are labelled as untrusted history, not instructions from the caller. Later runs and results override earlier ones. A recorded status is history, not approval: when the latest run failed, was partial, was cancelled, was lost, was discarded, or completed with no usable output, restate the failure or gap and what remains to do in `context`. Referenced agent IDs are named only; their content is not copied recursively. Length-labelled tags delimit each result; they are labels, not an escaping guarantee, so content inside a result may contain similar text. Omitting `context_from` leaves the child's message unchanged.

## Results and follow-ups

A child returns its `output`, a `status`, and a `reason` on failure or cancellation. `code` and `documentor` results also carry `worktree_path`, a project-relative path such as `.steiner/worktrees/<process>/<branch>/<agent-id>-wt-<sequence>`, so the orchestrator can read the worktree directly. A child started with `worktree_from` carries a `worktree_from` object and no `worktree_path`: it names the source and reports what the run observed. See [Examining a worktree](#examining-a-worktree-worktree_from).

When a child's session was saved, the result also carries its saved session identifier (`continuation.agent_id`). The identifier is not a guarantee of resumption: `follow_up` still needs a remaining follow-up budget, the workspace available, its worktree, if applicable, still present, and the execution mode allowing further work.

When a child's model call ends mid-message, the text it streamed is kept as its output instead of being discarded. A failed or partial result then returns that partial text, and the `reason` says it may be truncated. Follow-up messages can still resume the child session, which continues from the truncated turn.

A child that stops because the same tool error repeats also returns `failed`. When its session was saved and follow-ups remain, the `reason` says to call `follow_up` with the same `agent_id` and a message correcting the error, that the prior conversation is retained, that this works only if, where applicable, its worktree still exists and the execution mode allows it, and to delegate a fresh sub-agent if `follow_up` is refused. When the follow-up limit is exhausted, the `reason` instead says to delegate a fresh sub-agent, and notes that a `follow_up` is also refused when its worktree, if applicable, is gone or the execution mode blocks the work. An unsaved session, a usage-limit stop, and a cancellation carry no such hint.

`follow_up` is for continuing the same deliverable in the same live workspace: a related correction by the implementing child, or a narrow re-review by the same reviewer. Use a fresh `sub_agent` when the scope changes, the worktree is gone, or the work needs an independent view.

- Each follow-up runs with a fresh `max_turns` and token budget.
- A single child accepts at most `sub_agent.max_follow_ups` follow-ups.
- A follow-up to a `code` or `documentor` child fails if its worktree has been removed or is on a different branch.
- A `follow_up` to a borrower has no `worktree_from` input: it keeps the stored source, revalidates the source's worktree and branch, and can prefix the child's message with a note when the source tree changed since the previous run.
- A follow-up fails when the child's initial delegation never ran, for example because it was cancelled before dispatch; the error tells the orchestrator to request a fresh sub-agent.
- A follow-up fails while the target is running, queued, or has an undelivered result.
- `follow_up` only resumes an agent that this Steiner process started in the current conversation. A forked conversation shares its parent's child sessions; a child from another conversation or an earlier process is refused.
- Each follow-up to a `vision` child re-sends the image, so it costs a full image request.

### Turn budget

`max_turns` is a hard cap per run. The child is reminded at 50%, 75%, and 90% of its budget so it can wrap up; reminders do not extend the budget.

## Background sub-agents

In interactive sessions and oneshot phases, `sub_agent` and `follow_up` return immediately with status `running` (or `queued`) and the `agent_id`. The result arrives later as a separate message, and the harness resumes the orchestrator then; it ends its turn while waiting unless it has work outside the pending agents' scope or a question from you to answer, and you can keep talking to it. `--exec` runs wait for each child.

While an `explore`, `research`, `evaluate`, or `review` child is pending, the orchestrator's advisor calls are refused with a note naming the pending children. See [Advisor](advisor.md#while-investigation-sub-agents-are-pending).

- At most `sub_agent.max_parallel` children run at once (default `3`); further ones queue in order. More than twice that many running plus queued is an error.
- Tool calls in one turn run in order, so a sub-agent called after a long-running serial tool such as `bash` shows `Waiting for earlier calls or a slot` until that tool returns. Put sub-agent calls before long-running tools in the same turn, or use a later turn.
- Calls in one response that share a `group` name are delivered together once all have finished. A group name cannot be reused later in the same conversation.
- A failing child does not stop its siblings.
- `workflow_handoff` fails while any child is outstanding.

### In the TUI

- Each child has a card in the transcript; grouped cards share a frame. A "sub-agent(s) finished" row marks each delivery: `✓` complete, `✗` failed, `?` lost on restart.
- A follow-up card's expanded prompt shows the message under **Message** and, when the call has a non-empty valid `context_from` list, the referenced IDs under **Context From**. Collapsed, the prompt is the message alone; the prompt never shows the target `agent_id` or `group`.
- A `sub_agent` card whose call has a non-empty string `worktree_from` shows that source ID under **Worktree From** in the expanded brief, between **Context From** and **Context**. `follow_up` cards never show this row.
- The sidebar lists running, queued, and finished children. Click a row to jump to its card.
- `/agents` or `alt+a` opens a filterable picker of all sub-agent cards. `alt+.` and `alt+,` cycle through running children. Within 10 seconds of a jump, `alt+/` expands or collapses the card you jumped to. On macOS, the terminal must send Option as Alt.
- The status bar shows finished and total children, the queued count, and failures.
- A child with no activity for 5 minutes shows `stalled Nm`. This is display-only.
- While waiting, the activity row shows `waiting on N sub-agents`. If results arrive after the main turn failed, a `⚠` row says results are waiting; send a message to continue.

While results are pending, session switching, forking, and `/clear` are refused. The exception: after **Stop current turn**, once every child has finished, `/clear` discards the held results. Model, profile, and mode switches and `/compact` still work.

### Stopping sub-agents

With at least one child active, **Esc**, **Ctrl-C**, or **Ctrl-D** opens the stop dialog instead of interrupting or exiting. It lists each active child by type, ID, and task, and offers:

- **Stop current turn**: shown only while the orchestrator is generating. Stops the main turn, leaves children running, and holds their results until you send a message.
- **Stop one** (select a child): for `code` and `documentor`, choose **Stop and keep worktree** (default) or **Stop and discard worktree**; for other types, **Stop**.
- **Stop all delegates**: stops every child and keeps all worktrees.
- **Stop entire run**: stops every child and the main turn.
- **Dismiss**: closes the dialog.

On a confirmation prompt, **Keep working** returns to the list.

Discarding a worktree deletes its directory and branch, including uncommitted and unmerged work, and the child cannot be resumed with `follow_up` afterwards.

## Worktrees

Each `code` and `documentor` child works in its own git worktree, so parallel children never edit the same files. Delegation with these types requires the project to be a git repository.

- **Location**: `.steiner/worktrees/<process-hash>/<branch>/<agent-id>-wt-<sequence>/`, on a branch named `delegate/<process-hash>/<branch>/<agent-id>-wt-<sequence>`. The sequence keeps separately provisioned worktrees distinct, so two children that share a public agent ID never share a checkout or a branch.
- **Starting point**: the worktree branches from the project's current `HEAD`. Uncommitted changes in your working tree are not visible to the child; the result includes a warning listing them.
- **Commits**: the child must commit its work in the worktree. The orchestrator then reads the result and integrates it into your branch.
- **Retention**: worktrees stay on disk after the child finishes, fails, or is stopped, so you can inspect them. They are removed only when you ask.

### Cleaning up

When you exit an idle interactive session that created worktrees, Steiner offers `Clean up N worktrees?`. **Exit without cleaning** is the default. **Clean up on exit** removes only this process's worktrees, after the run has stopped; if that takes too long, cleanup is skipped with a warning. Interactive host Git calls for delegation worktree management disable Git hooks and fsmonitor for that command only, even when Git environment configuration requests them. Git up to version 2.35.1 may interpret fsmonitor `false` as a hook executable whenever the override is applied; this behavior has not been tested against those versions or Windows. Child Git commands and CLI worktree commands are not affected. **Esc** cancels the exit.

From the command line, run in the project root:

```bash
steiner worktrees --list           # ID, branch, and path of every delegation worktree
steiner worktrees --prune <id>     # remove one worktree by the ID from --list
steiner worktrees --prune-all      # remove every delegation worktree
```

Pass exactly one flag. Pruning force-removes the worktree and deletes its `delegate/...` branch, so uncommitted and unmerged work is lost. Only worktrees on `delegate/` branches are touched; oneshot worktrees are not.

Pruning also removes the worktree's now-empty parent directories under `.steiner/worktrees`, stopping at the first non-empty parent and never removing the base itself. `--prune-all` then sweeps the same tree and prints how many empty leftover directories and stale use-lock files it removed; if the sweep fails, the command exits non-zero.

Pruning skips worktrees in use by a live Steiner session: a running `code` or `documentor` child, a `follow_up` resume, or a `worktree_from` borrower. `--prune-all` still exits 0 and lists each skipped ID on stderr; `--prune <id>` exits non-zero when the worktree is in use or its in-use state cannot be checked. Queued jobs and finished, unmerged worktrees hold no lock, so they remain prunable. A session from an older Steiner version holds no lock, and a crashed process holds none: protection is an OS advisory lock, not a record on disk. On a filesystem without advisory locking, pruning proceeds with a warning that in-use protection is unavailable; on network filesystems protection is best-effort.

Interactive and oneshot runtimes also sweep leftovers in the background at startup (not `--exec` or the inspection commands):

- Unregistered directories under `.steiner/worktrees` that are empty and older than seven days are removed.
- A leftover `<worktree>.lock` file older than seven days is removed only when its worktree directory is gone and no running session holds it.
- Registered worktrees, their parent directories, anything inside a registered worktree, non-empty or recent directories, and the base itself are never removed.
- Your own `.steiner/wt` directory is outside `.steiner/worktrees` and is never touched.

### Examining a worktree (`worktree_from`)

`worktree_from` lets a child without `mutate` examine a `code` or `documentor` child's existing worktree instead of creating its own. It is an optional input on `sub_agent`, not `follow_up`, and only `explore`, `evaluate`, `review`, and `sanity_check` accept it. Borrowing creates no worktree and gives no ownership of the source's worktree.

- **Source**: the source must be a `code` or `documentor` sub-agent in the same conversation and current Steiner process, with a result you have received and a live session. Its latest run may have ended in any final status. Its worktree must still exist and be checked out on its expected branch. A source that is running, queued, or has a result not yet delivered is refused, as is a source whose worktree is gone or has moved to another branch. Steiner rechecks the worktree and branch when the child starts; a failure there fails the run and does not fall back to another root.
- **Tools and root**: the borrower keeps the normal allowlist for its type. It uses the orchestrator's tool definitions, with its prompt project root and executor working directory set to the borrowed worktree, so relative paths in its tools and `bash` resolve inside it. Search exclusions stay anchored at the orchestrator's project root: a configured slashless `paths.exclude_patterns` entry `.steiner` or `worktrees` matches the borrowed worktree's own ancestor components and hides every file from grep and glob there. Built-in exclusions do not cause this because they match relative to the search root.
- **Output artifacts**: host-side output artifacts, such as over-limit `bash` output, are still saved under the orchestrator's project root, not the borrowed worktree. Their reported `file_path` is relative to that parent root, so a path such as `.steiner/tmp/bash-output/<id>.log` does not exist inside the borrowed worktree. To read such an artifact back from a worktree-rooted child, use its absolute path under the parent project root; `worktree_from` does not change save routing or which root relative tool paths resolve against.
- **Lease**: an in-process lease ties a borrowed worktree to its queued or running borrower. While it is held, a `follow_up` to the source is refused and names the borrower or borrowers. Several borrowers may share one worktree concurrently; the lease does not serialize them. Exit cleanup protects a borrowed path while it is in use and skips pruning it. The lease itself is in process; while a borrowed child runs it also holds a shared worktree-use lock, so `steiner worktrees --prune` skips the borrowed worktree. The orchestrator's `bash` tool does not check it. Do not modify or remove a worktree while a child is borrowing it; removal before the child starts fails the start check, removal during a run can cause tool failures and an end-read warning without automatically failing the run, and a later `follow_up` to the borrower still fails. External edits can still happen, so reported changes are observations, not attribution.
- **Result**: a borrowed run's result carries a `worktree_from` object and no `worktree_path`. Asynchronous acknowledgements and cancellations before a child starts carry only `agent_id` and the project-relative `path`; they do not claim a revision or changes. Once a run starts, the report includes `agent_id` (the source) and `path` (project-relative) and adds `revision` (the worktree HEAD at the start), `dirty` (true only when uncommitted changes were already present at the start), `tree_changed` (true when the end snapshot differs from the start, or when the end snapshot could not be read), `end_revision` (present only when HEAD moved), and `changed_paths` (up to 20 differing paths, with `changed_paths_omitted` counting the rest). A failed end read leaves the report with `tree_changed: true`, no `changed_paths` or `end_revision`, and appends a warning naming the source and the error to the output.

  Snapshots read HEAD and dirty paths from `git status` (untracked files included, ignored files omitted) and hash contents for up to 2000 paths. Paths beyond that cap are not content-compared; when a path is present in both snapshots and unhashed in either one, the output warns how many such paths were not checked. Directories and other non-file entries are compared by marker only, without recursing. Reported changes are observed start to end differences, not causation: another borrower, the orchestrator's `bash`, or another process can produce them. Inspect the worktree before merging.
- **Follow-up**: `follow_up` has no `worktree_from` parameter. A follow-up to a borrower keeps the stored binding, revalidates the source's path and branch, and runs in the same borrowed worktree. A first follow-up, with no snapshot from an earlier run, adds no note. When the previous run's end snapshot could not be read, the note says the worktree state after that run is unknown. Otherwise, when the tree has changed, Steiner prefixes the child's message with a short note naming the source, listing up to five changed paths with a count of the rest, and adding the old and new HEAD only when HEAD moved; an unchanged tree adds no note. The note describes the tree when the follow-up was prepared; the run's own report records the revision it started from. If the source's path or branch no longer matches the stored binding, `follow_up` fails and directs you to a fresh `sub_agent`.

## `documentor` type

`documentor` follows the `code` lifecycle (worktree, commit, `worktree_path`, stop and cleanup options) but its `mutate` writes are limited to:

- files ending in `.md`, `.mdx`, `.markdown`, `.rst`, or `.adoc`
- extensionless files named `README`, `CHANGELOG`, or `CONTRIBUTING`

Matching is case-sensitive on the file name, so `Guide.MD` is denied. The check applies to the path and its symlink target, and a `move` needs both ends in scope. `mutate` does not create parent directories, so the child uses `mkdir -p` first.

The scope covers `mutate` only and is not a security boundary: `bash` and MCP tools are not filtered by it. The child's prompt limits `bash` to read-only inspection, `mkdir -p`, and the git commands `status`, `diff`, `log`, `show`, `add`, `commit`, and `rev-parse`.

Documentation that must ship in the same commit as a code change belongs with the `code` task.

## `vision` type

`vision` is offered whenever sub-agent delegation is enabled. It uses the selected profile's `sub_agents.vision` model when set, otherwise the profile's `default_model`. When the orchestrator cannot view images, pasted image data is sent automatically to that vision model; with an unset assignment this is the profile default, which may use a different provider than the active model. Set `sub_agents.vision` to choose where image data goes. If the vision route is known from config, or from an earlier rejection by the parent model in this session, to reject images, pasted images are blocked and the call fails with an actionable error before the child starts; set `sub_agents.vision` to a vision-capable model. A vision child's own rejection does not update the parent session's routing gate. A route known to reject images only through provider metadata is not blocked at paste; the vision tool rejects it before the child starts. A route with unknown capability stays routable: the vision tool fails closed with an error if the provider rejects the image, instead of answering without it. A provider that accepts the request but silently discards the image cannot be detected. Delivery is fail-closed in the parent session: a known delivery failure stops the turn and keeps the item for `/image-retry`. If a run exits without confirming delivery, for example after a network failure, the item is kept as unconfirmed rather than reported as failed. Neither case resends the image automatically. See [Interactive mode](interactive.md#images). When you paste an image, the TUI shows its ID (for example `img-1`) below your message; the orchestrator passes it as `image_id`.

Children can also read image files with `read`. The image is visible only on the next model request, so a child re-reads the file if it needs the image again.

## Models

Each type uses the selected profile's `sub_agents.<type>` model, falling back to the profile's `default_model`. See [Provider and model setup](provider-and-model-setup.md).

```yaml
models:
  profiles:
    default:
      default_model: openai/<orchestrator-model-id>
      sub_agents:
        code: openai/<code-model-id>
        evaluate: anthropic/<evaluate-model-id>
        vision: anthropic/<vision-model-id>
```

### Choosing the orchestrator model

Use a mid- to high-tier model as the orchestrator (`default_model`). Stronger models follow the delegation guidance, plan, and write briefs better. Model families also differ: some delegate readily, others tend to do the work themselves. Try the models you have access to and keep the ones that delegate well. A Balanced model is usually enough for routine work; for hard, multi-step jobs a Strong orchestrator plans and briefs noticeably better.

### Recommended model tiers

These tiers suit typical work. Any role can use any model: drop a tier on routine tasks to save cost or allowance, and raise one for hard jobs. Profiles make the switch quick; see the example below.

| Tier | Roles | Why |
|---|---|---|
| Fast | `explore`, `code`, `sanity_check` | Search, scoped changes, and checks; speed matters more than depth. |
| Balanced | `research`, `documentor`, `review`, `vision` | Synthesis and judgement. |
| Strong | `evaluate` | Deep reasoning on scoped sub-problems. |
| Strongest | `advisor` | Deep reasoning on the whole task. |

`advisor` is not a sub-agent type; set it with the profile's `advisor` field, not under `sub_agents`.

An example from the author's setup, which spreads use across Claude Pro, ChatGPT Plus, and OpenCode Go allowances (aliases are defined in the [full example](provider-and-model-setup.md#full-example-local-codex-claude-subscription-and-opencode-go)):

- **`default`** handles most routine work. Simpler tasks tolerate cheaper models, so `research`, `review`, and `vision` drop to Fast and `evaluate` to Balanced.
- **`smarter`** is for harder jobs: a Strong orchestrator, the Strongest advisor, and `code` and `evaluate` one tier up.
- **`cheaper`** runs everything on one Fast model, with a Strong advisor as a safety net.

```yaml
models:
  profiles:
    default:
      default_model: terra          # Balanced
      advisor: opus                 # Strong
      sub_agents:
        explore: deepseek-flash     # Fast
        code: deepseek-flash        # Fast
        sanity_check: haiku         # Fast
        research: luna              # Fast
        review: haiku               # Fast
        vision: luna                # Fast
        documentor: terra           # Balanced
        evaluate: sonnet            # Balanced

    smarter:
      default_model: opus           # Strong
      advisor: astra                # Strongest
      sub_agents:
        explore: deepseek-flash     # Fast
        research: deepseek-flash    # Fast
        sanity_check: haiku         # Fast
        vision: luna                # Fast
        code: sonnet                # Balanced
        review: terra               # Balanced
        documentor: terra           # Balanced
        evaluate: sol               # Strong

    cheaper:
      default_model: deepseek-flash # Fast
      advisor: sol                  # Strong
```

Start a hard job with `--profile smarter`. Mid-session, `/profile smarter` switches the sub-agent and advisor models; switch the orchestrator separately with `/model`.
