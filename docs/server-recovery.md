# 服务端兼容与恢复

实现入口：`internal/goprotocol/`、`internal/goserver/` recovery/session 路径、`internal/goremote/` 和 `internal/goui/` Server Settings。共享模型、身份和生命周期硬规则见 [服务与连接](remote-connections.md)。

本文记录当前实现与限制；开发讨论先留在上下文，用户确认实现并要求 commit 后再按最终代码更新，见 [工作约定](../AGENTS.md#文档更新时机)。

Settings → **Server** applies to the selected Local or Remote connection. It shows GUI/server versions, the server source revision, and a matrix of capabilities each side provides or requires. Refresh, Save layout, Restart server and Retry restore use that connection's transport. Restart requires a second click after the warning about ending running tasks.

## Admission and build identity

`server.inspect` is a read-only metadata RPC with stable framing. It can be used across application protocol versions; the dev/release variant check still applies. `session.open` carries the GUI descriptor. GUI and server both assess protocol, API signature and required/provided capabilities before normal workspace operations. Incompatible sessions remain diagnostic sessions: both the client transport and the server reject normal model/terminal operations.

Product version is informational. Packaged GUI/server/payloads receive the same `gobuild.ServerRevision`, computed by `scripts/server-revision.py` from server dependency source files and go.mod/go.sum. Product-version overrides are excluded. Changes confined to GUI packages do not change this fingerprint; shared protocol/configuration changes do. An implementation revision difference prompts a restart even if the API remains usable.

Plain `go build` uses a development revision marker. For revision-sensitive development tests, supply the fingerprint linker flag, use the packaging scripts, or use the regression runner. Server executables are checked for variant, protocol, API signature and server revision before launch. Local restart checks that a matching server command (the merged main binary's `--internal-server` mode, or a sibling server executable) is available **before** stopping the existing server; stale sibling names are skipped rather than selected blindly. Duplicate candidate paths are probed once. Each descriptor subprocess has a five-second deadline and a 250 ms inherited-pipe wait limit; failures retain their execution error for diagnosis.

`water ctl client info` exposes the GUI descriptor. `water ctl server info` uses the stable inspection RPC with a bounded legacy fallback, retaining the established windows list.

## Remote discovery

Unix remote endpoints are stable across product and protocol upgrades:

```
/tmp/water-go-<variant>-<destination-hash>.sock
```

Payload caches remain scoped by product version, server revision, protocol and platform. Discovery probes the stable endpoint first, then the previous `water-go-<variant>-p*-*-<destination-hash>.sock` endpoints. A discoverable old instance is reused, including in diagnostic mode; it is not replaced automatically. Ambiguous or uninspectable legacy instances produce an error instead of starting an unrelated fresh workspace. `WATER_REMOTE_CONTROL_SOCKET` selects a particular endpoint explicitly.

Windows/portable SSH uses platform endpoints and stdio bridging as described in [remote connections](remote-connections.md#portable-ssh-与-windows-边界); Unix socket path probes and ControlMaster forwarding are specific to the Unix path.

Remote restart preserves the discovered endpoint, including a legacy endpoint. Replacement GUI views receive fresh forwarding sockets so cancelling the old forward does not remove the replacement's endpoint. Health reconnect and explicit server operations are serialized per connection.

GUI-driven server operations are blocked while application update installation or protected replacement startup is active. Recovery checks this guard both before preparation and immediately before `recovery.shutdown`; if protection starts after preparation, it cancels the lease and leaves the server running. This also covers explicit local shutdown and startup-failure session cleanup. Application updates retain existing servers rather than invoking this recovery transaction; their helper/first-frame protection and old-installation limits are described in [build and release](build-and-release.md#in-app-updates-macos-and-linux).

## Recovery transaction

1. `recovery.prepare` checks the expected server instance and refuses another GUI window or another active recovery lease. It freezes dispatched changes, exports topology, queries current directories on the owning server, and verifies the layout revision did not change. Directory collection has a total deadline.
2. The GUI projects its own workspace/tab/pane selection into the exported layout. It validates and atomically persists a private recovery artifact, syncing the file and directory before requesting shutdown. Failed saves cancel the lease and leave the server running.
3. `recovery.shutdown` checks the owning session, random token, expiry, window count and model revision. Ordinary quit/shutdown remains distinct from this guarded restart path.
4. The replacement starts empty. `EnableSupervisor` reaps any empty stale supervisors immediately and, when live legacy supervisors already exist, defers spawning a new-generation supervisor until a fresh shell is actually needed (so a post-upgrade restart does not leave an extra idle supervisor process alongside the legacy one). `command.dispatch` → `recovery.restore` validates the complete document and prepares new shells (materializing the new-generation supervisor on demand if a pane has no live legacy owner) or reattaches live supervised panes across current and prior supervisor generations before adopting the model. Missing directories or failed spawns roll back to an empty model: freshly spawned PTYs are removed and terminated, while already-resumed supervised terminals are detached without terminating their underlying processes so Retry restore can still reattach them. After a restore commits, unreachable orphaned terminals in non-shared legacy supervisors are pruned and empty legacy supervisors are shut down.
5. The GUI replaces the connection view, preserves its selection/settings, and marks the artifact completed. Repeated import of the same recovery ID into the same server is idempotent.

When a newly launched local GUI (outside in-app update protection and isolated tests) connects to an existing local server that supports `recovery/v1` whose `ServerRevision` differs or whose binary was replaced on disk (for example after `scripts/install-local-macos-app.sh --relaunch`), the GUI automatically runs this guarded recovery restart before opening the window so the replacement server takes over existing supervised PTYs. If preflight or `recovery.prepare` declines (such as when another GUI window is connected or a pending recovery already exists), the GUI keeps reusing the live server without interrupting sessions.

The schema retains workspace/tab/pane identities and order, names and title overrides, split axes/ratios, empty panes, active selections, terminal geometry, labels and current directories. It also retains optional client-observed Agent OSC metadata (`agent_osc`: OSC 7501 program status and OSC 9;4 progress) captured by `ProjectRecoveryLayout`, seeded ahead of retained supervisor output only on resumed supervised panes (never on freshly spawned shells). Restored terminals and terminal surfaces receive new UUIDv4 identities. Shells use the replacement server's configured shell. Without a resumable supervisor, running jobs/Agents, terminal replay/history and process memory are not resumed. A validated recovery shutdown can preserve the existing supervisor programs and reattach by pane identity; new terminal UUIDs and server replay are rebuilt from supervisor history. Server-side replay preserves the latest finite OSC 7501 and OSC 9;4 state across scrollback eviction and redraw capping, while newer reports, `state=clear`, or RIS (`ESC c`) still override the checkpoint.

Artifacts live under `recovery/` beside the GUI config, keyed by variant and logical endpoint; files use mode 0600 on Unix and private Windows access control. Pending artifacts are retried at startup/reconnect, but never imported into an unrelated nonempty model. A failed start/import retains the artifact and exposes Retry restore. An invalid existing artifact is not silently overwritten. Updating Water does not rewrite directories already stored in an artifact; if an older export contains an invalid directory, back up the artifact and verify the intended directory before correcting it and retrying.

Recovery availability and normal API admission are separate checks. A server
that satisfies all current required capabilities but lacks recovery support may
serve normal operations while automatic recovery restart is disabled. Current
clients require agent-profiles/v1 as well as workspace, terminal-stream and
window-selection. A legacy descriptor with no capability advertisement does not
acquire agent-profiles/v1 through baseline normalization and remains diagnostic;
its ordinary workspace operations are not available. A new GUI cannot add live
directory export to an old running server.

## Verification and ownership

The Unix fixture `go-ui-server-smoke.py` exercises both Local and Remote settings/restart paths through real Water actions. Its SSH stand-in uses actual Unix forwarding and actual server processes on this machine.

`go-ui-real-ssh-smoke.py` repeats the Local/Remote recovery assertions using an owned OpenSSH daemon on a random loopback port. It verifies key authentication and strict host-key checking, the default embedded payload detection/upload/start path, encrypted Unix socket forwarding, ControlMaster loss/reconnect, stable endpoint reuse, and GUI product-version upgrades. It uses an isolated forced-command configuration for the test server; it does not enable Remote Login or modify system SSH configuration. Host/client private keys are removed before exporting logs, including on test failure. This is a real SSH network connection to a separate server process on the same macOS host; this fixture alone does not establish native Linux or Windows runtime behavior. Windows ConPTY/Job and portable SSH verification uses the separate native suite in [testing](testing.md#native-windows-verification).

Run it with revision-matched dev binaries and refreshed payloads:

```sh
WATER_BIN=/path/to/owned/water-test-gui \
WATER_SERVER_BIN=/path/to/owned/water-srv-dev \
WATER_UPGRADE_BIN=/path/to/owned/new-product-version-gui \
WATER_TEST_EVIDENCE_DIR=/path/to/test-evidence \
~/.venv/bin/python scripts/go-ui-real-ssh-smoke.py
```

`WATER_UPGRADE_BIN` is optional; providing it checks a different GUI product version against the unchanged server revision.

The reusable GUI fixture sets a unique socket/config and `WATER_TEST_INSTANCE`; dev windows visibly say **Water Test**. It records existing Water process identities before launch. Before shutdown it checks socket, variant, instance/PID ownership and process arguments, and refuses cleanup when ownership cannot be proven. Cleanup records whether pre-existing Water processes were preserved. Regression builds use unique per-run binary directories.

Use the unit regression profile for transport/model/race coverage and the owned native server smoke for GUI behavior. Test evidence includes commands, PIDs, exit codes, screenshots, state/content, recovery documents and cleanup results. Never target a user's existing Water socket to exercise restart.

普通关闭界面和服务器会结束终端及全部已跟踪的独占 PTY supervisor（包括仍残留的旧代 supervisor）；仅通过经过 token 和布局校验的 `recovery.shutdown` 保留 PTY。恢复保留状态与普通关闭在同一个生命周期锁下决定，成功确认不得早于保留状态生效；一旦确认提交，即使准备租约随后过期，服务端冻结（包括模型命令、`pane.execute`、WT5 二进制输入和新 session 接入）仍持续到进程退出，后续重复 `recovery.*` 请求直接拒绝且不得回滚已提交的保留状态。旧版共享 supervisor 允许兼容接回，关闭时不得影响其他 server 的 pane，仅在共享 supervisor 无剩余存活终端时关闭。
