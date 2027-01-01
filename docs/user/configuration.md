# Configuration reference

Steiner is configured with YAML files, a small set of environment variables, and command-line flags. This page is the reference for every config field, its type, default and constraints, plus file locations, precedence, environment variables, expansion syntax and project trust.

For provider and model recipes (aliases, profiles, selection), see [Provider and model setup](provider-and-model-setup.md). Command-line flags are listed in [CLI](cli.md).

## File locations and precedence

Sources are applied in this order; later sources win:

1. Compiled defaults.
2. Global config: `~/.config/steiner/config.yaml` (under `$HOME`).
3. Project config: `<project>/.steiner/config.yaml`, applied only once the project is trusted (see [Project trust](#project-trust)).
4. [Environment variables](#environment-variables), except the `STEINER_MODEL` selector.
5. Repeatable [`--set` overrides](#command-line-overrides), in command-line order.
6. The `STEINER_MODEL` selector, then applicable dedicated flags, including `--profile`, `--model`, `--verbose` (sets `logging.level` to `debug`) and `--unsafe` (sets `sandbox.enabled` to `false`). For runtime logging, `--log-file` and `--compaction-log-file` take precedence over `logging.file` and `logging.compaction_log_file`, respectively.

Both files are optional and neither is created for you. `--config <path>` replaces the project config path (the global file is still read); unlike the default path, that file must exist. With no providers, models or profiles configured, starting a session fails with `no model configured`; inspection commands such as `steiner config` still work.

Maps generally merge by key across files (providers, model definitions, profiles, tools, MCP and LSP servers, `limits.tool_timeouts`, and many string maps inside them). Scalars and lists are replaced by the later file. Provider `headers`, model `params` and `extra_params`, and custom tool `parameters` are replacement maps; see [Command-line overrides](#command-line-overrides).

Unknown structured configuration fields are rejected. Map entries have their own validation rules. Durations are Go duration strings such as `250ms`, `30s`, `5m` or `1h`. A leading `~/` is expanded to your home directory in these path fields: `logging.file`, `logging.compaction_log_file`, `diagnostics.dir`, `lsp.cache_dir`, `paths.writable_paths`, `paths.blocked_paths`, `paths.exclude_paths`, `sandbox.host_mounts.<index>.path`, `sandbox.windows_launcher_path`, `tools.<name>.exec`, `project_context.extra_files` and `project_context.ignore_files`.

`steiner config` prints the resolved configuration. It includes secrets in the output, so redact before sharing.

## Command-line overrides

Use `--set PATH=YAML_VALUE` to apply a configuration patch for one invocation. The flag is repeatable, and assignments apply in order. Commands that do not load configuration accept the flag but do not parse or validate its assignments. For example, the second assignment wins here:

```bash
steiner --set 'limits.max_turns=3' --set 'limits.max_turns=7' config
```

The path consists of dot-separated key segments. Segments are strings, including names that look like YAML scalars. Use a Go double-quoted string literal for a segment containing a dot, whitespace, a quote, an equals sign or brackets. List indices are not supported; assign the whole list instead. Shell quoting protects the assignment from the shell:

```bash
steiner --set 'paths.exclude_patterns=["**/a,b/**", "**/c/**"]' config
steiner --set 'sandbox.host_mounts=[{path: /tmp/one, mode: ro}, {path: /tmp/two, mode: rw}]' config
steiner --set 'models.definitions."claude.4".provider=local' --set 'models.definitions."claude.4".id=claude-set' config
```

The model example requires a configured `local` provider, for example:

```yaml
providers:
  local:
    type: ollama
    base_url: http://localhost:11434/v1
```

Without that provider, the example fails with a combined-config error. Named models must already exist or be defined sufficiently for validation.

The right-hand side is exactly one YAML value. Blank values, top-level `null`, and YAML comments are rejected. A nested `null` leaves a typed patch field unset; inside freeform data it can be a null value. Unlike config file values, `--set` values do not expand environment variables. Quote values that must be strings rather than YAML booleans or numbers. For a boolean field, `--set 'sandbox.enabled=false'` is valid, while `--set 'sandbox.enabled="false"'` is a string and is rejected. Path fields still receive the home-directory expansion described above.

Each assignment follows the file merge rules. Lists replace the previous list, and `[]` clears a list. Most maps merge by key, so `{}` does not clear them. Provider `headers`, model `params` and `extra_params`, and custom tool `parameters` replace the whole map in file merging too. Each `--set` is one patch, so a nested path replaces the map and drops its siblings. Assign the complete map to keep other entries; `{}` clears each of these replacement maps, including provider headers.

A `--set` assignment overrides the environment for the same field. If an integer environment variable is malformed, parsing it is skipped only when `--set` assigns that same field; an unrelated malformed integer still fails. `STEINER_MODEL` is a separate model selector, not a `--set` config field. A valid `STEINER_MODEL` overrides a profile `default_model` assigned with `--set`; `--model` takes precedence over `STEINER_MODEL`. Applicable dedicated flags take precedence over `--set`.

For safety, `--set` rejects `providers.<name>.api_key`, `search.kagi_api_key` and `search.brave_api_key`, including when supplied inside an object assignment. `providers.<name>.api_key_env` is allowed. Other fields can still contain sensitive data: command arguments can be exposed through shell history, process listings and scripts, so do not put secrets in `--set` values.

`steiner config` displays the resolved configuration with overrides but does not save patches or grant project trust. It can display secrets, so redact its output before sharing. `--set` does not grant, persist or remove project trust or change how approvals are enforced. Safety and approval settings that trusted YAML can set can also be set with `--set` and take effect.

When final validation fails with `--set`, some errors with fixed field text appear as `invalid combined config after --set: <message> (supplied paths: ...)`. Other validation errors and profile resolution failures withhold the underlying cause and use `invalid combined config after --set (supplied paths: ...)`. The listed paths are the supplied paths, not necessarily the cause.

## Environment variables

Only the variables below override configuration; there is no generic `STEINER_` prefix mapping. Integer variables that do not parse make config loading fail unless a `--set` assignment overrides the same field. Steiner reads a few other variables outside config loading: `STEINER_GITHUB_TOKEN` for update checks (see [Installation](installation.md)), `STEINER_USAGE_TELEMETRY` and `STEINER_USAGE_TELEMETRY_RUN` for usage telemetry (see [Usage and cache statistics](usage.md)), the variable named by `providers.<name>.api_key_env`, and any variable referenced by `${VAR}` expansion below.

| Variable | Effect |
| --- | --- |
| `STEINER_MODEL` | Active orchestrator model: a `models.definitions` alias or `provider/model-id`. An invalid value is silently ignored. `--model` wins over it; an invalid `--model` is also silently ignored. |
| `STEINER_SUB_AGENTS_MAX_PARALLEL` | Sets `sub_agent.max_parallel`. |
| `STEINER_TUI_FPS` | Sets `tui.fps`. |
| `STEINER_MAX_TURNS` | Sets `limits.max_turns`. |
| `STEINER_MAX_TOKENS` | Sets `limits.max_tokens`. |
| `STEINER_TOOL_OUTPUT_MAX_BYTES` | Sets `limits.tool_output_max_bytes`. |
| `STEINER_MAX_PARALLEL_TOOLS` | Sets `limits.max_parallel_tools`. |
| `STEINER_LOG_LEVEL` | Sets `logging.level`. |
| `STEINER_LOG_FILE` | Sets `logging.file`. |
| `STEINER_COMPACTION_LOG_FILE` | Sets `logging.compaction_log_file`. |
| `KAGI_API_KEY` | Fills `search.kagi_api_key` when it is empty. |
| `BRAVE_API_KEY` | Fills `search.brave_api_key` when it is empty. |
| `STEINER_TRUST_PROJECT_CONFIG` | `1` or `true` trusts the current project's config for this run without prompting. Nothing is persisted. See [Project trust](#project-trust). |

## Environment variable expansion in config values

Scalar values in config files can reference environment variables. Keys and comments are never expanded.

| Form | Result |
| --- | --- |
| `${VAR}` | Value of `VAR`. Loading fails if `VAR` is unset. A set but empty `VAR` expands to an empty string. |
| `${VAR:-default}` | Value of `VAR` if set and non-empty, otherwise `default` (itself expanded). `${VAR:-}` allows an empty value. |
| `$VAR` | Same as `${VAR}`; has no default syntax. |
| `$$` | A literal `$`. |

Backslash is not an escape character. An unquoted expansion is re-typed after substitution, so `max_attempts: ${RETRIES:-5}` and `enabled: ${FLAG:-true}` work; quoted values stay strings.

An undefined variable aborts loading at the first file that references one. The error lists every undefined variable in that file with its line, YAML path and name.

```yaml
providers:
  openai:
    type: openai
    base_url: ${OPENAI_BASE_URL:-https://api.openai.com/v1}
    api_key: ${OPENAI_API_KEY}
```

## Project trust

The first time Steiner runs in a directory it has not seen, it asks whether to trust that project before applying `.steiner/config.yaml`. The prompt appears whether or not the project has a config file. The trust key is the symlink-resolved absolute working directory, not a discovered git root, so a subdirectory of a trusted project prompts again.

When the project has a config, the dialog lists each leaf setting it overrides, compared against your global config (or the compiled defaults where the global file does not set it). Security-relevant fields are flagged with a leading `!`: `sandbox`, `permissions`, `shell.bash_path`, `paths.writable_paths`, `paths.blocked_paths`, `paths.project_root_only`, `mcp.servers.<name>.transport`, `command`, `args`, `env`, `url`, `headers`, `approval` and `trust_annotations`, `lsp.servers.<name>.command`, `args` and `env`, `tools.<name>.exec` and `subcommand`, and `providers.<name>.base_url`, `headers`, `api_key` and `api_key_env`. Existing values of `api_key` fields and anything under `headers` or `env` are shown as `(set)`. Project values are shown unexpanded, so `${VAR}` shows which variable would be used. If the project YAML fails to parse, the dialog shows the parse error instead of the diff.

Dialog styling comes only from your user-level TUI preferences. If those preferences cannot be loaded or their background colours are invalid, the dialog falls back to the default styles. Warnings are buffered and never written while the dialog is open. Runtime commands defer them before config load and flush them once the runtime logger is configured: when a runtime log file is set (`--log-file`, or `logging.enabled` with `logging.file`) they go to the sibling `.slog` file, and when no log file is set the runtime slog writer is `io.Discard`, so they are discarded by design. A build failure after logging is configured leaves the warning once in that `.slog` file before the writer closes. If the file log sink fails to open after the slog writer is configured, buffered warnings are flushed to that configured writer before it closes, so they land once in the `.slog` file (or are discarded when the configured level excludes them). Failures before logger configuration also flush through the default handler to stderr. Other commands emit each buffered warning through `slog` after the trust flow returns, which writes to stderr when no logger is installed.

Choices:

- `a` Always trust: recorded in `~/.config/steiner/trusted_projects.json`; later config changes do not prompt again.
- `s` This session only: nothing is written.
- `d` Deny and exit: the default; `Esc` and `Ctrl-C` choose it. The process exits non-zero.

There is no revoke command: edit or delete `trusted_projects.json`. A corrupt or unrecognised-version file is deleted with a one-time notice; a read, lock, or permission error is fatal and leaves the file untouched. Inspecting the store (including `steiner config`) creates `~/.config/steiner` and the sibling `trusted_projects.json.lock` lock file when they are missing, and fails when either cannot be created.

Steiner holds that lock file while it reads and rewrites the store, so concurrent processes keep each other's trust decisions. Windows uses `LockFileEx` for cross-process locking. AIX and filesystems that do not support advisory file locking are exceptions: Steiner continues without the lock and does not report it, so trust decisions written by separate processes at the same moment can be lost.

The dialog needs an interactive terminal. With `--exec` or without a TTY, an untrusted project makes Steiner exit non-zero unless you pass `--trust-project-config` or set `STEINER_TRUST_PROJECT_CONFIG=1` (or `true`). Both trust the project for that run only. `steiner oneshot` follows the same rule.

`steiner config` never prompts: it prints the resolved config including the project layer, prefixed with `# project <root> is NOT trusted` when the project is not in the trust store.

`--unsafe` and project trust are independent of each other. [`--set`](#command-line-overrides) does not grant, persist or remove project trust.

Integrations that build a runtime with their own project-trust decision can select user-only configuration (`ProjectTrustIgnore`) or pass an already trusted decision directly, skipping the trust store read and prompt. The ordinary CLI flow above is unchanged.

## Top-level keys

| Path | Type | Default | Description |
| --- | --- | --- | --- |
| `providers` | map | empty | Model API connections. See [`providers` block](#providers-block). |
| `models` | block | see section | Model definitions, discovery and profiles. See [`models` block](#models-block). |
| `limits` | block | see section | Turn, token, timeout and concurrency limits. See [`limits` block](#limits-block). |
| `sandbox` | block | enabled | Subprocess sandbox. See [`sandbox` block](#sandbox-block). |
| `permissions` | block | see section | Host capabilities granted to the sandbox. See [`permissions` block](#permissions-block). |
| `sub_agent` | block | enabled | Delegated child agents. See [`sub_agent` block](#sub_agent-block). |
| `advisor` | block | disabled | Stronger-model advisor. See [`advisor` block](#advisor-block). |
| `oneshot` | block | see section | Oneshot closeout. See [`oneshot` block](#oneshot-block). |
| `desktop_notifications` | block | disabled | Desktop notifications. See [`desktop_notifications` block](#desktop_notifications-block). |
| `update_check` | block | enabled | Startup update check. See [`update_check` block](#update_check-block). |
| `tools` | map | empty | Custom subprocess tools. See [`tools` block](#tools-block). |
| `project_context` | block | see section | Extra files added to the prompt. See [`project_context` block](#project_context-block). |
| `paths` | block | see section | Filesystem access limits. See [`paths` block](#paths-block). |
| `logging` | block | see section | Session log files. See [`logging` block](#logging-block). |
| `diagnostics` | block | disabled | Structured diagnostics capture. See [`diagnostics` block](#diagnostics-block). |
| `context_management` | block | see section | Context management baseline. See [`context_management` block](#context_management-block). |
| `search` | block | unset | Web search backend. See [`search` block](#search-block). |
| `mcp` | block | enabled | MCP servers. See [`mcp` block](#mcp-block). |
| `lsp` | block | disabled | Language servers. See [`lsp` block](#lsp-block). |
| `modes` | block | see section | Execution mode default. See [`modes` block](#modes-block). |
| `shell` | block | platform default | Shell used by the `bash` tool. See [`shell` block](#shell-block). |
| `tui` | block | see section | Interactive UI settings. See [`tui` block](#tui-block). |

TUI appearance preferences (accent, sidebar, backgrounds) are not config keys; they live in `~/.config/steiner/prefs.yaml`. See [Interactive mode](interactive.md).

## `providers` block

A map of named provider connections. The key is an arbitrary name that `models.definitions.<alias>.provider` and `provider/model-id` references use. Setup recipes are in [Provider and model setup](provider-and-model-setup.md).

| Path | Type | Default | Description |
| --- | --- | --- | --- |
| `providers.<name>.type` | string | none | Required. One of `openai_compat`, `ollama`, `lmstudio`, `openrouter`, `openai`, `anthropic`, `gemini`, `litellm`, `codex`, `opencode_go`, `opencode_zen`, `mistral`, `claude_subscription`. See [Provider types](#provider-types). |
| `providers.<name>.base_url` | string | per type | API endpoint. Required for `openai_compat`, `ollama`, `lmstudio` and `litellm`. |
| `providers.<name>.api_key` | string | none | API key. Prefer `api_key_env` or `${VAR}` to keep secrets out of files. |
| `providers.<name>.api_key_env` | string | none | Name of an environment variable holding the API key, read at startup. `api_key` wins when both are set. |
| `providers.<name>.headers.<header>` | string | none | Extra HTTP header sent with every request to this provider. |
| `providers.<name>.timeout` | duration | unset | Timeout for each request attempt, covering headers, body and streaming. Unset means no overall request timeout, and a 30s response-header timeout applies instead. Setting a timeout bounds the whole request, including headers, and replaces the header timeout. Retries replay the request, so one call can take up to `retry.max_attempts` times `timeout` plus backoff. |
| `providers.<name>.prompt_cache_ttl` | duration | `5m` anthropic, `60m` claude_subscription, `30m` openai and codex, `0` otherwise | How long Steiner presumes the provider prompt cache stays warm after a successful request. A positive value enables the cache expiry estimate in the sidebar and status bar; `0` disables it; negative is invalid. Other provider types default to `0`, so set this key explicitly for them. Because `compaction_fallback_after` is unset by default and inherits this value, `0` also disables the compaction fallback unless `compaction_fallback_after` is set explicitly. See [Cache expiry indicator](context-management.md#cache-expiry-indicator). |
| `providers.<name>.compaction_fallback_after` | duration | unset, uses `prompt_cache_ttl` | Idle time after which compaction may use the selected profile's explicit `compaction_fallback`. It controls fallback selection only and does not affect the cache expiry estimate. `0` disables the fallback; negative is invalid. See [Compaction fallback](context-management.md#compaction-fallback). |
| `providers.<name>.codex.min_request_interval` | duration | `0s` | `codex` only. Minimum gap between consecutive requests; `0` disables pacing. |

### Provider types

| Type | `base_url` | Credentials | Notes |
| --- | --- | --- | --- |
| `openai_compat` | required | `api_key` or `api_key_env` optional | Any OpenAI chat-completions compatible server. |
| `ollama` | required, e.g. `http://localhost:11434/v1` | optional | Ollama through its OpenAI-compatible API. |
| `lmstudio` | required, typically `http://127.0.0.1:1234/v1` | optional | LM Studio's local server. |
| `litellm` | required | optional | LiteLLM gateway. A 429 without `Retry-After` has its delay parsed from the body; budget-exhaustion 429s are not retried. |
| `openrouter` | default `https://openrouter.ai/api/v1` | required | OpenRouter gateway. |
| `openai` | default `https://api.openai.com/v1` | required | Native OpenAI API. |
| `anthropic` | default `https://api.anthropic.com/v1` | required | Native Anthropic API. Steiner appends `/messages` to `base_url`, so a custom `base_url` must include the `/v1` suffix. |
| `opencode_go` | default `https://opencode.ai/zen/go/v1` | required | OpenCode Go gateway. Create the key in your OpenCode account. |
| `opencode_zen` | default `https://opencode.ai/zen/v1` | required | OpenCode Zen gateway. |
| `mistral` | default `https://api.mistral.ai/v1` | required | Mistral La Plateforme, through its OpenAI-compatible API. |
| `codex` | optional | ignored | OpenAI Codex subscription. Sign in with `steiner login codex`; authentication uses that OAuth login, not `api_key`. |
| `claude_subscription` | rejected | rejected | Runs your signed-in `claude` CLI. `base_url`, `api_key`, `api_key_env`, `headers` and `timeout` are rejected. See [Claude subscription](claude-subscription.md). |
| `gemini` | none | required | Accepted by validation but not supported at runtime; do not use. |

"Required" credentials mean one of `api_key` or `api_key_env` must be set, or validation fails.

## `models` block

Model definitions, discovery and named profiles. A profile assigns models to roles; a definition (alias) persists settings for one model. Every selection accepts a raw `provider/model-id` reference, so an alias is only needed to persist settings or give a model a short name. Selection order, aliases and profile usage are in [Provider and model setup](provider-and-model-setup.md).

No profile is required. Every declared profile must set `default_model`, and profiles never inherit from each other. Without `--profile`, the profile named `default` is used; if there is none, role assignments are unselected and `--model` or `STEINER_MODEL` still sets the orchestrator model.

| Path | Type | Default | Description |
| --- | --- | --- | --- |
| `models.discovery_enabled` | bool | `true` | Discover models from configured providers. `false` skips provider enumeration and network refresh; the chooser lists configured entries only. |
| `models.definitions.<alias>.provider` | string | none | Required. Name of a key in `providers`. |
| `models.definitions.<alias>.id` | string | none | Required. Model ID as the provider's API expects it. |
| `models.definitions.<alias>.params` | map[string]any | none | Request parameters sent in the request body, such as `temperature`, `top_p`, `top_k`. |
| `models.definitions.<alias>.extra_params` | map[string]any | none | Additional provider-specific body parameters. |
| `models.definitions.<alias>.prompt_suffix` | string | none | Text appended to the last user message of each request. |
| `models.definitions.<alias>.vision` | bool or null | null | `false` strips image attachments from requests to this model with a warning. Unset assumes vision support. |
| `models.definitions.<alias>.retry.enabled` | bool | `true` | Retry transient and rate-limit errors. Usage and quota limit errors are never retried. |
| `models.definitions.<alias>.retry.max_attempts` | int | `5` | Total attempts including the first; at least 1. |
| `models.definitions.<alias>.retry.initial_backoff` | duration | `250ms` | Wait before the first retry; greater than zero. |
| `models.definitions.<alias>.retry.max_backoff` | duration | `5s` | Cap on exponential backoff; at least `initial_backoff`. |
| `models.definitions.<alias>.retry.retry_after_max` | duration | `60s` | Longest `Retry-After` wait honoured; at least `initial_backoff`. |
| `models.definitions.<alias>.prompts.system` | string | none | Replaces the default system prompt for this model. Identity, delegation, advisor and LSP guidance, the workflow section including its working rules, tool batching, and output voice still render around the override; sandbox and execution modes are replaced. |
| `models.definitions.<alias>.prompts.system_suffix` | string | none | Appended after the default preamble. |
| `models.definitions.<alias>.prompts.compaction` | string | none | Replaces the compaction prompt for this model. |
| `models.definitions.<alias>.advanced.limits.context_window` | int | resolved from metadata | Context window in tokens. An explicit value wins over discovered metadata. If nothing resolves, `32768` is used. |
| `models.definitions.<alias>.advanced.limits.max_output_tokens` | int | resolved from metadata | Maximum tokens per response. If nothing resolves, `4096` is used. |
| `models.definitions.<alias>.advanced.limits.compaction_threshold_tokens` | int | 70% of the context window | Prompt-token count that triggers compaction; greater than zero and below the resolved context window. |
| `models.definitions.<alias>.advanced.reasoning_echo_back` | bool or null | resolved from metadata | Whether the model's reasoning content is echoed back in later requests. |
| `models.definitions.<alias>.advanced.transport` | string | `auto` | `auto`, `openai_compat` or `anthropic`. `auto` follows models.dev metadata when available, otherwise the provider type. An explicit value overrides metadata. |
| `models.definitions.<alias>.advanced.reasoning.effort` | string | unset | Reasoning effort to request, as the provider names it (for example `low`, `high`). Unset sends no reasoning field. Must not be blank and must appear in `supported_efforts` when that is set. |
| `models.definitions.<alias>.advanced.reasoning.supported_efforts` | []string | discovered | Efforts this model accepts, used to validate `effort` and fill the `/model` picker. No blank or duplicate values. Unset uses models.dev data. |
| `models.definitions.<alias>.advanced.codex.use_max_context_window` | bool | `false` | `codex` providers only (rejected otherwise). Use the catalogue's `max_context_window` when positive, else its `context_window`. |
| `models.profiles.<profile>.default_model` | string | none | Required in every declared profile. A model reference, also the fallback for roles without their own assignment. |
| `models.profiles.<profile>.advisor` | string | unset | Model for advisor calls; falls back to `default_model`. |
| `models.profiles.<profile>.compaction_fallback` | string | unset | Model for compaction when the prompt cache is presumed cold. Needs a positive effective cold-cache delay: `providers.<name>.compaction_fallback_after`, or the provider's `prompt_cache_ttl` when that key is unset. Unset disables the fallback; set `compaction_fallback_after: 0` to disable an explicit fallback. |
| `models.profiles.<profile>.sub_agents.<type>` | string | unset | Model per agent type: `explore`, `research`, `code`, `documentor`, `evaluate`, `sanity_check`, `review`, `vision`. Empty or unset assignments use `default_model`. |
| `models.profiles.<profile>.oneshot.<phase>` | string | unset | Model per oneshot phase: `plan`, `implement`, `review`. Unset phases use `default_model`. |
| `models.profiles.<profile>.workflow_handoff.<destination>` | string | unset | Model per handoff destination: `implement`, `review`, `build`. Unset destinations use `default_model`. |

The `vision` sub-agent type needs a vision-capable model. The `vision` tool is registered when sub-agent delegation is enabled; its model is `sub_agents.vision` when set, otherwise the profile's `default_model`. When the active model cannot view images, the parent routes pasted image data automatically to that vision model, which may be on a different provider than the orchestrator. A model known not to accept images is rejected before the child starts, and an unknown model that rejects the image fails the call rather than answering without it. A provider that silently discards images after returning success cannot be detected. See [Sub-agent delegation](sub-agent-delegation.md).

## `limits` block

Runtime limits for turns, tokens, timeouts and tool concurrency. The caps apply to the parent run; `tool_output_max_bytes`, `max_parallel_tools`, the `bash` cap, the `grep` deadline and MCP call timeouts also apply to each sub-agent. See [Tools](tools.md) for tool behaviour.

| Path | Type | Default | Description |
| --- | --- | --- | --- |
| `limits.max_turns` | int | `50` | Maximum agent-loop turns before the run stops. `0` removes the limit; negative is invalid. |
| `limits.max_tokens` | int | `500000` | Maximum output (completion) tokens generated across a run before it stops; at least 1. Input tokens are not counted. |
| `limits.model_call_timeout` | duration | `10m` | Longest a single provider call may take. `0` disables it. Tool work and sub-agent calls inside a turn are not covered. |
| `limits.tool_timeout_default` | duration | `30s` | Fallback timeout for MCP tool calls whose tool has no `tool_timeouts` entry; greater than zero. Built-in tools and custom tools do not use it. |
| `limits.tool_timeouts.<tool>` | duration | see below | Per-tool timeout; greater than zero. Tool names must be non-empty but are not validated against the tool registry; an unmatched name has no effect. Defaults: `bash` `600s`, `grep` `30s`. For an MCP tool the key is its registered name `mcp__<server>__<tool>`, as shown by `steiner tools`. The `bash` entry is the ceiling for the model's per-call `timeout_seconds`: a whole number of seconds, greater than zero, with no fixed maximum. Raise it for long unattended commands, for example `bash: 2h`; the request default stays `120s` unless the cap is lower. An enclosing run, sub-agent, or cancellation deadline still ends a call sooner. Values are bounded only by duration representation (about 292 years); on 32-bit builds the int conversion clamps at about 68 years. The `grep` entry is enforced cooperatively: an interrupted search returns an error instead of partial results. The deadline is checked between directory entries and before each file scan, so regex matching on one file or a blocking filesystem operation can run past it. `read` has no enforced deadline; a `read` entry has no effect. Custom subprocess tools use `tools.<name>.timeout` instead. |
| `limits.tool_output_max_bytes` | int | `65536` | Output kept from one tool call; the rest is truncated. At least 1. |
| `limits.max_parallel_tools` | int | `4` | Parallel-safe tool calls run concurrently in one turn, including built-in read-only tools, LSP tools and MCP tools with a read-only hint. At least 1; `1` is serial. Separate from `sub_agent.max_parallel`. |

## `sandbox` block

Sandbox for `bash` and subprocess tools, using Bubblewrap on Linux and MXC on Windows. What the sandbox isolates, how approvals interact with it and platform limits are in [Sandboxing](sandboxing.md).

| Path | Type | Default | Description |
| --- | --- | --- | --- |
| `sandbox.enabled` | bool | `true` | Enable the sandbox. `--unsafe` forces `false`. |
| `sandbox.warning_on_unsupported_platform` | bool | `true` | Control the `--exec` warning on stdout when the sandbox is unavailable or bypassed. The interactive startup notice and oneshot warnings are not gated by this setting. |
| `sandbox.env_passthrough` | []string | `[]` | Extra host environment variable names passed to sandboxed processes. A trailing `*` matches a prefix (`MYAPP_*`). Entries must be non-empty, contain no `=`, and `*` may only be the last character. A bare `*` is rejected; use `env_passthrough_all`. |
| `sandbox.env_passthrough_all` | bool | `false` | Pass the full host environment, credentials included, with no filtering. Always prints a warning while the sandbox is enabled, regardless of `warning_on_unsupported_platform`. |
| `sandbox.bind_host_cache` | bool | `true` | Bind the real `~/.cache` read-write, so sandboxed commands read and write the host cache and share it with unsandboxed runs. `false` binds a per-project private cache directory (`.steiner/home/cache`) instead, which is pruned at startup of `go-build`, `golangci-lint` and `gh` entries older than 48 hours. |
| `sandbox.go_trimpath` | bool | `true` | Append `-trimpath` to `GOFLAGS` for sandboxed commands running in a worktree under `.steiner/worktrees`, so Go builds in every worktree share one set of build cache entries. Your effective `GOFLAGS`, including a value set with `go env -w`, is kept: Steiner reads it once per session, so a mid-session `go env -w` applies to later sessions. Nothing is appended when it carries any `-trimpath` token, `-trimpath=false` included, or when the command carries its own `GOFLAGS`. Set `false` if your tests locate source files through `runtime.Caller`. |
| `sandbox.host_mounts.<index>.path` | string | none | Host path to mount; `~/` expands. |
| `sandbox.host_mounts.<index>.mode` | string | read-only | `rw` for writable access; anything else mounts read-only. |
| `sandbox.windows_launcher_path` | string | none | Absolute path to a Windows MXC launcher (`wxc-exec.exe`); `~/` expands and relative paths are rejected. Ignored on other platforms. It only locates a file: an embedded launcher and a `wxc-exec.exe` beside the Steiner executable are looked up first, and the located launcher must still match the pinned version's SHA-256 and signature. |

## `permissions` block

Opt-in host capabilities for the sandbox. See [Sandboxing](sandboxing.md).

| Path | Type | Default | Description |
| --- | --- | --- | --- |
| `permissions.docker` | bool | `false` | On Linux, `false` masks existing known Docker socket paths and unsets `DOCKER_HOST`; `true` skips those restrictions. Windows MXC does not enforce or verify Docker isolation. |

## `sub_agent` block

Delegated child agents. Behaviour, agent types and worktrees are in [Sub-agent delegation](sub-agent-delegation.md). Per-type models are set in `models.profiles.<profile>.sub_agents`.

| Path | Type | Default | Description |
| --- | --- | --- | --- |
| `sub_agent.enabled` | bool | `true` | `false` removes all delegation tools. The constraints below apply only when enabled. |
| `sub_agent.orchestration_level` | string | `standard` | `standard` or `low`. `low` omits the delegation-steering sections of the system prompt. |
| `sub_agent.max_turns` | int | `120` | Turn cap for each child run; at least 15. |
| `sub_agent.max_tokens` | int | `400000` | Maximum output (completion) tokens per child run; at least 1. |
| `sub_agent.max_parallel` | int | `3` | Session-wide cap on running children. Extra spawns queue; more than twice this many outstanding (running plus queued) fail. At least 1. |
| `sub_agent.max_follow_ups` | int | `5` | Follow-up resumes allowed per child; at least 1. Each resume extends the child's turn budget. |

## `advisor` block

Optional advisor tool: a stronger model reviews the conversation and returns guidance. The model is chosen by `models.profiles.<profile>.advisor`. See [Advisor](advisor.md).

| Path | Type | Default | Description |
| --- | --- | --- | --- |
| `advisor.enabled` | bool | `false` | Enable the advisor tool. |
| `advisor.max_uses_per_run` | int | `3` | Advisor calls allowed per session; at least 1 when enabled. |
| `advisor.max_uses_per_sub_agent` | int | `1` | Advisor calls allowed per child agent; at least 1 when enabled. |
| `advisor.max_tokens` | int | unset | Output-token ceiling for advisor calls; greater than zero when set. |
| `advisor.context_reduction_threshold_tokens` | int | `64000` | Soft input-token threshold above which the advisor trims older ordinary tool output. `0` disables; any other value must be at least `48000`. The advisor model's context window can lower the effective trigger below the configured value. |
| `advisor.timeout` | duration | `180s` | Timeout for each advisor request attempt. Overrides `providers.<name>.timeout` for advisor calls only; greater than zero when set. |

## `oneshot` block

Closeout settings for autonomous `steiner oneshot` runs. Per-phase models are set in `models.profiles.<profile>.oneshot`. See [Oneshot](oneshot.md).

| Path | Type | Default | Description |
| --- | --- | --- | --- |
| `oneshot.auto_pr` | bool | `false` | Let closeout push the branch and open a PR or MR after a passing review. |

## `desktop_notifications` block

Desktop notifications from the interactive TUI. They fire when a tool approval is required and when a workflow handoff is requested; there is no run-completion notification. See [Desktop notifications](desktop-notifications.md).

| Path | Type | Default | Description |
| --- | --- | --- | --- |
| `desktop_notifications.enabled` | bool | `false` | Enable notifications. |
| `desktop_notifications.duration` | int | `0` | Display time in seconds. `0` leaves the notification until dismissed; negative is invalid. |

## `update_check` block

Background check for a newer Steiner release at startup. It runs in the interactive TUI only. See [Installation](installation.md).

| Path | Type | Default | Description |
| --- | --- | --- | --- |
| `update_check.enabled` | bool | `true` | Enable the startup check. |
| `update_check.interval_hours` | int | `6` | Minimum hours between checks; `0` checks on every startup; negative is invalid. |

## `tools` block

Custom subprocess tools registered next to the built-ins. The map key is the tool name the model sees. Names reserved by built-ins (`read`, `glob`, `grep`, `bash`, `mutate`, `fetch_url`, `workflow_handoff`) are rejected. The stdin/stdout contract a tool must follow is in [Tools](tools.md).

| Path | Type | Default | Description |
| --- | --- | --- | --- |
| `tools.<name>.exec` | string | none | Required. Executable to run; `~/` expands. |
| `tools.<name>.subcommand` | string | none | Passed to `exec` as its first argument. |
| `tools.<name>.description` | string | none | Description shown to the model. |
| `tools.<name>.parameters` | map[string]any | none | JSON Schema fragment for the tool's input. |
| `tools.<name>.timeout` | duration | none | Required; greater than zero. |

On Windows, each tool process is placed in a kill-on-close Job Object right after it starts, so when it exits normally, descendants still assigned to that job are terminated as the job closes. Other platforms do not clean up descendants after a normal exit, so background processes a tool leaves behind keep running. Attachment is best-effort and happens after the process starts, so a descendant spawned in that short window can escape the job and survive.

## `project_context` block

Extra files added to the system prompt, under a byte budget. See [Context management](context-management.md).

| Path | Type | Default | Description |
| --- | --- | --- | --- |
| `project_context.max_bytes` | int | `8000` | Byte budget for extra context files; files are truncated or skipped to fit. At least 1. |
| `project_context.max_tokens` | int | none | Deprecated alias of `max_bytes` (multiplied by 4); `max_bytes` wins when both are set. |
| `project_context.extra_files` | []string | none | Files to include, relative to the project root. A path resolving outside the root is an error; missing files and directories are skipped. |
| `project_context.ignore_files` | []string | none | Entries of `extra_files` to skip. An ignore entry matches a file by exact path, by base name, or as a trailing path suffix. Globs and directories do not match. |

## `paths` block

Filesystem access limits for file tools, including each sub-agent's tools. Exclusion semantics are in [Tools](tools.md).

| Path | Type | Default | Description |
| --- | --- | --- | --- |
| `paths.project_root_only` | bool | `true` | Restrict tools to paths inside the project root. |
| `paths.writable_paths` | []string | `[]` | When set, an allowlist that restricts mutation tools to these paths, including inside the project root. Outside the root it only adds to what `project_root_only` permits once that restriction is lifted by approval. May be inside or outside the project root; `~/` expands. |
| `paths.blocked_paths` | []string | `[]` | Paths always denied, even inside the project root; `~/` expands. |
| `paths.exclude_paths` | []string | none | Paths excluded from searches and directory walks. Relative entries are anchored to the workspace root; `~/` expands. `glob` applies them to each entry's own path, so a symlink into an excluded path is still listed by name. |
| `paths.exclude_patterns` | []string | none | Globs excluded from searches and directory walks. Braces expand before matching and one entry is capped at 256 expanded forms. A malformed entry, or one that exceeds that cap, is ignored; the interactive error log (`alt+e`) reports it, and the `internal` diagnostics stream receives the same message when enabled. Syntax is in [Tools](tools.md#paths-and-exclusions). |

## `logging` block

Session log files. Treat log files as sensitive: they can contain prompts and tool output. The `--log-file` flag overrides `logging.file` and enables logging for the run.

| Path | Type | Default | Description |
| --- | --- | --- | --- |
| `logging.enabled` | bool | `false` | Write the session log to `logging.file`. |
| `logging.level` | string | `info` | `trace`, `debug`, `info`, `warn` or `error`. |
| `logging.file` | string | `~/.local/share/steiner/steiner.log` | Log path; required, `~/` expands. JSONL, appended across runs and rotated by size. |
| `logging.thinking_chunk` | bool | `false` | Include reasoning chunks in the log. |
| `logging.assistant_chunk` | bool | `false` | Include streamed assistant chunks, which duplicate the completed assistant message record. |
| `logging.compaction_log_file` | string | none | Separate log of compaction events; `~/` expands. |

The derived logs beside the session log (the `.slog` file, and the `-mcp`, `-lsp`, `-delegation` and `-stream-errors` siblings) rotate at 20 MB, keeping 2 previous files.

## `diagnostics` block

Structured JSONL capture for measuring cache hit rates, provider calls, tool runs and TUI cost. Disabled by default and independent of `logging`: the directory is never derived from `logging.file`. Each record carries `run_id`, `build_sha` and `dirty`. Streams that write to disk are listed below; see [Usage](usage.md) for cache statistics.

| Path | Type | Default | Description |
| --- | --- | --- | --- |
| `diagnostics.enabled` | bool | `false` | Master switch. When `false` nothing is created. |
| `diagnostics.dir` | string | `$XDG_STATE_HOME/steiner/diagnostics`, else `~/.local/state/steiner/diagnostics` | Directory with one file per stream. Required when enabled; must not resolve inside the project root; `~/` expands. |
| `diagnostics.retention_days` | int | `30` | Records older than this are dropped when the writer opens; greater than zero when enabled. |
| `diagnostics.streams.cache` | bool | `false` | Prompt-cache observations (`cache.jsonl`). |
| `diagnostics.streams.provider` | bool | `false` | One record per model call, whatever the outcome (`provider.jsonl`). |
| `diagnostics.streams.tool` | bool | `false` | Tool execution and delegation traces (`tool.jsonl`). |
| `diagnostics.streams.tui` | bool | `false` | Interactive TUI timings, counts and sizes, never content (`tui.jsonl`). |
| `diagnostics.streams.internal` | bool | `false` | TUI developer error entries (`internal.jsonl`); sanitised and capped, but may still carry prompt or tool content. |
| `diagnostics.capture_bodies` | bool | `false` | Capture full message, tool and block content instead of bounded fields. Expensive, and captures prompts. |

Several processes can write the same directory: the parent run, its sub-agents and a second terminal. Cooperating processes coordinate through a per-stream lock file kept beside each stream, `<kind>.jsonl.lock`; it is created once and left in place. A writer that cannot take the lock within 100ms (5s on Windows, where peers hold the lock across a whole append), or that runs where file locking does not work, warns and drops records instead of writing without the lock, so contention can lose records but does not corrupt the stream. Each record waits synchronously for up to that bound before it is dropped, and opening the writer takes the lock once per enabled stream, so startup can wait up to the bound for each enabled stream.

Rotation is restartable. A crash during rotation leaves `<kind>.jsonl.rotate.json` and `.rot` stage files beside the stream only while the transaction is pending, and the next write finishes the rotation before appending. A crash during a record leaves an unterminated last line, which is trimmed back to the previous newline before the next record is written. Retention runs under the same lock. A rotation that fails keeps appending past the cap for at most one more cap worth of records; if the next attempt fails too, it drops records and retries every few seconds, so a stuck rotation cannot grow a stream file without bound.

Limits remain. Only writers that take the lock exclude each other, so another program touching the files can still lose or interleave records, and power loss can lose the most recent records. On Windows, steiner writers open their streams so another steiner process can rotate and prune them while they stay open; a program that opens a stream without sharing deletes can still block rotation and retention until it closes. A blocked rotation keeps appending until a retry can rotate it, or drops records once that retry stalls. Retention is not retried: it runs only when the writer opens, so a blocked prune there fails the writer's construction and the run does not start until the blocking handle is gone. A failed rotation, write, lock or tail repair logs `diagnostics writer degraded` once per writer, to the `.slog` file beside the log file (`--log-file`, or `logging.file` when logging is enabled); without a log file the warning is discarded.

## `context_management` block

Baseline context management. Applies to the parent and to each sub-agent. See [Context management](context-management.md).

| Path | Type | Default | Description |
| --- | --- | --- | --- |
| `context_management.read_annotations` | bool | `true` | Annotate a read when an identical full read (same `file_hash` and range) is already in the carried conversation. `false` keeps full read results. |
| `context_management.compaction_segments.max_count` | int | `8` | Maximum segment count, from 1 to 64. |
| `context_management.compaction_segments.max_chain_percent` | float | `12.5` | Maximum chain size as a percentage of the compaction budget, greater than 0 and at most 100. |
| `context_management.compaction_segments.max_post_compaction_percent` | float | `50` | Maximum projected post-compaction size as a percentage of the compaction budget, greater than 0 and at most 100. |

Segment settings merge field by field across config layers and are validated when config loads. Percentages use the context window as the compaction budget, limited to the effective compaction threshold when that threshold is positive.

Other compaction settings:

- `models.definitions.<alias>.advanced.limits.compaction_threshold_tokens`: model trigger.
- `models.profiles.<profile>.compaction_fallback`: fallback model.
- `providers.<name>.compaction_fallback_after`: cold-cache delay for fallback selection.
- `models.definitions.<alias>.prompts.compaction`: model compaction prompt.
- `logging.compaction_log_file`: compaction event log.

## `search` block

Backend for the `web_search` tool. Setup is in [Web search](web-search.md). The key fields can be filled from the unprefixed environment variables in [Environment variables](#environment-variables) when empty.

| Path | Type | Default | Description |
| --- | --- | --- | --- |
| `search.backend` | string | unset | `searxng`, `kagi` or `brave`. Selects which fields below are required. |
| `search.searxng_url` | string | none | SearXNG base URL. Required for `searxng`. |
| `search.kagi_api_key` | string | none | Kagi API key. Required for `kagi`. |
| `search.brave_api_key` | string | none | Brave Search API key. Required for `brave`. |

## `mcp` block

Model Context Protocol servers. MCP is on by default, but each server must be enabled individually. Approval behaviour and TUI surfaces are in [MCP](mcp.md).

| Path | Type | Default | Description |
| --- | --- | --- | --- |
| `mcp.enabled` | bool | `true` | Master switch for the MCP client. |
| `mcp.servers.<server>.enabled` | bool | `false` | Start this server. The name must not contain `__`. |
| `mcp.servers.<server>.transport` | string | `stdio` | `stdio` (subprocess) or `http`. |
| `mcp.servers.<server>.command` | string | none | Executable. Required for `stdio`; must be empty for `http`. |
| `mcp.servers.<server>.args` | []string | none | Command arguments; must be empty for `http`. |
| `mcp.servers.<server>.env.<key>` | string | none | Extra environment variable for the server process; must be empty for `http`. |
| `mcp.servers.<server>.url` | string | none | `http` or `https` endpoint. Required for `http`; must be empty for `stdio`. |
| `mcp.servers.<server>.headers.<header>` | string | none | Header sent with every request; must be empty for `stdio`. Names reserved by the MCP SDK (`Content-Type`, `Accept`, `Mcp-Protocol-Version`, `Mcp-Session-Id`, `Last-Event-Id`, `Mcp-Method`, `Mcp-Name`, and the `Mcp-Param-` prefix) are rejected. Use `${VAR}` for bearer tokens. |
| `mcp.servers.<server>.approval` | string | `ask` | `ask`, `allow` or `deny`. `deny` registers no tools. |
| `mcp.servers.<server>.trust_annotations` | bool | `false` | Honour a tool's `readOnlyHint` annotation to skip approval. |
| `mcp.servers.<server>.connect_timeout` | duration | `15s` | Time allowed to connect. Unset or `0` uses `15s`; negative is invalid. |
| `mcp.servers.<server>.allowed_tools` | []string | none | Allowlist of the server's native tool names. Unset means no restriction; `[]` registers nothing. |
| `mcp.servers.<server>.blocked_tools` | []string | none | Native tool names to drop, applied after `allowed_tools`. |
| `mcp.servers.<server>.sub_agents` | []string | none | Agent types allowed to use this server's tools. Unset or `[]` grants none. Valid types: `explore`, `research`, `code`, `documentor`, `evaluate`, `sanity_check`, `review`, `vision`. |

## `lsp` block

Optional language servers for code intelligence tools. Disabled by default; servers are never installed by Steiner. Validation runs only when `lsp.enabled` is `true`. Server setup is in [LSP](lsp.md).

| Path | Type | Default | Description |
| --- | --- | --- | --- |
| `lsp.enabled` | bool | `false` | Enable LSP tools. |
| `lsp.idle_timeout` | duration | `5m` | Stop an idle server after this long; greater than zero. |
| `lsp.request_timeout` | duration | `10s` | Timeout for one request; greater than zero. |
| `lsp.ready_timeout` | duration | `30s` | Wait for a server to finish indexing before answering anyway; greater than zero. |
| `lsp.ready_grace_period` | duration | `2s` | Grace period for servers that never report progress; greater than zero. |
| `lsp.diagnostics_window` | duration | `2s` | Time to collect published diagnostics after opening a file; greater than zero. |
| `lsp.max_results` | int | `200` | Maximum results per navigation query; greater than zero. |
| `lsp.cache_dir` | string | user cache directory | Base directory for server state; `~/` expands. |
| `lsp.servers.<name>.enabled` | bool | `false` | Enable this server. The fields below are validated only for enabled servers. |
| `lsp.servers.<name>.command` | string | none | Required. Server executable. |
| `lsp.servers.<name>.args` | []string | none | Command arguments. |
| `lsp.servers.<name>.env.<key>` | string | none | Extra environment variable for the server process. |
| `lsp.servers.<name>.file_extensions` | []string | none | Required, non-empty, each starting with `.`. Two enabled servers cannot claim the same extension (case-insensitive). |
| `lsp.servers.<name>.root_markers` | []string | none | Required, non-empty. Files or directories that identify a workspace root. |
| `lsp.servers.<name>.initialization_options` | map[string]any | none | Options passed to the server in the initialize handshake. |

## `modes` block

Execution mode at startup. Mode behaviour and switching are in [Execution modes](working-with-steiner.md#plan-and-build-modes).

| Path | Type | Default | Description |
| --- | --- | --- | --- |
| `modes.default` | string | `build` | `plan` or `build`. `plan` limits project edits to `.steiner/plans` and `.steiner/security`. |

## `shell` block

The shell that runs `bash` tool commands.

| Path | Type | Default | Description |
| --- | --- | --- | --- |
| `shell.bash_path` | string | platform default | Absolute path to the bash executable. Empty selects the platform default. The value must be absolute; Steiner checks that the executable exists when it launches a command, not at load time. |

On Unix the default is `/bin/bash`. On Windows Steiner looks for Git for Windows bash in this order and launches the resolved `usr\bin\bash.exe`:

1. `shell.bash_path` when set. A `<root>\bin\bash.exe` value is remapped to `<root>\usr\bin\bash.exe` when that file exists.
2. The `InstallPath` value under `HKLM\SOFTWARE\GitForWindows`, then `HKCU\SOFTWARE\GitForWindows`.
3. `git.exe` on `PATH`: Steiner walks up from its directory to the first ancestor containing `usr\bin\bash.exe`.
4. `usr\bin\bash.exe` under `%ProgramFiles%\Git`, `%ProgramFiles(x86)%\Git`, then `%LOCALAPPDATA%\Programs\Git`.

A `bash.exe` found under `%SystemRoot%\System32` or a WindowsApps directory is rejected: those are WSL or app-execution aliases, not Git Bash. Launching `usr\bin\bash.exe` uses the MSYS environment so Unix-style paths work. There is no PowerShell fallback: when no Git Bash is found, `bash` calls fail with an error.

A configured `shell.bash_path` is used as given apart from the remap above. Steiner does not fall back to discovery when that path is missing, is a directory, or (on Windows) is rejected: the `bash` call fails instead, and the error names `shell.bash_path`. Unix performs no executable-bit check. `shell.bash_path` is security-relevant for [project trust](#project-trust), because a project layer could otherwise point tool commands at an arbitrary executable.

## `tui` block

Interactive terminal UI settings; ignored outside the TUI. See [Interactive mode](interactive.md).

| Path | Type | Default | Description |
| --- | --- | --- | --- |
| `tui.fps` | int | `60` | Renderer frame rate, 1 to 120. Higher values reduce input latency at the cost of CPU. |
| `tui.quota_refresh_interval` | duration | `5m` | Age after which a finished run refetches subscription usage for accounts it used. `0` disables only this refresh; negative is invalid. See [Usage](usage.md). |

## Examples

Minimal local setup with Ollama:

```yaml
providers:
  local:
    type: ollama
    base_url: http://localhost:11434/v1
models:
  profiles:
    default:
      default_model: local/qwen2.5-coder:14b
```

Cloud provider (Anthropic):

```yaml
providers:
  cloud:
    type: anthropic
    base_url: https://api.anthropic.com/v1
    api_key_env: ANTHROPIC_API_KEY
models:
  profiles:
    default:
      default_model: cloud/claude-sonnet-4-5
```
