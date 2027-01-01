# Interactive mode

Run `steiner` with no arguments to start the interactive terminal UI (TUI). For command-line flags and subcommands, see [CLI reference](cli.md).

## Startup log

Before the TUI draws, interactive startup prints one line per step to standard error: project directory, configuration and project trust, model check, logging destination, skill discovery, sandbox status, MCP server count, LSP server count, runtime readiness, session creation, and the TUI launch. The MCP line appears only when MCP is enabled (the default) and the LSP line only when LSP is enabled (off by default). Lines appear only when standard error is an interactive terminal, `NO_COLOR` is unset and `TERM` is not `dumb`, so piping or redirecting it prints nothing and scripts are unaffected. `--log-file` and `logging.file` still control the file logs; this console summary replaces none of them.

## Layout

- **Transcript**: the main pane. It shows your messages, model replies, thinking blocks, tool calls, approval prompts, sub-agent cards and the compaction banner. Click anywhere on a tool call, thinking block, compaction banner or sub-agent card to expand or collapse it; the `prompt` row of a sub-agent card toggles its prompt. While following new output, expanding or collapsing keeps the transcript at the bottom. When scrolled up, collapsing keeps the item's header in place where possible; this can leave blank space below the transcript until new output arrives or you scroll down.
- **Composer**: the input box at the bottom. Queued messages appear in a box above it.
- **Status bar**: below the composer. It shows the model, context usage, the execution mode and key hints. Context usage reads `ctx --` until a model request reports usage together with a usable context window, and stays `ctx --` if no usable window is reported; after that it shows used / budget tokens with a percentage. Once the main prompt cache is presumed cold, it also shows `cache expired` after the context segment (see [Cache expiry indicator](context-management.md#cache-expiry-indicator)).
- **Sidebar**: model and profile, context gauge, sandbox status, orchestration level, active skill, MCP and LSP server counts, sub-agents, performance, session start and active runtime, repository branch and modified files. While a oneshot run is active, a centered `ONESHOT  ▸  <phase>` row sits one blank row below the execution-mode divider, with `ONESHOT` and the arrow in the accent colour and the phase in bold white. When a newer release is available, the sidebar shows `↑ <version> · upgrade` (see [Installation](installation.md)). Press `ctrl+b` to show or hide it. It is hidden when the terminal is narrower than 100 columns.

![Steiner screenshot](../images/tui.png)

## Key bindings

Open the help overlay with `ctrl+f1` for a short list of key bindings.

### Composer

| Key | Action |
|-----|--------|
| `enter` | Submit. During a run, queue the text as a steer (see [Steering a run](#steering-a-run)) |
| `shift+enter`, `alt+enter`, `ctrl+j` | Insert a newline |
| `up` / `down` | Recall earlier prompts when the cursor is on the first row; otherwise move the cursor |
| `/` | Open the slash overlay of commands and skills (when the composer is empty) |
| `tab` | Cycle completions for a slash command |
| `@` | Open the file picker; `enter` accepts, `tab` accepts a file or drills into a directory, `esc` cancels |
| `ctrl+a` / `ctrl+e` | Move to line start / end |
| `alt+b`, `alt+left`, `ctrl+left` / `alt+f`, `alt+right`, `ctrl+right` | Move back / forward one word |
| `alt+backspace`, `ctrl+alt+h`, `ctrl+backspace` | Delete the word before the cursor |
| `alt+d`, `alt+delete`, `ctrl+delete` | Delete the word after the cursor |
| `ctrl+w` | Delete the previous path component |
| `ctrl+k` | Delete to end of line |
| `ctrl+u` | Delete to start of line |
| `ctrl+h`, `backspace` | Delete one character |
| `ctrl+v` | Paste an image (see [Images](#images)) |

Word editing follows bash: a word is a run of letters and digits, so `_`, `-` and
punctuation separate words. `ctrl+w` follows fish's path-component rule and also
stops at `/`, whitespace and shell punctuation such as `@`, `=`, `{`, `:` and `|`.
On terminals without the kitty keyboard protocol `ctrl+backspace` arrives as
`ctrl+h`, so it deletes a single character there. At the start of a line, word
delete back (`alt+backspace`, `ctrl+backspace`) and `ctrl+w` join it with the
previous line; at a line edge, the word moves cross to the adjacent line.

### Session and view

| Key | Action |
|-----|--------|
| `ctrl+b` | Toggle the sidebar |
| `ctrl+t` | Open the context report overlay with the agent sidebar (see [Overlays and pickers](#overlays-and-pickers)) |
| `ctrl+o` | Open or close the usage dashboard (`r` refreshes; see [Usage](usage.md)) |
| `ctrl+x` | Expand or collapse the latest delegation output |
| `ctrl+g` | Take queued steers back into the composer |
| `shift+tab` | Toggle between plan and build mode (see [Execution modes](working-with-steiner.md#plan-and-build-modes)) |
| `alt+m` | Open the model picker |
| `alt+p` | Open the profile picker |
| `alt+e` | Open or close the error log |
| `alt+r` | Apply a new random accent colour (see [Appearance](#appearance)) |
| `alt+a` | Open or close the sub-agent picker |
| `alt+.` / `alt+,` | Jump to the next / previous running sub-agent |
| `alt+/` | Expand or collapse the sub-agent you jumped to |
| `pgup` / `pgdn`, mouse wheel | Scroll the transcript |
| `ctrl+f1` | Toggle the help overlay (`esc` also closes it) |

### Stopping and quitting

| Key | While a run is active | While idle |
|-----|-----------------------|------------|
| `esc` | Interrupt the run | Clear the text selection |
| `ctrl+c`, `ctrl+d` | Interrupt the run | Open the exit dialog; press again to exit |

When sub-agents are running, these keys open a stop dialog instead. Depending on what is running, it offers to stop the current turn, one delegate, all delegates, or the entire run. Use the arrow keys to move, `enter` to confirm and `esc` to go back.

If delegation worktrees remain when you exit, Steiner asks whether to clean them up first. See [Sub-agent delegation](sub-agent-delegation.md).

### Overlays and pickers

Scrollable overlays (usage, error log, MCP, LSP and similar reports) scroll with `up`/`down`, `j`/`k`, `pgup`/`pgdn` and `home`/`end`, and close with `esc` or `enter`. The context overlay (`ctrl+t`) scrolls with `up`/`down` and `pgup`/`pgdn`, and closes with `esc`.

Pickers filter as you type, select with `enter` and close with `esc`. Every picker with a search query uses fuzzy matching: the query's characters must appear in order, not necessarily next to each other, and case is ignored. Results are ranked best match first, with the matched characters highlighted. In the model, profile, accent, reasoning and orchestration pickers the applied value is shown as bold accent text, independent of the highlighted row: the highlight background and cursor marker still follow the keyboard. The slash overlay ranks command matches above name matches, and name matches above description matches. The sub-agent picker filters its rows without reordering them and does not highlight matches. The query line is a real single-line input: `left`/`right`, `home`/`end` and `ctrl+a`/`ctrl+e` move the cursor, `backspace`/`delete`, `ctrl+u` and `ctrl+k` edit around it, typing inserts at the cursor, and a paste adds the clipboard text. The word-editing keys from the [composer](#composer) also work in a picker query, including `alt+backspace`, `ctrl+w` and their forward and movement variants. Move the highlight with `up`/`down` or `ctrl+p`/`ctrl+n`, and by a page with `pgup`/`pgdn`. The file picker (`@`) and the slash overlay follow the composer text, so their typing and paste go to the composer. The composer token is highlighted in the picker: `up`/`down`, `ctrl+p`/`ctrl+n` and `pgup`/`pgdn` preview the highlighted path in that token without re-filtering, and typing after a preview turns the previewed path into the new query. `esc` while previewing puts the typed query back and keeps the picker open; a second `esc` removes the token and closes it. `tab` on a directory drills into it, `tab` on a file and `enter` accept the path with a trailing space.

The profile picker (`/profile` with no name, or `alt+p`) lists the profiles on the left and the highlighted profile's model assignments on the right, with the search row spanning the full overlay above both panes. The profile list sits at the bottom of its pane, including its overflow footer, while the assignments start at the top. When the overlay is too narrow for two readable panes, the assignments sit above the search row and the list below it. The assignment pane lists the profile's own `default_model`, advisor and compaction fallback, its oneshot and workflow-handoff destinations, and its sub-agents under `Core`, `Oneshot`, `Handoff defaults` and `Sub-agents` headings, with one blank row between groups. The highlighted list entry already names the profile, so the pane does not repeat it. On a wide overlay the core, oneshot and handoff assignments take one column and the sub-agents a second side-by-side column; the sections stack into one column as the pane narrows. Values are the references configured on that profile: aliases or raw model references. Rows that inherit the profile default end with a `*` after the inherited reference, explained while there is room by a dim italic legend, with a blank row above it when a spare row remains. In an extremely narrow pane the reference can be dropped, but the `*` remains. Handoff rows show the configured handoff defaults; a handoff confirmation preselects one only when it names a defined model alias, otherwise it falls back to the profile default. The arrows and filtering still move the profile list. When the assignments overflow, `shift+up`/`shift+down` scroll them independently of the list; the hint appears while they overflow and the pane has room for it. Detail scrolling resets when the highlighted profile changes, and a filter with no matches hides the assignments. On a short terminal, details are hidden unless their minimum rows and inherited legend fit, and the remaining list and preview stay above the composer. Below that the picker is not drawn, and while it is hidden every key except `esc` is ignored.

The file picker indexes the working directory in the background the first time it opens, so it appears immediately even on large trees. Indexing respects `.gitignore`, `.git/info/exclude` and your global git excludes, and skips heavy build directories such as `node_modules` and `vendor`; `.steiner` stays searchable even when it is gitignored, except `.steiner/tmp`, `.steiner/worktrees`, `.steiner/home`, `.steiner/wt`, `.steiner/oneshot`, `.steiner/traces` and `.steiner/sessions`. The header shows the query and the match count against the indexed count, with an `indexing…` marker while the scan runs and `(truncated)` if the tree hits the index cap. With an empty query the list starts with the paths you accepted earlier in the session (most recent first), then the files git reports as changed, then the rest.

The context overlay reports the latest request context and lists the orchestrator and the turn's sub-agents in a sidebar. `tab` selects the next agent and `shift+tab` the previous one (instead of toggling the mode), and both wrap at either end; clicking an agent row selects it too. The report of the selected agent fills the pane beside the sidebar, and the rows follow sub-agents as they queue, start, finish or fail. The mouse wheel scrolls the agent list while the pointer is over the sidebar and the report while it is over the pane. On narrow terminals a single-line agent cycler replaces the sidebar.

## Slash commands

Type `/` in an empty composer to open the overlay of commands and skills. While a run is active, `enter` queues the composer text as a steer, including text that starts with `/`. Commands that open a picker, such as `/model`, still open it when you complete them from the overlay.

| Command | Purpose | Details |
|---------|---------|---------|
| `/clear` | Start a new, empty session | [Sessions](#sessions) |
| `/compact [focus]` | Compact the conversation, optionally steering the summary | [Context management](context-management.md) |
| `/config` | Show the resolved configuration | [Configuration](configuration.md) |
| `/errors` | Show the error log (same as `alt+e`) | [Error log](#error-log) |
| `/exit` | Quit Steiner | |
| `/fork` | Fork the current conversation into a new session | [Sessions](#sessions) |
| `/image-retry [n]` | Restore a failed or unconfirmed image delivery into the composer | [Images](#images) |
| `/implement` | Pick a plan from `.steiner/plans/` and run the `implement` skill on it | [Skills](skills.md) |
| `/ls [path]` | List directory contents | |
| `/lsp` | Show LSP server status | [LSP](lsp.md) |
| `/mcp` | Show MCP server status | [MCP](mcp.md) |
| `/token-stats` | Show token usage statistics | [Usage](usage.md) |
| `/usage` | Show provider subscription usage (same as `ctrl+o`) | [Usage](usage.md) |
| `/model [ref]` | Switch the orchestrator model; no argument opens the picker | [Provider and model setup](provider-and-model-setup.md) |
| `/profile [name]` | Switch the profile for future role assignments; no argument opens the picker | [Provider and model setup](provider-and-model-setup.md) |
| `/mode [plan\|build]` | Set the execution mode; no argument toggles it | [Execution modes](working-with-steiner.md#plan-and-build-modes) |
| `/orchestration [low\|standard]` | Set the sub-agent orchestration level; no argument opens the picker | [Sub-agent delegation](sub-agent-delegation.md) |
| `/oneshot <task>` | Run an autonomous oneshot task; `/oneshot --resume <id>` resumes one | [Oneshot](oneshot.md) |
| `/oneshot-resume` | Pick a oneshot run to resume | [Oneshot](oneshot.md) |
| `/agents` | Find and jump to a sub-agent (same as `alt+a`) | [Sub-agent delegation](sub-agent-delegation.md) |
| `/recall` | Show conversation history archived by compaction | [Context management](context-management.md) |
| `/release-notes [on\|off]` | Show the running version's release notes, or enable (`on`) or disable (`off`) showing them automatically at startup | [Release notes](#release-notes) |
| `/resume` | Open the session picker | [Sessions](#sessions) |
| `/review` | Pick a plan from `.steiner/plans/` and run the `review` skill on it | [Skills](skills.md) |
| `/skill [+\|-]name` | Enable (`+name` or `name`) or disable (`-name`) a skill | [Skills](skills.md) |
| `/skills` | List available skills | [Skills](skills.md) |
| `/thinking` | Show or hide thinking blocks | [Appearance](#appearance) |
| `/accent [preset]` | Change the accent colour; no argument opens the picker | [Appearance](#appearance) |
| `/<skill> [args]` | Invoke a skill directly | [Skills](skills.md) |

While a oneshot run is active in the TUI, only `/exit`, `/thinking` and `/accent` run as commands. Other input is queued as a steer for the running phase.

## Approvals

When a tool call needs approval, an approval prompt appears in the transcript. [Sandboxing](sandboxing.md) explains which calls need approval and what approving allows. A path approval lists the outside paths the approval would authorize, plus a remainder count when the list is capped.

| Key | Action |
|-----|--------|
| `y` | Approve this call once |
| `a` | Approve and allow this tool for the rest of the session (for MCP tools, that server's tool). Not offered for sandbox retries, which allow only this call |
| `n`, `esc` | Deny |
| arrow keys, `tab` | Move between the options |
| `enter` | Confirm the selected option |
| `ctrl+c`, `ctrl+d` | Interrupt the run |

When sub-agents are running, `esc`, `ctrl+c` and `ctrl+d` open the stop dialog instead.

## Steering a run

While a run is active, type a message and press `enter` to queue it as a steer. Queued messages appear in a box above the composer. Steiner delivers all queued messages together, merged into one message, the next time the agent takes input. Pending images go with the steer. While a model or profile change is waiting for the next run, an image steer is refused with a notice and stays in the draft, while text-only steers still queue (see [Images](#images)).

Press `ctrl+g` to take queued steers back before delivery. They are merged with your current draft and placed in the composer for editing.

## Sessions

Steiner saves interactive sessions under `~/.config/steiner/sessions`.

- `/resume` opens the session picker. Type to fuzzy-match titles, `enter` loads the selected session, `f` forks it and `esc` closes the picker.
- Loading a session restores the model and reasoning effort it was using. The saved model wins over `--model` and `STEINER_MODEL`, and a notice after the replayed transcript names any explicit choice it replaced. If the saved model's provider or credentials are no longer available locally, the session keeps the startup model instead and the notice gives the reason. See [Provider and model setup](provider-and-model-setup.md#choosing-the-active-model).
- `steiner --resume` prints saved sessions with their IDs, and `steiner --resume <id>` starts the TUI with that session. See [CLI reference](cli.md).
- `/fork` copies the current conversation into a new session and switches to it. Forking from the picker does the same for a saved session. The fork is titled `Fork of: <original title>`, and changes in one session do not affect the other. When the history copy succeeds, `/recall` in a fork shows the parent's history at fork time, plus anything the fork compacts afterwards. If copying recall files fails after history was copied, `/recall` still shows that history. If any copy fails, Steiner reports a session-health warning, and inherited archive references keep pointing at the parent while it exists.
- `/clear` starts a new, empty session. It resets enabled skills, queued steers and pending images. After a successful clear, the next sub-agent is `child-1`, and live `follow_up` handles from before the clear are not preserved. Resuming a saved session restores its sub-agent output history and numbering floor, not those old live handles. The previous session stays saved.
- The sidebar's `started` row records the local time of the first prompt, and `runtime` counts how long the session has been working. `/clear`, `/fork` and `/resume` reset both. See [Usage](usage.md#session-start-and-runtime).
- Session files whose conversation is stored outside `lineage`, in top-level `conversation` or `messages` fields, still load with their saved metadata, but resume without their stored transcript.

Loading, forking and clearing are refused while a run or sub-agent is still active.

## Release notes

Clean stable release builds show the GitHub release notes for the exact version they are running in a visually distinct block in the transcript, once per version, unless `hide_release_notes` is set. The block starts with a heading such as `✨ v0.46.0 release notes` and renders the release body as Markdown. It is capped at half the height of the conversation viewport. When the notes do not fit, the block ends with a bold `Read more:` label followed by the link to the release page on GitHub; notes that fit keep the link without the label. It scrolls with the transcript, so the mouse wheel and `pgup`/`pgdn` move it.

- Notes appear only on a fresh start, not when you resume a session with `steiner --resume`. `/release-notes` run while the startup fetch is still in flight reuses that request instead of starting another. If you start a run before the startup fetch returns, that start skips the notes; run `/release-notes` afterwards to see them.
- Source, dev, git-describe, dirty and prerelease builds never fetch release notes, and `/release-notes` reports that they are unavailable.
- A failed automatic fetch is silent and is not retried for that version for six hours. A request times out after five seconds. The GitHub API request uses `STEINER_GITHUB_TOKEN` when set (see [Installation](installation.md#github-token)).
- Release notes are independent of the [`update_check` block](configuration.md#update_check-block): either can be configured without the other. Notes are display-only; they are not added to the session or sent to the model.

`/release-notes` shows the running version's notes on demand and reports fetch errors. `/release-notes off` stops showing them automatically at startup and `/release-notes on` turns that back on; both save `hide_release_notes` in [TUI preferences](#appearance).

## Images

Press `ctrl+v` to paste an image. Steiner reads an image from the clipboard; if there is none, it uses clipboard text that is a path to an image file. On Wayland, clipboard images are read with `wl-paste`.

- Supported formats: PNG, JPEG, GIF and WebP.
- Maximum size: 5 MB per image. Images larger than 2048 px on the longest side are resized.
- Each image appears in the composer as a marker such as `[img-3]`. You can paste several before sending. `Backspace` at the end of a marker or `Delete` at its start removes that image. Labels are not reused.
- If the current model cannot view images and no vision sub-agent can accept them, the paste is ignored with a notice. Routing is unavailable when sub-agent delegation is disabled or when the selected vision model is known from config, or from an earlier rejection by the same model in the parent session, to reject images; a vision child's own rejection is not propagated to the parent session. In that case set `sub_agents.vision` to a vision-capable model. A route whose capability is not known yet still accepts the paste. That includes a route known to reject images only through provider metadata: the vision tool rejects it before the child starts instead of the paste being blocked. If the provider rejects an unknown route, the vision call fails closed with an error. See [Sub-agent delegation](sub-agent-delegation.md).
- Submitting and steering apply the same check as pasting: when the active model is known not to accept images and no vision route can accept them, the message is not sent and its attachments stay in the draft.
- A model or profile change made during a run applies to the next run. Until the current run finishes, an image steer is refused with a notice and its attachments stay in the draft, while text-only steers still queue.
- A submitted image is fail-closed: it must reach the model or the configured vision route. If there is no route, the vision delegate fails, or its result cannot be used, the turn stops before the model answers, and the failure names the affected images. The failed items are kept as recovery records, and text-only steers, sub-agent results and other unrelated queued items in the same delivery stay in the conversation. Steiner does not retry the delivery automatically.
- `/image-retry [n]` restores a failed delivery into the composer. With no argument it restores the most recent record; `n` picks one by its 1-based position. Every referenced file is checked before anything changes, so a missing or unreadable file leaves the composer and the records untouched. The `/image-retry` command text in the composer is replaced by the restored item. If the action runs with an existing draft, such as when invoked programmatically, the draft is kept and the restored item is appended below it; typing the command replaces the draft. Markers restored this way are history-owned, so removing one from the composer does not delete its stored file. Restoring is not a submission: nothing is sent, and a restored record is not offered again by `/image-retry` for the rest of the session. Submitting the restored prompt retires the saved record, so it is not offered after you resume the session; an attempt that fails again is kept as a new recovery record. A steer never retires the saved record: if you take the queued steers back with `ctrl+g` and discard the restored draft, the record survives and resuming offers it again.
- A delivery whose request may have reached a provider without a confirmed answer, such as a stream or network failure, is recorded as unconfirmed rather than failed. Recovery records, including unconfirmed ones, also surface after you resume a saved session, and `/image-retry` restores them the same way.

Image data is removed from the conversation once the model has responded. A text placeholder with the image ID and file path stays in the history, so the model can look at the image again later. Steiner writes the placeholder before the image is first sent, so removing the data later does not change the conversation text.

Images are stored under `.steiner/tmp/images/<session id>/` in the project. Folders unused for 30 days are removed at startup. `--exec` and `oneshot` runs use a temporary folder that is removed on exit. `/clear` discards images that have not been sent.

## Copying text

Select text in the transcript with the mouse; it is copied when you release the button. A click that wobbles by one column still counts as a click. Double-click and triple-click on a box toggle it rather than selecting text; selection elsewhere is unchanged. In the error log, press `y` to copy the whole log.

Steiner tries `wl-copy` (when `WAYLAND_DISPLAY` is set), then `xclip` or `xsel` (when `DISPLAY` is set). If none succeeds, it sends an OSC 52 escape sequence, which asks your terminal emulator to set the clipboard.

Over SSH, copying usually relies on OSC 52:

- Terminals with OSC 52 support, such as kitty, WezTerm, Alacritty, foot, Ghostty and recent Konsole, work without extra setup.
- VTE-based terminals, such as Terminator, GNOME Terminal, Ptyxis and Tilix, ignore OSC 52. Use X11 forwarding instead: connect with `ssh -X` (or set `ForwardX11 yes` in `~/.ssh/config`), allow `X11Forwarding yes` on the server, and install `xclip` or `xsel` on the remote host.
- Inside tmux, add `set -s set-clipboard on` to your tmux config.

If copied text lands in the remote host's clipboard, `WAYLAND_DISPLAY` or `DISPLAY` is set in the remote shell. Unset it before starting Steiner.

## Error log

Press `alt+e` or use `/errors` to open the error log. It lists internal errors and warnings from the session. Press `y` to copy it, and `esc`, `enter` or `alt+e` to close it.

## Appearance

TUI preferences live in `~/.config/steiner/prefs.yaml`, separate from the main configuration. Steiner creates the file when you change a preference from the TUI.

```yaml
accent: violet
show_thinking: true
hide_release_notes: false
sidebar_position: left
sidebar_bg: "#050505"
content_bg: "#000000"
```

| Field | Default | Meaning |
|-------|---------|---------|
| `accent` | `amber` | Accent colour preset, or `random` for a different preset on each start. Set with `/accent` or `alt+r`. |
| `show_thinking` | `true` | Show thinking blocks in the transcript. Toggle with `/thinking`. |
| `hide_release_notes` | `false` | Skip showing release notes automatically at startup. Set with `/release-notes on` or `/release-notes off`. |
| `sidebar_position` | `left` | `right` places the sidebar on the right; any other value places it on the left. Edit the file to change it. |
| `sidebar_bg` | `#050505` | Sidebar background colour. Edit the file to change it. |
| `content_bg` | `#000000` | Main pane background colour. Edit the file to change it. |

Accent presets: `amber`, `coral`, `rose`, `magenta`, `gold`, `violet`, `indigo`, `blue`, `cyan`, `teal`, `green`, `mint`, `lime`, `red`, `pink`, `sky`, `lavender`, `terracotta`, `yellow`, `purple`. `/accent` with no argument opens a picker with colour swatches; `/accent <preset>` sets one directly.

Press `alt+r` for a new random accent without submitting or clearing your draft; the cursor stays where it was. The preference is saved as `accent: random`, so each later start also picks a random preset. Press `alt+r` again for another colour in the same session. A random pick can repeat the current colour.

On macOS, terminals only send `alt` as Meta when Option is configured to: enable "Use Option as Meta key" in Terminal (Settings > Profiles > Keyboard) or set the Option key to send Esc+ in iTerm2 (Settings > Profiles > Keys). Otherwise Option+R types a character instead of triggering the shortcut.

Background colours must be `#RRGGBB`. Quote them in YAML, because `#` starts a comment. Empty or missing values use the defaults. If the file is not valid YAML or a colour is invalid, the TUI does not start and reports the error.

Other TUI settings, such as the frame rate, are in the [`tui` block](configuration.md#tui-block) of the main configuration.
