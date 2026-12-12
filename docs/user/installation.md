# Installation

## Prerequisites

- On Linux, the sandbox needs `bubblewrap` (`bwrap`) on `PATH`. Without it, tools run unsandboxed and the sandbox is reported as `unavailable`. See [Sandboxing](sandboxing.md).
- On Windows, the sandbox needs a supported Windows build and Git for Windows with a bash that runs under MXC. See [Windows sandboxing](sandboxing.md#windows).
- `git` is needed for sub-agent delegation worktrees and oneshot runs.

On macOS, tools run without the sandbox.

## Cross-process locking

Steiner coordinates cooperating processes with advisory locks on stable lock files, including the session index (`index.json.lock`), trusted-projects store (`trusted_projects.json.lock`), prompt history (`history.log.lock`), models.dev cache (`models.dev.lock`), provider model cache (a hashed alias with `.lock`), model popularity data (its path plus `.lock`), and OAuth token data (its path plus `.lock`).

These locks need a filesystem that supports kernel file locking. Linux, macOS and other Unix systems except AIX use `flock`; Windows uses `LockFileEx`. On AIX, other non-Unix, non-Windows platforms, and filesystems that report locking as unsupported (some NFS and SMB mounts, for example), these stores continue without cross-process exclusion, so concurrent updates can be lost. The session and trust stores do not report degraded locks. History logs a warning once per writer; the metadata, model catalog, and OAuth packages each log one per process.

For the session index, trust store, history, metadata, model catalog, and OAuth, ordinary lock file open or acquisition errors fail the protected operation. This includes login token saves and token refresh on all platforms, including Windows. Some best-effort callers handle errors differently: a model popularity snapshot returns empty, and models.dev loading can fall back to cached data.

Quota history and usage statistics also use stable sibling lock files. On supported Unix platforms they use `flock`; on Windows they use `LockFileEx`. Unlike the stores above, they do not write data when locking is unsupported. Lock acquisition errors also prevent writes. Quota history appends fail; usage statistics saves are retried once, then dropped and logged if the retry fails. See [What is stored](usage.md#what-is-stored).

Diagnostics streams are locked per stream through a stable sibling lock file, `<kind>.jsonl.lock`, which coordinates cooperating processes. A writer that cannot take that lock within a short timeout, or that runs where file locking does not work, warns and drops records instead of writing unlocked. See the [`diagnostics` block](configuration.md#diagnostics-block).

## Download a release binary

Download the binary for your operating system and CPU from [GitHub Releases](https://github.com/luispabon/steiner/releases):

| Platform | Asset |
|----------|-------|
| Linux x86-64 | `steiner-linux-amd64` |
| Linux ARM64 | `steiner-linux-arm64` |
| macOS Intel | `steiner-darwin-amd64` |
| macOS Apple silicon | `steiner-darwin-arm64` |
| Windows x86-64 | `steiner-windows-amd64.exe` |

Each release also has a `steiner_<version>_checksums.txt` file with SHA-256 sums. Download it from the same release and check the line for your asset, for example:

```bash
sha256sum --check --ignore-missing steiner_<version>_checksums.txt
```

On Linux and macOS, make the file executable, rename it to `steiner` if you like, and put it in a directory on your `PATH`. No package manager or fixed install location is needed. Check the installation:

```bash
steiner version
```

Next, configure a provider and start a session: see [Quickstart](quickstart.md).

## Install with Go

With the Go version named in [`go.mod`](https://github.com/luispabon/steiner/blob/main/go.mod) or newer:

```bash
go install github.com/luispabon/steiner/cmd/steiner@latest
```

This builds from source. The binary reports its version as `dev`.

## Build from source

Clone the repository, then build `bin/steiner` with `make build-binaries`, or build or run it directly with Go:

```bash
make build-binaries
go build ./cmd/steiner
go run ./cmd/steiner
```

## Updating

`steiner update` (alias `steiner upgrade`) updates the binary that is running:

```bash
steiner update            # latest stable release
steiner update v1.2.0     # a specific release; 1.2.0 also works
steiner update --dev      # latest dev build
```

Steiner downloads the release asset for the current platform, verifies it against the release checksums file, and replaces the running executable. If the replacement fails, the previous binary is restored. The directory holding the executable must be writable by your user.

If the running version is already the latest stable release, `steiner update` reports `Up to date` and changes nothing.

The updater always installs a release binary over whatever is running; it does not know about source checkouts. A binary built with `go install` or `go build` reports version `dev`, and `steiner update` replaces it with the latest stable release. To stay on a source build, rebuild it instead.

### Release channels

- **stable** (default): tagged releases.
- **dev**: the `dev` prerelease, rebuilt from every push to `main`. `steiner update --dev` (or `steiner --dev update`) always reinstalls the current dev build.

`--dev` cannot be combined with a version. When the requested channel differs from the running build's channel, Steiner warns that the current build will be replaced.

### GitHub token

Update checks and release-notes fetches use the GitHub API, which applies rate limits to anonymous requests. Set `STEINER_GITHUB_TOKEN` to use a token:

```bash
export STEINER_GITHUB_TOKEN=ghp_...
```

### Network timeouts

Update requests fail instead of hanging: release lookups time out after 30 seconds, the checksums file after 60 seconds and the binary after 15 minutes. A request that makes no progress for 30 seconds is abandoned. Release-notes fetches are separate and time out after 5 seconds.

### Update notices

The interactive TUI checks for a newer release in the background at startup and shows a notice in the sidebar when one is available. `steiner --exec` and other commands do not check. Configure or disable the check with the [`update_check` block](configuration.md#update_check-block).

Clean stable interactive release builds also fetch the GitHub release notes for the exact version they are running and show them in the transcript once per version at startup. The two features are independent: disabling `update_check` leaves release notes on, and `/release-notes off` leaves the update check on. Source, dev, git-describe, dirty and prerelease builds do not fetch release notes. See [Release notes](interactive.md#release-notes) for the `/release-notes` command and the `hide_release_notes` preference.
