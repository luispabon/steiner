# Windows

## Requirements

Install [Git for Windows](https://git-scm.com/download/win) for Git and the `bash` tool. A compatible bash can also be configured explicitly.

## How Steiner finds bash

On Windows, Steiner searches in this order:

1. `shell.bash_path`, if set. A configured path that is missing, is a directory, or is rejected is an error; Steiner does not fall back to discovery.
2. The `InstallPath` value under `SOFTWARE\GitForWindows` in the registry, first in `HKEY_LOCAL_MACHINE`, then in `HKEY_CURRENT_USER`.
3. The directory containing `git.exe` on `PATH` and its ancestors.
4. `%ProgramFiles%\Git`, `%ProgramFiles(x86)%\Git`, and `%LOCALAPPDATA%\Programs\Git`.

For discovered Git installations, Steiner looks for `usr\bin\bash.exe` under each candidate root. Paths under `%SystemRoot%\System32` and paths with a `WindowsApps` component are rejected. If no bash is found, the tool reports an error.

Steiner launches bash with `--norc --noprofile` and removes `BASH_ENV` and `ENV` from its environment. For a recognized Git-style installation, it launches `usr\bin\bash.exe` directly, selects the first installed toolchain directory among `ucrt64`, `mingw64`, and `clangarm64` for `MSYSTEM`, and prepends its `bin` and `usr\bin` to `PATH`. If no toolchain directory exists, only `usr\bin` is prepended.

Set the path in your [configuration](configuration.md), for example:

```yaml
shell:
  bash_path: 'C:\Program Files\Git\bin\bash.exe'
```

The configured file must exist and must not be a directory. A path under `%SystemRoot%\System32` or with a `WindowsApps` component is rejected with a message saying it is a WSL launcher or Store alias, not Git Bash. When its name is `bin\bash.exe` and the same root contains `usr\bin\bash.exe`, Steiner uses the latter. A `git-bash.exe` path is not remapped, so prefer `bin\bash.exe` or `usr\bin\bash.exe`.

For an MSYS2 installation, adjust the path to your install:

```yaml
shell:
  bash_path: 'C:\msys64\usr\bin\bash.exe'
```

## Storage locations

Typical defaults on Windows are:

- `%USERPROFILE%\.config\steiner\config.yaml`: global configuration. An explicit home or `HOME` can change the configuration home.
- `%USERPROFILE%\.cache\steiner`: caches, including model metadata. `XDG_CACHE_HOME` changes the metadata cache base.
- `%USERPROFILE%\.local\state\steiner`: usage and quota history, model popularity, and diagnostics. `XDG_STATE_HOME` changes their base.
- `%APPDATA%\steiner\codex_auth.json`: Codex OAuth tokens.

## Sandbox

Windows release builds include the native Microsoft MXC sandbox. It requires a supported Windows build and Git for Windows with a bash that runs under MXC; a startup probe checks availability. Use `--unsafe` to bypass the sandbox. Microsoft documents required MXC diagnostic events that exclude commands, paths and output. See [Windows sandboxing](sandboxing.md#windows) for requirements and limits.

## Line endings

On all platforms, `mutate` replacement tries exact matches first, excluding matches that split a CRLF pair. An `old_string` that ends in a lone `\r` which is the first half of a `\r\n` in the file is not matched, and the error says to include the `\n` or drop the `\r`. If none remain and the search text contains a newline, it also tries matching with CRLF normalized to LF. Replacement line endings follow the matched region's first line ending, or the file's dominant ending if the region has none. Untouched bytes are preserved. A whole-file write converts LF to CRLF when the original is CRLF-dominant and the new content contains no CR.

This repository's `.gitattributes` requests LF checkouts for text files. Other repositories can set their own line-ending rules.

## Paths

The `read`, `glob`, and `grep` path fields and `mutate` path, from, and to fields accept Windows paths and MSYS drive paths such as `/c/Users/me/project/file.txt`. This conversion does not apply to patterns or bash commands. Normal path policy still applies. A path spelled with an 8.3 short name, such as `C:\Users\RUNNER~1\...`, is treated as an alias of its long form when Steiner compares it with the project root and excluded paths.

Result path fields for `read`, `mutate`, `glob`, and `grep`, and delegated `worktree_path` values use forward slashes. For in-project files, `read` returns an absolute path, as on Linux. LSP output remains native. In `glob` patterns and the `grep` glob filter, backslashes are treated as path separators, not escapes.

## Known limits

- Process tree cleanup uses a Windows Job Object when attachment succeeds, but attachment occurs after process start and can fail. The default direct bash launch avoids a launcher spawning bash before attachment; custom bash paths, MCP servers, and language servers can still spawn children before attachment. Cleanup is best effort.
- Saved bash output is checked for directory swaps, but an opened directory moved after opening follows its handle. The returned path is not guaranteed to remain confined to the project after verification.
- Atomic file replacement does not sync the parent directory after rename, so a rename may not survive a power loss.
- There is no PowerShell tool. See [issue #1141](https://github.com/luispabon/steiner/issues/1141).
- For file tools, `/tmp/x` resolves under the project root on Windows, not to a system temporary directory. Use an explicit Windows path when you need a different location, subject to path policy.
- A project root reached through a junction, a `subst` drive, or a mapped drive may not match the paths Git reports for worktree list and prune, so delegation worktrees there may be left behind instead of pruned. This fails safe: worktrees are never removed while still registered.
- Git for Windows fails `git worktree add` when the worktree path is longer than about 215 characters, reporting `fatal: '$GIT_DIR' too big`. Delegated worktrees live at `<project>\.steiner\worktrees\<hash>\<branch>\<agent>`, so a deep project root or a long branch name can fail provisioning; the provisioning error keeps git's message. Move the project to a shorter path. Opening the project through an 8.3 short path does not help, because the worktree root is canonicalized to its long form.
