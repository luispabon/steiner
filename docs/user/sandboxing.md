# Sandboxing and approvals

Steiner can run subprocesses inside a Linux `bubblewrap` (`bwrap`) or Windows Microsoft MXC sandbox and checks file paths before tools touch them. Some boundary violations trigger an approval prompt. This page covers what the sandbox does, what triggers an approval prompt, and what approving does. Prompt keys are listed in [Interactive mode](interactive.md).

## What the sandbox covers

Sandboxed:

- `bash` commands
- custom tools ([Tools](tools.md))
- locally launched MCP stdio servers ([MCP](mcp.md))
- language servers ([LSP](lsp.md))

Not sandboxed:

- the built-in file tools (`read`, `mutate`, `glob`, `grep`), which enforce path policy inside Steiner
- `fetch_url` and `web_search`
- remote HTTP MCP servers, which run on someone else's infrastructure

## What the sandbox is not

The sandbox limits accidental and model-driven writes. It is not a confidentiality boundary:

- The whole host filesystem stays readable, including credential files such as `~/.ssh` and `~/.aws`.
- Network access is shared with the host, so a sandboxed command can send anything it can read.
- The environment allowlist keeps credential variables out, but not credential files on disk.

Treat it as protection against mistakes, not against deliberately malicious code.

## Platform support and fallback

The sandbox works on Linux with `bwrap` on `PATH`. For oneshot status and warnings, see [Sandbox and Git limits](oneshot.md#sandbox-and-git-limits). Install it with `sudo apt-get install bubblewrap`, `sudo dnf install bubblewrap`, or `apk add bubblewrap`.

On Windows, Steiner uses Microsoft MXC `wxc-exec` when the host supports it. Windows release builds embed MXC 1.2.0. The minimum Windows builds are 24H2 26100.9278 and 25H2 26200.9278, or a later supported build. Git for Windows must provide a Bash that runs under MXC. In validation on Windows 10.0.26300.10251, Git for Windows 2.56.1 was unavailable: its Bash failed with 0xC0000142 after one retry, though sandboxed native `git.exe` worked. Git for Windows 2.98.0-rc1 with Bash 5.3.20 was active. These are observations, not a minimum Git version; the startup probe decides. Startup discovers Git Bash, validates the sandbox configuration, checks the Windows build and launcher, runs a sandboxed Bash probe, and runs an enforcement self-test. A configuration conflict, a launcher integrity failure, a failed self-test, or a cleanup failure stops startup instead of running unsandboxed. The enforcement self-test's probe file is removed only through the file object the sandboxed fixture created and the host verified, so a file that replaces the probe is reported and left in place. The two `bash -c :` checks and the plain read-only fixture run are bounded: each gets a 20-second deadline (or the caller's earlier deadline) plus up to one second for the run to settle. If one does not finish, startup stops with a hard error and never falls back to running unsandboxed. These bounds cover how long startup waits for those launches, not sandbox wrapping, starting the process, or how long the operating system takes to clean up a process that has not exited. The attested write probe keeps its own protocol deadline and synchronous wait; that deadline is not a hard bound on how long startup waits for it. An unsupported Windows build, missing launcher, missing MXC base-container tier, desktop failure, unsupported temp-directory locking, or a failed sandboxed Bash probe reports the sandbox unavailable with a reason. A missing or invalid configured Bash override can instead stop startup. Configuration validation covers the paths a session would write through, including a scoped `.git/logs` and the plan-mode directories, and creates nothing itself. Later startup can prepare scoped Git logs and the sandbox temp parent before reporting the sandbox unavailable; cleanup does not promise to remove all parent directories.

**If the sandbox is unavailable, Steiner does not refuse to run.** On macOS, on Windows when the native backend is unavailable, or on Linux when `bwrap` is missing or cannot create a namespace, Steiner starts with the sandbox unavailable and runs `bash`, custom tools, MCP stdio servers, and language servers directly on the host. It shows a warning that tools run unsandboxed. Setting `sandbox.warning_on_unsupported_platform: false` suppresses the `--exec` warning on stdout, but not the interactive startup notice. Oneshot always warns before phases. WSL2 or a Linux VM still provides the sandbox when the native backend is unavailable.

Path policy for the built-in file tools, plan-mode `mutate` limits, and MCP approval still apply without the sandbox.

## Windows

When the Windows sandbox is active, startup prints `sandbox active (Microsoft MXC)`. Microsoft documents four required diagnostic event types per execution (start, end, error and process exit) that exclude commands, paths, environment and output, with no opt-out short of disabling the sandbox; Steiner shows that disclosure in the notice, and network transmission was not verified. The startup sequence and unavailable reasons are described under [Platform support and fallback](#platform-support-and-fallback).

With the default `permissions.docker: false`, the notice adds `Docker access is not restricted on Windows.` The setting is neither enforced nor verified on Windows, and Steiner adds no Docker-specific grant or block. Treat Docker access as unrestricted. Docker Desktop endpoints and named pipe access in general have not been verified. In validation, one task-owned named pipe with a default DACL could not be opened inside the sandbox; that observation does not establish Docker isolation. Run Steiner under Linux or WSL2, where `bubblewrap` masks Docker sockets, when Docker isolation matters.

Sandboxed processes run on a hidden Steiner-owned desktop. GUI prompts are invisible and can time out. Interactive sessions use a desktop under `WinSta0`; SSH and service sessions use a private window station.

MXC permits broad host reads and network access, including loopback. Build mode grants project writes; plan mode and MCP and LSP servers see the project read-only with the plan and Git exceptions described below. The session temp directory, sandbox home and host cache are writable. Configured host mounts add read-only or writable paths. In oneshot, only the current worktree's administrative Git directory is writable, not every worktree's administrative directory. An empty writable plan directory itself can be deleted and recreated even when its parent is read-only.

Windows environment matching is case-insensitive and includes Windows runtime variables. The MXC policy keeps one entry per case-insensitive name, with the last entry winning; explicit MCP server environment entries are applied last. `TEMP` and `TMP` point to the session temp directory. By default Steiner grants the host `~\.cache` and `%LocalAppData%\go-build` read-write and leaves the cache variables alone, so sandboxed tools share the host cache; the `go-build` grant is dropped when the user cache directory cannot be resolved. With `sandbox.bind_host_cache: false`, the shared host caches are replaced by the private cache `.steiner\home\cache` and, unless already set, `GOCACHE` and `XDG_CACHE_HOME` point there. Other tool caches under `%LocalAppData%` are read-only unless they fall under a writable grant. Configured MCP server environment entries bypass the filter. Windows never removes a `.steiner\home\cache` left by an earlier private cache; delete it manually.

The protected launch directory is `%LocalAppData%\steiner\mxc`. Writable host mounts covering it, including `%LocalAppData%\steiner` or `%LocalAppData%`, are rejected at startup.

Each call starts a launcher and adds overhead. In the validation session, median trivial Bash calls took about 216 ms sandboxed and 23 ms with `--unsafe`, about 190 ms extra. About 1 in 200 sandboxed Bash calls failed to start with 0xC0000142. The tool does not retry and returns:

```text
[sandboxed bash failed to start or exited with 0xC0000142 (a known intermittent Git for Windows startup failure under MXC); the command may have run partly or not at all, so check the workspace before re-running, and re-run only if repeating it is safe]
```

No exit marker arrived, but that is not proof the command did nothing: it may have made changes and then `exec`ed a process that exited with 0xC0000142 before the marker printed. Check the workspace state before repeating a command, and repeat it only when running it twice is safe.

The startup Bash probe and the enforcement self-test each retry a launch once on this status; tool calls never retry. On denial-looking output, Windows appends `Add a sandbox.host_mounts entry in .steiner/config.yaml or re-run with --unsafe`. It does not offer an approval prompt or rerun the call unsandboxed.

MXC 1.2.0 is distributed under the MIT license. See [Third-party notices](../../THIRD_PARTY_NOTICES.md).

## Turning the sandbox off

```bash
steiner --unsafe
```

`--unsafe`, `--set sandbox.enabled=false`, or `sandbox.enabled: false` in config runs subprocesses directly on the host for the whole session. Unless `sandbox.warning_on_unsupported_platform` is false, the `--exec` warning on stdout names the source: `--unsafe`, `--set`, the project config, or the global config. The interactive startup notice is not gated by that setting. Oneshot always warns before phases. Without the sandbox there are no sandbox denial prompts. These settings do not grant project trust or change other tool approvals. See [Command-line overrides](configuration.md#command-line-overrides) and [Project trust](configuration.md#project-trust).

## Filesystem inside the sandbox

- On Linux, the host root is mounted read-only. On Windows, host paths outside writable grants are read-only. Paths keep their host locations.
- The project root is writable in build mode.
- On Linux, `/tmp` is a session directory under `.steiner/tmp/sandbox-tmp/`. It persists across tool calls and is cleared on `/clear`, `/resume`, `/fork`, and exit. If it disappears mid-session, Steiner recovers it and warns once that files written there earlier are lost.
- The sandbox home, `.steiner/home/`, holds tool state and persists across sessions. Delete it to reset.
- On Linux, when `~/.cache` exists, the host cache is mounted read-write at its host path. With the default `sandbox.bind_host_cache: true`, sandboxed commands read and write the host `~/.cache`, sharing it with unsandboxed runs: the sandbox is not a cache isolation boundary. Set `sandbox.bind_host_cache: false` to mount a private cache (`.steiner/home/cache/`) in its place instead, so sandboxed tools cannot poison the cache used by unsandboxed runs. The first builds are then slower.
- On Linux, a private cache is pruned at startup: entries in the `go-build`, `golangci-lint`, and `gh` caches older than 48 hours are removed, including compile outputs that are still being reused, so each one costs a rebuild. Only files inside two-hex shard directories are pruned; bookkeeping files and unknown tool state are kept. This runs only when the sandbox is active and `sandbox.bind_host_cache` is false. Pruned entries are rebuilt on demand, so the first build after a long pause is slower.
- On Linux, a `.steiner/home/cache/` left by an earlier private cache is removed at startup when `sandbox.bind_host_cache` is true (the default): when no other live Steiner session in the project is using it, Steiner renames it and deletes it in the background, and a partial removal is finished on the next startup. On Windows, delete `.steiner\home\cache` manually.
- On Linux, `/dev` is minimal and `/proc` is fresh.
- On Linux, Docker sockets are masked and `DOCKER_HOST` is unset unless `permissions.docker: true`. Docker access is equivalent to root on the host, so only enable it when you mean to. A `docker context` that uses `ssh://` is not covered.
- MCP stdio servers and language servers always see the project read-only, with the same writable exceptions as plan mode below.

`sandbox.host_mounts` mounts extra paths. Everything is already readable, so use them for writable access outside the project:

```yaml
sandbox:
  host_mounts:
    - path: /var/log
      mode: rw    # default is ro
```

See the [`sandbox` block](configuration.md#sandbox-block) and [`permissions` block](configuration.md#permissions-block).

When a session has extra writable roots, each must be an absolute existing directory. Symlinks are resolved, duplicates are removed, and roots overlapping the project root, working or write root, worktree, Git metadata, sandbox temp or state paths, `paths.blocked_paths`, or `sandbox.host_mounts` are rejected. On Linux each root is bind-mounted at its own path, writable in build mode and read-only in plan mode, before configured host mounts. On Windows each root is an ordinary grant with the same modes: read-write in build mode and read-only in plan mode, validated with the other grants. Windows startup rejects an invalid or blocked root before checking the platform or creating the sandbox temporary directory.

### Oneshot write scope

With an active sandbox, oneshot uses the run worktree as its writable checkout and keeps its `.git` pointer read-only. Shared Git `objects`, `refs` and `logs` directories are writable, as is `reftable` when present. On Linux, all `worktrees` administrative metadata is writable. On Windows, only the current worktree's administrative directory is writable. Refs for other branches can change. The common Git root, hooks, config, `info` and `packed-refs` are not writable. Operations requiring changes to `packed-refs` or `rr-cache` are unavailable; even deleting a loose ref may require a `packed-refs` lock with Git's files backend.

This scope contains main checkout writes, not shared Git metadata changes. `objects/info/alternates`, worktree Git configuration and repository contents remain untrusted. The sandbox home under the main root remains writable, as do the normal temporary and cache mounts and any permitted external host mounts. Writable host mounts overlapping the checkout or scoped Git paths are rejected. See [Oneshot sandbox and Git limits](oneshot.md#sandbox-and-git-limits) for fallback and host Git risks.

### Plan mode

In plan mode, sandboxed `bash` and custom tools see the project read-only, except:

- `.steiner/plans/` and `.steiner/security/`, only when they are real directories inside the project and not symlinks
- `.git`, and for a linked worktree its git directory and the shared repository directory, so plan-mode `bash` can stage, commit, and create branches. Oneshot uses the narrower Git scope above instead.

A symlinked `.steiner`, sandbox home, or sandbox temp directory is rejected rather than granted writable access. Steiner still writes saved bash output under `.steiner/tmp/bash-output/` itself, but sandboxed commands cannot write there in plan mode.

Without a working sandbox, plan-mode `bash` and custom tools can write anywhere your user can, so plan mode is not a filesystem guarantee in that state. See [Execution modes](working-with-steiner.md#what-each-mode-allows).

## Environment variables

Sandboxed processes receive only allowlisted host variables:

| Group | Variables |
|-------|-----------|
| Core | `PATH`, `HOME`, `TERM`, `LANG`, `LC_*`, `TZ`, `SSH_AUTH_SOCK`, `EDITOR`, `VISUAL`, `SHELL`, `USER`, `LOGNAME`, `XDG_RUNTIME_DIR` |
| Proxy | `HTTP_PROXY`, `HTTPS_PROXY`, `FTP_PROXY`, `NO_PROXY`, and lowercase `http_proxy`, `https_proxy`, `ftp_proxy`, `no_proxy` |
| TLS trust | `SSL_CERT_FILE`, `SSL_CERT_DIR`, `CURL_CA_BUNDLE`, `REQUESTS_CA_BUNDLE`, `NODE_EXTRA_CA_CERTS`, `GIT_SSL_CAINFO` |
| Go | `GOFLAGS`, `GOPROXY`, `GOPRIVATE`, `GOSUMDB`, `GONOSUMDB`, `GOTOOLCHAIN`, `GOPATH`, `GOCACHE`, `GOMODCACHE` |
| Rust | `CARGO_HOME`, `RUSTUP_HOME` |
| Node | `NODE_OPTIONS` |
| Python | `PYTHONPATH`, `VIRTUAL_ENV`, `PYENV_ROOT` |
| Java | `JAVA_HOME` |
| XDG | `XDG_CONFIG_HOME`, `XDG_DATA_HOME`, `XDG_CACHE_HOME`, `XDG_STATE_HOME` |
| Terminal | `COLORTERM`, `NO_COLOR`, `TERM_PROGRAM` |

For a sandboxed command running in a worktree under `.steiner/worktrees` (sub-agents and oneshot phases), Steiner appends `-trimpath` to `GOFLAGS`, so Go builds in every worktree share one set of build cache entries. Your effective `GOFLAGS`, including a value set with `go env -w`, is kept: Steiner reads it with `go env GOFLAGS` once per session, so a mid-session `go env -w` applies to later sessions, and falls back to the `GOFLAGS` environment entry when `go` cannot run. Nothing is appended when the effective value carries any `-trimpath` token, `-trimpath=false` included, or when the command carries its own `GOFLAGS` (for example an MCP server `env` entry). Set `sandbox.go_trimpath: false` to turn this off, for example when tests locate source files through `runtime.Caller`.

Everything else is dropped, including tokens such as `GITHUB_TOKEN`, `AWS_SECRET_ACCESS_KEY`, `ANTHROPIC_API_KEY`, and `OPENAI_API_KEY`. To pass a variable through, add its name to `sandbox.env_passthrough`; a trailing `*` matches a prefix:

```yaml
sandbox:
  env_passthrough: ["MYAPP_*", "SOME_TOOL_TOKEN"]
```

`sandbox.env_passthrough_all: true` passes the entire host environment, credentials included. Steiner warns at startup whenever it is set with the sandbox enabled.

Variables under `mcp.servers.<name>.env` are passed to that MCP server without filtering. Language server `env` values pass through the sandbox filter; see [LSP](lsp.md).

## Approval prompts

Steiner asks for approval in three cases:

| Trigger | What approving does |
|---------|---------------------|
| On Linux, a sandboxed `bash` command exits nonzero with `Permission denied` or `Operation not permitted` in its output, unless the command timed out or was cancelled | Runs the same command again **without the sandbox**, directly on the host |
| `mutate` targets a path outside the project root, or `bash` gets a `cwd` outside it, while `paths.project_root_only` is on | Lets that call skip the project-root check; `paths.blocked_paths` and `paths.writable_paths` still apply |
| An MCP tool on a server with approval `ask` | Calls the tool; see [MCP](mcp.md) |

Approving a sandbox denial does not add a writable mount: the retry runs unsandboxed with full host access. In plan mode, and for sub-agents limited to a read-only project, the retry stays in the read-only sandbox instead.

On Linux, if OpenSSH rejects a config file inside the sandbox (`Bad owner or permissions on ...`), Steiner prompts the same way. Approving reruns the command outside the sandbox.

A timed-out or cancelled command never prompts, even when its partial output contains these markers. Its result is returned to the model unchanged, with no unsandboxed retry.

Denying a sandbox denial returns the original result to the model with a hint to add a `sandbox.host_mounts` entry or use `--unsafe`. Path violations that are not about the project root, such as `paths.blocked_paths`, `paths.writable_paths`, or plan-mode write limits, are denied without a prompt.

A `mutate` batch is approved or denied as a whole, so Steiner collects the paths outside the project root across every operation before asking. The `--exec` prompt lists each distinct path on its own line, up to 20, then `and N more outside the project`, and never truncates a path. The embedded tool-call card shows the truncated arguments preview, then the sanitized list of outside paths the batch would authorize, plus a remainder count when the list is capped. The standalone approval pill shows that outside-path list, including the remainder count, without an arguments preview. Both cards keep that block within a fixed number of lines; when the first path wraps past that budget, it keeps a shortened prefix ending in `… (path truncated)`, and the paths still left out stay counted in the remainder line. If any operation in the batch breaks a rule you cannot approve, the whole call is denied without a prompt; that includes a path outside the project root that is also under `paths.blocked_paths`, outside `paths.writable_paths`, or a special file such as a pipe or device. Listed paths are the resolved paths with control and formatting characters sanitized, so whitespace and other unusual characters can display differently from the text the model sent.

### Choices and their scope

The interactive prompt offers **Allow once**, **Allowed for session**, and **Deny**. Approving a path request relaxes the project-root policy, not the sandbox's writable mounts. Relative paths in the approved call still resolve against the project root, and `paths.blocked_paths`, `paths.writable_paths`, and plan-mode write limits still apply.

- **Allow once** approves this call only.
- **Allowed for session** approves this call and every later prompt of the same kind until Steiner exits. For `mutate` and `bash` path prompts this grants the whole tool; for MCP the grant covers one server's tool.
- Grants live in memory only. They are never written to disk and end when Steiner exits.

A sandbox denial or SSH-config denial prompts with **Allow once** or **Deny** only. Approving reruns the whole command, so the prompt offers no session-wide grant: an earlier **Allowed for session** for `bash` does not answer it, and the `a` key does nothing while it is shown. The prompt warns that the command runs again and side effects may repeat. The same one-time rule applies in `--exec`, where every prompt is answered separately anyway.

### Non-interactive runs

- `steiner --exec` reads the answer from the terminal (`/dev/tty`) when one is available, otherwise from stdin. `y` or `yes` approves; anything else, or no input, denies. Each prompt is answered separately.
- [Oneshot](oneshot.md) runs have nobody to ask, so every prompt is denied. Edits inside the run worktree need no approval; a path outside it is refused rather than approved, and a sandbox denial is returned without an unsandboxed retry. The path refusal depends on `paths.project_root_only`, which defaults to `true`; setting it to `false` turns that refusal off. Subprocess write containment depends separately on an active sandbox.
- MCP `ask` tools use the same approval input in `--exec`. Oneshot denies calls that require approval. See [MCP](mcp.md).

### Avoiding prompts

There is no per-tool approval setting. To change what prompts, use:

- `sandbox.host_mounts` with `mode: rw` for paths commands need to write
- `paths.project_root_only`, `paths.writable_paths`, and `paths.blocked_paths` for `mutate` and `bash` working directories ([`paths` block](configuration.md#paths-block))
- `permissions.docker` for Docker access on Linux
- `mcp.servers.<name>.approval` and `trust_annotations` for MCP tools

## Troubleshooting

- **A write outside the project fails**: add a writable `sandbox.host_mounts` entry, or on Linux approve the retry if running it unsandboxed is acceptable.
- **Startup says the sandbox is unavailable on Linux**: check `which bwrap` and `bwrap --version`, then `bwrap --ro-bind / / true` in a host terminal. Some containers and hardened kernels block the user namespaces bwrap needs.
- **Nested sandboxes**: running Steiner, or `bwrap`, inside a sandboxed command can fail even when the host supports it.
- **A tool cannot find a credential**: the variable is probably not on the allowlist. Add it to `sandbox.env_passthrough`.
- **To check whether the sandbox is the cause**, run once with `--unsafe`.
