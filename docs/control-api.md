# 控制命令与自动化

`water ctl` 是内置的控制入口，与 GUI 共用真实命令和动作路径。自动化必须通过所属 connection 操作对象，用有界状态条件等待完成，并只清理自身实例。GUI 自动化遵守 [测试策略](testing.md)。

## `water ctl`
The control client is built into the `water` binary; the old standalone `waterctl` binary no longer exists. Prefer the explicit `ctl` namespace:

```sh
target/go-ui-smoke/water ctl --socket /tmp/water-dev.sock ping
target/go-ui-smoke/water ctl --socket /tmp/water-dev.sock info
target/go-ui-smoke/water ctl --socket /tmp/water-dev.sock server info
target/go-ui-smoke/water ctl --socket /tmp/water-dev.sock connections list
target/go-ui-smoke/water ctl --socket /tmp/water-dev.sock state
```

The socket resolves from `--socket` / `--control-socket`, `WATER_CONTROL_SOCKET`, `WATER_SOCKET`, `server.socket_path`, `startup.control_socket`, and then the dev/release default. Bare aliases cover all `water ctl` subcommands (such as `water state`, `water agent list`, and `water ui key cmd-t`), but `water ctl` makes scripts unambiguous.

### Model and terminal commands

```sh
target/go-ui-smoke/water ctl --socket /tmp/water-dev.sock workspace new
target/go-ui-smoke/water ctl --socket /tmp/water-dev.sock tab new
target/go-ui-smoke/water ctl --socket /tmp/water-dev.sock pane split --right
target/go-ui-smoke/water ctl --socket /tmp/water-dev.sock pane content \
  --pane PANE_ID --row 0 --rows 8 --column 0 --columns 120
target/go-ui-smoke/water ctl --socket /tmp/water-dev.sock terminal snapshot \
  --terminal TERMINAL_ID
target/go-ui-smoke/water ctl --socket /tmp/water-dev.sock debug memory
```

Model dispatch commands return an operation snapshot. `pane execute` is a synchronous RPC and returns its execution result directly, without an operation ID. Synchronize on the returned operation, terminal output, revision, or process exit; do not add arbitrary sleeps to make a test pass.

协议命令 `workspace.new` 支持可选 `cwd`，用于新 workspace 中的首个终端。显式目录必须是存在的绝对目录，非法值在创建 workspace 前拒绝；省略时沿用配置默认目录。Finder 服务通过本地 connection 发送此命令。

### Real GUI control

`ui key` dispatches a keystroke through the GUI's input handler. `ui click` dispatches a control-API click at a window-local point, `ui drag` drags between two points, `ui wheel` sends a wheel event, `ui menu` triggers window/app menu actions, `ui state` (alias `ui snapshot`) reports the current window state, `ui content` reads the client's viewport/history buffer, and `ui screenshot` captures the real Ebitengine rendered frame.

```sh
target/go-ui-smoke/water ctl --socket /tmp/water-dev.sock ui key cmd-t
target/go-ui-smoke/water ctl --socket /tmp/water-dev.sock ui click \
  --x 240 --y 100 --click-count 2
target/go-ui-smoke/water ctl --socket /tmp/water-dev.sock ui state
target/go-ui-smoke/water ctl --socket /tmp/water-dev.sock ui screenshot \
  --output /tmp/water-window.png
```

Use Water's control API for GUI checks. Do not use `xdotool`, `xte`, AppleScript keystrokes, or native desktop coordinate injection. The control screenshot is a Water-window capture, not a desktop-wide screenshot; platform support must be verified on the machine running the check.

### Scenarios

```sh
target/go-ui-smoke/water ctl --socket /tmp/water-dev.sock scenario run \
  tests/scenarios/workspace_basic.json
target/go-ui-smoke/water ctl --socket /tmp/water-dev.sock scenario run \
  tests/scenarios/terminal_basic.json
target/go-ui-smoke/water ctl --socket /tmp/water-dev.sock scenario run \
  tests/scenarios/terminal_zsh.json
target/go-ui-smoke/water ctl --socket /tmp/water-dev.sock scenario run \
  tests/scenarios/agent_detection.json
```

Scenarios are expected to use bounded operation/output/exit waits. `process_exit` waits for both exit replay (`terminal.wait_exit`) and model removal (`state.dump`) within the shared `timeout_ms` budget so subsequent assertions do not race async pane auto-close. Run them against a dedicated socket and temporary config, then shut down only the server created for that run.

## 在指定 pane 执行命令

```sh
water ctl server info
water ctl pane execute --pane PANE_UUID \
  --command 'printf "hello\n"; exit 7' --timeout-ms 30000
```

先检查目标 connection 的 `server info` 是否含 `pane-execute/v1` capability。本地或远端 server 可能继续运行旧代码；升级 GUI 不会自动替换它，也不得为获得此接口擅自重启用户 server。

RPC 为 `pane.execute`，参数是 `pane_id`、`command`、`timeout_ms`、`max_rows`、`max_bytes`。必须显式指定终端 pane，且处于空闲交互式 shell；Unix 支持 `sh`、`bash`、`dash`、`ksh` 或 `zsh`，Windows 支持 `powershell.exe` / `pwsh.exe`。调用时必须处于空输入行。只能检测前台进程归属，无法证明输入行为空；调用方须先检查目标，执行期间避免并发输入。每个终端仅允许一个 execute，其他连接的模型命令不受执行等待阻塞。 本地及 supervised/resumed 终端使用独立保存的启动参数检查 shell 资格，不依赖仅本地进程才有的 `exec.Cmd`；仍拒绝 `-c` 和脚本参数等非交互启动方式。

Unix 命令通过当前 pane 的交互 shell 启动前台 `/bin/sh` 子进程，继承当前工作目录与导出环境；不承诺父 shell 的 alias/function，`cd` 和变量赋值不会持久化到交互 shell。传输依赖系统 `base64 -d`，命令通过编码传入以避免 PTY 控制字符和 canonical 长行限制。

| 参数 | 默认与范围 |
| --- | --- |
| `command` | 1–16384 bytes，不含 NUL |
| `timeout_ms` | 默认 30000；1–600000；RPC 的 0 使用默认值，CLI 显式 0 无效 |
| `max_rows` / `--max-rows` | 默认及上限 256，最小 1；0 使用默认值 |
| `max_bytes` / `--max-bytes` | 默认及上限 1048576，最小 1；0 使用默认值 |

响应包含 `pane_id`、`terminal_id`、`status`、`text`、`lines`、可选 `exit_code`、`timed_out`、`signals`、`truncated`、`alt_screen` 和失败时的 `error`。`completed` 表示命令已结束，`exit_code` 仍可能非零；`timed_out` 表示超时；`failed` 表示执行或清理失败，仍尽量携带屏幕文本。CLI 对 `completed`（包括非零命令退出码）和 `timed_out` 返回 0，仅 `failed` 或 RPC/参数错误返回非零。Agent 必须同时检查状态、超时与退出码。

输出来自保留 replay 和本次有序 PTY 流构建的临时终端模拟器，Unix 通过唯一 OSC 标记、Windows 通过可见随机标记记录开始/结束行，在范围有效时提取其中的最终屏幕文本，排除输入回显。它不是 stdout/stderr 字节日志，也不是 GUI viewport，不应用 GUI 的 Agent clear policy。重绘覆盖或历史裁剪的内容无法恢复；行/字节上限、resize、备用屏幕和部分光标定位会触发截断或退化为有界活动屏幕，检查 `truncated`、`alt_screen`；退化屏幕可能包含执行前内容或输入回显。若模拟器读取本身超过 1 MiB cell-text 预算，可能返回 `failed` 且没有文本，而不是截断结果。标记用于同步，不是对恶意终端程序的安全边界。

Unix 超时先校验本次包装进程的 PID、PGID、开始身份和前台所有权，再向其进程组发送 SIGTERM，250ms 后必要时 SIGKILL；绝不把 pane shell 当作取消目标。包装进程收到 TERM 后保留到宽限期结束以便清理忽略 TERM 的后代，因此通常会记录两种信号，不能据此判断用户命令是否忽略 TERM。执行计时从 replay 重建之后开始，覆盖命令提交与运行；清理最多额外等待约 2s，CLI 给 RPC 额外 5s，因此该时限不保证整个请求的严格墙钟耗时。后台或脱离进程组的后代、SSH 远端任务不保证终止；身份不明时拒绝发信号并报告清理失败。调用方断开连接不构成取消请求，服务端仍受原执行时限约束。

Windows execute 使用 pane 当前 PowerShell 可执行文件启动 `-NoLogo -NoProfile -NonInteractive` 子进程，继承导出环境与 `$PWD.ProviderPath` 文件系统目录；父 shell 的变量、函数及子进程中的目录修改不持久化。仅接受无脚本/命令参数的交互启动（允许 `-NoLogo`、`-NoProfile`、`-NoExit`）。子进程 suspended 创建后加入独立嵌套 Job，再恢复运行；取消或超时通过私有 cancel 文件请求包装器清理该 Job，`signals` 记录 `JOB_KILL`，不是 POSIX 信号。取消后额外等待最多约 3s，清理失败返回错误；这不是整个 RPC 的严格墙钟上限。ConPTY 会重绘、合并输出，因此等待可见开始/结束标记进入模拟器后提取文本，输出仍受行/字节预算和终端显示语义限制。

## MCP 编排服务、Help 与四端同步规范

`water help` / `water --help` / `water -h` 输出统一的 CLI 顶层入口（GUI、`water tui`、`water mcp`、`water ctl`）与完整子命令说明。`water mcp [--socket PATH] [--config PATH]` 在标准输入/输出上提供零依赖 MCP JSON-RPC 2.0 服务（入口：`cmd/water/mcp.go`），支持 `Ctrl+C`（`SIGINT`）与 `SIGTERM` 优雅退出并自动关闭受管子 Agent 进程。

Water 的 **CLI 实现（`water ctl`）、CLI 帮助（`water help` / `water --help`）、MCP 服务（`water mcp`）与 Skill（`.agents/skills/water-control/SKILL.md`）** 遵循严格的四端双向对齐规范：任意一处新增、修改或删除命令、参数、工具或行为时，必须在同一次变更中检查并同步其余三处，并通过 `cmd/water/parity_test.go` 中的 `TestControlSurfaceParity` 自动化校验：

- **全量 Water 控制工具**：覆盖自检与状态（`water_ping`、`water_info`、`water_server_info`、`water_connections_list`、`water_state_dump`、`water_debug_memory`、`water_debug_metrics`）、Server/Web（`water_server_web`、`water_server_shutdown`）、Workspace/Tab/Pane/Surface/Terminal、GUI/UI（`water_ui_*`）、Agent 识别配置（`water_agent_profiles`）及操作/场景（`water_operation`、`water_scenario_run`）。所有服务端工具均支持可选 `socket` 参数覆写默认连接，用于配合 `water_connections_list` 控制 SSH 远端服务端。
- **原生 Daemon Agent 编排**：MCP 提供 `water_agent_spawn`、`water_agent_send`、`water_agent_wait`、`water_agent_read`、`water_agent_list`、`water_agent_interrupt`、`water_agent_stop`，CLI 对应提供单次编排入口 `water ctl agent run --agent claude|codex|pi --prompt ...`。
- **Git Worktree 隔离**：MCP 提供 `water_worktree_create`、`water_worktree_list`、`water_worktree_remove`，CLI 对应提供 `water ctl worktree create|list|remove`。

