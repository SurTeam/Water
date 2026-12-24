---
name: water-control
description: >-
  Control and verify a running Water terminal GUI/server through its control
  socket. Use for inspecting workspaces, tabs, panes, terminals, agents, remote
  SSH connections, and server Web access; executing or reading terminal output;
  exercising GUI actions; taking screenshots; and running Water scenarios. Do
  not use for generic shell work outside Water.
---

# Water control

Use the Water control CLI (`water ctl ...`) for all interaction with a running
Water GUI or server. This skill is for Water's control path, not for
manipulating host windows with native OS input injection.

## Safety and scope

- Use `water ctl ...` (or the resolved executable below) for Water GUI
  interaction. Never use `xdotool`, `xte`, AppleScript keystroke injection, or
  any other system-input workaround.
- Discover state before acting. Treat workspace, tab, pane, terminal, surface,
  window, and operation IDs as opaque UUID strings, not numeric IDs. Never
  substitute a `surface_id` for a `pane_id`.
- Terminal input is shell code executed in the target pane. Send only the
  command the user requested or a small, clearly benign verification command.
  Do not send destructive, privileged, network, or repository-mutating commands
  without explicit user authorization.
- `server shutdown`, `server web` mutations, `agent configure`,
  workspace/tab/pane close, surface replacement, terminal spawning, and
  terminal input/execution are state-changing. Do not perform them merely to
  diagnose a connection. If the control socket is unavailable, report it; do
  not start a second Water instance or kill an existing one.
- Never terminate a user's GUI, server, or terminal session. Never run
  `pkill water`, `pkill -9 water`, `killall water`, or broad process matches.

## Resolve the CLI, config, and socket

The documented interface is `water ctl <command>`. Prefer `water` on `PATH`;
if it is not on `PATH`, use the merged Water executable directly:

- macOS release bundle: `"/Applications/Water.app/Contents/MacOS/water"` (or
  `"<path>/Water.app/Contents/MacOS/water"`)
- macOS dev bundle: `"<path>/Water Dev.app/Contents/MacOS/water-dev"`
- Linux / Windows: installed or packaged `water` / `water.exe` binary

Keep app-bundle paths quoted because macOS bundle paths commonly contain
spaces. Replace `water ctl` in the examples below with `"<resolved-binary>" ctl`
when using a full path.

Config file resolution, from highest to lowest priority:

1. `--config PATH` or `--config=PATH`
2. `WATER_CONFIG`
3. `$XDG_CONFIG_HOME/water[-dev]/config.json` or `$XDG_CONFIG/water[-dev]/config.json`
4. `~/.config/water[-dev]/config.json` on Unix, or the OS user config directory
   (`%APPDATA%\water[-dev]\config.json`) on Windows

Control socket resolution, from highest to lowest priority:

1. `--socket PATH` / `--socket=PATH` or `--control-socket PATH` / `--control-socket=PATH`
2. `WATER_CONTROL_SOCKET`
3. `WATER_SOCKET`
4. `server.socket_path` in the Water config
5. `startup.control_socket` in the Water config
6. Platform default: `/tmp/water-dev.sock` (dev) or `/tmp/water.sock` (release)
   on Unix; `%LOCALAPPDATA%\Water\run\water-dev.sock` or
   `%LOCALAPPDATA%\Water\run\water.sock` on Windows

Run `ping` first. A missing executable, missing socket, or failed `ping` is a
connection/setup failure—not a reason to launch or terminate Water.

```sh
water ctl ping
water ctl server info
```

`water ctl server info` reports `build_variant`, `server_version`,
`protocol_version`, `api_signature`, `server_revision`, `capabilities`,
`required_capabilities`, and instance/window metadata. Product version alone is
not a compatibility contract. When a local client talks to a server of a
different build (`dev` vs `release`) or incompatible protocol/capabilities,
report the mismatch instead of forcing the connection or restarting the server.

## Remote connections (SSH) and TUI

Water GUI can attach to one or more remote Water servers over SSH tunnels;
`water ctl` commands then run against a remote server through its local
forwarded socket.

Discover active connections (and their current local sockets) with:

```sh
water ctl connections list
```

Each entry carries `kind` (`local` or `remote`), `status`, `socket_path` (the
local Unix/IPC socket you control through), `remote_socket_path` (the socket
path on the remote host), and `destination` (the SSH destination).

Control a remote server by passing its current `socket_path` from
`connections list`:

```sh
water ctl --socket <LOCAL_FORWARD_SOCKET> state
```

Local forward sockets are created per tunnel with a random UUID
(`/tmp/water-go-ssh-<uid>-<uuid32>.sock` or
`/tmp/water-go-forward-<uuid>.sock`). They do **not** persist across
reconnects—always re-query `connections list` instead of caching an old tunnel
socket path.

Client launch entrypoints (not `ctl` subcommands):

```sh
# Start GUI attached to one or more remote hosts (--ssh is repeatable)
water --ssh <DESTINATION> [--ssh <DESTINATION_2>]

# Attach the in-terminal TUI frontend locally or over SSH
water tui [--socket <PATH>] [--config <PATH>] [--ssh <DESTINATION>]
```

The GUI also has a `Connect remote` dialog (shortcut configured under
`connect-remote`).

Remote mechanics (needed for debugging):

- On Unix, the OpenSSH tunnel reuses a ControlMaster at
  `/tmp/water-go-ssh-<variant>-<uid>-<hash16>.ctl` (persisted up to 10 min via
  `ControlPersist`). Dropping a GUI connection cancels only Water's forward;
  the SSH master and remote server stay alive.
- On first attach, the remote server is started automatically from the GUI's
  bundled payload, cached on the remote host at
  `$HOME/.cache/water-go/<variant>/v-<verhash16>-r-<revhash16>/p<proto>/<os>-<arch>/water-server`
  (always named `water-server`). Set `WATER_REMOTE_SERVER_COMMAND` to use a
  specific remote binary instead.
- Default remote control sockets are stable across GUI upgrades:
  `/tmp/water-go-<variant>-<hash16>.sock`.
- If an incompatible server already occupies the primary remote socket, Water
  leaves that server untouched and can start a compatible server beside it on a
  protocol-scoped side socket
  (`/tmp/water-go-<variant>-<hash16>-p<proto>-<apihash8>.sock`), surfacing the
  sidelined server's metadata instead of killing or replacing it.
- `Settings -> Server` shows bilateral GUI/server capabilities for the selected
  connection. Save layout and explicit confirmed restart use live directory
  export and a persisted recovery artifact; restart ends running jobs and
  recreates shells. Legacy servers without recovery support are not stopped
  automatically. (In a source checkout, see `docs/server-recovery.md`.)
- Remote override env vars: `WATER_REMOTE_CONTROL_SOCKET` (remote socket path),
  `WATER_REMOTE_SERVER_COMMAND` (remote binary), `WATER_SSH_TRANSPORT` (`stdio`
  or `go`, useful on portable/Windows builds), `WATER_SSH_PROGRAM`,
  `WATER_SCP_PROGRAM`, and `WATER_SSH_CONFIG` (`ssh -F` config file).

## Discover the current tab and its panes

Run `state` once and parse the JSON; do not rely on screen position or a stale
ID. `state` returns workspaces, tabs, active workspace/tab/pane, and each tab's
pane tree. Walk the target tab's tree and flatten its terminal leaves; each
terminal leaf provides a `pane_id` and terminal metadata with `terminal_id`.
Use `pane_id` with `pane ...` commands and `terminal_id` with `terminal ...`
commands.

To target "the other pane":

1. Select the user-mentioned tab. If none is mentioned, use the active tab in
   the active workspace.
2. Read that tab's `active_pane`.
3. Collect terminal leaves in the same tab and exclude `active_pane`.
4. If exactly one terminal pane remains, use it. If several remain, use an
   explicit label or position from the request; otherwise report the candidates
   instead of guessing.
5. Read the target pane with `pane content` before sending input. Confirm it is
   a terminal surface and shows a live prompt.

Useful read-only commands:

```sh
water ctl state
water ctl pane content --pane <PANE_ID> --row 0 --rows 24 --column 0 --columns 120
water ctl terminal snapshot --terminal <TERMINAL_ID>
```

`pane content` returns JSON (`pane_id`, `terminal_id`, `row`, `column`, `rows`,
`columns`, `text`, `lines`). It reconstructs the live screen from server PTY
replay in the CLI; it does not read the GUI's viewport or apply the GUI
client's Agent clear policy. Use it for ordinary shell output checks.

For GUI viewport or retained-history assertions, use the read-only client
query:

```sh
water ctl ui content --pane <PANE_ID> --window <WINDOW_ID>
water ctl ui content --pane <PANE_ID> --start-row 0 --rows 256 --window <WINDOW_ID>
```

Without `--start-row`, `ui content` reads the client's current viewport. With
`--start-row`, rows are absolute within retained history. Each request is
limited to 256 rows and 1 MiB of cell text. Verify `source=gui-client`,
window/pane/terminal IDs, `last_seq`, `y_base`, `y_disp`, `trimmed_lines`,
`alt_screen`, and `synchronized_output`. Multi-page reads must have matching
sequence, trim, and buffer metadata; retry a changing range rather than
combining inconsistent pages. The query does not scroll, select, copy, publish
a frame, or touch the clipboard. Text comes from the client's parsed buffer;
use `ui screenshot` separately to verify actual rendered pixels. Always send
`ui content` through the object's owning connection socket for remote panes.

Do not drag-select/copy or use OCR merely to read content. Reserve selection
and clipboard paths for selection/clipboard tests and restore any clipboard
side effects afterward.

## Execute a command and collect its screen output

Prefer `pane execute` for running a complete command on an idle interactive
shell. Discover the pane and inspect `pane content` first. Require an empty
input line and an idle foreground interactive shell; do not execute into an
editor, running job, or partially typed line. Check the owning connection's
`server info` for capability `pane-execute/v1`. A retained older server may not
support it; report that rather than restarting a user instance.

```sh
water ctl pane execute --pane <PANE_ID> \
  --command 'printf "WATER_EXEC_OK\n"' --timeout-ms 5000
```

This synchronous RPC returns its result directly without an operation ID. Never
run `operation wait` on a `pane execute` result. Inspect `status`, `timed_out`,
and `exit_code` in addition to CLI exit status: `completed` can have a nonzero
command `exit_code`, and both `completed` and `timed_out` return CLI exit
status `0`; only `failed` or RPC/argument errors return nonzero. `failed`
preserves collected screen content when possible.

Parameter limits:

- `--command`: 1–16384 bytes, no NUL byte.
- `--timeout-ms`: default `30000`, range `1`–`600000` (explicit `0` is rejected
  by the CLI; the CLI grants an extra 5 s RPC transport margin).
- `--max-rows`: default and max `256` (min `1`; `0` selects default).
- `--max-bytes`: default and max `1048576` / 1 MiB (min `1`; `0` selects
  default).

Output semantics:

- `text` and `lines` are rendered terminal rows between execution markers, not
  a raw stdout/stderr log or GUI viewport, and do not apply GUI Agent clear
  policies.
- Check `truncated` and `alt_screen`. Overwritten or trimmed text is
  unrecoverable; resize, cursor motion, or alternate-screen apps can fall back
  to a bounded active-screen capture containing pre-existing content or input
  echo. Oversized emulator cell-text reads can return `failed` without text
  before byte truncation.
- Avoid concurrent input on the same pane while executing. Caller disconnect
  does not cancel execution.

Platform execution and cancellation behavior:

- **Unix** (`sh`, `bash`, `dash`, `ksh`, `zsh`; rejects `-c`/script launches):
  runs a child `/bin/sh` inheriting cwd and exported environment, requires
  system `base64 -d`, uses unique OSC markers, and does not persist `cd`,
  variables, or parent-shell aliases/functions. On timeout, validates wrapper
  PID/PGID/start identity and foreground ownership, sends `SIGTERM` to its
  process group, then `SIGKILL` after 250 ms (cleanup adds up to ~2 s). Because
  the wrapper stays alive through the grace period to clean up descendants,
  both signals are normally reported in `signals` and do not prove the command
  ignored `SIGTERM`. Detached/background descendants and remote SSH jobs are
  not guaranteed to stop.
- **Windows** (`powershell.exe` / `pwsh.exe`; allows `-NoLogo`, `-NoProfile`,
  `-NoExit`, rejects script/command launches): runs a child PowerShell with
  `-NoLogo -NoProfile -NonInteractive` inheriting exported environment and
  `$PWD.ProviderPath` (does not persist parent-shell variables, functions, or
  `cd`), uses visible random markers under ConPTY, and isolates descendants in
  a nested Win32 Job Object. Timeout/cancellation requests Job termination via
  a private cancel file and records `JOB_KILL` in `signals` (cleanup adds up to
  ~3 s).

(In a source checkout, see `docs/control-api.md` for full RPC details.)

## Terminal round-trip

For an interactive smoke test (or when `pane-execute/v1` is unavailable), send
a unique harmless marker with a real line ending. In zsh/bash, `$'...\n'`
passes Enter cleanly; a single-quoted `'\n'` sends two literal characters.

```sh
water ctl pane input \
  --pane <TARGET_PANE_ID> \
  --text $'echo WATER_ROUNDTRIP_OK\n'

# Exit status 0 means the marker was found; output is JSON terminal state.
water ctl terminal contains \
  --terminal <TARGET_TERMINAL_ID> \
  WATER_ROUNDTRIP_OK \
  --timeout-ms 5000

water ctl pane content --pane <TARGET_PANE_ID> --columns 120
```

Accept the round-trip only when all three hold:

- input dispatch succeeds;
- the bounded `terminal contains` check succeeds; and
- a fresh `pane content` read contains the exact marker in recent output.

Use a fresh unique marker when old scrollback might already contain the text.
Prefer `terminal contains`, `terminal wait-exit`, or `operation wait` with a
bounded timeout over fixed `sleep` calls. If a dispatch response is pending
rather than succeeded, run `operation wait <OPERATION_ID>` and stop on error.

`terminal send --terminal <TERMINAL_ID> <text>` is also valid when targeting a
terminal ID directly; prefer `pane input` when the pane ID is the primary
handle.

## GUI actions, snapshots, and screenshots

All `ui` commands accept `--window <WINDOW_UUID>` to target a specific window.

```sh
water ctl ui state
water ctl ui snapshot
water ctl ui key cmd-t
water ctl ui key text:hello
water ctl ui click --x 240 --y 100 --click-count 2
water ctl ui drag --x 400 --y 300 --to-x 520 --to-y 300
water ctl ui wheel --x 400 --y 300 --dx 0 --dy 500
water ctl ui menu --action <MENU_ACTION>
water ctl ui screenshot --output /tmp/water-check.png
```

Details:

- `ui state` / `ui snapshot` (aliases) return window and layout metadata
  including `window_id`, `gui_pid`, `test_instance`, `window_size`,
  `window_position`, `display_scale`, `window_focused`, `frame_size`,
  `frame_state_revision`, `frame_active_workspace`, `frame_focused_pane`,
  `frame_active_terminal`, `active_terminal_last_seq`, `terminal_grids`,
  `sidebar_agents`, `sidebar_visible`, `chat_visible`, `settings_visible`,
  `server_status`, `native_menu`, and `automation_hits`.
  - Caveat: newer right-panel/chat/files/sidebar-toggle hit regions currently
    report `"unknown"` in `automation_hits`.
- `ui key` / `ui keystroke`: supports `text:<literal>` (edit text),
  `key:<name>`, modifiers (`ctrl`/`control`, `alt`/`option`, `shift`,
  `cmd`/`command`, `super`), and named keys (`space`, `minus`, `enter`/`return`,
  `tab`, `escape`/`esc`, `backspace`, `delete`, `insert`, `up`, `down`, `left`,
  `right`, `home`, `end`, `pageup`/`page-up`, `pagedown`/`page-down`,
  `f1`–`f24`). A trailing `--` represents the minus key (e.g. `cmd--`).
- `ui click`: requires `--x` and `--y`; optional `--click-count <N>` (default
  `1`) and `--shift`.
- `ui drag`: requires `--x`, `--y`, `--to-x`, and `--to-y` (pointer press,
  move, and release through the GUI handler).
- `ui wheel`: optional `--x` (default `120`), `--y` (default `20`), `--dx`
  (default `0`), `--dy` (default `0`).
- `ui menu`: invokes an enabled native menu action from `native_menu.items`; on
  macOS, when a file picker is open, also accepts `file-picker-select:<PATH>`
  and `file-picker-cancel`.
- `ui screenshot` / `ui capture`: captures the real rendered Water window
  (default output `target/water-screenshot.png`; pass an explicit `--output`
  path and verify the file when visual confirmation is requested).

## Agent rules and Server Web access

Inspect and test coding-agent recognition rules on the target server:

```sh
water ctl agent list
water ctl agent export
water ctl agent configure --file /tmp/agents.json
water ctl agent test --pane <PANE_ID> [--file /tmp/agents.json]
water ctl agent test --terminal <TERMINAL_ID> [--file /tmp/agents.json]
```

Manage the server's built-in Web access listener and paired browser devices:

```sh
water ctl server web status
water ctl server web configure \
  --listen-address 127.0.0.1 --listen-port 8080 --tls false --enabled true
water ctl server web start
water ctl server web pair
water ctl server web cancel <INVITE_UUID>
water ctl server web devices
water ctl server web revoke <DEVICE_UUID>
water ctl server web stop
```

`server web configure` also accepts `--cert <PATH>`, `--key <PATH>`, and legacy
`--url <URL>`. Do not combine legacy `--url` with `--listen-address` or
`--listen-port`. `--cert` and `--key` are **server-local filesystem paths**
(the CLI does not upload certificate files from the client machine).

## Command groups

| Group | Commands and key flags |
| --- | --- |
| Introspection | `version` (`-V`/`--version`), `client [info\|version\|connections]`, `info`, `connections list` (`connection`/`socket`/`sockets`), `debug memory`, `debug metrics` |
| Connection / state | `ping`, `state` |
| Server | `server info` (`version`), `server connections`, `server shutdown`, `server web status\|configure\|start\|stop\|pair\|cancel <UUID>\|devices\|revoke <UUID>` |
| UI | `ui state` (`snapshot`), `ui content --pane <UUID> [--start-row N] [--rows 1..256]`, `ui key <SPEC>`, `ui click --x F --y F [--click-count N] [--shift]`, `ui drag --x F --y F --to-x F --to-y F`, `ui wheel [--x F --y F --dx F --dy F]`, `ui menu [--action] <ACTION>`, `ui screenshot [--output PATH]` (all accept `--window <UUID>`) |
| Workspace | `workspace list`, `workspace new` (`create`), `workspace activate <UUID>`, `workspace rename [--workspace UUID] --title <T>`, `workspace reorder <UUID> --index <N>`, `workspace close` (`delete`) `[<UUID>]` |
| Tab | `tab new [--title T] [--workspace UUID]`, `tab activate (<UUID>\|--index N)`, `tab rename [--tab UUID] --title <T>`, `tab move-to-workspace <TAB_UUID> --workspace <WS_UUID>`, `tab close [<UUID>]` |
| Pane | `pane execute --pane <UUID> --command <CMD> [--timeout-ms N] [--max-rows N] [--max-bytes N]`, `pane content --pane <UUID> [--row N --column N --rows N --columns N]`, `pane input <UUID> --text <S>`, `pane focus (<UUID>\|--left\|--right\|--up\|--down)`, `pane split [--pane UUID] (--left\|--right\|--up\|--down)`, `pane resize [--pane UUID] --ratio <F>`, `pane resize-split --tab <UUID> [--path 0,1,...] --ratio <F>`, `pane rename-agent [--pane UUID] --label <S>`, `pane move-to-workspace <PANE_UUID> --workspace <WS_UUID>`, `pane promote` (`promote-to-tab`) `[<UUID>]`, `pane close [<UUID>]` |
| Surface | `surface replace --empty [--pane UUID]` |
| Terminal | `terminal spawn [--pane UUID] [--columns N] [--lines N] [--program P] [args...]`, `terminal send [--terminal UUID\|--pane UUID] <text>`, `terminal send-bytes [--terminal UUID\|--pane UUID] (--hex HEX\|HEX)`, `terminal contains --terminal <UUID> <text> [--timeout-ms N]`, `terminal snapshot --terminal <UUID>`, `terminal wait-exit --terminal <UUID> [--timeout-ms N]`, `terminal resize [--terminal UUID\|--pane UUID] --columns <N> --lines <N>`, `terminal scroll [--terminal UUID\|--pane UUID] --lines <N>`, `terminal attach <UUID>` |
| Agent | `agent list`, `agent export`, `agent configure --file <PATH>`, `agent test [--pane UUID\|--terminal UUID] [--file PATH]`, `agent run --agent claude\|codex\|pi --prompt <TEXT> [--cwd DIR] [--model M] [--provider P] [--sandbox S] [--permission-mode M] [--approval-policy deny\|auto_approve] [--no-session] [--worktree] [--worktree-branch B] [--worktree-path P] [--worktree-base R] [--remove-worktree] [--timeout-ms N]` |
| Worktree | `worktree create [--repo-dir DIR] [--branch NAME] [--path PATH] [--base-ref REF]`, `worktree list [--repo-dir DIR]`, `worktree remove [--repo-dir DIR] --path <PATH> [--force]` |
| Top-level CLI & MCP | `water help` / `water --help` / `water -h`, `water tui [--socket PATH] [--config PATH] [--ssh DEST]`, `water mcp [--socket PATH] [--config PATH]` (top-level entrypoints, not `ctl` subcommands) |
| Async operations | `operation get <OP_UUID>`, `operation wait <OP_UUID>` |
| Repeatable tests | `scenario run <PATH>` |

## MCP server and native agent orchestration (CLI ↔ MCP parity)

Water exposes the same control, worktree, and native agent orchestration surface
over both `water ctl` (CLI) and `water mcp` (stdio JSON-RPC 2.0 MCP server):

```sh
# Start the stdio MCP server targeting the default or explicit Water socket
water mcp [--socket <PATH>] [--config <PATH>]

# Example registration in Claude Code
claude mcp add --transport stdio water -- water mcp
```

Every Water server MCP tool accepts an optional `socket` argument that overrides
the server's default control socket—use `water_connections_list` first and pass
a remote connection's current `socket_path` to operate on SSH remote servers
without restarting `water mcp`.

Native daemon/RPC orchestration drives coding agents through their structured
subprocess protocols rather than scraping PTY text:

- **Claude Code (`claude`)**: `claude -p --input-format stream-json --output-format stream-json --verbose`
- **Codex (`codex`)**: `codex app-server` (bidirectional JSON-RPC 2.0 over stdio)
- **Pi Coding Agent (`pi`)**: `pi --mode rpc` (ID-correlated JSONL commands/events, settling on `agent_settled`)

Default headless approval policy is `deny`; pass `approval_policy: "auto_approve"`
(or `--approval-policy auto_approve`) only when explicitly authorized. Use
`worktree: true` (or `--worktree`) to isolate parallel agents in separate Git
worktrees.

| Capability group | `water ctl` (CLI) | `water mcp` (MCP tools) |
| --- | --- | --- |
| Introspection & state | `ping`, `info`, `server info`, `connections list`, `state`, `debug memory`, `debug metrics` | `water_ping`, `water_info`, `water_server_info`, `water_connections_list`, `water_state_dump`, `water_debug_memory`, `water_debug_metrics` |
| Server & Web | `server web status\|start\|stop\|pair\|cancel\|devices\|revoke\|configure`, `server shutdown` | `water_server_web`, `water_server_shutdown` |
| Workspace & Tab | `workspace list\|new\|activate\|rename\|reorder\|close`, `tab new\|activate\|rename\|move-to-workspace\|close` | `water_workspace`, `water_tab` |
| Pane & Surface | `pane split\|focus\|resize\|resize-split\|rename-agent\|move-to-workspace\|promote\|close\|execute\|content\|input`, `surface replace --empty` | `water_pane_split`, `water_pane_focus`, `water_pane_resize`, `water_pane_manage`, `water_pane_execute`, `water_pane_content`, `water_pane_input`, `water_surface_replace` |
| Terminal | `terminal spawn\|send\|send-bytes\|contains\|wait-exit\|snapshot\|resize\|scroll` | `water_terminal_spawn`, `water_terminal_send`, `water_terminal_contains`, `water_terminal_wait_exit`, `water_terminal_snapshot`, `water_terminal_resize`, `water_terminal_scroll` |
| GUI / UI | `ui state\|content\|key\|click\|drag\|wheel\|menu\|screenshot` | `water_ui_state`, `water_ui_content`, `water_ui_key`, `water_ui_click`, `water_ui_drag`, `water_ui_wheel`, `water_ui_menu`, `water_ui_screenshot` |
| Agent profiles | `agent list\|export\|configure\|test` | `water_agent_profiles` |
| Operations & Scenarios | `operation get\|wait`, `scenario run` | `water_operation`, `water_scenario_run` |
| Agent orchestration | `agent run --agent claude\|codex\|pi --prompt ...` | `water_agent_spawn`, `water_agent_send`, `water_agent_wait`, `water_agent_read`, `water_agent_list`, `water_agent_interrupt`, `water_agent_stop` |
| Git Worktree | `worktree create\|list\|remove` | `water_worktree_create`, `water_worktree_list`, `water_worktree_remove` |

Notes on invocation and CLI boundaries:

- Prefer `water ctl <command>` in scripts and automation. Bare aliases without
  `ctl` (`water state`, `water ui key cmd-t`, `water agent list`, ...) are also
  supported in current builds (older binaries may lack bare `water agent`,
  making `water ctl` safer across versions).
- Most ID arguments accept either a bare positional UUID or a `--<kind> <UUID>`
  flag.
- Dispatch commands wait for operation completion and return JSON with an
  operation/result status. Check both the CLI exit status and the returned
  status field; printed JSON alone does not prove success.
- **CLI vs. internal RPC boundary**: Newer GUI/server protocol RPCs—including
  `fs.list`, `fs.stat`, `fs.read`, `workspace.set_default_cwd`,
  `workspace.new`'s `cwd` parameter (CLI `workspace new` has no `--cwd` flag),
  `pane.cwd`, `agents.probe_providers`, and `recovery.*`—are internal to the
  GUI/server protocol and are **not** exposed as `water ctl` CLI subcommands.

## Isolated verification and safe cleanup

Local `water-server` always runs as an independent process (the legacy
`server.detached=false` config field is a deprecated no-op), and Water's
`--pty-supervisor` intentionally outlives server exit so terminals can survive
server restarts. Terminating a test GUI alone will leak both `water-server` and
`--pty-supervisor`.

For any test or diagnostic instance that must not touch the user's running
Water:

1. Create a unique temporary directory and isolate **all three** environment
   variables:
   - `WATER_CONTROL_SOCKET=/tmp/<run-dir>/control.sock`
   - `WATER_CONFIG=/tmp/<run-dir>/config.json` (or `--config`)
   - `WATER_PTY_SUPERVISOR_SOCKET=/tmp/<run-dir>/pty-supervisor.sock`
2. For automated GUI runs, also set `WATER_TEST_UNFOCUSED=1` (prevents stealing
   host window focus) and `WATER_TEST_INSTANCE=<unique-id>` (tags the window
   title and `ui state`'s `test_instance` field for ownership checks).
3. Record the PIDs of processes you start, and in your `finally`/cleanup path:
   - Verify socket, instance, and PID ownership before requesting shutdown
     (refuse shutdown if ownership does not match).
   - Send `water ctl --socket "$WATER_CONTROL_SOCKET" server shutdown` and wait
     for both your owned server and owned GUI to exit.
   - Explicitly stop only the `--pty-supervisor` process bound to your isolated
     `WATER_PTY_SUPERVISOR_SOCKET` and remove your temporary socket files.
   - Verify no owned processes remain and pre-existing host Water/PTY processes
     are untouched.

Prefer an existing scenario file (`water ctl scenario run <PATH>`) for
repeatable checks. In scenarios, `process_exit` waits for both exit replay
(`terminal.wait_exit`) and model removal (`state.dump`) within the shared
`timeout_ms` budget so subsequent assertions do not race async pane auto-close.
In a source checkout, reusable owned GUI fixtures live in `scripts/water_test.py`
and regression profiles/evidence rules are documented in `docs/testing.md`
(these source-repository files are not bundled inside packaged Water apps).

## Failure handling

Stop and report the smallest useful diagnosis for these cases:

- CLI executable not found: resolve the installed binary or app-bundle
  executable (`Water.app/Contents/MacOS/water` for release,
  `Water Dev.app/Contents/MacOS/water-dev` for dev).
- A remote connection exists but `ping` on its local forward socket fails: the
  tunnel forward may have dropped or rotated; re-query `connections list` and
  wait for GUI reconnect rather than starting a new instance.
- `ping` or socket failure: check the explicit socket/config and environment
  variables, but do not launch or kill Water.
- `state` has no matching active tab or target pane: report the discovered IDs.
- Target pane is not a terminal or its terminal has exited: do not send input.
- Dispatch, `contains`, `execute`, or `wait` times out or returns an error:
  preserve the returned error and avoid unbounded retries.
- Remote or local connection reports an incompatible server or sidelined remote
  server: report the versions, revisions, and capabilities from `server info`
  and `connections list`; do not kill or restart a user server to fix it.
- During isolated remote testing, `server shutdown` on a remote tunnel socket
  stops the remote server; the local `/tmp/water-go-ssh-*` forward socket
  disappears when the GUI drops the tunnel.
