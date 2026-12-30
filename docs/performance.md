# 性能与资源管理

性能优化同时受输出正确性、交互响应和资源所有权约束。实现入口为 `internal/goui/workspace.go`、`echo.go`、`ebiten_pacing.go`、`internal/goclient/client.go`、`internal/govt/`、`internal/goterminal/`；字体依赖见 [WATER_CHANGES](../third_party/typesetting/WATER_CHANGES.md)。

## 设计原则

1. 减少重复工作，不靠丢原始输出、损坏历史或人为延迟输入换取低 CPU。局部基准改善需要整条路径独立验收。
2. 解析、传输和呈现分别调度。线程间共享不可变行，合并不可见中间画面时仍完整处理原始字节与终端回复。
3. 每层队列和缓存明确归属、容量、溢出与取消语义。单一洪泛终端不能阻塞全局控制；关闭和取消应解除等待。
4. 资源预算按实际所有者计算，Go 堆、GPU、原生分配与 replay 分别观察；软预算不是进程内存硬上限。

## 当前调度与队列逻辑

GUI 窗口使用可变期限 timer：空闲时每 1s 进行维护检查，仅在聚焦且可见窗口的活动终端光标可见并启用闪烁时追加相位期限（600ms 显示、400ms 隐藏）。隐藏、非活动或滚出视口的光标不驱动闪烁重绘。worker invalidation 立即唤醒；排队输入、持续按键或未呈现 revision 按当前显示周期 `publicationPeriod(frameInterval)`（限制在 `[240Hz, 10Hz]`）重试，若重试期限触发时 `Draw` 已呈现最新 revision 则直接转回空闲期限，避免每次失效触发双帧。一次唤醒可能落在 Ebitengine 时钟的下一个 tick 之前，该帧只调用 `Draw`、不调用 `Update`，而输入与排队请求只在 `Update` 中处理；`Draw` 发现本帧没有 `Update`（零 tick 帧）时调用 `invalidateOutput`，让调度器按当前显示周期重试直到 tick 落地，不把输入留给 1s 空闲维护期限。光标闪烁资格改变后重新设置期限。窗口失焦时绘制稳定的非活动光标。悬停命中变化、焦点/缩放/字体变更走单帧失效（`invalidateOutput`），不再为了悬停切换拉起 120ms 的 `FPSModeVsyncOn` 连续渲染。

每帧在 `Update` 入口集中缓存 `focused`/`minimized`/`fullscreen`（稳态帧每 250ms 或尺寸/焦点变化时刷新 `minimized`/`fullscreen`），避免 `Update`/`Draw`/`layout`/IME 重复跨主线程同步查询；`Layout` 仅在窗口尺寸变化或每 500ms 刷新显示器缩放；`platform.Update` 与 `maybeFitWindowHeight` 在配置/尺寸/焦点变化或每 500ms 运行；通知与长运行扫描按连接状态/`StateRevision` 指纹变化或每 1s 运行；空闲期不再每 250ms 强制执行空 `layout(c, nil)`（设置保存与 Agent 设置完成已主动触发失效）。每帧采集一次按下的物理键，输入法消费和物理键分发复用该快照；释放检查只查询已追踪的按键。长按按系统重复间隔推进，不逐次累积帧采样的偏差，也不在卡顿后补发一串按键；终端未启用 `any` 鼠标追踪时跳过普通 `MouseMove` 的终端鼠标回调；`Draw` 在未修改帧早退时不唤醒 `snapshotWake`。

该策略减少空闲定时唤醒，不保证持续输出 CPU 或 macOS Energy Impact 按固定比例下降。未聚焦隔离窗口的短时 CPU 对照不能替代聚焦交互、长期能耗和系统标签验收；恢复延迟及 Metal 稳定性仍需独立检查。

可见终端的持续输出跟随当前显示器刷新率（经 `refreshDisplayScale` 读取 `monitor.RefreshRate()`，macOS 12+ 在 `CGDisplayModeGetRefreshRate` 返回 0 时回退到 `NSScreen.maximumFramesPerSecond` 以识别 ProMotion 120Hz，并限制在 `[240Hz, 10Hz]`）；`ui.snapshot` 暴露 `display_refresh_rate`。窗口期外按终端区分：大块输出（≥ 4 KiB）立即请求发布，小块空闲突发（< 4 KiB，如分多次 syscall 写入的单行重绘）按 `min(4ms, period/3)` 空闲 / `min(8ms, period*2/3)` 上限短合并后再发布（60Hz 保持 4 ms / 8 ms，高刷屏保持在单帧内），避免呈现截断前缀且不阻塞其他终端或大流；`frameInterval` 由显示刷新率初始化并仅由 `FPSModeVsyncOn` 帧平滑更新，避免事件驱动间隔将持续输出拉低到 30 Hz；它会合并中间画面，持续流中的回显也可能等到下一次发布。快照发布时会比对行 hash、几何、光标、图形、颜色覆盖、选区/输入跟随及标题/进度/程序状态，无视觉或外观变化时不触发窗口重绘（但仍更新 live snapshot 中的非视觉输入模式并释放 pump）；维护布局期间完成的延迟快照刷新、光标或几何变更会显式请求重绘。紧跟输入的首个输出例外：每终端有界配额（上限 4、按各次输入独立 120 ms 过期，消耗按序列号绑定避免误扣后续输入）、每次输入最多一次、每帧最多一个终端、连接级整纳秒令牌桶上限 `240/s` 且不快于当前显示周期，可跳过该窗口立即发布；自上次输入以来输出超过 512 字节的终端清空积压配额并继续合并。帧末可在实测延迟能落进当帧时等待 `min(P/6−R−S, 2×EMA)`（R 与 S 是实测的 IME 重建与快照构建开销），启用条件是写 PTY 到发布的延迟不超过 `0.6 ms + budget`；未测到延迟、延迟超限、连续 8 次未命中或出现丢帧则自动关闭。输入活动和窗口显示同步独立，空闲保留已有画面。后台快照发布在整个构建与发布期间持有解析/生命周期锁；视图锁只用于读取状态、处理已待定的输入跟随和替换快照，构建不可变快照时释放视图锁，使绘制和 pane 命中测试可以继续读取上一帧。构建期间发生的选区变化和新输入不会被发布覆盖。隐藏终端继续解析但不持续制作可见快照。恢复、几何与样式同步先尝试取得该 pane 的解析/生命周期锁，忙时保留旧状态并由后续 layout 重试；成功后仍同步构建视图，不能据此保证所有 GUI 路径完全无等待。具体交互边界见 [Go 桌面界面与配置](desktop-gui.md#当前限制)。

GUI 正常 socket 路径按 terminal 实例拥有独立订阅连接和解析 worker，直接消费该连接容量为 8 的事件队列；满队列只对所属终端连接施加背压，不占用控制 RPC 或其他 pane 的消费循环，也不把未解析的 live 字节丢弃后用历史 replay 代替。订阅在 attach 前建立，按句柄取消，旧 attach 的取消不能关闭同 UUID 的新订阅。TUI/legacy socket 路径仍通过独立终端连接转发到容量为 64 的聚合队列；浏览器复用 WebSocket。服务端 subscriber 队列容量为 64，满时等待容量或取消。TUI 输入侧在 tcell 的有界 EventQ 之上做合流消费：大粘贴与连续 KeyRune 合并为字节块再分块 `SendInput`；普通大粘贴另按 `MAX_CANON` 上限节奏泵出，`ErrSessionBackpressure` 进入可重试 pending，不因队列饱和退出进程。GUI 对同类普通粘贴与背压使用每终端 FIFO pending（离开帧线程），显示为临时输入错误；Web 输出等待缓冲超限时先报告再断开重连。

GUI 的兼容/in-memory 聚合事件路径另有每终端 256 events / 1 MiB mailbox，超限显式停止该终端输出并报告错误。owned socket 订阅异常结束（含 unexpected EOF）或 live 序列出现 gap 时，所属 pane 从 server replay 重新 attach，不永久保留 `output stopped`；重挂仍受同一初始 attach 重试与取消规则约束。初始 attach/replay 在后台执行，失败最多尝试四次，退避为 100/200/400ms；取消可中断连接与 RPC。实时输出和 replay 按 4 KiB 块解析，块间检查关闭；正在执行的一次图形解析仍需自行返回。关闭立即取消订阅并清空待处理队列，worker 随后释放 emulator。

纯 `terminal.send_text` / `terminal.send_bytes` 成功后不广播 workspace 模型快照，输入回显继续由终端输出流传递；命令结果与 operation 查询保留。

普通 session send 队列为 64 frames，并受 `MaxFrameBytes` 对应字节预算约束。终端输入/resize 先进入 staging，合并相邻同终端同类型操作，再分块送往 socket 队列；staging 同时限制字节数和 256 个事件，超限显式返回背压错误。GUI 输入错误归属到对应 pane，不升级为共享 connection 错误。

每个 terminal 的输入由独立 writer 消费 64 项 / 1 MiB 队列。进程不读取 stdin 时，PTY 写入按 250ms 截止时间重试实际未写的后缀，不能重发已写字节或静默丢弃剩余字节；关闭解除等待，永久写入错误停止该 writer 并拒绝后续输入。supervisor 满输入队列只背压该 pane 的输入连接；输入、输出和控制使用三个独立连接，resize/close 不排在输入积压之后。server 输入和 resize 不持全局命令锁。本地 resize 队列为 8 项，请求有 1s 预算，超时请求取消后不得迟到应用。

## 内存与历史逻辑

常规 GUI 帧的文本行重绘预算为估计显示周期的一半，最多 8 ms。每个可见 pane 至少推进一条待绘制行，超出预算时从下一条待绘制行继续。已匹配的行纹理可继续显示，待绘制槽位完成后才参与匹配和合成。此预算在行之间检查，单行绘制、窗口合成与截图不受该期限约束。存在待绘制行时跳过帧末回显等待。

终端纹理样式缓存按字体、字号、像素几何、完整主题及 256 色 palette、链接/连字开关和字体 generation 做值比较，不在每次绘制时格式化主题字符串。终端绘制在行数、索引和内容 hash 均未变化时直接保留纹理和 prepared-row 缓存，避免光标或其他局部重绘重复建立行匹配表；滚动、内容变化和几何/样式失效继续走原有匹配与重建路径，`recycleNativeRows` 复用缓冲切片与 map，减少每帧分配。`prepareRowInto` 按指针传递 `TerminalTheme` 与 `govt.Cell`，为 ASCII 单字符提供快速路径并延迟 `strings.Builder.String()` 刷新；`govt.Emulator.snapshot` 使用等字节内联 FNV-1a 行哈希并跳过短字符串的 Kitty 占位符扫描；`xterm.CellData.GetChars` 对 ASCII 码点复用预分配字符串表。可见 pane 另维护按 4 种字体样式索引的有界 ASCII 非连字字形缓存表（样式或字体 generation 变化时清空），对不含相邻标点的纯 ASCII run 复用单字符字形以减少持续输出时的重复 HarfBuzz shaping 与 Bidi 分配，含相邻标点连字或非 ASCII/CJK/emoji 的 run 仍走完整 shaping 路径。字体 `text.Face` 实例和 tab 标题宽度按配置与 `fontGeneration` 有界缓存；`WorkspaceClient` 按 `StateRevision` 缓存解析后的 `paneTree`、`foregroundCommands` 与基础 `sidebarAgents`（合成 `StateRevision == 0` 状态不缓存），单帧通知与长运行指示器复用同一份扫描结果，避免每帧重复 JSON 编解码。macOS 内部可见性检查直接读取不可变发布状态，不复制控制 API 的状态表；窗口绑定使用 `mainWindow()` 而非仅 `keyWindow`，使未聚焦窗口同样上报遮挡状态，避免被遮挡时继续向未 flush 的图形命令队列堆积绘制命令；按键重复参数初始化后复用，焦点重置后重新读取。这些减少局部工作，不代表已证明整体 CPU 或系统能耗下降。

字体按需解析并有界缓存，emoji 按字号选择 bitmap strike；可见行和 PTY 读取块复用不得改变历史可访问范围。进程内 PTY 与 supervisor 均在 reader 内将内核碎片聚合进 128 KiB 块，最多缓存两个备用块；暂无数据时交给 runtime poller 等待，部分块按 1 ms 空闲 / 5 ms 最大窗口刷出。紧跟输入的小块（不超过 64 字节且距最近一次输入写入不足 100 ms）例外，立即刷出以免按键回显被合并窗口推迟；更大的块仍按原窗口合并，事件数不变。supervisor 消费端对部分块复制到 pending 后归还，对 pending 为空且已满 128 KiB 的完整块在 publish 同步拷贝进历史环与订阅帧后直接归还；发布数据不能引用已复用的读取块。

supervisor 的原始历史使用最大 2 MiB 的环形缓冲，满后仅覆盖新字节对应的区域；attach 时按绝对 offset 复制为独立、有序的 replay。历史快照与订阅登记在同一锁区间建立边界。

GUI Go 堆软预算至少 192 MiB，并给存活数据保留 64 MiB 余量；显式 `GOMEMLIMIT` 优先。server/CLI 不套用 GUI 预算，native/GPU 分配不在其中。

Ebitengine 共享纹理 atlas 单页上限为 2048×2048（见 [WATER_CHANGES](../third_party/ebiten/WATER_CHANGES.md)），防止含常驻像素/字形的共享 atlas 在 Metal 上倍增到数百 MiB，溢出页在变空时整页释放；终端内联图、右侧文件/PDF 预览图及配对 QR 码均使用 `Unmanaged` 独立纹理，`Deallocate()` 时直接归还 GPU 内存。右侧文件/PDF 预览在上传 GPU 纹理后释放 CPU 侧 `[]image.Image`，退出预览时释放旧预览纹理；不可见 pane 清理 `w.textures` 时同步清空 `preparedRow` 缓存。`xterm.BufferLine` 在行滚入 scrollback 或由 CSI 2 J 推入历史时无损裁剪尾部默认空 cell 与空稀疏 map（空行零字节），读写、reflow、选区与复制仍保持完整逻辑列宽。`Buffer` 另维护有界整行 `[]uint32` 复用池（`Clear` 与列宽变化 `Resize` 时清空），滚屏回收与行尾默认空清除走懒前缀与原位重置，裁剪释放的满宽切片脱钩后归还池中；`EscapeSequenceParser` 对低位简单 CSI 使用固定数组直查。

server replay 扫描 escape 以识别主副屏边界与不完整序列，普通 escape 和相邻文本按连续原始 span 写入，避免逐 escape 重复统计与追加；跨块未完成序列仍保留到下一块或事件屏障。主屏压缩资格判断使用增量片段元数据并在非 Output 事件屏障处重置（`notePrimarySegmentsLocked` 合并统计换行并对未超阈值的完整短行跳过重复 escape 扫描，超限主屏行按批量推进裁剪），主屏重绘压缩按连续 Output 段独立执行（不跨 Resize/Exit 屏障），escape 裁剪使用单调游标，减少重复扫描原始字节；每次 publish 仍遍历保留事件重算 replay accounting。supervisor 历史边界状态机 `historyRestore` 使用固定 128 字节内联缓冲避免每字节字符串拼接。超限副本不得持有超大输入；原样返回切片可能 alias，其所有权不能被假设为独立。主屏按行保留与单帧传输限制见 [终端输出与渲染](terminal-rendering.md)。

## 静态审查确认的边界

| 路径 | 当前事实与需要验证的风险 |
| --- | --- |
| staging | 同时限制字节与事件数量；交错终端输入和 resize 也计入事件预算 |
| GUI 输入拒绝 | 同步拒绝及异步无请求 ID 的错误均终止或标记所属 pane 的输入流，保留其他 pane 与控制连接 |
| subscriber 关闭 | 满队列 publish 可被订阅取消或 terminal 关闭解除；有容量时优先发送最终事件，已关闭慢消费者不保证收到全部积压或 Exit |
| 恢复隐藏视图 | TryLock 忙时保留旧视图并延后恢复；取得锁后仍同步构建 FrameSnapshot |
| 回显旁路归属 | 只能按「输入后首个输出事件 + 配额 + 120 ms 窗口」近似，PTY 无回显标识；同一终端先到的后台输出可能消耗该次旁路，后续回显回到发布上限 |
| 回显同步 | 仅在聚焦、可见、非 catchUp 且实测延迟能落进当帧时等待；高刷新率下帧预算较小，可能完全不启用；不持锁等待但仍占用本帧时间 |

pane 隔离、繁忙恢复、延迟读取后的输入逐字节一致性与满队列关闭已有专门回归；验收范围见 [测试与验证](testing.md)。浏览器仍复用 WebSocket，不能将独立 GUI 流的隔离证据当作浏览器传输完全隔离的保证。

## 测量与验收

比较同一输入、历史、几何、字体、可见性、构建和窗口时长，记录实际吞吐、CPU、分配、画面节奏及最终输出一致性。没有负载定义，不承诺固定 CPU 百分比、RSS 上限或跨机器延迟。

CPU 为进程 CPU 时间差/墙钟时间差，一个核 100%。累计分配、GC 后存活堆、RSS、physical footprint 和 GPU 内存分别报告；不能相减推断对象归属，也不能把分配降幅写成常驻内存降幅。阶段墙钟计时可能含等待且互相包含，不能相加充当 CPU。

control 往返包含 CLI/transport，Draw 提交不是硬件上屏；物理输入/IME 单独验收。短期稳定与 GC 回落不能证明长期无泄漏，后续通过不能消除未定位失败。

## 诊断入口

```sh
go build -tags water_cpu_diagnostic -o /tmp/water-profile ./cmd/water
~/.venv/bin/python scripts/diagnose-gui-cpu.py --water /tmp/water-profile --memory --sustained-seconds 40
~/.venv/bin/python scripts/diagnose-gui-input.py --water /tmp/water-profile --timings --seconds 25 --rate-mib 4
~/.venv/bin/python scripts/diagnose-gui-cadence.py --water /tmp/water-profile
```

这些脚本隔离 `WATER_CONTROL_SOCKET`、`WATER_CONFIG`、`WATER_PTY_SUPERVISOR_SOCKET` 与进程，并在退出时通过 `scripts/water_test.py` 显式关闭自有 server、GUI 与 `--pty-supervisor`（记录 `cleanup.json`，不触碰宿主已有 Water 进程）；诊断端点仅显式 tag 构建存在。`scripts/diagnose-gui-stalls.py` 只读观察指定 GUI，在慢请求时采样；一次未捕获不排除间歇卡顿。`scripts/diagnose-server-cpu.py` 做同录制输入对照，录制内容仅保存在私有目录，退出时同样清理自有 server 与 PTY supervisor。

`/debug/latency` 在诊断构建中报告分段计时，包括 `input.send`、`input.ime`、`input.echo_latency`（写 PTY 到快照发布）、`publish.present`、`input.present`（输入到含该回显的帧被绘制）、`present.interval`、`count.present_miss` 与 `count.echo_bypass`。`input.present` 是端到端值，其余是分段值；它们都包含采样间隔与系统调度，不能当成硬件上屏计时。

`water ctl debug memory` 分别报告 Go 堆与 replay；`terminal_count` 是 active PTY，`exited_terminal_count`/`exited_replay_bytes` 是退出缓存。释放检查须覆盖 reader 结束、取消订阅、退出缓存淘汰和引用移除。证据与进程所有权见 [测试与验证](testing.md)。
