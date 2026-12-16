# Editor integration (ACP)

`steiner acp` runs Steiner as an Agent Client Protocol (ACP) agent over stdio, so an ACP-capable editor such as Zed or a JetBrains IDE can drive it. The editor starts the process, sends prompts, and shows the transcript, tool calls, diffs and permission prompts in its own UI. The command takes no arguments, and standard output carries protocol messages only.

Sessions use the same configuration, providers, tools, skills, sub-agents and MCP servers as the terminal. See [Configuration](configuration.md) and [Provider and model setup](provider-and-model-setup.md). For the implementation, see [Agent Client Protocol internals](../internals/acp.md).

## Setup

Install `steiner` and put it on the `PATH` the editor uses, then configure at least one provider and model. Run `steiner` in a terminal once first if you want to check that it starts.

### Zed

Add a custom agent server to Zed's `settings.json`:

```json
{
  "agent_servers": {
    "Steiner": {
      "command": "steiner",
      "args": ["acp"]
    }
  }
}
```

Open the agent panel and start a new thread with Steiner. Zed can also preselect session options through `default_config_options`, keyed by the option ids in [Session options](#session-options):

```json
{
  "agent_servers": {
    "Steiner": {
      "command": "steiner",
      "args": ["acp"],
      "default_config_options": {
        "mode": "plan",
        "orchestration": "low"
      }
    }
  }
}
```

### JetBrains

Add the agent to `~/.jetbrains/acp.json`:

```json
{
  "agent_servers": {
    "Steiner": {
      "command": "steiner",
      "args": ["acp"]
    }
  }
}
```

Restart the IDE or reload the AI chat agent list, then pick Steiner in the chat.

The file path and schema come from JetBrains documentation and field reports, and may differ by IDE version. If the agent does not load, check your IDE's ACP settings for the current location and format.

### Command-line flags

`steiner acp` accepts the global flags. These matter for editor use:

| Flag | Effect |
| --- | --- |
| `--trust-project-config` | Trust every project's `.steiner/config.yaml` for this process without prompting. Nothing is persisted. `STEINER_TRUST_PROJECT_CONFIG=1` has the same effect. See [Project trust](#project-trust). |
| `--profile <name>`, `--model <ref>`, `--set PATH=VALUE` | Apply to every session this process serves. See [CLI](cli.md). |
| `--log-file <path>` | Send server diagnostics to a sibling `.slog` file instead of stderr. See [Troubleshooting](#troubleshooting). |
| `--verbose` | Set the server log level to `debug`. |

Put the flags in `args`, for example `["acp", "--trust-project-config"]`.

## Authentication

For a Codex (ChatGPT sign-in) orchestrator, the editor offers the `codex-chatgpt` sign-in method. Choosing it opens your browser and stores the token the same way `steiner login codex` does. The flow waits up to 120 seconds. A second sign-in while one is running fails with `codex sign-in already in progress`. Browser-flow messages go to stderr. With a Codex orchestrator configured and no stored sign-in, creating or loading a session fails with `Authentication required`, which prompts the editor to start the sign-in. See [Codex (ChatGPT sign-in)](provider-and-model-setup.md#codex-chatgpt-sign-in) for the terminal flow and token storage.

## Project trust

A session reads the selected project config only when the project is trusted. `--config PATH` selects that file instead of the cwd's `.steiner/config.yaml`, and its path is resolved from the process working directory. On the first prompt in a project with a config file that is not yet trusted, Steiner asks through a permission prompt that lists each setting the project config changes, with security-relevant ones marked:

- **Trust for this session**: applies the config now and stores nothing.
- **Always trust**: applies the config and records the project in `~/.config/steiner/trusted_projects.json`.
- **Don't trust**: ignores the project config for this session and posts a notice. Dismissing the prompt does the same.

A project with no selected config file does not prompt. Trust is keyed to the canonical session cwd even when `--config` selects a file elsewhere. The trust key and the stored file are the ones described in [Project trust](configuration.md#project-trust). `--trust-project-config` (or `STEINER_TRUST_PROJECT_CONFIG=1`) skips the prompt for every project the process serves, so use it only for repositories you trust.

## Session options

Steiner publishes these selectors, which the editor shows as pickers. A change applies to the live session, and agent-driven changes (a workflow handoff, a skill that switches mode) update the pickers too. A selection made before the first prompt takes effect when the session is built.

| Option id | Picker | Values |
| --- | --- | --- |
| `mode` | Mode | `plan` or `build`. See [Working with Steiner](working-with-steiner.md). |
| `model` | Model | Configured model aliases. After the session starts, the list comes from the live host. |
| `thought_level` | Thought level | `default` plus the reasoning efforts the current model supports. Absent when the model exposes none. |
| `profile` | Profile | Configured profile names. Absent when no profiles are configured. |
| `orchestration` | Orchestration | `standard` or `low`. See [Sub-agent delegation](sub-agent-delegation.md). |

A client that only supports the older mode selector still gets `plan` and `build` through it.

## Slash commands

The editor lists these as available commands. Type them as the start of a prompt.

| Command | Effect |
| --- | --- |
| `/compact [steering]` | Compact the conversation context. Optional text steers the summary. See [Context management](context-management.md). |
| `/stop` | Stop the active run. |
| `/cancel-subagents` | Cancel all active sub-agents. |
| `/profile <name>` | Switch the active profile. |
| `/model <name>` | Switch the active model. |
| `/<skill> [arguments]` | Invoke a discovered skill. Each skill found in the user, project and bundled skill roots appears by name. See [Skills](skills.md). |

`/stop`, `/cancel-subagents`, `/profile` and `/model` act out of band and answer with a one-line message, even while a run is active. `/stop` and `/cancel-subagents` take no arguments, and `/profile` and `/model` require a name. `/model` and `/profile` require an initialized session runtime, so use them after a prompt has started the session. `/compact` and skills queue like normal prompts. A skill invocation can include trailing text, resource links, embedded text resources and images. Invalid content blocks, unsupported audio and invalid images are rejected. A skill whose name matches a built-in command is not listed. Unknown slash text is sent to the model as a normal prompt.

## Prompts, queueing and autonomous runs

A session keeps its host for its whole life, so work can continue between prompts. Sub-agents run in the background: the delegation call returns at once, and the result arrives later and resumes the orchestrator without a new prompt from you (see [Background sub-agents](sub-agent-delegation.md#background-sub-agents)). While such an autonomous run is generating and no prompt is active, a new message steers it. Otherwise prompts are handled in order.

Cancelling a prompt from the editor interrupts the active run and cancels queued prompts, foreground permission requests and pending handoff prompts. It does not cancel background sub-agents or their pending approvals, even when those approvals are routed to the parent session. Use `/cancel-subagents` for sub-agents. Closing a session leaves running sub-agents uncancelled, and settles any delegation tool call still shown as in progress.

## Sub-agents in the editor

A client that advertises the ACP `subagents` capability gets each sub-agent as its own child session, with id `<sessionID>:<agentID>`, containing that agent's output, tool calls and diffs. A child with a pending approval is reported as requiring action. You can cancel one child from the client. Prompting, loading, closing or reconfiguring a child session is rejected.

Without the capability, the parent session still shows each delegation as a tool call with its status and result summary. Child output and diffs are not shown separately.

## Editor file review

When the client advertises both `fs/read_text_file` and `fs/write_text_file`, the read and edit tools work on the editor's buffers instead of the files on disk:

- Reads return the buffer, including unsaved edits.
- Before each write, Steiner re-reads the buffer. If its existence or content differs from what the edit was planned against, the edit stops with `file changed in editor; retry`. Earlier writes are rolled back where possible, but the batch is not atomic. The editor may not support deleting an earlier creation during rollback. Rollback failures report potentially modified paths; inspect them before retrying.
- A write goes through the editor's write call, so the editor shows and applies it like its own change. Steiner never falls back to writing the file on disk if an editor call fails.
- After an edit, the tool call carries a diff for each changed text file.

These stay on local disk: deletes and moves, anything under a `.steiner` directory, paths outside the session roots, directories, and symlinks that leave a root. If a file's route moves to the editor partway through a call, the call fails rather than writing that file to disk. A move reads the editor buffer to check its source for unsaved changes and fails when they differ from the source on disk; save them before moving. Deletes and moves still write on disk, so an editor with the file open sees them as external changes. The editor's own write handling still applies, so format-on-save or similar settings can change the saved content from what Steiner wrote. Creating a file needs the client to create files on write. If it cannot, the edit fails with a hint to create the file manually and retry. If Steiner confirms the file was not created, the edit is reported as not written. If it cannot tell, the error says to check the file before retrying. A client must also report a missing file with JSON-RPC error code `-32002` for a new file to be created.

## Additional folders

If the client sends `additionalDirectories` when it creates or loads a session, each one becomes an extra root alongside the project folder. Roots must be absolute paths to existing directories and are checked with the sandbox's extra-root rules, so a directory that overlaps the project root, `.steiner` state, git metadata, a configured blocked path, or similar is rejected. Editor file review applies to extra roots too.

## Sessions

- **Listing**: the editor lists the stored conversations for the session's folder, newest first. The id is the thread id, shared with terminal sessions in the same folder.
- **Loading**: loading a thread resumes its newest stored session and replays the history to the editor: your messages, thinking, replies, tool calls and delivered sub-agent results. A delegation with no recorded result shows as failed with `Lost when the session was reloaded`. With the `subagents` capability, children replay once with their final state and recorded output. Child transcripts are not stored, so nothing else about a child is replayed.
- **Deleting**: deleting a thread removes every stored session in it, including those started from the terminal. A session that is open on the connection cannot be deleted. Deletion is not tied to the folder.
- **Closing and renaming**: closing a session ends its host. A title set by the editor is saved.

## Context usage

After each model call, Steiner sends the editor a context usage update. Its window size is the model's context window, and its used count is the provider's reported prompt tokens for that call. When the provider reports none, Steiner falls back to the prompt-token estimate from the latest context budget, and then to `0`. Updates are sent only while the latest retained context budget has a positive context window; a later prompt-only budget stops them. A budget whose only token field is the context-window alias does not make that alias a used count. Used tokens are not clamped to the window.

## Permission prompts

When a tool needs approval under your [permissions and approval settings](configuration.md), the editor shows a prompt with:

- **Allow**: this call only.
- **Always allow for this session**: later matching calls in this session do not prompt. Not offered when the request cannot be remembered.
- **Reject**: deny the call.

Dismissing the prompt rejects the call. Prompts from a child session go to the child session when the client has the `subagents` capability, and to the parent otherwise. Prompts can arrive during autonomous runs, so check the editor for them while waiting.

When the agent proposes a workflow handoff (for example from `plan` to `implement`), the editor shows a separate prompt: **Start /<workflow>** (with the proposed model when one applies), a second start option with your current model when it differs, and **Decline**. Accepting starts the workflow in the same thread.

## Editor-supplied MCP servers

ACP clients can pass `mcpServers` when they create or load a session. Steiner merges them with the [configured MCP servers](mcp.md) for that session only. If a name matches a configured server, the configured server wins and the editor's server is skipped; a notice naming only the server is written to stderr. Secrets in `env` and `headers` are never logged.

## Known limitations

- **Zed**: autonomous runs started by a finished sub-agent show no spinner and no Stop button. Use `/stop` or `/cancel-subagents`. Zed also queues messages on the client side while a turn is active.
- **JetBrains**: the input can be blocked while a turn is running, and the chat has no slash command UI, so type commands by hand where the field accepts them. An elicitation during a promptless turn can leave the UI stuck in Thinking (LLM-31742).
- Child transcripts are shown live only. After a reload, a child shows its final state and recorded output.
- Deletes and moves do not go through the editor buffer (see [Editor file review](#editor-file-review)).
- Format-on-save and similar editor features can change file content after Steiner writes it.

## Troubleshooting

Standard output is the protocol channel, so nothing else is written there. Diagnostics go to standard error, which editors capture in their own logs:

- **Zed**: run `dev: open acp logs` from the command palette.
- **JetBrains**: use the **Get ACP Logs** action.

Pass `--verbose` in `args` for debug output. With `--log-file <path>`, server diagnostics go to the sibling `.slog` file next to that path instead of stderr. Log files may hold prompts, file contents and tool output, so treat them as sensitive. The ACP process installs one process-wide logger, and its sessions do not reconfigure it.

Common problems:

| Symptom | Cause |
| --- | --- |
| `Authentication required` on a new or loaded session | Codex orchestrator with no stored sign-in. Use the editor's sign-in. |
| Project settings seem ignored | The project was not trusted. Accept the trust prompt, or see [Project trust](#project-trust). |
| `file changed in editor; retry` | The buffer changed between Steiner's read and write. Ask for the edit again. |
| Edit to a new file fails with a manual-create hint | The client rejected the create. If the error says the outcome is unknown, check whether the file exists before retrying. Otherwise create the file in the editor and retry. |
| Extra folder rejected at session start | The directory is relative, missing, a file, or overlaps a protected path. |

## Manual verification

Run these in Zed and in JetBrains after installing a new build:

1. **New file**: ask Steiner to create a file. Confirm it appears in the editor with a diff and no error.
2. **Dirty buffer**: edit a file in the editor without saving, then ask Steiner to change it. Confirm the edit sees your unsaved text and goes through the editor.
3. **Conflicting edit**: change a buffer after Steiner reads it but before it writes. Confirm the conflict is reported and inspect any potentially modified paths before retrying.
4. **Permission prompts in autonomous runs**: start a background sub-agent that needs approval, send no further prompt, and confirm the prompt appears and works with Allow, Always allow and Reject.
5. **Child sessions**: delegate to a sub-agent and confirm a child session (or, without the capability, a parent tool call with its result) appears and completes.
6. **Slash commands and pickers**: change mode, model, thought level, profile and orchestration, and run `/compact`, `/stop` and a skill where the client supports commands.
7. **Reload**: reopen the thread from history and confirm the transcript replays.

Optionally, run the ACP TCK against `steiner acp` using the TCK's instructions as a protocol compatibility check. This does not replace the editor checks above.
