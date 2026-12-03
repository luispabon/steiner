# Architecture

How Steiner's packages fit together and how one turn moves through them. Topic details live in the linked pages. Repo map and contributor rules are in [AGENTS.md](https://github.com/luispabon/steiner/blob/main/AGENTS.md).

## Entry points and composition root

`cmd/steiner` wires dependencies and flags. It holds no business logic.

| Mode | Entry | Path to `agent.Runner` |
|---|---|---|
| exec | `runExecMode` (`exec.go`) | `cliRunner.RunWithHooks` → `cliRunner.run` → `Runner.Run` |
| interactive | `runInteractiveMode` (`interactive.go`) | `interactive.Session.driverRun` (`driver_run.go`) → `sessionRunner.Run` (`interactive_session.go`) → `cliRunner.RunWithHooks` → `cliRunner.run` → `Runner.Run` |
| oneshot | `runOneshotTask`, `runOneshotResume` (`cmd_oneshot.go`) | `oneshot` orchestrator → `phaseRunner.RunPhase` → `agent.NewConversationDriver` (`internal/agent/conversation_driver.go`, called from `phase_driver.go`) → `cliRunner.driverRun` (`runner_driver.go`) → `cliRunner.run` → `Runner.Run` |

`defaultBuildRuntime` (`runtime.go`) calls `buildRuntimeWithRoots` (`runtime_build.go`). It builds the config, sandbox (`buildRuntimeSandbox`), diagnostics, event sink, delegation supervisor, MCP and LSP managers (`connectRuntimeMCP`, `connectRuntimeLSP`), provider factory (`buildRuntimeProviderFactory`), tool registry (`buildRuntimeRegistry`), and history and session stores. The result is the `cliRuntime` struct.

## Package layers

| Layer | Packages | Key internal imports |
|---|---|---|
| Composition | `cmd/steiner` | `agent`, `interactive`, `oneshot`, `provider`, `session`, `tool`, `tui` |
| Orchestration | `interactive`, `oneshot`, `delegation` | interactive: `agent`, `delegation`, `session`, `prompt`, `tool`. oneshot: `agent`, `session`, `fsatomic`, `tool`. delegation: `agent`, `advisor`, `prompt`, `provider`, `tool` |
| Turn loop | `agent` | `config`, `diagnostics`, `output`, `prompt`, `provider`, `tool`, `tool/builtin`, `usagestats` |
| Context | `prompt` | `config`, `provider`, `skill` |
| Transport | `provider` | `config`, `diagnostics`, `metadata`, `oauth`, `quota`, `usagestats` |
| Tools | `tool` (with `tool/builtin`), `mcp`, `lsp`, `sandbox` | `tool`: `config`, `diagnostics`, `provider`; `sandbox`: `config`; `mcp`, `lsp`: `config`, `tool` |
| Persistence | `session` | `agent`, `delegation`, `fsatomic`, `prompt`, `tool` |
| Presentation | `output`, `tui` | `output`: `prompt`, `provider`, `tool`, `usagestats`; `tui`: `agent`, `interactive`, `output` |

`tool` and `provider` never import `agent`. `prompt` never imports `delegation`. `session` imports `delegation` only in `history_render.go`, for tool-argument summaries and delegation failure classification when archived history is rendered.

## Turn lifecycle

1. `Runner.run` (`internal/agent/runner.go`) validates the request, builds `RunState`, and creates a `turnProgressor` (`newTurnProgressor`). The loop ends on a stop reason. `stopRunBeforeTurn` enforces `Limits.MaxTurns`, and `Limits.TurnTimeout` bounds each turn.
2. `turnProgressor.advance` prepares the turn (`prepareTurn`), compacts when the budget requires it (`handleCompaction`), and calls the model (`executeModelCall`) under `Limits.ModelCallTimeout`.
3. `executeChatRequest` (`model_call.go`) calls `ChatCompletion` first unless `RunRequest.StreamingPreferred` is set, then falls back to `StreamChatCompletion`. Streamed chunks become output events.
4. `executeToolCalls` (`turn_progression_tools.go`) walks the tool calls in order. Consecutive calls with the same `ParallelClassOf` class form a batch if that class limit is above 1 (`parallelRunLength`). `invokeParallel` runs the batch behind a `semaphore.Weighted` sized by `MaxParallelTools` or `MaxParallelDelegations`. Other calls run one at a time (`executeSingleToolCall`).
5. Each call runs through `tool.Executor.Execute`. `appendToolOutcome` records the result as a tool message in the conversation.
6. Repeat failure guard: `turnProgressor` (`repeat_failure_guard.go`) counts tool failure signatures (tool, kind, message) once per model response. A signature present in a completed response advances its consecutive-response count from the previous committed response, an absent signature drops out, and an all-success response clears the counts. A response with no dispatched call is neutral; a response that exits early (cancellation, a limit timeout, or workflow handoff) before every call runs does not commit, though a cancellation arriving after the last per-call cancellation check still commits. After every call in a response has run, three consecutive responses reporting the same signature stop the run with `StopReasonError`. The stop error is `*RepeatedToolFailureError`, matchable with `errors.As` through `ReportedError`. When several signatures reach three in one response, the guard picks the one sorted first by tool, then kind, then message. Signature matching is exact on the full error message: decoder messages can include field names, nested indexes, and suggestions, so failures from differently shaped calls can carry different signatures.
7. `RunRequest.DrainInbox` supplies queued input for the run (nil for sub-agents). Runs end with a `StopReason`: `complete`, `max_turns`, `max_tokens`, `cancelled`, `error`, `usage_limit`, or `workflow_handoff`. Normal, limit, and in-loop error endings call `emitStop`. Run-validation and post-ingestion failures set `StopReasonError` and return without it.
8. A transient provider error that survives provider-level retries gets a bounded per-turn retry (`handleTransientProviderRetry`).

## Provider

- `provider.Provider` (`interface.go`) has `ChatCompletion`, `StreamChatCompletion`, and `SupportsUsageStats`. `StatefulTranscript` marks backends that own the transcript, so callers must not rewrite it.
- `provider.Client` (`client.go`) implements `Provider` for HTTP backends. It handles pacing (`pace`), retries, and diagnostics. It delegates format work to a `Wire` (`wire.go`: `Payload`, `HTTPRequest`, `DecodeResponse`, `DecodeStream`). Wires are `openaiWire`, `responsesWire`, and `anthropicWire`.
- Retry: `Client.withRetry` (`retry.go`) loops over attempts, waiting for `retryBackoffDelay` or the server `Retry-After`. `classifyRetryError` calls `classifyProviderError` (`client.go`), which uses `isRetryableHTTPStatus` and `isRetryableTransportError` (`http_error.go`). Classification uses the original call context to tell caller cancellation apart from a provider-side timeout: a timeout error that matches `context.DeadlineExceeded`, such as a `net/http` client or response-header timeout, is retryable while the call context is still live and stays subject to the configured attempt and backoff limits. A closed connection (`net.ErrClosed`, or the `use of closed network connection` text) is retryable on the same terms through `isRetryableClosedConnection`. `streamWithRetry` (`client.go`) marks a partial stream once visible chunks (`chunkVisible`) have been forwarded; a deadline-shaped timeout or closed connection after visible output ends the call without another attempt because emitted chunks cannot be withdrawn, while pre-content timeouts and closed connections remain retryable. `classifyStreamRetryError` applies this rule while the call context is live. Once the call context is done, the call ends without another retry. The wire may refine the decision through `RefineRetry`. Usage-limit errors and non-transient decode errors (`errDecodeChatCompletionResponse`, `errResponsesStreamFailed`) are not retried. Transient decode failures (`errDecodeStreamChunkUnexpected`, `errResponsesStreamFailedTransient`) are retried (`classifyProviderError`).
- Provider types are `config.ProviderType` values. `claude_subscription` runs Claude CLI processes (`claudesub_*.go`) instead of `Client`. See [claude-subscription.md](claude-subscription.md).

### Stream-required retry

A non-streaming 400 whose body mentions `stream` and `must` or `required` is matched by `agent.IsStreamRequiredError` (`model_call.go`). The turn falls back to streaming, the run latches `skipNonStream` so later turns stream directly, and a `stream_required` warning diagnostic is emitted. Stateful transcripts return the error instead of falling back.

## Tools

- `tool.ToolDef` (`types.go`) has `Name`, `ParameterSchema`, `Timeout`, `ParallelSafe`, and MCP provenance. It runs either an in-process `Handler` or a subprocess (`ExecPath`, `Subcommand`).
- `tool.Registry` (`registry.go`) holds definitions. `Names` and `Definitions` sort by name, so tool order is deterministic.
- Sources: built-ins (`tool/builtin`, for example `NewBashTool`), MCP tools ([mcp.md](mcp.md)), LSP tools ([lsp.md](lsp.md)), the advisor ([advisor.md](advisor.md)), and sub-agent tools from `delegation`.
- `Executor.Execute` → `runPipeline` (`execution_pipeline.go`):
  1. Reject unparseable input (`KindInvalidToolInput`) and resolve the definition.
  2. Apply the execution mode. Plan mode narrows writes to the plan directories (`RestrictWritesTo`), and a scoped executor then applies `WithWriteScope`, so a `documentor` child's `mutate` only accepts documentation file names.
  3. `normalizeExecutionInput` runs `PathPolicy.ValidateToolInput`. A promptable out-of-project path raises an `ApprovalRequest` (`ApprovalKindPath`) through `ApprovalResponder`.
  4. Store the sandbox decision in context (`SandboxWrapperKey`).
  5. `executeTool` runs the handler directly, or the subprocess under its `tools.<name>.timeout`. `bash` applies its cap inside the handler. `grep` applies `limits.tool_timeouts.grep` to the handler context, so an expired deadline returns a context error instead of partial results, though the deadline is checked between directory entries and before each file scan, and CPU-bound regex matching or a blocking filesystem operation can overrun it. `read` has no deadline. Child registries (`Registry.Subset`) inherit these handler settings. Sandbox denials can re-enter approval (`execution_denial.go`).
- Output bounding: captures use `boundedCapture` (`output.go`). Bash keeps a head and tail (`captureUntilMarker`) and saves full output as an artifact (`bashArtifactStore`).
- `fetch_url` networking: `newHTTPGuardClient` (`tool/builtin/fetch_url.go`) wraps `wonton/httpguard`, so every dialed address, redirect hops included, must be public. Redirects are capped by `fetchRedirectLimit` (9 followed, a tenth hop refused) with plain HTTP hops allowed, and the client carries a 15s total timeout because httpguard sets none itself. The httpguard transport sets `Proxy: nil`, so ambient `HTTP(S)_PROXY` settings cannot relay a request around the dial check; the user-facing tradeoff is in [tools.md](../user/tools.md#fetching-urls). Search backends (`tool/builtin/brave_search.go`, `tool/builtin/search_backend.go`) keep plain `http.Client`s and proxy support, and read non-200 response bodies through `searchErrorBodyLimit` because only the leading 100 bytes reach the error message.
- Modes and sandboxing: [execution-modes.md](execution-modes.md), [sandboxing.md](sandboxing.md).

## Sessions and persistence

| Store | Location | Code | Holds |
|---|---|---|---|
| Sessions | `~/.config/steiner/sessions` | `session.Store` (`store.go`) | `session.Session`: model, mode, skills, `Lineage`, cache key, sub-agent ledger, sub-agent output ledger |
| Compaction history | `~/.config/steiner/sessions/<sessionID>/history.md` | `session.HistoryArchive` (`history_archive.go`) | Markdown source removed by compaction |
| Prompt history | `~/.config/steiner/history.log` | `history.Writer` | Input history |
| Project directory | `.steiner/` in the project | `session.EnsureSteinerProjectDir` (`project_dir.go`) | Project state, with a `.gitignore` |

- `EnsureSteinerProjectDir` anchors every step to the project root through `os.OpenRoot`. It creates `.steiner` when missing and refuses a symlinked or non-directory `.steiner`, checked with `Lstat` plus `os.SameFile` against the opened directory so a swap cannot redirect the write. It creates `.steiner/.gitignore` with `O_EXCL` when missing, preserves an existing regular file, and refuses a symlink or non-regular file instead of following it. A project root that is itself a symlink is resolved once when the root is opened. Concurrent callers, in one process or in separate ones, are safe.
- `Store` writes one file per session and an index, using atomic writes (`writeAtomic`). It evicts the oldest entries and removes each evicted session's history directory.
- `Store` serializes every index read-modify-write across processes through `internal/filelock` on the stable sibling `index.json.lock` (`indexLockFile`). The lock file is created with mode `0o600` on Unix and never deleted, because `index.json` itself is replaced by rename. `acquireIndex` takes the store mutex, the file lock, then reloads the index from disk, and `NewStore`, `Save`, `Delete`, `List` and eviction all run under it, so stores in separate processes merge their entries instead of overwriting each other's. `List` refreshes the index rather than returning the cached copy. Ordinary lock errors fail the call, a missing index file still yields an empty index, and a corrupt index still fails. A platform or filesystem without advisory locking proceeds unlocked, so concurrent index updates can still be lost.
- Cross-process locks elsewhere use the same shape: a stable sibling lock file that survives the data file's rename, held for the whole read-modify-write. The trust store uses `withTrustStoreLock` (`internal/config/trust_store.go`). `internal/config` and the session store ignore `filelock.Lock.Unsupported` and continue silently, so a degraded trust or session write is unreported. Diagnostics streams take the same lock shape: `(*Writer).lockStream` (`internal/diagnostics/locks.go`) serializes every mutation of one stream through the stable sibling `<kind>.jsonl.lock`, and a lock it cannot take is warned and the protected mutation skipped rather than run unprotected. `stream.reopenIfNeeded` (`internal/diagnostics/writer.go`) still reopens the active file when `os.SameFile` detects a replacement by a writer that takes no lock. Owning pages: [configuration.md](configuration.md), [diagnostics.md](diagnostics.md).
- `HistoryPath`, `AppendHistory`, and `ReadHistory` (`session/store.go`) manage the per-session compaction archive. Deletion removes the archive directory with the session.
- Resume: `Session.LoadSessionByID` (`persistence.go`) → `loadSession`. `replayLoadedTranscript` (`interactive/replay.go`) re-emits events so the TUI shows the transcript. Each `agent.Message` carries a `Timestamp` stamped when it is appended, and resume re-emits timestamped transcript events with that stored time; a session saved before the field existed replays with zero timestamps and renders no time. `session.Fork` copies only the latest lineage generation; the parent's compaction archive remains with the parent.
- Compaction adds a generation with `ConversationLineage.WithNewGeneration` (`compaction_escalation.go`, `interactive/compaction.go`).
- Run exit: when a model call ends after streaming assistant text, `Runner.Run` commits that text as an assistant message with `Message.Incomplete` set, in `Conversation` and, when one exists, `Lineage`, before images are stripped (`partial_assistant.go`). The stored message keeps the exact streamed text.
- Other stores: diagnostics ([diagnostics.md](diagnostics.md)), usage stats ([prompt-caching.md](prompt-caching.md)), quota snapshots ([usage-dashboard.md](usage-dashboard.md)), oneshot manifests ([oneshot.md](oneshot.md)).

## Events, approvals, and the TUI

- Components emit `output.Event` values (`event_types.go`: `Type`, `Timestamp`, `Payload`, `Scope`) through `output.EventSink.Emit`. Sub-agent events carry `Scope.AgentID`.
- Sinks: `output.NewStream` writes terminal output, `output.NewFileLogSink` writes the log file, and `output.NewMultiSink` fans out to both (`runtime_build_logging.go`).
- TUI: `tui.eventBridge` (`event_bridge.go`) buffers events and delivers them as `runtimeEventMsg`. `Model.updateDispatch` (`model_update.go`) routes each message to one handler. `handleRuntimeEventMsg` calls `applyEvent` (`model_events.go`), which routes sub-agent events to `applySubAgentEvent` and payload events to `applyPayloadEvent`.
- User input flows back as `interactive.Action` values (`actions.go`: `SubmitPrompt`, `SubmitApproval`, `InterruptActiveRun`, `CancelDelegate`), dispatched by `Session.Handle` (`session_dispatch.go`).
- Approval round trip: `agent.NewEventingApprover` (`approval.go`) emits an approval event. In interactive mode, `approvalResponder.RequestApproval` (`interactive/wiring.go`) registers the request with `ApprovalCoordinator` before the event is emitted. The coordinator key is a request ID generated when the request registers (`tool.NewApprovalRequestID`, `ApprovalCoordinator.Begin`), not derived from the agent scope or provider call ID. The requested and decision events carry it as `ApprovalEvent.RequestID`, and the tray, submission and transcript match on it exactly, so two requests from one agent with one call ID remain distinct and a stale decision can only resolve the request it was emitted for. The provider call ID carried by approval events is never rewritten. The cached-grant check runs before the empty-call-ID check: a cached always-allow answers the request without registration. Unless `ApprovalRequest.NoPersist` is set, which sandbox and SSH-config denials do because approving reruns the whole command outside the sandbox; such a request skips the cache lookup, downgrades a submitted `always_allow` to allow once, and caches nothing. `ApprovalEvent.NoPersist` carries the flag to the TUI, whose approval state then offers allow once and deny only, hides the session-wide action, ignores the `a` key, and renders the one-time retry warning. Otherwise a request without a call ID has no identity, so `approvalResponder` denies it without registering rather than leaving an unpromptable FIFO head; an event without a request ID never prompts, clears the tray, or resolves content. Scoped approval events reach the same tray through `applySubAgentEvent` (`tui/model_events_subagent.go`), and standalone pills highlight the selected decision like embedded tool-call approvals. The TUI shows the request and sends `SubmitApproval`, and `ApprovalCoordinator.Submit` releases the waiting request. In exec mode, `stdinApprovalResponder` (`cmd/steiner/approval.go`) answers instead. A top-level terminal reset (`resetTopLevelTerminalState`, `RunFinished` or `StopReason`) preserves exactly what `Session.ApprovalSnapshot` reports: `ApprovalCoordinator.Snapshot` reads the FIFO head and every registered identity under one lock, so a concurrent `Finish` cannot leave the head outside the preserved set. That snapshot is a point in time: every control registered when it is taken keeps its pending state (so an async child approval survives the parent run), controls already unregistered at that moment are cleared, and only the FIFO head re-prompts. A `Finish` that lands after the snapshot leaves the preserved control pending until its own decision event resolves it. `contentBuffer.approvalCoordinated` separates a coordinated queue with no unclaimed head, which attaches no queue depth suffix and promotes nothing, from no coordinator at all, where depth falls back to the first pending segment and promotion follows transcript order. A cancelled root approval cannot be preserved this way: `approvalResponder` defers `Finish` before its decision event is emitted, and the runner emits the stop reason only after every tool goroutine of the turn has returned (`executeSingleToolCall`, `invokeParallel`), while delegated children run on `context.WithoutCancel` so their approvals stay live. The TUI therefore needs no scope heuristic at a stop; a registration is the only liveness signal.

## Invariants

- Prompt source order and tool ordering: [context-management.md](context-management.md), [prompt-caching.md](prompt-caching.md)
- Cache hint preservation: [prompt-caching.md](prompt-caching.md)
- Tool output bounds: [Tools](#tools)
- Approval gating for paths and MCP calls: [execution-modes.md](execution-modes.md), [mcp.md](mcp.md)
- Concurrency limits and sub-agent nesting: [sub-agent-delegation.md](sub-agent-delegation.md)
- Retry layers: [Provider](#provider)

Other topic pages: [configuration.md](configuration.md), [desktop-notifications.md](desktop-notifications.md).
