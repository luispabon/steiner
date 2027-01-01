# Configuration internals

User guide: [Configuration](../user/configuration.md).

## Load pipeline

`config.Load` merges, with later sources winning:

1. Compiled defaults (`internal/config/defaults.go`).
2. Global config, `~/.config/steiner/config.yaml`.
3. Project config, `.steiner/config.yaml`.
4. Environment overrides, except `STEINER_MODEL`.
5. Ordered `--set` patches.
6. The `STEINER_MODEL` selector, then dedicated CLI overrides (`load_override.go`).

`parseCLISetPatches` (`internal/config/load.go`) parses each assignment once in command-line order, then reuses the typed patches for the environment mask and application. `parseCLISet` (`internal/config/cli_set.go`) splits a dotted path from one YAML value, wraps it as a patch, and uses the same strict decoder as config files. The value is not environment-expanded; comments, multiple documents, and a top-level null are rejected. `scanCLISetCredentials` checks declared provider and search credential fields before decoding, including aliases and YAML merges, with bounded traversal. It does not descend into free-form maps.

`envIntMaskFromPatches` (`internal/config/env.go`) masks the six integer environment destinations assigned by any patch, including through a parent object, so their environment values are not parsed. Other environment overrides run before the patches. `applyEnvModelOverride` resolves `STEINER_MODEL` separately against the resulting model catalog and accepts only a valid reference. `applyCLIOverrides` then applies the dedicated profile, model, verbose, and unsafe flags. See the [user configuration guide](../user/configuration.md) for the user-facing options.

Parse errors identify the assignment occurrence and a fixed category; value errors also identify the rendered path without the value. For failures in dedicated overrides, validation, or effective assignment resolution after any `--set`, `cliSetFinalError` (`internal/config/load.go`) reports supplied paths, which are not necessarily the cause. Some validation errors marked as safe include fixed text as `invalid combined config after --set: <message> (supplied paths: ...)`. Other validation errors and failures in dedicated overrides or effective assignment resolution withhold the underlying cause and use `invalid combined config after --set (supplied paths: ...)`.

After the merge, `Load` normalizes paths and execution modes, applies MCP defaults, validates, resolves role assignments for the selected profile, and applies any model override to the active orchestrator model. Runtime MCP overlays use `config.MergeMCPServers` and `config.CloneMCPServerConfig` (`internal/config/mcp_merge.go`): configured entries win collisions, skipped names are returned in sorted order for caller-owned notices, and merged entries do not share reference fields with either input.

Env expansion runs per file before decoding. `readConfigPatch` returns the first file with undefined references, so one error names one file. Within that file, every missing reference is listed, sorted by line, path, and name. Syntax and messages: [environment variable expansion](../user/configuration.md#environment-variable-expansion-in-config-values).

`--config` sets `allowMissing` to false on the project layer, so a missing file fails.

`applyContextManagementPatch` (`internal/config/patch_context.go`) merges segment thresholds field by field. `validateCompactionSegmentsConfig` (`internal/config/validate_compaction_segments.go`) checks them during config validation. See [segment settings](../user/configuration.md#context_management-block).

## Project trust

`checkProjectTrust` returns `ErrProjectUntrusted` only when the project file exists and `LoadOptions.ProjectTrust` is `ProjectTrustUntrusted` (the zero value). `Load` never reads the trust store; the caller supplies the decision. `ProjectTrustIgnore` skips the project layer before this check: `Load` neither stats nor reads the project path, including one set by `--config`, so malformed, unreadable, or missing project data cannot fail or alter the load. Built-in defaults and the global (user) layer merge unchanged, and post-merge defaulting and validation are identical.

`config.InspectProject` produces the inputs for that decision and the display data. It parses the project file to a raw YAML node without expansion or validation, normalizes anchors, aliases, and merge keys, and diffs against the global config and defaults into `ProjectInspection.Changes`, with security-relevant entries first. A YAML error is returned as `ParseError` text. It also reads the trust store, which deletes a corrupt or unsupported-version file and reports `StoreNotice`, so the call has a side effect.

The trust store is `~/.config/steiner/trusted_projects.json`, keyed by absolute, symlink-resolved project root. The directory is mode `0o700` and the file `0o600`. `TrustProject` writes it through `fsatomic.WriteFile`.

`withTrustStoreLock` in `trust_store.go` serializes trust store access across processes. It creates the store directory when missing, then holds the stable sibling lock file `trusted_projects.json.lock` (via `internal/filelock`) for the whole callback: `TrustProject`'s read-modify-write, and `InspectProject`'s read, which can delete a corrupt file. Because the lock file lives beside the store, `InspectProject` fails when the directory or lock file cannot be created, even when no store exists yet.

An ordinary lock error fails the call. On Windows, `internal/filelock` uses `LockFileEx`; if the platform reports locking as unsupported, it returns an unsupported lock. AIX and filesystems that report locking as unsupported also return an unsupported lock and the callback runs unlocked; this package does not surface the lock warning, so concurrent trust writes there can be lost. `ProjectInspection.StoreNotice` is not a warning channel: it carries only the corrupt-store reset notice.

`config.ResolveTrustDecision` (`internal/config/project_trust_policy.go`) applies the trust precedence without I/O: stored trust, `--trust-project-config`, `STEINER_TRUST_PROJECT_CONFIG` through `config.EnvTruthy`, then the trust dialog when the caller reports interactivity, and finally an error naming both escape hatches. Its `TrustDecision` carries a `Source` from the `config.TrustSource*` constants, plus `Persist` and `NeedsDialog` for the caller.

`ensureProjectTrust` in `cmd/steiner` resolves trust once per process, memoized on `cliFlags.trustResolved`, and runs the policy with `exec` or a non-terminal forcing the non-interactive path. It calls `tui.RunTrustFlow` (`internal/tui/trust_flow.go`) with a `tui.DialogIO` bound to the real terminal streams (`os.Stdin`, `os.Stderr`) so the dialog stays visible on commands whose stderr writer is `io.Discard`, while `TrustFlowOptions.NoticeOut` carries the command's stderr writer for the plain-text store notice. The flow presents the store notice (a dialog when interactive, a plain line to `NoticeOut` otherwise, falling back to `DialogIO.Out` when it is nil) and, when the decision needs it, the trust dialog; the flow returns only the dialog choice. The notice is presented before any trust resolution error. The adapter owns the rest: `TrustAlways` sets `Persist` and calls `config.TrustProject`, `TrustSession` trusts for the run only, and `TrustDeny` and any unrecognised choice are an error before persistence. Trust granted by flag or environment prints its one-line notice to stderr; stored, dialog and session decisions are silent.

`loadCLIConfig` (`cmd/steiner/project_trust.go`) resolves trust before passing `flags.set` to `config.Load`; CLI patches do not bypass the project trust gate. `newConfigCommand` (`cmd/steiner/commands.go`) instead passes the same assignments to `Load` with `ProjectTrustTrusted`, prints the untrusted-project header from `InspectProject`, and never persists trust. Trust dialog styles come only from user-level TUI preferences, so a project cannot restyle its own trust prompt. `DialogIO.Warn` carries non-fatal dialog fallback diagnostics from `dialogStyles` (`internal/tui/trust_dialog.go`): a prefs load or palette resolution error falls back to the defaults and calls the callback instead of `slog` or stderr. `ensureProjectTrust` buffers those warnings in a local slice while `runTrustFlow` runs, never emitting during the flow. After the flow returns, and before any flow or resolution error is returned, it either appends the buffer to `cliFlags.dialogWarnings` when `cliFlags.deferTrustWarnings` is set, or emits each warning through `slog.Warn` (`message`, `"error"`, `err`) immediately. Non-runtime commands (`model inspect`, `models`, and other callers of `loadCLIConfig`) take the immediate path, whose default destination is stderr when no logger is installed. `prepareRuntimeConfig` (`cmd/steiner/runtime_build_prepare.go`) sets `deferTrustWarnings` before `loadCLIConfigWithTrustOverride`, and `buildRuntimeCore` (`cmd/steiner/runtime_build.go`) registers a deferred `flushDialogWarnings(flags)` call that clears `deferTrustWarnings` and emits any remaining buffer. `flushDialogWarnings` emits the buffered warnings and clears the slice so a later flush does not log them twice. `attachRuntimeObservability` (`cmd/steiner/runtime_build.go`) calls it immediately after `buildRuntimeEventSink` (`cmd/steiner/runtime_build_logging.go`) succeeds. When `configureGlobalLogger` is set, `buildRuntimeEventSink` configures the process slog handler through `output.ConfigureLogger`, using the sibling `.slog` writer when a runtime log file resolves or `io.Discard` when none does; otherwise the caller owns process logging. The mid-build flush therefore writes each warning once while the configured writer is open, and a later failure in `buildRuntimeDiagnostics`, `buildDelegationLogger`, or `buildStreamErrorLogger` closes that writer through `closeRuntime` after the flush. If `output.NewFileLogSink` fails after `output.ConfigureLogger`, `buildRuntimeEventSink` calls `flushDialogWarnings(flags)` while the configured writer is still open, then closes that writer; the flush clears the buffer, so the deferred flush in `buildRuntimeCore` is a no-op and no warning is written to a closed file. Failures before logger configuration also reach the default handler through the deferred flush. With no runtime log file, `runtimeSlogWriter` returns `io.Discard`, so warnings are discarded by design. This keeps runtime slog output off stderr and prevents duplicate emission.

`loadCLIConfigWithTrustOverride` (`cmd/steiner/project_trust.go`) is the additive seam for `runtimeOptions`: a non-nil `ConfigTrust` skips `ensureProjectTrust` entirely (no memoized flag update, trust-store read, or dialog) and passes the decision plus the runtime project root as `LoadOptions.WorkingDir` straight to `config.Load`, so a runtime outside the process working directory loads its own project layer. A nil override keeps the `loadCLIConfig` path above, including its per-process memoization.

`security_fields_test.go` requires every MCP server field to be covered by an `mcp.servers.*` security pattern or a named exception set, so new fields fail tests until classified.

## Model fact resolution

`internal/provider` resolves six facts separately: context window, max output tokens, vision, reasoning efforts, reasoning echo-back, and transport. The first source in precedence order that answers a fact wins, and lower sources are not consulted for it (`fact_resolver.go`). A source is skipped when none of its facts are pending, so fully configured limits never load models.dev.

| Fact | Precedence |
| --- | --- |
| Context window | config, provider model catalog, discovery (Ollama live probe), models.dev, fallback |
| Max output tokens | config, provider model catalog, discovery (Ollama live probe), models.dev, fallback only when the context window also fell back, otherwise unknown |
| Vision | config, models.dev, unknown |
| Reasoning efforts | config, provider model catalog, models.dev, built-in OpenAI reasoning family table (`builtinSource`), unknown |
| Reasoning echo-back | config, models.dev, unknown (false) |
| Transport | config (including the Codex fixed override), models.dev npm-based override, configured provider type |

The context-window fallback is `defaultContextWindow` at confidence `low`, with the note `conservative default`. `DefaultMaxOutputTokens` gets the same fallback only when the context window also fell back (`applyFactDefaults`). Otherwise an unresolved max output stays unknown. The catalog source reads through the `provider.ModelCatalog` interface (`CatalogModel`). For OpenAI-style providers the catalog reads `max_model_len` and `capabilities.reasoning_efforts` from `/v1/models` (`internal/modelcatalog/enumerate_openai_fields.go`). The catalog supplies no output limit, so max output still resolves from models.dev when the model ID matches, and otherwise stays unknown.

Generic profiles (`openai_compat`, `ollama`, `litellm`) have no fixed models.dev ID. Their lookup first tries the alias as a strict provider key. Only `not_found` or `provider_mismatch` falls back to `Index.LookupMerged`, which merges all providers' entries: minimum positive context window and max output, AND of vision and echo-back, and the intersection of reasoning efforts. A merged result has confidence `low`, a provider-count note, and no transport override. A malformed strict result is never replaced by a merge. Named providers use their fixed `ModelsDevID`.

## Provenance, notes, and warnings

Each fact carries value, known flag, source, confidence, and an optional note. `ResolvedModel.Facts` exposes them, and `steiner model inspect` prints them in its `facts:` block. Notes record models.dev degradation only for `malformed` and `provider_mismatch`. A `not_found` result records nothing.

Warnings are derived once from final facts (`model_warnings.go`). Only two cases produce one: a source-level error such as `models.dev unavailable: <reason>`, and a context window on the conservative fallback. A degraded lookup result for a fact that a higher source already answered produces a note only. `MetadataSource` and `Confidence` on `ResolvedModel` describe limits provenance only.

## Resolver lifetime

`provider.Resolver` is created per interactive session or CLI run. It memoizes successful resolutions by reference plus a fingerprint of the resolved model and provider config, so an edited alias resolves again. Concurrent identical calls share one resolution. Failures are not memoized. `Invalidate` drops memoized entries and keeps the loaded models.dev index, which is parsed once (`ParseIndex`) and loaded at most once via `sync.Once`. The same index carries each model's `ModelPrice` (`internal/metadata/price.go`), which `(*Resolver).ModelPrice` serves to the usage recorder's cost estimates ([prompt caching](prompt-caching.md#usage-statistics-storage)).

`metadata.Cache.Refresh` (`internal/metadata/cache.go`) fetches before taking the stable `models.dev.lock` for cache writes. Its context has an 8-second default timeout spanning the fetch and lock wait; a successful fetch can be discarded if the deadline expires while waiting. Lock acquisition errors fail the refresh, while `LoadBestEffortWithStatus` can still load cached data. Reads and `Clear` do not take this lock.

## Compaction fallback

Runtime behaviour is in [context management internals](context-management.md#compaction-fallback).

- `ModelProfile.CompactionFallback` (`compaction_fallback`) is a model reference. `validateResolvedProfile` (`internal/config/profile.go`) requires it to pass `IsValidModelReference` (`internal/config/model_reference.go`). `ResolveEffectiveAssignments` copies it into `EffectiveModelAssignments.CompactionFallback`; the raw field keeps an empty value. Profile patches set it in `applyProfilePatch` (`internal/config/patch_apply.go`). `delegation.NewCompactionFallback` uses only the trimmed explicit reference; a blank reference disables the fallback regardless of `DefaultModel`.
- `ProviderConfig.PromptCacheTTL` (`prompt_cache_ttl`) is a duration on the provider entry: the presumed prompt cache lifetime after a successful request. Provider patches set it in `applyProviderPatch` (`internal/config/patch_model.go`). `appendProviderProblems` (`internal/config/validate_model.go`) rejects a negative value.
- `Config.PromptCacheTTL(alias)` (`internal/config/compaction_fallback.go`) returns that value for a provider alias. A nil config or unknown alias returns 0. An explicit value, including 0, is returned as set. An unset value uses the per-type default: `5m` for `anthropic`, `60m` for `claude_subscription`, `30m` for `openai` and `codex`, and `0` for every other type, so an unknown type gets no estimate.
- `ProviderConfig.CompactionFallbackAfter` (`compaction_fallback_after`) is a duration on the provider entry that controls fallback selection only. Provider patches set it in `applyProviderPatch`. `appendProviderProblems` rejects a negative value.
- `Config.CompactionFallbackAfter(alias)` (`internal/config/compaction_fallback.go`) returns the fallback threshold for a provider alias. A nil config or unknown alias returns 0. An explicit value, including 0, is returned as set. An unset value returns `Config.PromptCacheTTL(alias)`, so the fallback inherits the prompt cache lifetime.
- `RunRequest.PromptCacheTTL` (`internal/agent/run_request.go`) carries the run's own provider TTL, set from `Config.PromptCacheTTL` for `ResolvedModel.ProviderAlias`. A delegated child resolves it from its own provider alias, so it is not always the main model's provider. The cache expiry deadline uses it; see [context management internals](context-management.md#cache-expiry-indicator).

- `delegation.NewCompactionFallback` (`internal/delegation/compaction_fallback.go`) returns the disabled zero value unless `Config`, `Targets`, `ResolveModel`, and `ProviderFactory` are all non-nil, the resolved reference is non-empty, and the delay for the main model's provider alias is positive. The resolved reference is the trimmed `Config.Models.Effective.CompactionFallback`; a blank reference disables the fallback. Otherwise it returns a `CompactionFallback` whose `Resolve` runs on demand.
- Delegated children read their config through `childFallbackConfig` (`internal/delegation/bootstrap.go`). When `CurrentEffective` is set, its result replaces `Models.Effective` in a copy of the config, so a profile switch reaches children built afterwards. Provider config is not changed.
- `delegation.CompactionFallbackTargets` memoizes built compaction providers. It is separate from `provider.Resolver`, which memoizes model resolutions.

Related: [prompt caching](prompt-caching.md), [diagnostics](diagnostics.md), [advisor](advisor.md), [MCP](mcp.md), [Claude subscription](claude-subscription.md).
