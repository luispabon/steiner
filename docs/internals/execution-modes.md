# Execution modes internals

User guide: [Execution modes](../user/working-with-steiner.md#plan-and-build-modes).

## Prompt and cache mechanics

Mode is conveyed to the model with `prompt.ModeNotice` (`internal/prompt/mode_notice.go`). Interactive sessions keep the notice sticky (`modeNotice`, `internal/interactive/session.go`), so it stays under the provider's second-to-last user cache breakpoint (`internal/provider/anthropic_cache_breakpoints.go`).

Delegated child workflow modes omit the execution-modes section. `sectionExecutionModes` in `internal/prompt/system.go` returns nothing for them.

## Enforcement

- Sandbox resolution is documented in [Tool sandboxing internals](sandboxing.md#resolution).
- With no mode getter set, the mode defaults to build.
- Plan-mode path checks use a lexical allowlist and a symlink-resolved check (`internal/tool/policy_paths.go`). On Windows the lexical checks treat 8.3 short names as aliases of their long form (`expandShortNames`), so a short-spelled root and a long-spelled path compare as the same location.
- Plan-mode writable directories come from `config.PlanModeWritableDirs()`: `.steiner/plans` and `.steiner/security`.
- Mode changes call `mcpManager.UpdatePlanMode` (`cmd/steiner/interactive_session.go`). Delegated child executors take the parent's mode getter through `WithModeGetter` (`internal/delegation/bootstrap.go`).
- Plan-mode limits on delegation use `UsesWorktree` (`internal/delegation/agent_type.go`): `checkPlanModeWriteDenial` (`internal/delegation/specialized_tools.go`) denies `code` and `documentor` children, and `denyFollowUpInPlanMode` (`internal/delegation/follow_up.go`) denies `follow_up` when the child has `mutate`. Details are in [Sub-agent delegation internals](sub-agent-delegation.md).
- A per-executor write scope is attached with `Executor.WithWriteScope` (`internal/tool/executor.go`) and applied in `runPipeline` (`internal/tool/execution_pipeline.go`) after plan-mode restrictions, so a scoped executor is bound by both limits. The scope rules are in [Sub-agent delegation internals](sub-agent-delegation.md#write-scope).

## Persistence and restoration

`internal/interactive/persistence.go` saves `sess.Mode`. An empty saved mode falls back to `Config.Modes.Default`, which is build by default (`internal/config/load.go`). Restore accepts only `plan` and `build`. Any other value fails with `load session: unknown mode "<mode>"`, reported as `load session failed: %v`.

A successful session load emits one `conversation_reset` event before replay, carrying the effective mode and the complete enabled skill set. The TUI clears its previous conversation display, then silently replaces its mode and known enabled skills from this snapshot before refreshing the sidebar. Replayed skill state events remain transcript history and do not change the active set.
