# Agent Client Protocol

How `steiner acp` serves the Agent Client Protocol over stdio. `internal/acp` adapts the protocol to a headless interactive session host; the turn loop, tools and persistence are the ones described in [Architecture](architecture.md). For user-facing behaviour and editor setup, see [Editor integration (ACP)](../user/acp.md).

## Package boundary

* `internal/acp` is the only importer of `github.com/caelis-labs/acp-go-sdk`. The depguard rule `acp-sdk-boundary` in the golangci config denies the SDK everywhere outside `internal/acp`.
* The depguard rule `steiner-acp-boundary` allows `internal/acp` to be imported only from `internal/acp` and `cmd/steiner/acp*.go`.
* `internal/acp` does not import `cmd/steiner`. Composition crosses the boundary through injected options: `ServerOptions` (`Factory`, `Store`, `LoadConfig`, `LoadSkills`, `CodexLogin`, `Logger`, `TrustProcessWide`) and the `SessionFactory` interface implemented by `acpSessionFactory` (`cmd/steiner/acp.go`).
* Core packages (`agent`, `interactive`, `tool`, `output`, ...) carry no ACP vocabulary. ACP-only behaviour reaches them through generic seams: `output.EventSink`, `builtin.Env` hooks, and `runtimeOptions`.

## Startup and composition

`runACPCommand` (`cmd/steiner/acp.go`) builds no runtime at startup. It installs one process-wide slog logger (`configureACPLogger`), one `signal.NotifyContext` for SIGINT and SIGTERM, opens the user session store at `~/.config/steiner/sessions`, and constructs `acp.Server` with the command's Cobra streams. `acpConfigLoader` supplies `ServerOptions.LoadConfig`: it loads configuration anchored at the requested root with the trust decision supplied by the server. The raw CLI config path also flows through `ServerOptions.ConfigPath` into descriptor and first-prompt trust inspection, so both inspect the same explicit file the loader selects. `ServerOptions.TrustProcessWide` is true when `--trust-project-config` or a truthy `STEINER_TRUST_PROJECT_CONFIG` is set (`acpTrustProcessWide`, using `config.EnvTruthy`). `Server.Serve` returns nil on peer EOF; a signal-derived `context.Canceled` is a clean exit. A panic on the `runACPCommand` goroutine is logged with its stack through the process logger and returned as an `acp: panic:` error, so the process exits non-zero; panics on other goroutines are not covered.

`acpSessionFactory.Build` maps `acp.SessionSpec` to `runtimeOptions` (`acpRuntimeOptionsForSession`): explicit `ConfigTrust`, `HandleRunSignals`, `ConfigureGlobalLogger` and `NoteGlobalResume` false, `WorkDir` equal to `ProjectRoot`, plus the session's extra roots, MCP servers, tool env options, event sink, thread ID and resume session ID. It then calls `buildSessionHost`; see [Architecture](architecture.md#entry-points-and-composition-root) for the host and runtime build.

`acpLoadSkills` discovers skills through `skill.Loader` with `prompt.SkillRoots` and returns `acp.SkillInfo` values to `ServerOptions.LoadSkills`. It is the only skill discovery hook ACP needs.

## Session lifecycle

* **Descriptor.** `NewSession` (`lifecycle.go`) calls `newSessionDescriptor` (`descriptor.go`), which validates the cwd and extra roots (`canonicalSessionCwd`, `canonicalExtraRoots`, `validateExtraRoots`) and resolves project trust (`sessionConfigTrust`) before any host exists. The result is an `acpSession` with no host. The response carries `modes` and the pre-host `configOptions`; `available_commands_update` follows through `sdk.AfterResponse`.
* **Lazy host build.** `ensureHost` (`bootstrap.go`) builds the host on the first owned prompt, single-flight across concurrent callers. It takes `acpSession.mu` only to inspect or install the in-flight build; trust resolution, client calls, `Build` and cleanup run unlocked. `hostBuildBlocked` rechecks closure and cancellation before the factory runs. `publishHostBuild` publishes the host, replays pending config selections through `applyPending`, and activates prompt ownership. A host that cannot be published is retired by `retireUnpublishedHost`.
* **Host lifetime.** The host has session lifetime, not prompt lifetime, so autonomous work and background delegates outlive a prompt.
* **Thread and underlying session ids.** The ACP session id is the thread id. It is passed as `SessionSpec.ThreadID`. After a workflow handoff one thread can hold several stored sessions; the descriptor records the stored record id as `ResumeSessionID` (`resumeSessionID`) so the host resumes the newest one.
* **Registry.** `sessionRegistry` (`registry.go`) guards one connection's map and nothing else; callers run file I/O, config loads and host calls outside its lock. `insert` rejects duplicates. `reserveLoad`/`publishLoaded` and `reserveDelete`/`releaseDelete` are reservations that make load, delete and insert of one id mutually exclusive. `detach` removes an id only if the registry still maps it to the expected descriptor. `drain` detaches all descriptors and seals the registry so late handlers cannot publish.
* **Teardown.** Close terminates prompt ownership, cancels both bridges and waits for their goroutines on a bounded cleanup timeout, retires the host, then flushes and closes the update sink (`lifecycle.go`). `closeSink` first settles each outstanding delegation occurrence (`settleOutstanding`, `subagents_lifecycle.go`) so no parent tool call stays in progress; delegates are not cancelled. When `host.Close` fails, the descriptor stays registered and the failure is recorded on the terminal ownership controller (`failClose`): later prompts return `-32603` saying the session failed to close and must be closed again, and a retried `CloseSession` completes teardown and detaches it.

## Prompt ownership

`Prompt` (`prompt_rpc.go`) first matches the first text block against the published commands (`parsePromptCommand`). Control commands run immediately and return `end_turn` without ownership. Everything else goes through `promptOwnership` (`ownership.go`), a per-session FIFO with one active owner.

State machine:

* **Admit.** `admit` queues the prompt. Each submission gets a correlated submission id and the driver receives it through `submit`. When the conversation view reports generating (autonomous work with no owner), `steer` is tried first and falls back to `submit` only on `errSteerNotRunning`. Queued successors always `submit`.
* **Acknowledge.** `observe` consumes unscoped events from the session sink. The owner is acknowledged when `user_input` or `steer_received` names its exact submission id (`acknowledgeLocked`, `submissionAcknowledged`).
* **Settle.** The owner settles only after acknowledgement and a subsequent driver `idle` or `waiting` conversation state (`trySettleLocked`). The last `stop_reason` event maps to the ACP stop reason (`outcomeForStopReason`, `promptStopReason`); unknown reasons become `end_turn`.
* **Completion-gated owners.** `/compact` uses `admitCompletion`: the action returning success acknowledges, and the owner settles only when `TriggerManualCompaction.Done` calls `complete`, including the no-source path. Cancellation still resolves it as `cancelled`.
* **Workflow continuation.** `newOwnerSubmissionID` lets the owner adopt a new submission id for the workflow turn launched by a handoff. It clears acknowledgement and settlement held from the `workflow_handoff` stop reason, so the owner settles only after the continuation is acknowledged and the driver goes idle. If handoff settlement fails, `abandonContinuation` reverts an unacknowledged adopted id so the owner settles from its previous acknowledgement; a cancelled owner resolves as cancelled. The adoption snapshot is `ownershipAdoption`.
* **Autonomous runs.** With no owner, generating work belongs to no prompt. `cancel` interrupts even without an owner, so unowned autonomous runs stop.
* **Cancel.** `cancel` (session/cancel) detaches queued prompts as cancelled, cancels the owner (withdrawing first, then interrupting regardless of the withdraw result), cancels foreground permission and handoff requests, and interrupts the run. It does not cancel background delegates or child-scoped approvals, including those routed to the parent. `dropEntry` handles a request context that ends before settlement: a queued entry is removed, an owner follows the cancel path.
* **Close.** `close` resolves the owner and every queued prompt as cancelled.

## Event translation

`updateSink` (`translate.go`) is the session-lifetime `output.EventSink`. A single goroutine drains an ordered queue, so updates keep event order; `flush` waits for the queue and `close` drains it. `processEvent` sends tool updates, delegation updates and translator output, then fans the event out to `promptOwnership.observe` and the bridges. Events with a child agent scope never reach the translator; they go to `processScopedEvent` and the delegation tracker.

| Event | Update |
|---|---|
| `assistant_chunk` | `agent_message_chunk` |
| `thinking_chunk` | `agent_thought_chunk` |
| `assistant_message` | `agent_message_chunk`, only during replay (live calls already streamed chunks) |
| `user_input` | `user_message_chunk` text and image blocks, only during replay or for mode `resume`; live input is not echoed |
| `tool_call_started`, `tool_call_finished` | `tool_call` and `tool_call_update` (`translateToolEvent`), with kind, title and locations from `tool_kinds.go`; result text is bounded by `boundToolResultText` |
| `context_budget` then `model_call_finished` | no update on the budget itself; each `model_call_finished` after a budget with a positive context window emits `usage_update` sized to that window. Used is the model call's `PromptTokens` when positive, otherwise the budget's `PromptTokens` when positive, otherwise zero, with no clamping to the window. `ContextTokens` is a window alias and is ignored |
| `context_compaction` | compaction updates when the client advertised `session.compaction`; otherwise a synthetic tool call titled "Compacting context" |
| `mcp_status` | one `notice` per failed or unavailable server when the client advertised `session.notices`; otherwise an agent message line |
| `replay_started`, `replay_finished` | no update; toggle the translator's replay mode |
| approval and handoff events | not translated here; handled by the bridges below |

Tool call `rawInput` carries the decoded arguments unchanged while their JSON form is at most 16 KiB; larger arguments are sent as the truncated JSON text in a string (`boundRawInput`).

Tool kinds: `read` maps to read, `glob`, `grep` and `lsp_*` to search, `bash` to execute, `fetch_url` and `web_search` to fetch, `advisor` to think, `workflow_handoff` to switch mode, `mutate` by its operations (`mutateToolKind`), everything else to other.

## Permissions and workflow handoff

`permissionBridge` (`permissions.go`) turns `approval_requested` events into `session/request_permission` calls. The options are `allow_once`, `allow_always` (omitted when the event has `NoPersist`) and `reject_once` (`permissionOptions`). `permissionDecisionForOutcome` maps the selection to `allow_once`, `always_allow` or `deny`; a cancelled or missing selection denies. The decision is submitted through the live session action surface. A scoped approval from a child goes to the child session id when announced (`permissionBridgeOptions.SessionIDFor`), else to the parent. `cancelSession` aborts the in-flight requests aimed at a child session when `onChildIdle` reports that child idle, and each aborted request submits `deny`.

`handoffBridge` (`handoff.go`) answers `workflow_handoff_requested` with its own permission request and dispatches the accept or dismiss action. While it waits it holds ownership settlement (`handoffBusy`; `recheck` re-evaluates afterwards). On accept it allocates the continuation submission id for the launched workflow turn and settles the handoff through `interactive.Session.SettleWorkflowHandoff`. Notices go through the ordered sink. A second handoff request while one is active, and an accept dispatch failure, submit a best-effort dismiss under a bounded detached context. See [Execution modes](execution-modes.md) for the handoff itself.

## Config options and slash commands

* **Options.** `configOptionStore` (`config_options.go`) defines `mode`, `model`, `thought_level`, `profile` and `orchestration`. Before the host exists, `session/set_config_option` and `session/set_mode` are recorded as pending values; `applyPending` replays them at host publication and a reconciled `config_option_update` is sent. `configOptionCoordinator` (`config_options_wire.go`) tracks the last published options and mode, emits `config_option_update` and `current_mode_update` on change, and serializes set requests against publication. After the host exists, `SetSessionConfigOption` and `SetSessionMode` (`session_config.go`) apply directly and refresh through the ordered sink. `SetSessionTitle` (`lifecycle.go`) sends its `session_info_update` through the same sink once the prompt protocol exists, and directly before that. Unknown option ids or values return `-32602`.
* **Agent-initiated changes** refresh the list on `mode_changed` and `orchestration_level_changed` events, after handoff settlement (`handoffBridgeOptions.Refresh`), and after `/model`, `/profile` and skill mode switches.
* **Commands.** `publishedCommands` (`commands.go`) lists enabled skills (sorted) then `builtinCommands`: `/compact` (owned), and the control commands `/stop`, `/cancel-subagents`, `/profile`, `/model`. Skill invocation is owned and goes through `interactive.Session.InvokeSkill`. `convertSkillCommandContent` validates trailing blocks and passes text, resource links, embedded text resources and images through the prompt converter; invalid blocks are rejected. Control commands remain out of band. `/model` and `/profile` require a published host and return a runtime-unavailable reply before it exists. Unrecognized slash text is an ordinary prompt.

## File I/O hooks and conflict policy

`acpSession.toolEnvOptions` (`tool_hooks.go`) returns `builtin.Env` options carried by `SessionSpec.ToolEnvOptions`. Sub-agent tools reuse the parent handlers, so the hooks see their read and mutate calls too.

* **Editor file I/O.** `editorFileIO` (`fileio.go`) sets `Env.FileReader` and `Env.FileCommitter`. It is installed only when the client advertised both `fs/read_text_file` and `fs/write_text_file` (`editorFileIOEnabled`). `route` serves only absolute paths inside the session cwd or canonical extra roots and outside every root's `.steiner` directory; other paths, directories, symlinks escaping a root and dangling symlinks stay on local disk. Reads return the editor buffer. A resolve or stat error (for example a symlink loop) is a routing error: reads and writes return it and never fall back to disk. `RouteFile` exposes the error to the mutate planner.
* **Conflicts.** A write re-reads the editor buffer and compares existence and content with what the caller planned from. A mismatch returns `file changed in editor; retry`, wrapping `builtin.ErrFileChanged`, so mutate stops and attempts to roll back earlier writes. Rollback can fail, including for routed creations because the editor committer cannot delete them; mutate reports potentially modified paths. The batch is not atomic. The revalidation read and the write request are separate calls; ACP has no compare-and-swap, so an editor change between them is not detected.
* **Known no-write.** A routing failure or a revalidation read failure wraps `builtin.ErrFileNotWritten`, which mutate treats as nothing written. A create rejected by a JSON-RPC error response wraps it only when a detached read-back, bounded by `editorReadBackTimeout`, reports the file absent. Otherwise it stays uncertain and the error says to check the file before retrying. A failed write to an existing file, or a create that failed with a transport or context error (no read-back), stays uncertain because the editor may have applied it. A content write planned local is rechecked just before it reaches disk (`checkLocalWriteStillLocal`); if the route now reaches the committer or cannot be resolved, the batch fails at that write and its bytes are not written locally. Deletes and moves never route through the committer and are not rechecked at commit; both act on disk, so an editor holding the file sees them as external changes. A move whose source the reader serves fails when the buffer differs from the disk bytes the move would carry, so unsaved editor edits are not discarded; a reader error fails that move only. Editor call errors never fall back to disk. ACP carries no file mode.
* **Diffs.** `diffObserver` (`diffs.go`) is installed as `Env.ChangeObserver` for every session. After a committed mutate it sends one `tool_call_update` with diff content per text change and no status; binary or non-diffable changes are skipped. The sink tracks in-flight call ids from `tool_call_started` and sends a diff only while its call is in flight. ACP replaces a call's `Content` on each update, so the sink records diffs per session and call id (`trackDiffContent`) and the completed update resends them before the result text (`attachDiffContent`).

### Limits

Bounded: tool result text at 16 KiB, tool call titles at 256 bytes, and tool locations at 8 paths of at most 1024 bytes each (`tool_kinds.go`); prompt images at 5 MB and 2048 px (`maxPromptImageBytes`, `maxPromptImageDimension`, `content.go`); inbound frames at the SDK's 10 MiB `defaultMaxFrameSize`. Not bounded: the session update queue in `updateSink` (`translate.go`) is an unbounded slice, so it relies on the client reading updates.

## Replay and session load

* **Listing.** `ListSessions` (`listing.go`) returns each stored thread once for the canonical cwd, with the thread id as `sessionId`, sorted by `updatedAt` descending then id. `cursor` is an offset into that order.
* **Load.** Initialize advertises `loadSession`. `LoadSession` (`lifecycle_load.go`) treats the id as a thread id and resolves the newest stored record for the canonical cwd through `Store.List`. An id that is active, loading or deleting returns `-32600`; an unknown id or one stored under another root returns `-32002`. The id is reserved before the record is read and the descriptor is published only after replay (`publishLoaded`), so a prompt during replay finds no session. The host stays lazy and the first prompt builds it with the resume id. A title change on an idle loaded descriptor updates that stored record under the session-store index lock before success; fresh descriptors do not write a record. Signed-out Codex is rejected first (`requireAuth`).
* **Replay.** `replayUpdates` (`replay.go`) emits user text, thinking, assistant text, tool calls and delivered sub-agent results before the load response. Only real user messages replay; delivery framing, skill blocks and typed envelopes are stripped. A tool call with no stored result and no delivery replays as failed with `No result recorded`. Delegation calls take their final status from the delivered result (`replay_delegation.go`); a cancelled delegation replays as failed with `Cancelled by user`, one outstanding at save time as failed with `Lost when the session was reloaded`.
* **Duplicate suppression.** The host resume replays the transcript to its event sink, so a loaded descriptor sets `suppressReplay` on its `updateSink` to drop events between `replay_started` and `replay_finished`.
* **Config seeding.** Persisted mode and model seed the pre-host options when offered, without becoming pending selections; publication reconciles with `config_option_update` if the live host differs.

## Child sessions and delegation tracker

`sessionProtocol.delegations` (`subagents.go`) is the per-session tracker fed by child-scoped events and by parent delegation tool events.

* With the client capability `subagents`, each announced child is a session with id `<sessionID>:<agentID>` (`childTarget`, `isChild`; `sessionRegistry.childOwner` splits on the last colon). Without it the parent still receives delegation updates.
* `Prompt`, `LoadSession`, `CloseSession`, `SetSessionTitle`, `SetSessionMode` and `SetSessionConfigOption` on a child id return `-32600` with `data.sessionId` and `data.parentSessionId` (`childPromptError`, `unknownSessionError`). `Cancel` on a child id dispatches `CancelDelegate` for that agent; an unknown child is a no-op. `DeleteSession` has no child handling and returns `-32002`.
* A child with a pending approval is reported as `requires_action` (`approvalStateUpdates`) until a decision returns it to running.
* An idle child's pending approval state is dropped and its open permission requests are cancelled (`childIdleLocked`).
* A child's diff goes to the child session only while the client advertised `subagents` and the tracker reports a live occurrence (`diffTarget`); otherwise it is dropped.
* Replay emits each child once, after its last delegation call (`replay_children.go`): a `subagent_update` on the parent and an agent message chunk on the child session with the recorded output. Child transcripts are not stored.

Delegation itself is described in [Sub-agent delegation](sub-agent-delegation.md).

## Authentication

`newAuthenticator` (`auth.go`) is built once per server. `Initialize` advertises the `codex-chatgpt` method when `ServerOptions.CodexLogin` is set. `Authenticate` returns `-32602` for an unknown or unconfigured method and `-32603` `codex sign-in already in progress` for a concurrent sign-in; runner cancellation passes through only when the request context is cancelled, and every other runner failure, including the fixed 120-second browser-flow timeout, maps to `-32603` with credential shapes redacted.

`NewSession` and `LoadSession` return `-32000` `Authentication required` (`requireAuth`) when the descriptor's pre-config orchestrator provider is Codex and no stored sign-in exists. A first-prompt host build failure reaches the prompt RPC through `mapBootstrapError` and `bootstrapRPCError`: a wrapped `oauth.ErrNoToken` becomes `-32000`, anything else `-32603` with credential shapes redacted. For user-facing setup see [Provider and model setup](../user/provider-and-model-setup.md).

## SDK isolation and stdout hygiene

* Stdout carries protocol frames only. `Serve` receives the command's stdin and stdout (`newAgentConnection`, `sdk.go`); everything else writes to stderr or files.
* The slog logger is installed once by `configureACPLogger`, writing to stderr or the sibling slog file of `--log-file`, never stdout. Sessions build with `ConfigureGlobalLogger` false, so no host replaces it. `ServerOptions.Logger` is the same logger; components fall back to `slog.DiscardHandler` when none is given.
* Codex browser sign-in output goes to a `lockedWriter` over stderr (`acpCodexLogin`), so it never reaches the protocol channel. The runner is `runCodexLogin` with default options and no `--timeout` or `--debug-url` flags.
* The name-only MCP collision notice is written to `acpSessionFactory.mcpNoticeWriter`, a locked writer over stderr, passed as `runtimeOptions.MCPNoticeWriter`. MCP connection failures reach the client as `mcp_status` notices (see the translation table).
* `buildSessionHost` runs with discarded stdout and stderr and empty stdin, so host code cannot write to the protocol stream.
* SDK types stay inside `internal/acp`: handlers convert SDK content to `agent` types (`convertPromptContent`, `content.go`; `mcp_convert.go` for MCP servers) before crossing into core packages.
