# Sub-agent delegation internals

User guide: [Sub-agent delegation](../user/sub-agent-delegation.md).

## Call sequence

1. `cliRunner.run` (`cmd/steiner/runner.go`) calls `delegation.BuildDelegateRegistry` (`internal/delegation/registry.go`), which registers `sub_agent`, `follow_up`, and the advisor tool.
2. A `sub_agent` call with `type: vision` goes to `newVisionHandler` (`vision_tool.go`). Other types go to `newSpecializedHandler` (`specialized_tools.go`). `follow_up` goes to `runFollowUp` (`follow_up.go`).
3. `newSpecializedHandler` (`specialized_tools.go`) and `newVisionHandler` (`vision_tool.go`) install a `Prepare` hook. For a worktree-isolated type (`UsesWorktree` in `agent_type.go`: `code` and `documentor`), the hook provisions the worktree (`provisionCodePlan`, `specialized_worktree.go`). Every hook then builds the child `agent.RunRequest` through `BuildChildRun` (`bootstrap.go`). `follow_up` has no `Prepare` hook.
4. `superviseDelegate` (`specialized_execute.go`) hands the job to the `Supervisor`, which calls `Spawn` in async mode or `SpawnAndWait` otherwise. Specialized, vision, and `follow_up` calls all reach it. In `Supervisor.execute` (`supervisor.go`), the supervisor runs `Prepare` and then registers the child with `ActiveController`. Jobs without `Prepare` (`follow_up`) register in `startQueuedLocked` (`supervisor_queue.go`) when they start.
5. The supervised job runs `SpawnDelegate` (`task.go`), which returns a `tool.ExecutionResult` with retention metadata.
6. Session persistence, unregistration, and cleanup follow.

`follow_up` resumes the child session stored in `SessionStore` (`internal/delegation/session.go`). `validateFollowUp` (`follow_up.go`) refuses a session whose `ChildSession.Conversation` is empty: the initial delegation was cancelled before it dispatched, so there is nothing to resume and the error points at a fresh `sub_agent`. A follow-up's turn-stamp baseline is `Spec.PriorTurnCount`, set from the replay-safe source conversation; results attribute output and activity only to messages stamped after that baseline.

## Host Git policy

`HostGitOptions` (`worktree_git.go`) carries the complete environment and an optional command-local policy. The interactive runner sets `DisableHooksAndFSMonitor`; the shared host Git command constructor applies `-c core.hooksPath=<os.DevNull> -c core.fsmonitor=false` to delegation worktree-management Git calls. Git versions up to 2.35.1 may interpret `false` as a hook executable when the override is applied. This behavior has not been tested against those versions or Windows; the override remains to disable fsmonitor against hostile configuration, and affected older versions may attempt to run `false`. The settings win over `GIT_CONFIG_PARAMETERS` without replacing the environment, including `GIT_COMMON_DIR` and unrelated Git settings. The zero value preserves existing behavior. Interactive cleanup discovery and pruning use the same policy, including ownership rechecks and branch deletion. It does not cover child Git commands, standalone `steiner worktrees` CLI commands, or oneshot phase runs.

## Tool registration

- The `sub_agent` schema in `specialized_tools.go` requires `type` and six brief fields: `objective`, `context`, `deliverable`, `constraints`, `success_criteria`, and `checks`. `follow_up` requires `agent_id` and `message`. Both tools take an optional `context_from` array of agent ID strings; `contextFromSchema` builds that one property for both schemas.
- `research` is omitted when `deps.Searcher` is nil (`registry.go`). `vision` is omitted when `Models.Effective.SubAgents["vision"]` is empty or `ImageStore` is nil, and it requires `image_id`.
- Per-type allowlists are in `agent_type.go` (`agentAllowlists`). `documentor` clones `codeAgentAllowlist`, so its narrower write surface is enforced by `documentorWriteScope`, not by a shorter tool list. `mergedAllowedTools` (`specialized_tools.go`) sorts and dedupes the allowed tool names.

## Write scope

- `tool.WriteScope` (`internal/tool/write_scope.go`) matches writable files by final component: exact extension (leading dot included) or exact basename. Matching is case-sensitive and directory components never grant eligibility.
- `Executor.WithWriteScope` (`internal/tool/executor.go`) attaches a scope to a child executor. `runPipeline` (`internal/tool/execution_pipeline.go`) applies it to the effective policy after plan-mode restrictions, so both limits hold. `PathPolicy.ensureWriteScopeAllowed` (`internal/tool/policy.go`) checks root containment and the name rules against both the lexical path and its symlink-resolved form, denies an existing directory whose name matches, and fails closed when the policy has no root.
- `mutate` resolves both `move` endpoints through the policy (`planMove`, `internal/tool/builtin/mutate_ops.go`), so a move inside the scope cannot escape it.
- `agentWriteScope` (`internal/delegation/agent_type.go`) returns `documentorWriteScope` for `AgentTypeDocumentor`. `buildChildRunRequest` (`bootstrap.go`) installs it on the child executor, so the initial run, follow-ups, and commit remediation reuse the same restriction.
- The restriction covers `mutate` paths only. `bash`, MCP tools, and other tools that write through their own mechanisms are outside it; worktrees share git metadata with the parent repository, and hardlinks or races can bypass name checks. The user-facing rules and limits are in [Sub-agent delegation](../user/sub-agent-delegation.md#documentor-type).

## Supervisor and active controller

`Supervisor` (`internal/delegation/supervisor.go`) owns child jobs. `cmd/steiner/runtime_build.go` builds it with `NewSupervisor` and builds the `ActiveController` with `NewActiveController`. `MaxParallel` comes from `cfg.SubAgent.MaxParallel`, with a floor of 1.

- **Caps.** At most `MaxParallel` children run at once. Others wait in the queue. Running plus queued children are capped at `2 * MaxParallel`. Beyond that, `Spawn` and `SpawnAndWait` return `ErrOutstandingCap` (`supervisor_queue.go`).
- **Context.** Children run on `context.WithoutCancel(handlerCtx)` (`supervisor_queue.go`). Cancellation reaches them only through the supervisor's cancel methods.
- **Cancellation.** `CancelAgent` and `CancelAll` (`supervisor.go`) take a `CancelCause` (`cancel_cause.go`). The interactive canceller passes `CancelCauseUser` (`cmd/steiner/interactive_session.go`). Phase shutdown passes `CancelCauseSystem` (`cmd/steiner/phase_driver.go`). A queued job cancelled before it starts gets its result from `OnCancelledBeforeStart`. A run starts when the supervisor dequeues the job in `startQueuedLocked` (`supervisor_queue.go`), which allocates its run sequence and history entry before `Execute` runs, so a cancel that arrives before the runner is dispatched closes that started run instead of counting as a cancellation before start.
- **Shutdown.** `Shutdown` (`supervisor_shutdown.go`) rejects new spawns with `ErrSupervisorClosed`, cancels children, and waits up to the shorter of the caller's context and `JoinTimeout` (10 seconds by default, `supervisor.go`). Jobs still unresolved get `ErrSupervisorClosed` results.

`ActiveController` (`internal/delegation/active.go`) tracks live children by agent ID. `RegisterWithCancel` stores each child's cancel function, agent type, and worktree, and returns `ErrAgentAlreadyActive` for a duplicate ID. The child's context is created in `Supervisor.enqueue` (`context.WithCancel(context.WithoutCancel(handlerCtx))`). `CancelAgentWithDiscard` cancels one child.

## Async path

`AsyncSubAgents` is fixed for a session. `newDelegateDeps` (`cmd/steiner/runner.go`) sets it from `asyncSubAgents()` (`cmd/steiner/runner_run.go`), which is true for every run mode except `exec`. In `exec`, calls block until the child finishes.

In async mode, `superviseDelegate` returns an `AckResult` (`ack.go`) with status `running` or `queued` and the agent ID needed for `follow_up`.

The harness also backstops the wait. `(*turnProgressor).applyLookupStreakNudge` (`lookup_streak_nudge.go`) counts consecutive lookup tool results (`read`, `grep`, `glob`, `lsp_*`) and, on the third, appends a fixed note to the tool result when `RunRequest.PendingSubAgents` reports a running or queued child. The note is added once per streak; any non-lookup or delegation call, and every mid-run delivery in `Runner.Run`, restarts the count. It is inserted as a `harness_note` field inside a JSON object result, so JSON consumers keep parsing the result, and as a trailing line for any other content. The note is written into the persisted tool message, so the live `tool_call_finished` event keeps the tool's own output while session replay re-emits the persisted content and shows the note in replayed tool output.

The conversation driver (`internal/agent/conversation_driver.go`) calls `Supervisor.MarkDelivered` (`supervisor_async.go`) on delivery and coalesces completions within `completionCoalesceWindow` (five seconds, `internal/agent/conversation_driver_policy.go`). Deliveries emit `output.SubAgentsDeliveredEvent`. `output.SubAgentResultsUnansweredEvent` is emitted from `internal/interactive/unanswered_results.go`. The boundary scan skips `Message.Incomplete` assistants, so an interrupted partial response does not count as an answer; the warning then says the response was interrupted before the results were handled.

- **Ledger.** `Supervisor.Ledger()` lists outstanding children, and `IsPending` reports whether one is still outstanding (`supervisor_async.go`). Sessions persist the ledger as `SubAgentLedger` (`internal/agent/sub_agent_types.go`, `internal/session/session.go`) and group state as `DelegationGroups` (`internal/agent/delegation_groups.go`, `internal/session/session.go`).
- **Groups.** `jobGroup` (`supervisor_groups.go`) holds one label's members within a tool batch. `sealBatch` seals the batch's groups. `releaseGroupLocked` holds completions until a group is sealed and every member has a final result, then posts them together, ordered by `Seq`.
- **follow_up admission.** `follow_up` is rejected at `FollowUpCount >= SubAgent.MaxFollowUps`, while the agent is still pending in async sessions (`Supervisor.IsPending`), and when the conversation scope holds no output record for the agent with this supervisor's origin (`Supervisor.ownsAgent`, `supervisor_outputs.go`); `validateFollowUp` (`follow_up.go`) reports the last case as `errFollowUpNoSession`. A fork or a new driver seeds its scope from the copied ledger, so the records keep the process origin and stay resumable.
- **Advisor guard.** The top-level advisor is refused while an `explore`, `research`, `evaluate`, or `review` child is pending. `advisorPendingInvestigations` (`registry.go`) reads `Supervisor.Pending` and keeps entries whose type satisfies `BlocksAdvisor` (`agent_type.go`). Child advisors stay unguarded. The handler side is described in [Advisor sub-agent internals](advisor.md#pending-investigations).

### Clearing held results

`Supervisor.ClearFinishedSubAgents(scope)` (`supervisor_async.go`) atomically discards unacknowledged finished results for one scope. It runs under `Supervisor.mu` and is all-or-nothing: every unacknowledged job must match `scope` exactly, already hold a completion, and have reached `phaseDone`. Otherwise it changes nothing and returns the outstanding count, leaving the completions and groups available for delivery. An empty scope matches jobs enqueued without a group scope; it is not a wildcard.

On success it acknowledges and prunes each job, removes it from its `jobGroup` (`discardGroupMemberLocked`, `supervisor_groups.go`), and deletes any group left empty, so a later `SealGroupBatch` cannot post the discarded members. It does not post to the completion sink itself, and a later `MarkDelivered` finds the jobs already acknowledged, so it cannot publish what a clear dropped. Every discarded job closes its pending run history entry as `discarded` whether a group held the completion or it was already routed to a sink that may still deliver it; a never-started cancellation has no run entry, so its record mirror takes the terminal status instead of staying pending. The discarded jobs also leave `Supervisor.Ledger()`, so the old driver's retire save (`writeLineageAs`, `internal/interactive/driver_host.go`) omits them from the replaced session's `SubAgentLedger`. `/clear` calls this only when the live driver is waiting with completions held and every outstanding result is finished in that driver's group scope; `/new`, session switching, and forking still refuse every pending result through `pendingRefusalLocked` (`internal/interactive/persistence.go`).

## Output records

`Supervisor` keeps one output record per accepted child on the conversation-scoped delegation state (`delegationGroupScope.outputs`, `supervisor_group_scopes.go`). Records are keyed by agent ID, so a scope key alone selects them, and they are dropped when the scope is deleted; hosts snapshot before releasing a scope. Every read and write happens under `Supervisor.mu`.

- **Origin.** `NewSupervisor` (`supervisor.go`) sets `Supervisor.origin` from `crypto/rand.Text()`, one token per supervisor process, and every accepted record carries it.
- **Accept.** `enqueue` (`supervisor_queue.go`) writes a `pending` mirror record (`agent.SubAgentOutputPending`, `internal/agent/sub_agent_outputs.go`) with the agent ID, type, objective, and producing batch ID. A rejected enqueue writes nothing. A `follow_up` re-enqueue starts a fresh mirror record and keeps the earlier record's `Runs` history and `CancelledBeforeStart` count (`recordAcceptedLocked`); pending entries in that carried history become `agent.SubAgentOutputDiscarded` because their run generation can no longer publish. Jobs without a group scope record nothing; blocking runs are recorded because they enqueue too.
- **Run history.** `startOutputRunLocked` appends one `agent.SubAgentRun` when a queued job is dequeued for execution (`startQueuedLocked`, `supervisor_queue.go`). `ChildJob.StartRun` calls `SessionStore.StartRun` (`session.go`), which increments `ChildSession.RunSeq` under the store lock. Sequences are independent of the follow-up count, so runs of a session shared by live forks get distinct numbers and a gap marks a run that started on another branch. A job without a stored session, which is an initial delegation, continues the record's own numbering, starting at 1 when it has none. The entry stores the exact `ChildJob.Message` and `ContextFrom` taken from `Spec.RunMessage` and `Spec.RunContextFrom`; an initial delegation has no message. Status is `pending` until the parent receives the run's result. Only a delivered `complete` result stores output, so the history never holds text the parent did not get. The history stores requests and delivered outputs, not transcript messages, so intermediate tool activity and reasoning are not included. Starting a run takes the session store lock while `Supervisor.mu` is held; session store methods never call the supervisor.
- **Complete.** `completeLocked` (`supervisor_async.go`) stores `ProjectToolResult().Output` for a complete result, the same provider-facing text the parent receives. The mirror stays pending until publication.
- **Publish.** `MarkDelivered` (`supervisor_async.go`) publishes each completion the parent has consumed unless a group still holds it, and `SpawnAndWait` (`supervisor.go`) publishes when a blocking run returns with a completion, through the shared `settleBlockingLocked` tail. Publication sets the completion status and, for a complete result, the stored output, and closes the matching run entry with the same status and output (`publishRun`). Group-held results stay pending until delivered, and `ClearFinishedSubAgents` never publishes. A clear that drops a held or posted completion marks its started run `discarded` (`discardClearedOutputLocked`); `discarded` appears only in run history, never as a mirror status. Each accepted record carries a run generation (`Supervisor.outputRunSeq`, `jobState.outputRun`, `delegationGroupScope.outputRuns`): only the latest accepted run may publish, clearing a run does not revoke it, so a cleared blocking state still publishes when its waiter returns, but a newer accepted run supersedes it and a seeded scope drops every pending generation.
- **Cancelled before start.** `recordCancelledBeforeStartLocked` records an accepted run cancelled while still queued, from `finishCancelled` (`supervisor.go`). It started nothing, so it adds no run entry and stores no message text: the mirror remains pending until delivery or clear, and `CancelledBeforeStart` aggregates the occurrences as a count.
- **Seed and snapshot.** `SeedSubAgentOutputs` replaces a scope's records with a persisted ledger and raises the agent ID counter to `max(LastAgentSeq, highest record sequence)`; the counter never moves backwards. It is meant for a newly opened scope before any job is accepted, and it resets the scope's run generations; a seeded `pending` record becomes the lost completion status with no output, and every seeded `pending` run entry becomes `lost` with no output, because the supervising process is gone, while run history and `CancelledBeforeStart` are otherwise kept. `SnapshotSubAgentOutputs` returns a versioned ledger sorted by agent sequence, unparsable IDs last by string, with deep copies of every record (`SubAgentOutput.Clone`), and reports `ok=false` for a scope that is unknown or already deleted.
- **Host persistence.** `internal/interactive` mirrors the ledger in `Session.subAgentOutputs`: a new driver seeds its scope through `Dependencies.SeedSubAgentOutputs` before any job is accepted and reads the live scope back through `Dependencies.SnapshotSubAgentOutputs` on each save, so a resumed or rotated session keeps recording. The snapshot callback only touches the supervisor, never the driver or the session lock. A driver swap snapshots the old scope before its successor opens, and a save after that scope is released falls back to the driver's last successful snapshot. Records persist as `session.Session.SubAgentOutputs`, with the key absent when there are none. `Runs` and `CancelledBeforeStart` are optional JSON fields of ledger version 1, so a session written by this build stays loadable by older builds; an older build that saves it drops them, and the retained mirror keeps each child's latest status and output. `/fork` copies them through `session.Fork`, `/clear` drops them, and `resolveSubAgentOutputs` drops the records of an unknown ledger version with a session-health warning while rebuilding the agent ID floor from structured fields. For a version 1 ledger it validates each record before seeding (`sanitizeSubAgentOutputLedger`, `sub_agent_outputs.go`), treating malformed run history and a corrupt summary mirror as separate defects. Run sequences must be nonzero and strictly increasing, run statuses must be ones this build writes, output is allowed only on a complete run, `pending` is legal only on the newest run, and `CancelledBeforeStart` cannot be negative. A record that fails keeps its mirror and metadata but loses `Runs` and `CancelledBeforeStart`; when it had no runs the warning says history metadata rather than run history was dropped. A corrupt mirror is normalized conservatively so it cannot enable inheritance: an unknown status becomes `lost` with its output cleared, and output on any other non-complete status is cleared, so a record without runs is not inheritable from it. A mirror repair never discards valid run history, every other record loads unchanged, and one session-health warning names each repair. Mirror status is not compared against the latest run status because designed lifecycle states diverge, such as a pending mirror over a discarded run or a never-started cancellation publishing a terminal mirror. Records from a ledger version 1 without `Runs` fall back to the mirror status and output; a sound one loads unchanged.

Completions still reach the sink through `postList.deliver()` after the supervisor unlock, so supervisor code never calls the conversation driver while holding `Supervisor.mu`.

## Inherited results (`context_from`)

`context_from` lets the orchestrator pass earlier sub-agent results to a child without restating them. Everything below is in `internal/delegation/inherited_context.go` unless named otherwise.

- **Parsing.** `parseContextFrom` treats an absent, null, or empty array as no references. A non-array value, a non-string element, or a blank ID is a model-guidance shape error. IDs are trimmed.
- **Classification.** `Supervisor.resolveOutputs` (`supervisor_outputs.go`) reads one conversation scope under `s.mu` and applies the first matching check to each ID in listed order: duplicate, self, unacked (a job in this scope whose completion the parent has not received), unknown, pending, same batch, not complete, empty output. `outputRecordStatus` takes the status of the newest started run, or the mirror for a record without history. A record resolves when `outputRecordInheritable` finds any delivered `complete` run with output, so a later `failed`, `partial`, `cancelled`, `lost`, `discarded`, or empty run does not revoke earlier complete responses. A `pending` latest run rejects the record. Same batch compares the record's `BatchID`, which mirrors the latest accepted run, so even a failed same-batch run rejects. A record without any delivered complete output rejects as `emptyOutput` when its latest run is complete and as `notComplete` with the latest status otherwise. Resolution returns deep copies (`SubAgentOutput.Clone`).
- **Eligible list.** `eligibleOutputs` mirrors classification for error guidance: results with a delivered complete response, newest first, capped at `maxEligibleResults` (20), excluding the caller's own record, an unacknowledged job in the scope, a pending latest run, and a same-batch record. Records without a parsed sequence sort oldest, so the cap drops them before any parsed result.
- **All-or-nothing.** `prepareInheritedContext` rejects the whole call when any reference fails, with one model-guidance error listing each failure in listed order and the eligible IDs. Without a supervisor or with an empty group scope, every ID resolves as unknown.
- **Rendering.** `renderInheritedBlocks` renders one `<steiner-inherited-result agent_id type bytes>` block per result in listed order, and `inheritedSection` wraps them with the header and provenance notice. `renderInheritedBlock` delegates its inner text to `inheritedBlockInner`. A record without `Runs`, or with one initial run, no referenced IDs, and no warnings, renders the whitespace-collapsed 200-character objective preview and the final output, the form used before history existed. Every other record renders the objective preview, the warnings from `inheritedRunNotes`, then one entry per run from `renderInheritedRun`: run number and status, `request: initial delegation` or the verbatim follow-up message, the `context_from` IDs that request listed, and, for a complete run, its delivered output. Requests and outputs are written unescaped; referenced IDs are named only, and their content is not rendered recursively. `bytes` counts the inner text only, matching `RenderSubAgentResultEnvelope`.
- **Warnings.** `inheritedRunNotes` reports missing run numbers from `runGapNotes` (runs that started on another branch of a shared session or in an earlier process), the `CancelledBeforeStart` count in singular or plural wording, a latest run that ended in another status, and a latest complete run with no output when an earlier run delivered output. A record with more than one run, or any request or referenced ID, also carries the untrusted-history note.
- **Cap.** `inheritedContextSection` builds the blocks once with `renderInheritedBlocks` and their section with `inheritedSection`, then estimates that whole section, history and warnings included, as one user message with `provider.EstimateMessageTokens`. The cap is the receiver's context window divided by four (25 percent, rounded down); a nonpositive window means no cap. Exceeding the cap is a hard error naming every reference's estimate, sized from the same rendered block, so no block is rendered twice. The section is never truncated and no model call is made.
- **Call sites.** `newSpecializedHandler` (`specialized_tools.go`) and `newVisionHandler` (`vision_tool.go`) run it after model resolution and before the worktree feasibility check, with an empty self ID and the current call's batch. `runFollowUp` (`follow_up.go`) runs it after the `MaxFollowUps` check with the resumed agent as self, the receiver's model from `session.Request.ResolvedModel`, and the current batch. Each caller takes both `Spec.InheritedContext` and `Spec.RunContextFrom` from its result, so the run history records the IDs it validated without reparsing the input. A rejection returns before any plan, child, event, or worktree is created.
- **Placement.** The specialized and vision handlers set `Spec.InheritedContext` (internal, `json:"-"`), which `buildChildPrompt` (`bootstrap.go`) appends after the assembled brief. `Spec.Task` and its previews stay unchanged. `runFollowUp` uses `buildContinuationRequestWithInherited`, which appends the section to the final user message and sets `Message.RequestText` to the message alone, so child compaction's latest-request block selects only the instruction. An empty inherited string produces exactly `buildContinuationRequest`'s request.
- **Scope lifetime.** Records live on the conversation scope. `/clear` drops the scope, a fork seeds a copied ledger, and a resumed session seeds its saved ledger, so complete delivered results and their run history stay referenceable. Oneshot phases open separate scopes and do not read another phase's records.

## Worktree provisioning

For a worktree-isolated type (`UsesWorktree` in `agent_type.go`: `code` and `documentor`), the `Prepare` hook (`provisionCodePlan`, `specialized_worktree.go`) runs these steps at dequeue, before `BuildChildRun`:

1. `DirtyPaths` (`worktree.go`) reports uncommitted and untracked parent changes, best effort. Found paths add a warning, because the worktree starts from parent HEAD and omits them.
2. `ProvisionCodeWorktree` (`worktree.go`) creates a git worktree on a `delegate/` branch from parent HEAD, at `.steiner/worktrees/<processHash>/<sanitizedBranch>/<agentID>`. A failure fails the call.
3. `codeRemediationConfig` (`specialized_worktree.go`) sets post-run remediation for the worktree.
4. `WorktreePath`, `WorktreeBranch`, and `Warnings` are host-only result fields. The model receives only the project-relative `worktree_path`, for worktree-isolated results and follow-ups (see Result and retention).

Other types skip provisioning. `denyFollowUpOnDeadCodeWorktree` (`follow_up.go`) runs before the child is registered and rejects a worktree-isolated follow-up whose worktree is missing or invalid.

`steiner worktrees` (`cmd/steiner/cmd_worktrees.go`) supports `--list`, `--prune <id>`, and `--prune-all`. Pruning (`worktree_prune.go`) removes only git-reported worktrees on `delegate/` branches. A directory that git does not track, such as one left by a crash during provisioning, must be removed by hand.

## Bootstrapping a child run

`BuildChildRun` (`internal/delegation/bootstrap.go`) builds the child `RunRequest`:

1. **Limits.** `SubAgent` defaults in `internal/config/defaults.go` are `MaxTurns` 120 and `MaxTokens` set from `DefaultSubAgentMaxTokens`. Timeout defaults to none. `DefaultLimits` (`limits.go`) raises `MaxTurns` to at least `config.MinSubAgentMaxTurns`.
2. **Prompt.** The child receives one user message carrying the six-field brief. Sandbox state (`SandboxEnabled` and `sandbox.WritableHostMounts`) is passed to the child as plain values (`cmd/steiner/runner.go`).
3. **Registries.** `buildChildRegistries` takes `Registry.Subset` of the parent base registry and always excludes `follow_up` and `workflow_handoff`. Child tool events classify only as `ParallelClassTool` or `ParallelClassNone` (`bootstrap.go`).
4. **Executor.** `scopedToolExecutor` (`bootstrap.go`) sets the child agent ID with `tool.WithApprovalAgentScope`. Approval code in `internal/agent/approval.go` and `internal/interactive/wiring.go` reads that scope. For `explore` and `evaluate` children with the sandbox enabled, `readOnlyBash` applies `tool.WithReadOnlyProjectBash`. The parent's mode getter is wired in with `WithModeGetter`, and `agentWriteScope` adds `WithWriteScope` for restricted types.
5. **Advisor.** The advisor tool is added only when the child's allowlist contains it and `AdvisorForChild` is set. `code`, `documentor`, `review`, and `evaluate` allowlist the advisor (`agent_type.go`). Uses are capped by `AdvisorConfig.MaxUsesPerSubAgent` (default 1) and counted in `AdvisorBudgetStore` (`advisor_budget.go`).
6. **Context flags.** `SkipAgents` is true only for `vision`. `SkipProjectContext` is true for every type except `code`, `documentor`, `review`, and `evaluate` (`childContextSkips`, `bootstrap.go`).
7. **Mode.** `checkPlanModeWriteDenial` (`specialized_tools.go`) denies worktree-isolated types (`UsesWorktree`, so `code` and `documentor`) in plan mode. `denyFollowUpInPlanMode` (`follow_up.go`) denies `follow_up` when the child has `mutate`.
8. **Workflow mode.** `childWorkflowMode` (`bootstrap.go`) maps `code` to `DelegatedCodeSubAgentWorkflowMode` and `documentor` to `DelegatedDocumentorWorkflowMode`. `explore`, `research`, `evaluate`, `sanity_check`, `review`, and `vision` map to `DelegatedNonCodeChildWorkflowMode`. Other types use `DelegatedChildWorkflowMode`.
9. **Cache key.** `CacheKeyStore.KeyFor` (`cache_keys.go`) assigns `PromptCacheKey`. Cache rules are in [Prompt caching](prompt-caching.md).

Child model resolution is in `resolveModel` (`specialized_tools.go`). It uses the per-type alias from `Models.Effective.SubAgents`, else the profile's `DefaultModel`, else the parent model. Assignments are read through `CurrentEffectiveModelAssignments` on each spawn, so a profile switch reaches later spawns. A `vision` child with no alias reuses the parent model.

## Execution

`SpawnDelegate` (`task.go`):

1. Applies `Limits.Timeout` when set and records the start trace. Callers emit `delegation_started` before calling it (`emitDelegateStarted` in `specialized_execute.go` and `executeFollowUp` in `follow_up.go`).
2. Runs the child, then maps its final state to a status.
3. Emits `delegation_complete` or `delegation_failed` and returns the result.

Stop reasons (`result.go`):

- `complete` maps to `complete`.
- `max_turns` and `max_tokens` map to `partial`.
- `cancelled` maps to `partial` when this run completed a turn, otherwise to `cancelled`. The child session stays resumable.
- `error` and `usage_limit` map to `failed`. A `usage_limit` failure carries `usageLimitDelegateNotice` (`task.go`), which tells the parent to delegate a fresh sub-agent. A repeated-tool-failure stop is detected with `errors.As` on `*agent.RepeatedToolFailureError` (`internal/agent/repeat_failure_guard.go`); a usage limit or child-context cancellation never sets the flag.
- Any other reason maps to `failed` with `unknown stop reason: <reason>`.

Failure classification reads the child context snapshot `childCtx.Err()` that `SpawnDelegate` (`task.go`) captures when `runner.Run` returns, before the deferred limit cancel. `failedDelegateExecution` and `runStateFields` use that snapshot, while the runner error supplies the failure message and usage-limit notice. A provider transport timeout that wraps `context.DeadlineExceeded` on a live child context is therefore `failed`; only a done child context maps to `partial` or `cancelled` and marks the session resumable. The provider retries that timeout inside the child only before visible stream output; once visible chunks have been emitted, it returns the timeout so the child run fails.

Token counters accumulate across follow-ups, seeded from `Spec.PriorTokenUsage`. Output, failure output, usefulness, and activity attribution are run-local: `lastRunAssistantMessage` and `countRunToolCalls` (`result.go`) only accept messages stamped after `Spec.PriorTurnCount`. Those helpers see only the retained messages, so compaction can hide activity whose messages it summarized. Run-local turns come from `runTurnCount` (`RunState.TurnCount - Spec.PriorTurnCount`), a scalar compaction does not rewrite; a cancelled run that completed a turn is never reported as having done no work. The runner stamps assistant, tool, and turn-budget-notice messages with their turn; user messages carry turn 0, and compaction stores summarized messages without a turn. `follow_up.go` sets the baseline from the replay-safe source it hands the runner.

`internal/agent` appends turn-budget notices at 50, 75, and 90 percent of the budget (`turnBudgetNoticeFractions`, `internal/agent/turn_budget_notice.go`). A follow-up counts from its own start turn (`RunState.BudgetStartTurn`). The notices do not change the limit.

`CacheKeyStore.beginDispatch` (`cache_keys.go`) lets the first child for a cache key dispatch at once. Later children with the same key wait until the leader releases the gate or `dispatchGateTimeout` (10 seconds) elapses. Waiting emits `delegation_cache_waiting`; the end of the wait emits `delegation_cache_released` with `waited_ms` and a `reason` of `leader_first_response` (the leader emitted its first provider response, successful or not), `leader_exited` (the leader finished, failed, or was cancelled before one), `timeout`, or `cancelled` (the follower's context ended while waiting).

## Parallel tool classification

`bootstrap.go` sets `RunRequest.ParallelClassOf`. `internal/agent/delegation_admission.go` uses it to identify delegation calls.

## Result and retention

`Result` (`internal/delegation/contract.go`) carries the terminal status (`complete`, `partial`, `failed`, or `cancelled`), output, turn and token counts, stop reason, and worktree fields. The provider receives only the projection `DelegationResultEnvelope` (`internal/agent/delegation_projection.go`), built by `Result.ProjectToolResult` (`result.go`):

| Field | Content |
|-------|---------|
| `output` | Child output: the last assistant message this run produced, never an earlier follow-up's answer. When the child's model call ended mid-message, this is the partial assistant message committed at run exit (`Message.Incomplete`). With advisor usage, an `advisor: N used` line follows it. |
| `status` | Omitted on success. Otherwise `partial`, `cancelled`, or `failed` |
| `reason` | The error for failures (`unknown failure` when empty). A persisted repeated-tool-failure result appends `repeatedToolFailureFollowUpHint` after `; ` when the follow-up budget is available, or `repeatedToolFailureExhaustedHint` when it is exhausted. Partial results carry the short token (`cancelled` or `limit reached`); when the run's last assistant message is incomplete, the truncation explanation follows it after `; `. Cancelled results usually carry the session-preserved explanation; a child cancelled before dispatch, or one whose session was discarded, carries a different notice. |
| `continuation` | `agent_id` of a saved child session. Resuming it with `follow_up` is subject to the remaining budget, workspace availability (including its worktree, when applicable), and mode; the field is set only when the child is persisted. |
| `worktree_path` | Project-relative path of a worktree-isolated child's worktree. |

`interruptedOutputNotice` (`result.go`) builds the truncation explanation for a child whose last assistant message is incomplete: it names the turn and warns the text may be truncated. It reaches the model through `failedDelegateReason`, and through partial projections via `Result.truncationNotice`, which `projectionReason` appends to the short token.

`failedDelegateExecution` (`task.go`) sets `Result.repeatedToolFailure` when the runner error unwraps to `*agent.RepeatedToolFailureError` and the result is `failed`, excluding usage limits and child-context cancellation. Handlers that save the session also record `Result.followUpBudget` with `followUpBudgetFor(count, max)` (`result.go`): `specialized_execute.go` uses the initial `FollowUpCount` of zero, and `follow_up.go` uses the count `SessionStore.Update` just incremented, both against `sub_agent.max_follow_ups`. `ProjectToolResult` appends `repeatedToolFailureFollowUpHint` only when the flag is set, `continuationAvailable` reports a persisted session with an agent ID, and the budget is available; that hint states the applicable worktree and execution-mode conditions and the fresh-sub-agent fallback instead of promising resumption. An exhausted budget appends `repeatedToolFailureExhaustedHint`, which points at a fresh sub-agent and states the applicable worktree and mode refusals without checking either. An unrecorded budget, an unsaved session, a usage limit, and a cancellation add no hint.

Delegation results also set `ToolRetention` with kind `delegate_summary` (`RetentionKindDelegateSummary`, `task.go`).

## Host-side diagnostics vs. the model-facing result

Host-only diagnostics stay out of the provider payload described above.

- `NewTraceLoggerWithDiagnostics` (`trace_log.go`) writes through the diagnostics writer as `KindTool` records from `SourceSubAgent` when one is set. Otherwise it writes to the file path it is given, and writes nothing when that path is empty. `LogPath` derives that path from the log file as `<base>-delegation<ext>`, using `.log` when the log file has no extension. Treat the file as sensitive, like `--log-file`.
- `SpawnDelegate` and `failedDelegateExecution` (`task.go`) add a `tool_calls` entry with the trace file and tool-call counts.
- Per-tool traces are JSONL files at `.steiner/traces/<session-id>/<agent-id>.jsonl` (`tool_call_trace.go`). Traces are pruned after `toolCallTraceRetention` (seven days). The session ID is the threaded `SessionID`: the interactive session ID (`cmd/steiner/runner.go`) or the oneshot run ID (`cmd/steiner/cmd_oneshot.go`). `traceSessionID` falls back to `processTraceSession`, a random per-process ID, when it is empty.
- Failure classes in trace records follow `mutateFailClasses`, which mirrors `classify` in `scripts/mutate-session-stats.mjs`. Keep the two in sync.

## Cancellation

- `CancelDelegate{AgentID, Discard}` and `CancelAllDelegates` reach `Supervisor.CancelAgent` or `Supervisor.CancelAll` through the consumer-defined `DelegateCanceller`.
- Finalization runs for a targeted cancel with `Discard` set. After the child run ends, it:
  1. Calls `SessionStore.Invalidate`, which deletes the session and records an agent-ID tombstone. `Get` and `Save` refuse tombstoned IDs, so a late save cannot restore the session.
  2. Removes the delegate worktree with `PruneCodeWorktree` (`worktree_prune.go`) under `cancellationCleanupTimeout` (30 seconds, `cancellation_finalize.go`).
- Each disposal attempt emits `delegation_worktree_disposal` (`NewDelegationWorktreeDisposalEvent`, `internal/output/event_delegation.go`).

## Vision handler

`newVisionHandler` (`vision_tool.go`) validates the brief and `image_id`, resolves the image from `ImageStore`, and base64-encodes it (`loadVisionImageBlock`). It runs the child on the `sub_agents.vision` assignment with the image block in the request.

`ImageStore` (`internal/agent/image_store.go`) maps `img-N` IDs to `ImageRef` values. Its images directory is `.steiner/tmp/images` under the working directory.

## Event lifecycle

Delegation events (`internal/output/event_types.go`): `delegation_accepted`, `delegation_queued`, `delegation_started`, `delegation_cache_waiting`, `delegation_cache_released`, `delegation_complete`, `delegation_failed`, and `delegation_worktree_disposal`.

`Supervisor.enqueue` (`supervisor_queue.go`) emits `delegation_accepted` for each accepted job and `delegation_queued` only when the job waits for a running slot.

A child cancelled while queued, or after dequeue but before its runner starts, emits `delegation_started`, a scoped cancelled `stop_reason`, and `delegation_complete` with status `cancelled` (`emitDelegateCancelled` in `task.go`). This covers a queued job cancelled in its `OnCancelledBeforeStart` callback (`specialized_execute.go`, `follow_up.go`), including queued shutdown, and a dequeued specialized child whose context is already done when `executeRegisteredDelegate` checks it after the dispatch gate (`finishCancelledBeforeDispatch`, `specialized_execute.go`). Neither path reaches `SpawnDelegate`, so this terminal event is the only completion the roster sees; without it the occurrence stays running. The child never ran, so usage counts are zero. A cancellation that surfaces as an error from the `Prepare` hook during worktree provisioning is outside this sequence: the prepare wrapper in `runRegisteredDelegate` (`specialized_execute.go`) emits `delegation_failed` and the call returns a setup error.

## Grouped card render invariant

Grouped card boxes are cached in `settledGroupRows` and `groupBoxCache` (`internal/tui`). `markDelegationDirty` (`content_events_delegation.go`) sets `renderDirty` and calls `invalidatePrefixIfCached`. `dirtyDelegationCard` (`delegation_jump.go`) sets `renderDirty` and bumps `gen`. After any entry change, call one of them. A direct `renderDirty` writer must also call `invalidatePrefixIfCached` or bump `gen`, or the settled prefix serves stale output. `AdvanceDelegationSpinners` must not set `renderDirty`. Inputs that change a settled entry's box belong in `settledRowsKey`.

## Follow-up card prompt

`ParseFollowUpDisplay` (`tool_args.go`) returns a `follow_up` call's trimmed message and its `context_from` IDs in sent order, using the backend's `parseContextFrom`; an absent or malformed list yields no IDs. `newFollowUpCard` (`content_events_delegation_bind.go`) builds the queued and started cards, so both show the message and IDs; the queued card keeps the `pending` header identity and the started path fills in the target ID and child label. `applyFollowUpDisplay` (`content_delegation_state.go`) stores those fields and clears any structured brief fields on the card. `renderFollowUpPromptBody` (`content_render_delegation_brief.go`) renders `Message` and, when valid IDs exist, `Context From` with the structured brief's heading and body styles and the same viewport cap; it never renders the target agent ID or group. The collapsed prompt preview stays the message through `promptPreviewText`.

## Canon and workflow

- `delegationInstructions` in `internal/prompt/system.go` is gated on `DelegationEnabled`. The `## Your sub-agents` roster renders from the `specialists` slice in `internal/prompt/specialists.go`. Edit the slice, not the rendered markdown.
- `sectionDocumentorChild` (`internal/prompt/system.go`) renders `documentor_child.md.tmpl` only in `DelegatedDocumentorWorkflowMode`, so its duties and write-scope text stay isolated from the parent and other child modes.
- Cache inputs in `internal/agent/context_manager_base.go` include `DelegationEnabled`.
- Consumer files (`skills/*/SKILL.md` and `internal/oneshot/prompts/*.md`) reuse canon blocks. Drift rules are in [canon drift checks](../maintenance/canon-drift-checks.md). The shared blocks are pinned by `skills/shared_blocks_test.go` and `internal/oneshot/prompts_shared_test.go`.

## Constraints

- Sub-agents cannot nest.
- Concurrent children are bounded by `MaxParallel`.
- Diagnostics and traces are host-only. The model receives only the projection.
- A write scope is a file-name guard on `mutate`, not a security boundary. Tools that bypass the path policy, shared git metadata, and filesystem races are outside it.
