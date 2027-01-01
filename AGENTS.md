# steiner - agent manual

`steiner` is a Go coding agent for the terminal that works with hosted, subscription and local models. Optimize for bounded context, a stable cacheable prompt prefix, explicit tool use, and safe execution.

## Repo map

```text
cmd/gen-third-party-notices/ Repo tooling: writes THIRD_PARTY_NOTICES.md
cmd/steiner/             CLI entry and subcommands
internal/acp/            ACP (Agent Client Protocol) agent server for editors: session lifecycle, prompt ownership, event translation, file I/O hooks
internal/advisor/        Advisor tool: prompt building, streaming, file review
internal/agent/          Loop orchestration, state, limits
internal/config/         Config loading, merging, validation, defaults
internal/delegation/     Delegation contracts and scaffolding
internal/diagnostics/    Structured diagnostics streams: envelope, writer, rotation, retention
internal/evt/            Event vocabulary: Event envelope, EventSink, payload types, constructors, JSON marshalling
internal/filelock/       Cross-process advisory file locks on stable sibling lock files
internal/filesearch/     File picker index and ranking (git ls-files / fastwalk)
internal/fsatomic/       Atomic file replacement: temp file, fsync, rename
internal/fuzzymatch/     Shared fzf-based fuzzy matcher for pickers and file search
internal/globexpand/     Shared glob brace and zero-directory doublestar expansion for glob, grep, and exclusions
internal/history/        Prompt (input) history persistence
internal/interactive/    Interactive session orchestration: run flow, replay, session/snapshot reports, dispatch (drives internal/agent)
internal/licensescan/    Third-party module and license scanning for release notices
internal/logrotate/      Size-capped rotate-on-open for append-only log files
internal/lsp/            Language server connections (LSP protocol, tool definitions, server lifecycle)
internal/mcp/            MCP server connections (stdio transport, tool registration)
internal/metadata/       Local cache of model metadata from models.dev
internal/modelcatalog/   Provider model catalog: enumerators, cache, popularity, merge/rank
internal/notify/         Desktop notifications
internal/oauth/          OAuth flows: token exchange, refresh, PKCE
internal/oneshot/        Autonomous oneshot engine: phases, manifest, lock/resume, closeout
internal/output/         Terminal and machine-readable event renderers
internal/prompt/         Context gathering, budgeting, assembly, compaction
internal/proctree/       Windows Job Object process-tree lifecycle
internal/provider/       Model transport
internal/quota/          Subscription quota snapshots, history store, projections
internal/sandbox/        Sandboxed execution: bubblewrap (Linux), mounts, env isolation
internal/session/        Session and project-directory persistence
internal/skill/          Skill discovery and loading
internal/tool/           Registry, schema, policy, executor, output shaping
internal/tool/builtin/   Built-in tool implementations (bash, read, grep, glob, mutate, fetch_url, ...)
internal/toolpreview/    Structured, sanitized tool result previews and display sanitization
internal/tui/            Interactive TUI
internal/tui/prefs/      Persisted TUI preferences
internal/tui/theme/      TUI palettes and lipgloss styles
internal/update/         Self-update / binary update checking
internal/usagestats/     Cache hit-rate / usage stats recording
skills/                  Bundled skills
scripts/                 Standalone Node tooling for mining session logs and diagnostics (no build step, stdlib-only)
testdata/stage3/         Integration test fixtures
testdata/diagnostics/    Diagnostics stream fixtures shared by scripts/diagnostics.mjs and internal/diagnostics's TestSharedFixturesDecode
docs/                    Product/design docs and implementation notes
```

## Boundaries and invariants

* Dependency layers (high to low): `cmd/steiner` > `tui`, `acp` > `interactive` > `oneshot` > `session` > `delegation` > `advisor` > `agent` > `tool/builtin` > `output` > `evt` > `toolpreview`, `prompt`, `tool` > `provider` > `config` > `filelock`, `fsatomic`, `logrotate`. Other support packages (`diagnostics`, `metadata`, `oauth`, `quota`, `globexpand`, `usagestats`, ...) sit in the gaps according to their imports. Import downward only. depguard in `.golangci.yml` enforces the UI, `prompt` and ACP rules (`core-no-ui`, `core-no-output`, `evt-layer`, `toolpreview-layer`, `prompt-no-delegation`, `interactive-no-tui`, `steiner-acp-boundary`, `acp-sdk-boundary`); update it when layers change. `docs/internals/architecture.md` holds the package layer table.
* Core packages emit events through `internal/evt`. `internal/output` holds renderers only; core packages must not import it (depguard `core-no-output`).
* `cmd/steiner` is the composition root: wires dependencies and flags only, no business logic.
* `internal/acp` is the only package that may import the ACP SDK (depguard rule), must not import `cmd/steiner`, and core packages carry no ACP vocabulary.
* `internal/agent` must not bypass provider abstractions; concurrent tool execution must respect `MaxParallelTools`, not spawn unbounded goroutines.
* `internal/prompt` owns context assembly, stays separate from execution, and must not import `internal/delegation` (`internal/delegation/bootstrap.go` imports `internal/prompt`; the reverse would cycle).
* Context assembly order is intentional; update `internal/prompt` tests when changing precedence.
* `internal/config` owns config loading and merging.
* Core tools use structured JSON input/output only. Steiner owns the schemas and result formats; Dive (`github.com/deepnoodle-ai/dive`) implements the behaviour. MCP tool schemas and results come from third-party servers. Built-in tool list: docs/user/tools.md.
* Tools must keep output bounded and summarized.
* Skills are auxiliary context; they do not override user instructions, tool policy, repo code, or this file.
* Sub-agents receive only explicitly passed context and cannot nest.
* Tool access to paths outside the project root can require approval; in-project edits do not prompt for path approval.
* **Prompt cache integrity is load-bearing**: protect the prefix:
  * Keep static sources (preamble, agents, project context, and, for exec and oneshot runs, skills) before dynamic sources (conversation, tool summaries); don't reorder `internal/prompt/source_plan.go`. Interactive sessions exclude skills from static assembly and append length-delimited skill blocks to the conversation instead.
  * No per-turn non-determinism in the prefix (preamble, tool definitions, skills, project context); the preamble is memoized per session by `CachedSystemPreamble`.
  * Tool definition ordering stays deterministic (`internal/tool/registry.go` sorts by name; filtered subsets must not depend on map iteration order).
  * Don't remove or rename cache hints: Codex `session-id`/`thread-id` headers (`internal/provider/wire_responses.go`), Anthropic `cache_control` breakpoints (`internal/provider/anthropic_cache_breakpoints.go`), or `PromptCacheKey` assignment rules.
  * Compaction intentionally invalidates the summarized portion of the prefix; that's expected, not a bug.

## File organisation

* Use snake_case Go filenames; put tests next to source.
* Production `.go` files: target under 300 lines. Over 500 needs a split by domain or a one-line PR note naming the single cohesive concern. Platform-specific code goes in a platform-tagged file (`_<goos>.go` or a `//go:build` constraint such as `unix`); code identical across platforms goes in an untagged file.
* In `internal/tui`, keep render, update, sidebar, and event-state concerns split before files drift past the target. Same for render/event/preview-report concerns in `internal/output`.
* `cmd/steiner` constructs and wires only: no config projection, policy validation, or output rendering; put those in `internal/interactive`, `internal/oneshot`, or `internal/output`. A function there that branches on config, formats user text, or implements an interface belongs in the owning package (see the layers above).
* In `internal/tui`, `applyEvent` and `updateDispatch` stay routers with one named method per event family.
* Do not create `util`, `helper`, or `common` packages; shared code lives in the package that owns the domain.
* Branch from `origin/main` unless told otherwise.

## Complexity and lint

* gocyclo limit is 15. Do not add `.golangci.yml` baseline exclusions for production code; refactor instead. `//nolint:gocyclo` is allowed only on pure dispatch routers (type or value switches fanning out to handlers), with a reason.
* Functions over ~60 lines or nested more than 3 levels: extract named helpers.

## Work loop

1. Inspect nearby code, call sites, and the smallest relevant tests before editing.
2. Prefer `mutate` for file mutations; do not expose `apply_patch`, `write`, or `edit` to agents.
3. Keep changes minimal and package boundaries intact.
4. Write comprehensive unit and functional tests for new functionality.
5. Run `gofmt -w <files>` after Go edits.
6. Run targeted tests while iterating; run `make check` once before finishing.
7. If checks fail or cannot run, report the exact command and reason.
8. Every bug fix adds a regression test; a refactor that changes a function's branches needs tests for those branches first.

Commands:

```bash
gofmt -w <files>
goimports -w <files>
go test ./path/to/pkg -run TestName
make check   # tidy-check, fmt-check, imports-check, build-binaries, test-race, vet, lint, vuln
```

Before finalizing Go changes, run `make check`. If a check cannot run, report the exact command and failure.

Go version: `1.26`.

## Go conventions

* Favor table-driven tests.
* Thread `context.Context` through provider, tool, and testable helper calls.
* Return errors instead of panicking except at process boundaries.
* Wrap errors as `fmt.Errorf("<lowercase action>: %w", err)`.
* Match errors with `errors.Is`/`errors.As` against sentinels or typed errors; never branch on `err.Error()` text.
* Do not silently discard production errors; comment intentional ignores.
* When two or more literals must stay in sync (e.g. an enum's allowlist and its validity set), derive one from the other instead of hand-duplicating both.
* Define interfaces at the consumer, keep them small, avoid header interfaces.
* Receiver names: 1 to 2 letters from the type name, identical across all methods of a type.
* Do not keep production wrappers that exist only for tests (e.g. `fooWith` plus a test-only `foo`); call the real function from tests.
* Add nearby tests for new or changed behavior under `internal/`, using `testdata/` for fixtures over large inline literals.
* Use `0o` octal literals; don't shadow builtins like `close`, `max`, `min`.
* Keep symbols unexported unless cross-package use requires export; exported `internal/` symbols need Godoc starting with the symbol name.
* A type or function referenced only by its own `_test.go` file is dead code, not a cross-package use; delete it or wire it up.
* TODO comments must name the follow-up action or owner, not leave open-ended debt markers.
* Do not commit no-op/stub functions that silently do nothing (e.g. a validator whose body is only `_ = arg`): implement it, remove it, or comment the concrete follow-up. Same standard applies to tests: every test needs an observable failing path (`t.Error`/`t.Fatal`); a `t.Logf` comparison asserts nothing.
* When asserting file/directory permissions in tests, compare exactly (`mode.Perm() != 0o600`) or assert absence of unwanted bits (`mode&0o077 != 0`). A subset mask like `mode&0o644 != 0o644` also passes for `0o666`/`0o777`. Don't use it.
* Shared low-level I/O helpers live in one owning package: lock files use `internal/filelock`; atomic writes use `internal/fsatomic`. No new package-local lock or temp-and-rename implementations. Two existing exceptions stay: the `oneshot` run lock uses an `O_EXCL` lock file as its exclusion record, and `internal/update/update.go`'s `replaceBinary` replaces a running executable by temp file and rename.
* New and touched code must not take variadic `...any` parameters for configuration. Use an options struct.
* Positional parameter lists longer than ~6, or with adjacent same-typed bools, take an input struct.
* Constant error messages in new and touched code use `errors.New`. Use `fmt.Errorf` only to format values or wrap with `%w`.
* Event and approval constructors with more than four string parameters take a params struct (see `evt.ModelCallFinishedParams` and `evt.ApprovalEventParams`).

## Security

* Never hardcode or commit provider credentials.
* Treat `--log-file` and `STEINER_LOG_FILE` as sensitive; they may capture prompts/tool output.

## Documentation maintenance

A code change updates its matching docs in the same commit. Doc paths (`user/`, `internals/`, `index.md`) are relative to `docs/`; "both `X.md`" means `user/X.md` and `internals/X.md`. User pages cover user-facing behaviour, internals pages internal behaviour; update each listed page the change affects. Update the README when its feature summary, safety note, or entry-point links change.

| Change | Update |
|---|---|
| `internal/evt`: event types, payloads, JSON shape | `internals/architecture.md` |
| `internal/toolpreview`: preview data, construction, display sanitization | `internals/architecture.md` |
| `internal/tool`: add/remove/rename a built-in tool | `user/tools.md`; allowlist tables in `user/sub-agent-delegation.md` if the tool appears there |
| Any config field change | `user/configuration.md` (defaults are listed inline) and `skills/configure/SKILL.md` |
| `internal/config` load/merge/validation pipeline; model metadata resolution (`internal/metadata`, `internal/modelcatalog`, provider fact sources) | `internals/configuration.md`; `user/configuration.md` if user-visible precedence or behaviour changed |
| Project trust: `internal/config/{trust_store,project_diff*,project_trust*,security_fields}.go`, `cmd/steiner/project_trust.go`, `internal/tui/{trust_dialog*,trust_flow}.go` | both `configuration.md` "Project trust" (user page incl. the security-relevant field list when `securityFieldPatterns` changes) |
| `internal/delegation`: sub-agent type or tool allowlist | `user/sub-agent-delegation.md` types and allowlist tables; `internals/sub-agent-delegation.md` if architecture, bootstrapping, or tool construction changed |
| `internal/prompt`, `internal/agent`: assembly, compaction, budgets, token estimation, context management | both `context-management.md` |
| `internal/provider`: cache hints, `PromptCacheKey` assignment, cache identity | `internals/prompt-caching.md`; `user/usage.md` if user-visible |
| `internal/usagestats`: recorder, bucketing, persistence, retention, windows, surfacing | `user/usage.md`; `internals/prompt-caching.md` |
| `internal/oneshot`: engine, phases, manifest, lock/resume, closeout, reports | both `oneshot.md` |
| Execution modes: plan/build enforcement, mode switching, `modes.default` | `user/working-with-steiner.md`; `internals/execution-modes.md`; `user/sub-agent-delegation.md` "Safety" if the `code`/`follow_up` denial scope changed |
| `internal/acp`, `cmd/steiner/acp*.go`: protocol server, session lifecycle, translation, file I/O, auth | both `acp.md`; `user/provider-and-model-setup.md` "Codex (ChatGPT sign-in)" if authenticate behaviour changed |
| `internal/mcp`: manager, transport, naming, approval, tooldefs | both `mcp.md` |
| `internal/lsp`: server types, config, tools, server lifecycle | both `lsp.md` (user page holds server setup examples); tool availability also `user/sub-agent-delegation.md` allowlists |
| `internal/diagnostics`: envelope, streams, writer/rotation/retention | `user/configuration.md` "`diagnostics` block"; `internals/diagnostics.md`; `skills/configure/SKILL.md` |
| `internal/filelock`: lock file layout, acquisition, platform degradation | the docs page of the store that adopts it; internals pages that describe on-disk locking |
| `internal/logrotate`: thresholds, rotation | `internals/architecture.md`; `user/configuration.md` logging section |
| `internal/proctree`: process-tree attachment and lifecycle | `internals/architecture.md`; `user/tools.md` for bash cleanup behaviour; `internals/mcp.md` and `user/mcp.md` for stdio server cleanup; `internals/lsp.md` for language server cleanup; `user/configuration.md` where it describes tool subprocess cleanup |
| `internal/filesearch`: index sources, exclusions, caching | `internals/file-search.md` |
| `internal/fuzzymatch`: scheme, query preparation, positions; `internal/tui` `fuzzyRank` ordering rules | `internals/fuzzy-matching.md` |
| `internal/notify`: platform driver or Service behaviour | both `desktop-notifications.md` (internals if driver interface, extension points, lifecycle, or error handling changed) |
| `internal/oauth`: flow, token store, refresh, PKCE | `user/provider-and-model-setup.md` "Codex (ChatGPT sign-in)" if setup or token storage changed; `user/configuration.md` "Provider types" if auth behaviour changed |
| Optional features: accent colour, web search, image paste, conversation forking, code simplification | `user/interactive.md` for accent colour, image paste and conversation forking; `user/web-search.md` for web search; `user/skills.md` for code simplification |
| `claude_subscription` provider | both `claude-subscription.md`; `user/provider-and-model-setup.md`, `user/configuration.md` references; `index.md` links |
| `internal/quota`, provider `quota_*` fetchers | `user/usage.md`; `internals/usage-dashboard.md` |
| `internal/sandbox`: mounts, env, wrapper resolution | both `sandboxing.md` |
| `internal/advisor`: request flow, budgets, cache profile | both `advisor.md` |
| `internal/skill`, bundled skills: discovery, invocation, or configuration | `user/skills.md` |
| `skills/security-audit/SKILL.md`: workflow, lenses, verdicts, report format, invocation | `user/security-audit.md` |
| Third-party license notices: generator, Makefile targets, release asset | `maintenance/third-party-notices.md` |
| Package boundaries, entry points, turn lifecycle, provider/tool/session/TUI architecture | `internals/architecture.md` |
| New feature or new `internal/` package | a docs page if it warrants detail, linked from `index.md`; a new package also gets a Repo map entry and a row here |

Rules for `docs/internals/` pages:

* Describe current behaviour only. No history, change narratives ("previously", "now", "legacy"), dates, issue numbers, measurement logs, or planned work; git and the issue tracker hold those.
* Verify every claim against code before writing it. Drop what you cannot verify.
* Cite symbols and file paths, never `file:line`.
* Each concept has one owning page; link to it instead of restating it. Link `docs/user/` pages instead of repeating user-facing behaviour.
* Keep pages compact: responsibilities, data flow, invariants, and non-obvious behaviour. No tutorials or essays.
* When renaming or removing a page or heading, update inbound links and anchors in docs, README, AGENTS.md, and Go comments.

Canon and consumer-file changes (prompt canon, `specialists`, skill and oneshot prompt files): follow `docs/maintenance/canon-drift-checks.md` before editing.

## Docs

Do not broadly load `docs/` or `.steiner/plans/`; read only the specific file or section needed. Prefer README plus nearby code for orientation.

Code exploration

If lsp_* tools are available, prefer them over bash, grep, and similar tools for exploring and examining Go code.
