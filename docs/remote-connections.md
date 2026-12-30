# 服务端与远程连接

实现入口：`internal/goserver/`、`internal/gomodel/`、`internal/goprotocol/`、`internal/goclient/`、`internal/goremote/`。整体数据流见 [整体设计](README.md)，恢复事务见 [兼容与恢复](server-recovery.md)，浏览器权限见 [Server Web](browser-access.md)。

## 必须保持的边界

- 外部模型修改必须走 command → dispatcher → model。UI、`water ctl`、scenario 和远端控制通过 transport/channel 调用，不能直接改模型或引入全局共享模型。
- 服务端拥有模型、PTY 元数据和按保留策略管理的原始 replay；PTY 本身与其中的程序由 supervisor 持有，服务端只是它的客户端（见下文 PTY 所有权）。客户端拥有模拟、选择、滚动与预览。禁止恢复逐屏服务端快照。终端流契约见 [终端管线](terminal-rendering.md)。
- 实体、connection、operation 使用 typed ID 与完整 UUIDv4；JSON/CLI 使用 UUID 字符串，二进制保留全部 16 字节。禁止集合下标、计数器、截断和浮点身份。命令路由到目标对象所属 connection。
- 协议版本、API signature、能力与构建 revision 以 `internal/goprotocol`、`internal/gobuild` 为准。产品版本不是兼容性判断条件。不兼容时保留诊断入口并阻止普通操作。
- 每个窗口独立保留 workspace/tab/pane 选择。共享快照不得覆盖其他窗口选择；仅焦点 session 自动修改共享 PTY 网格。获得焦点时重新提交当前几何，客户端像素度量不能因未聚焦而停止更新。
- listener 整个生命周期持有锁，不能替换活跃 endpoint；Unix socket 删除时校验自己创建的 inode，Windows 使用平台私有 endpoint 与访问控制。退出和共享 server 生命周期使用已有 session，Web listener 的存活也纳入判断。
- Unix 到 Unix 的默认 SSH 路径使用系统 OpenSSH ControlMaster 与 Unix socket forwarding；Windows 客户端使用原生 Go SSH，Windows 目标使用 portable stdio bridge。远端 endpoint 稳定发现，payload 按变体、平台、版本、协议与 server revision 隔离；可诊断的旧实例优先复用并提示升级，完全不可兼容时在旁边启动本版本实例并明确告知，旧实例原样保留，不得删除、替换或用空 server 冒充。
- GUI 远端重连保留 connection/pane 身份与设置草稿，健康检查和显式 server 操作按 connection 串行；RPC、SSH 与关闭等待均须有界。

## 当前命令与连接逻辑

客户端按对象 connection 建立 session，session.open 双向判断协议、API signature 和能力，不兼容则只开放诊断。普通变更通过 dispatcher 更新模型，再用 operation/revision 与客户端投影同步；`pane.execute` 是直接返回结果的有界终端 RPC，解析目标时短暂持有命令锁，执行等待不持有全局锁，且不创建 operation；`fs.list`、`fs.stat`、`fs.read` 为面向桌面客户端的只读文件系统 RPC（要求绝对路径、分块读取有界，`fs.list` 支持可选 `show_hidden` 默认过滤 `.` 开头条目并按 `os.Stat` 解析符号链接目录，不持全局命令锁、不写入 operation 历史、不广播快照，且不对受限浏览器 session 开放）；GUI 的本地导航、选择和 preview 不代替共享模型变更。

`tab.new` 和 `tab.new_in_workspace` 在所属 workspace 已设置且存在 `DefaultCWD` 时优先使用该默认目录，否则回退继承来源 pane 的实时目录；`pane.split` 始终继承来源 pane 的实时目录。来源 pane 实时目录优先查询前台进程，再查询 shell；查询失败时依次使用客户端报告目录和 pane 元数据，空窗格再按 workspace 与默认目录补齐。macOS 的 `lsof` 子进程固定使用 UTF-8 locale，避免 C locale 把中文路径转成显示转义；仅接受存在的绝对目录。外部查询预算为 250ms，并避免 `lsof` 的阻塞式文件系统探测；该预算不包含前置 ioctl、后续目录校验及 shell 启动，不能视为整个创建命令的延迟上限。

`tab.new`、`tab.new_in_workspace` 和 `pane.split` 创建模型对象后若 shell 启动失败，必须撤销新 tab/pane 并恢复原 workspace/tab/pane 选择，不能遗留空窗格。回滚只恢复选择，不导入整份旧模型，以保留启动等待期间积累的终端元数据。

启动探测发现正在监听的 endpoint 时，不因暂时超时就删除或替换；Unix listener 持锁并按 inode 清理自己的路径。SSH 先发现稳定 endpoint，复用可诊断旧实例，避免产品升级新建一套空工作区；缓存 payload 与 endpoint 身份分开管理。

远端存在两套 endpoint：稳定 endpoint 用于跨版本复用，side endpoint 在路径中带协议与 API signature 身份，仅在稳定 endpoint 被不可兼容实例占用时使用。Unix forwarding 路径的占用判定用 `test -S` 区分"尚无 server"（照常在稳定 endpoint 启动）与"有但无法通信"（转 side endpoint）；再次连接复用已存在的 side 实例，不重复启动。

GUI 多窗口按 focus 决定自动 PTY resize。TUI 也声明焦点；浏览器使用受限 session，不具备恢复、管理或 GUI 自动化权限。Go 桌面/TUI 正常 socket 路径的终端流独立于控制 RPC；GUI 进一步按 terminal 实例拥有独立订阅与 worker，满队列只背压该流。GUI 订阅按连接句柄持有和取消，迟到旧 attach 的取消不会 detach 同 UUID 的新订阅；初次 attach/replay 不占用共享模型消费循环。浏览器复用 WebSocket。具体背压与已知缺口见 [性能与资源管理](performance.md)。原始 replay 的行预算与单帧 attach 边界见 [终端输出与渲染](terminal-rendering.md)。

## SSH 认证与诊断

Unix forwarding 路径的 GUI 手动连接先复用 ControlMaster，再尝试非交互认证。仅在 OpenSSH 返回认证拒绝时通过私有 askpass helper 请求密码或 keyboard-interactive 输入；网络、主机密钥、配置和部署错误直接展示诊断，不误报为密码问题。密码输入遮蔽，凭据通过当前尝试的私有 Unix socket 传递，不放入命令参数或环境变量。认证支持取消并有超时。后台自动重连以及 GUI 启动前处理的 `--ssh` 保持非交互，不反复弹出认证框。

连接尝试独立收集 SSH stderr，机器可读探测仅解析 stdout；成功命令的 warning 不得丢弃或污染平台、socket 和 descriptor 解析。但 OpenSSH 控制命令的结果也写 stderr：`-O check` 成功时打印 `Master running (pid=N)` 并返回 0，这类状态行描述的是控制操作本身，不是连接诊断，不得作为 warning 展示；其余成功命令的 stderr 仍按 warning 保留。连接失败保留此前收集的诊断，成功后在新 connection 的远程面板显示 warning。完整错误的换行与滚动交互见 [界面布局与交互](ui-design.md)。

Unix 远端命令由远端登录 shell 解释执行，探测命令不能依赖其 glob 语义：zsh 在未匹配时直接以 `no matches found` 失败，而 sh/bash 会把 pattern 原样传入。旧实例探测固定用显式 `sh -c` 包裹，避免 shell 差异变成连接失败。

## Portable SSH 与 Windows 边界

`WATER_SSH_TRANSPORT=stdio` 显式选择 portable transport，`=go` 选择原生 Go SSH；Windows 客户端默认使用后者。stdio bridge 在 SSH channel 上承载已有服务协议，不依赖 Unix socket forwarding。关闭连接视图只清理该 tunnel 拥有的连接，远端 server 的生命周期独立。原生认证连接按解析后的配置复用，最后一个引用释放后保留最多 10 分钟，连接失效即从池移除；不保存密码供后台重新认证。

原生 SSH 读取用户 SSH config 的 `Host`（含否定 pattern）、`Include`、HostName/User/Port、IdentityFile、IdentitiesOnly、UserKnownHostsFile 与 ProxyJump，支持私钥、agent、密码和 keyboard-interactive。它不是完整 OpenSSH 配置解释器：`Match` 和 `ProxyCommand` 明确拒绝，多跳使用嵌套 Host 的 ProxyJump，不接受逗号分隔列表。主机密钥按 known_hosts 校验，未知密钥按配置与交互确认策略处理，已变更密钥不能由密码重试绕过。

原生上传通过 SFTP，远端 SSH 服务必须启用 SFTP subsystem。Windows 平台探测、部署和启动使用编码的 PowerShell 命令，payload 仍按平台、架构、变体与构建身份隔离；Unix 命令和 `test -S` 不能直接套用到 Windows。

## 远端 server 版本不一致

连接成功后按 `goprotocol.Assess` 判断远端 server 与本构建的关系，两种情况必须让用户可见：

- 兼容但更旧（revision 不同或 legacy 无 revision）：GUI 弹窗提示用当前版本重启，显示双方版本，用户可稍后。确认后走既有 recovery 重启：导出布局 → 关闭旧 server → 启动本版本 payload → 恢复布局。无 `recovery/v1` 的旧 server 无法安全导出布局，只提示在远端人工停止后重连，不自动重启。
- 完全不可兼容（协议、API signature 或变体不符，或 endpoint 被无法探测的实例占用）：旧 server 保持运行，本版本在 side endpoint 启动新实例（空工作区），并弹窗告知旧实例仍在其 socket 上运行。不导出旧实例布局，也不尝试关闭它。

远端部署需要缓存所在文件系统有可写空间；满盘会阻止 payload 部署。此类环境错误必须明确呈现，不能靠密码重试掩盖，也不能自动删除远端用户文件。

## PTY 所有权与升级不断行

PTY 与其中的程序由独立的 supervisor 进程持有（`internal/gosupervisor`），server 通过平台控制 transport 成为它的客户端。经过 recovery 校验并导出布局的升级重启会保留程序，新 server 按 pane id 重新 attach，并用 supervisor 保留的输出历史重建 replay。普通关闭 server 则终止其终端程序并关闭独占 supervisor；仅关闭 GUI 而保留 server 不触发清理。本地 GUI 始终通过打包的独立 server 连接，不会在 GUI 进程内启动 server；所有窗口退出后服务继续运行，只能通过显式 server shutdown/restart 或 Quit GUI and Local Server 停止。

- macOS 本地升级构建独立 `water-pty`（release）或 `water-pty-dev`（dev），优先以该名称启动 supervisor；合并版与仅携带 server 的远端 payload 回退到原可执行文件。`--pty-supervisor` 角色以平台 detached 方式启动（Unix 为新 session），生命周期不跟随 server。默认启用，`WATER_PTY_SUPERVISOR=off` 退回进程内模式。
- PTY 后端统一由 `internal/gopty` 持有。Windows 使用 ConPTY 与注册到 Go poller 的 overlapped 管道，支持读写 deadline 和 resize 顺序屏障；每个 terminal 拥有独立 kill-on-close Job。根进程以 suspended 状态创建，成功加入 Job 后才恢复执行；Job 分配失败则终止启动，不能让用户代码先运行。关闭 pane、替换 terminal 和普通关闭 server 终止该 Job 内的进程树，不能套用 Unix PID/进程组信号规则。Windows 前台进程查询依据该 terminal 的 Job，PowerShell prompt 目录报告带进程启动身份，避免 PID 复用污染目录继承。
- 独立 server 必须启用同一个 PTY supervisor 入口；否则本地重启会重新 spawn pane，而远端升级却能接回。启动 server 在初始化 supervisor 和初始终端前必须取得控制 socket 的所有权；supervisor 同样用独占 socket 锁，仅拒绝连接的已确认残留 socket 能在其锁内移除，超时或未知错误不能当成死亡证明；已发现的 supervisor 归属或终端列表无法确认时，新 server 中止启动而非降级创建其他终端。
- macOS 的 detached server、supervisor 与更新 helper 除新 session 外，还须解除启动它们的应用 responsibility，避免应用退出或替换时仍被作为下属进程处理。启动标记在角色初始化前消费，并以保留 PID 和继承描述符的原地 re-exec 完成；失败时中止启动。已有进程不会因磁盘上的应用更新而自动取得这一保护，具体更新边界见[构建与发布](build-and-release.md#in-app-updates-macos-and-linux)。
- supervisor 的键是 pane id（跨 server 重启稳定），terminal 实例 id 每次 spawn 都新建。两者必须分开：客户端按实例 id 订阅，替换 pane 的 terminal 时才会重新 attach；若让实例 id 等于 pane id，GUI 会继续挂在已退役的流上，OSC 标题、Agent 状态都会停在旧值。
- 普通 spawn 用 `Replace` 关闭该键上的旧程序；只有 recovery 导入时传 `resume`，才接回上一个 server 留下的程序。旧代的事件按 generation 丢弃，被替换的 terminal 从 registry 移除后其 Exit 不再关闭 pane。
- supervisor 按终端保留有界原始输出（上限 2 MiB，超出后保留最近的尾部）；重新 attach 时从指定 offset 继续，截断时明确标记，server 用自己的 replay 逻辑重建，不使用逐屏快照。
- 输出在 supervisor 内按 1 ms 空闲 / 5 ms 最大窗口合并后再转发，避免把每次 read 变成一个事件。
- resize 由 supervisor 的读循环串行处理：先 flush 已观察输出，再应用几何并发布 resize 事件，保证 server 不会先看到新几何。
- 每个连接一个写协程串行化帧，避免交叉破坏帧。server 为每个 pane 分离 supervisor 输入、输出和控制连接；输入积压不能延迟该 pane 的 resize/close 或其他 pane。supervisor 输出订阅溢出只取消该订阅，PTY 继续运行，server 从已消费 offset 重连。registry 的有界 subscriber 队列满时只等待所属 pane 的容量或取消，保留原始字节顺序。
- 只有已确认的 `recovery.shutdown` 才 detach 并保留程序；普通 `Close` 关闭当前及全部已跟踪的非共享旧代 supervisor 并等待连接结束。supervisor 收到关闭请求后终止程序并退出进程。默认按控制 socket 隔离 supervisor；升级时发现旧版共享 socket 则兼容接回，普通关闭只清理自己的 pane，共享 supervisor 无剩余存活终端时才关闭。异常强制终止不能保证执行清理。
- Unix 关闭 pane、替换 terminal 和普通关闭 server 时，进程内终端与新版 supervisor 共用 `internal/ptyprocess` 清理：spawn 后、启动 Wait 前保存根进程的原生启动身份，关闭时在终止 shell 前枚举同一 PTY 会话成员及仍可追溯的后代，并发送 `SIGKILL`，包括独立任务进程组和仍保有亲缘关系的另建会话子进程。此操作强制终止程序，不执行优雅退出。
- Unix 进程枚举使用 750 ms 预算和 4 MiB 输出上限；信号前复核根进程与目标身份，避免历史 PID 复用建立错误的清理归属。枚举失败时只回退到身份已确认的原进程组及直接子进程；根进程已回收或身份无法确认时只尝试由 `os.Process` 持有的直接子进程。清理为尽力执行，快照之后新建的后代，以及已经脱离会话且失去可追溯关系的进程，不保证被终止。预算不代表整个关闭操作的硬性时限。
- 升级后保留的旧 supervisor 继续使用旧清理实现；仅更新 GUI 或通过 recovery 接回已有 PTY，不会替换该 supervisor 的代码。
- 本机升级脚本使用独立签名 PTY helper；不相关的 GUI / server 模型改动重用同一 helper inode 与修改时间，因此不产生新 supervisor 世代。macOS 原地替换 supervisor 二进制后，旧进程仍持有已经在跑的 PTY，但 TCC 会按现在该路径上的签名检查它，新 shell 会丢失应用的完全磁盘访问。server 启动与世代刷新会扫描同一 base socket 及其全部有效世代 socket（`base.<8hex>` / `base.new`，含长路径截断形式）并清理失效的 `ECONNREFUSED` socket 文件，比较进程启动时间与当前二进制修改时间，按进程启动时间（非 macOS 回退 socket mtime）从旧到新排序：复用最新的未替换世代，否则启动新世代（`base` 空闲时优先复用 `base`）。所有仍含存活终端的旧代都会按 `paneID -> legacySocket` 保留在多代路由表中，跨越多次原地更新/重启时任意旧代中的存活 PTY 都能按 pane id 接回；若同一 `paneID` 因历史异常同时存在于多个旧代，优先选最新代（`current` 已持有该活跃 `paneID` 时优先 `current`）。无存活终端的非共享过期旧代在启动或刷新时立即关闭；`recovery.restore` 提交成功后异步清理非共享旧代中未被本次布局接管的孤儿终端并关闭已无接管终端的旧代；运行期间某非共享旧代的最后一个存活终端被关闭或自然退出时自动关闭该旧代。已经在跑的 shell 不会因此恢复权限。应用内更新会保活本地 server；替换 GUI 在首帧 ACK 释放保活后，若本地 server 仍是更新前的 revision，会自动走 recovery 重启以接上当前 supervisor。保活期间的 server 在新建 shell 前也会再跑一次该世代检查，避免只换磁盘二进制却继续把新 shell 交给旧 supervisor。
- 显式替换 pane 的 terminal 走 supervisor 的 `Replace`：先注册新 terminal 并把回复写到线上，再关闭旧程序，server 因此能在旧 Exit 到达前完成安装。
- Unix supervisor 的 PTY 必须是 nonblocking 并注册到 runtime poller：阻塞读会占住线程，使并发的 `TIOCGPGRP` 查询（前台进程组，Agent 分类依赖它）等待数秒。
- 客户端须在发送请求前登记响应等待项，登记顺序与帧写入顺序共用同一个可取消的门；带终端身份的响应还须校验目标，避免后台采样与手动诊断并发时丢失或错配回复。请求写入与等待均受截止时间约束。
- 当前 supervisor 协议没有请求关联 ID；已发送请求取消后保留 FIFO 占位，迟到响应只消费原请求的位置。不能直接删除等待项而让旧响应满足新请求。永不返回的响应占位保留至连接关闭；协议字段保持兼容已有 supervisor。

性能边界：多一跳平台控制 transport，但保留了服务端原有的批处理与背压；PTY 读取不得因慢客户端阻塞，控制回复不得因输出拥挤而超时。终端流预算见 [性能与资源管理](performance.md)。

实时终端输出使用 WT4 二进制帧直接携带原始字节。输入在协商 `terminal-input-binary/v1` 后使用 WT5，保留完整 terminal UUID；旧 server/supervisor 使用兼容输入路径。控制 RPC 继续使用结构化协议，不能把键盘 escape 序列当作文本重新编码。专用终端 session 出错只关闭本流；浏览器聚合 session 通过 `push.terminal_error` 报告对应 terminal 的错误。

## 验证

SSH 认证和诊断变化须覆盖密钥拒绝后的 GUI 密码输入、取消、非认证错误不触发密码回退、完整长错误滚动，以及成功连接时的 warning；使用独立 config/socket 的 GUI 和拥有明确进程归属的 SSH fixture，保留现有用户实例。机器输出与 stderr 分离另做解析回归。

远端版本差异须在真实主机上验证：兼容旧版本弹窗并可重启（布局保留）、不可兼容时新实例与旧实例并存且旧实例仍在应答、稍后路径不触发重启。以 `WATER_TEST_INSTANCE`、独立 config/socket 的隔离实例执行，结束后只清理自己创建的进程、socket 与 ControlMaster。

supervisor 改动须覆盖：程序跨 server 重启存活（PID 不变、输出计数继续增长）、跨多代二进制替换的重启接回、空过期旧代与重复 `paneID` 孤儿旧代自动回收、最后一个旧代终端关闭或自然退出后旧代退出、恢复回滚保留已接回 PTY、普通关闭清理当前与全部旧代 supervisor、从 offset 重放不丢字节、resize/exit 与输出有序、历史有界但保留尾部、并发 spawn 各自拿到自己的回复、慢消费者不阻塞控制流量也不杀死程序。即时回复不得丢失，并发前台查询须返回各自终端的结果；取消后迟到回复不得污染后续查询，阻塞写入必须可取消。真实升级另需在远端主机上验证。

目录继承与创建失败回滚须覆盖 C locale 下的中文及空格路径、父 shell `cd` 后实时目录与启动元数据不同、进程查询失败时的目录回退，以及启动失败后的原布局与跨 workspace 选择保持。

协议/dispatcher/model/session 改动先运行相关包的单元与 race 检查；远端、焦点和生命周期变化另用真实多窗口/SSH fixture。恢复不能只断言进程重启，必须验证拓扑、目录、选择、失败后 artifact 保留及用户实例未被操作。可复用入口见 [测试策略](testing.md)。
