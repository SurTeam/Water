# Go 桌面界面与配置

桌面运行时使用 Ebitengine。`internal/gouiapp/app.go` 负责启动，`internal/goui/ebiten_window.go`、`ebiten_layout.go`、`ebiten_input.go`、`ebiten_terminal.go` 负责窗口、布局、输入与绘制，`internal/goui/workspace.go` 维护 connection 和终端客户端。Gio 路径保留用于内部兼容测试，不创建当前桌面窗口。

## 设计原则

- 窗口负责本地交互和视图，模型变更通过对象所属 connection 的命令路径提交；原生输入与 `water ctl ui` 共用动作处理，截图来自实际 Draw。
- 帧循环以交互和绘制为主；socket、SSH、持久化和重型解析交给 worker。不可变视图承担线程间画面交接，不能把“后台解析”理解为所有路径都已无锁等待，具体限制见下文。
- 配置必须贯通类型、默认值、override、校验、可达控件、保存往返与运行时投影。保存保留未知字段，生效范围不能混用“立即”“新窗口”和“重启服务”。
- 原生对象遵守平台线程归属；macOS autorelease pool 的创建、使用和释放固定在同一 OS thread。Go race 不能替代原生生命周期验证。

## 窗口与会话逻辑

Cmd+N 启动同变体的独立 GUI 进程，复用 socket 和配置。各窗口独立保留 workspace/tab/pane 选择；共享快照不覆盖其他窗口选择。焦点 session 负责自动调整共享 PTY 网格，失焦窗口仍更新自身像素度量；获得焦点时重发当前几何。

GUI 启动或连接的本地 server 始终是独立进程，GUI 不持有其生命周期。普通关闭只释放当前窗口的 session；最后一个窗口退出后，server、workspace、PTY 和 Web listener 继续运行。旧配置中的 `server.detached` 与 `server.detach_on_quit` 仅为读取兼容字段，不再显示在 Settings，保存时清除，也不影响生命周期。显式 Quit GUI and Local Server 会停止共享本地服务，并在有界超时内等待本地会话断开与 `water-server` 退出后再退出 GUI，避免主进程先于 `water-server`/`water-pty` 退出；不能把此动作等同于只关闭当前窗口。详见 [服务端与远程连接](remote-connections.md)。

GUI 会话关闭从不发送 `shutdown_if_last`；更新退出和替换 GUI 的失败清理同样只断开自己的 session，并保留 server 与终端。更新启动的首帧确认前仍禁止显式 server shutdown/restart；安装与 Quit GUI and Local Server 互斥，已准备的 recovery 在 shutdown 前重新检查保护并按需取消。首帧 ACK 成功后恢复普通退出语义。helper 接管、回滚与旧版本首次升级边界见 [构建与发布](build-and-release.md#in-app-updates-macos-and-linux)。

Ebitengine 的 Water 维护副本位于 `third_party/ebiten`，具体差异见其 [WATER_CHANGES](../third_party/ebiten/WATER_CHANGES.md)。事件处理完成后才采样可见性；不可见帧继续允许 offscreen 绘制与截图，但不排入最终屏幕命令。Metal 缓存 drawable 显式持有跨 readback autorelease pool 的引用，并在呈现完成调用后释放，避免截图后复用失效对象。原生生命周期通过真实 macOS 读回回归验证。

显示器模式或缩放变化不产生 monitor connect/disconnect 事件，而显示器快照的 `contentScale` 与 bounds 在建立时读取一次。窗口实际 content scale 与缓存 monitor 不一致时必须重新枚举，否则长运行进程会按旧缩放绘制：framebuffer 小于窗口 backing store，被系统放大后整屏发虚，且只有重启才恢复。该判定只在两者不一致时触发，窗口 scale 未知时不视为不一致。

macOS 最小化恢复调用返回不代表动画及事件处理完成；AppKit/Dock 可在后续事件读取中暂时阻塞主线程。原生对照也可复现，不能把恢复期查询延迟等同于 CPU 开销或保证固定恢复时长。

macOS 无边框主窗口在应用激活（`NSApplicationDidBecomeActiveNotification`、`NSApplicationDidUnhideNotification`）时，若应用已处于激活态、无 modal 窗口或原生文件选择器打开且当前无 `keyWindow`，会自动将主 `GLFWWindow` 设为 key & front 并确保 `firstResponder` 指向 `contentView`（普通激活不强行还原已最小化窗口，非激活测试实例不抢焦）；通过 Dock/Spotlight/Launcher 重新唤起（`applicationShouldHandleReopen:hasVisibleWindows:`，挂接在现有 `GLFWApplicationDelegate` 上并保持该 delegate）时会 unhide、deminiaturize 并前置主窗口。窗口 key、occlusion 与 deminiaturize 通知以及可见性快照从不可见翻回可见时都会立即刷新状态并唤醒渲染帧，避免恢复首帧停留在旧失焦画面。

圆角由透明窗口、缓存 shader 和 macOS layer clipping 实现；仅真正全屏使用方角，最大化/铺满仍保留配置圆角。UI 尺寸、标题栏和 tabs 按配置及字体度量计算，布局和弹窗原则见 [界面布局与交互](ui-design.md)。

macOS 标题栏与侧栏空白区域共用同一命中：单击拖动窗口，双击铺满当前屏幕的可见区域或恢复。侧栏上的连接、workspace、Agent 等控件仍优先于这层空白表面。铺满后仍可拖动；`isZoomed` 只表示当前帧等于屏幕的 zoom 帧，不再拦截系统拖动。窗口换到更矮的屏幕且高度超出该屏幕时，高度收到该屏幕 `visibleFrame` 内，宽度和水平位置不变；高度本可放下时不强制把上下边弹回可视区。全屏和最小化不做这次收缩。

## 输入与终端呈现

按键处理在每帧 `Update` 内、二次 layout 之前完成，键盘与 IME 提交后立即进入所属 pane 的输入队列，不等布局或同步 PTY 写入；IME 重定位按几何与缩放去重，几何未变时不再每帧发起同步主线程调用。回显延迟与发布节奏见 [性能与资源管理](performance.md)。

终端快照携带 Kitty 键盘模式，桌面编码器支持消歧（1）、事件类型/释放（2）和全部按键报告（8），按 xterm set/push/pop 语义更新。功能键保留协议定义的 CSI 编号与后缀；未启用时保留传统编码。此处不宣称实现 alternate keys（4）及 associated text（16）。输入与输出错误显示在所属 pane，不能令其他 pane 进入共享连接失败状态。

Cmd+C 只复制，无选区不发送字节；Ctrl+C 才是中断，Command/Super 不隐式编码成 Control。Cmd+D 不隐式发送 EOF。文本粘贴走终端 bracketed-paste 状态；macOS 图片粘贴交给前台 Agent 的图像读取路径，不自动上传本地剪贴板到远端。普通大粘贴（未带 `\x1b[200~`）离开帧线程进入所属终端的 FIFO pending，按换行优先切成不超过 512 字节的块并短间隔泵出，避免 cooked/ICANON 的 `MAX_CANON`/`MAX_INPUT`（1024）截断；bracketed paste 与短按键在队列空闲时仍可直接写入。会话背压继续排队重试，输入错误只归属该 pane。

Cmd+V 优先处理剪贴板中的原生文件 URL，转成 shell 引用的路径文本，包括同时附带 TIFF 数据的图片文件。其余富剪贴板内容通常优先读取纯文本，保留 Tab 与换行；纯图片，以及同时带有单个图片路径或 `file://` URL 纯文本的图片数据，通过 Ctrl+V 交给前台应用。纯文本图片路径识别要求绝对路径、无 Tab 或换行，并匹配 PNG、TIFF、JPEG、HEIC、HEIF、GIF、BMP 或 WebP 扩展名。

IME composition/caret 使用统一坐标变换，平台缩放只应用一次。macOS 的 marked text 由 `NSTextInputClient` 回调同步记录，按键归属和 IME 查询都读取该平台状态，不等待下一帧才排空的 Go 组合状态；`unmarkText` 清除 preedit，同时保留后续 `insertText` 所需的替换范围映射。macOS app bundle 的 `Info.plist` 设置 `NSAutoFillRequiresTextContentTypeForOneTimeCodeOnMac=true`，验证码 AutoFill 只对显式声明一次性验证码内容类型的原生文本字段提供；Water 的自定义文本输入视图不触发该提示，未打包运行不读取 bundle 配置。控制 API 注入用于验证共享处理器，真实系统键盘、IME 候选窗口和 AutoFill 弹窗仍需人工验收。

编辑字段（远程连接表单、Settings 行、rename、Agent rules）的光标与终端光标一致：形状跟随 `cursor_style`（block 反转覆盖字符、bar、underline），颜色使用 `cursor_background`/`cursor_foreground`，闪烁跟随 `cursor_blink` 并与终端光标共享同一相位；空闲窗口在相位边界为聚焦字段唤醒帧。macOS 上 IME 视图先于 GLFW 键采样消费编辑键（Backspace、方向键等）；文本命令入队即唤醒帧循环。应用命令即使 Go 侧 composition 尚未清空也执行，输入法仅因持有 marked text 而拒绝的 fallback 命令在组合期间丢弃；应用命令后立即触发一次帧失效，空队列不触发。本地编辑因此当帧呈现，不再等待下一次 IME 字符提交。

字体按配置的逗号分隔 family 顺序逐字形 fallback；字体元数据和 collection index 由实际字体文件读取。普通 Unicode 字形在绘制区内时保留字体原点与共同基线，越界时等比适配；emoji 和私用图标走专用适配。字形与选择的列宽语义由 [终端输出与渲染](terminal-rendering.md) 维护。

系统通知中的 Agent 注意提示来自已识别 Agent 的 OSC 状态变化，普通 BEL 不触发通知。Agent 持续运行不再产生“仍在运行”通知；长时间 shell 命令仍在完成或切换前台命令时按原规则通知。macOS 系统通知附带触发事件的 connection、workspace、tab 与 pane 标识；点击通知（`UNNotificationDefaultActionIdentifier`，忽略关闭/划掉动作）时恢复并前置窗口，切换到所属连接并聚焦该 pane，若原 pane 或 tab 已关闭则依次回退至所属 tab 或 workspace。

## Settings 与配置生效

Settings 是客户端草稿，保存成功更新基线并保持面板打开；重连保留草稿。Cancel、Escape 和设置快捷键退出脏草稿时需要明确丢弃；关闭整个窗口或 Quit GUI 不走同一草稿确认流程。异步结果必须核验当前 pane、connection 与面板生命周期。

| 配置范围 | 当前生效方式 |
| --- | --- |
| 语言、主题、字体、快捷键、cursor_style/cursor_blink 等 | 按字段实时投影；应用可用终端序列覆盖光标偏好 |
| startup.window_columns/window_rows 初始网格 | 用于新窗口计算像素与默认网格，不重设已有窗口 |
| startup.window_min_columns/window_min_rows 最小网格 | Settings 标注 New windows；当前已有窗口在后续边框拖动时也读取新最小值，保存瞬间不自动调整窗口 |
| shell/server 与已有 PTY 生命周期相关选项 | 不改变已经启动的进程；按相应字段使用新终端或重启 server |
| GUI Settings 的 Agent/Web/Server 操作 | 使用所选 connection 的服务配置，不能替代成本地外观保存 |

完整字段见 [config.example.json](../config.example.json)。release 默认 `~/.config/water/config.json`，dev 使用 `water-dev`。配置根目录优先使用绝对路径 `$XDG_CONFIG_HOME`，其次兼容 `$XDG_CONFIG`，否则使用 `~/.config`；相对路径环境值被忽略。GUI、TUI、控制命令和 server 使用一致的 `--config` > `WATER_CONFIG` > 默认路径优先级。缺失文件用默认值，格式错误使启动失败。

macOS 首次读取默认新路径时，按原始字节复制 `~/Library/Application Support/water[-dev]/config.json`，以 0600 权限原子发布且不覆盖现有目标；旧文件保留。迁移需要目标文件系统支持硬链接，失败会报告错误。运行中旧进程继续使用旧路径，升级后重新启动 GUI/server 才能统一路径；旧文件后续不会自动同步。Web 授权、recovery 等其他目录数据不随配置文件复制，Web 可能需要重新配对；回退旧版本时需自行同步后来保存的新配置。

设置顶部显示实际配置文件绝对路径，并支持打开其所在目录（目录不存在时创建）。恢复默认先修改客户端偏好草稿，保存后持久化；Agent/Web/Server 仍使用各自的设置流程。

普通 Settings、Agent 识别字段、Web 配置和已配对浏览器列表共用 `ebiten_settings_scroll.go` 的像素滚动视口。滚动偏移保留小数，绘制时取整，避免小幅触控板输入被逐次丢弃；范围按内容高度与视口高度钳制。内容溢出时显示比例滚动条，可拖动滑块并保留按下位置相对滑块的偏移，点击轨道按一个视口翻页；内容不溢出时不显示滚动条。绘制与命中区域使用同一视口裁剪，部分可见字段只能在可见区域接收点击，固定操作区不随字段滚动。键盘切换字段时按实际行高将目标带入视口。

Agent 页面以独立主题面板区分 profile 导航和字段编辑，保留导航分页与底部识别测试/保存区域，Save 使用主操作样式。Web 服务弹窗以状态卡和状态点呈现服务状态，集中排列启动/停止、设置、设备和配对入口；Web 字段使用对齐的标签与输入列，设备使用独立行。HTTP/TLS 和配对/设备等内容决定弹窗高度，字段溢出仍由视口滚动处理。这些外观调整不改变操作所属 connection 或配置保存语义。

UI 支持 `en`、`zh-Hans`；加载兼容 `zh`/`zh-CN`。语言预览同时影响原生菜单，取消恢复已保存值；终端内容及用户名称不翻译。

## Finder 文件夹服务

macOS app 声明 Finder 服务 `Open New Workspace in Water`，开发版名称为 `Open New Workspace in Water Dev`。安装应用并由系统注册服务后，可在 Finder 文件夹右键菜单的 Services 中调用；菜单是否显示也受 macOS 服务启用状态和缓存影响。

服务读取调用方 pasteboard 的文件路径或 file URL，校验所选项目均为目录。每个目录分别创建一个新的本地 workspace，终端以该目录为工作目录；重复打开同一目录仍创建新 workspace，不向 shell 注入 `cd`。当前选中远程连接时切换至本地连接。多选目录按完整请求放入有界队列，队列满时返回服务错误。

原生服务 provider 在 GUI 初始化时注册，保持 GLFW 的 application delegate。尚未验证 Finder 实际菜单点击、冷启动投递和多个 GUI 进程同时运行时的系统目标窗口选择；这些行为不能由构建、plist 校验或普通 GUI 冒烟测试推断。

## 启动与验证

使用 `go.mod` 指定的 Go 版本。macOS 原生构建需要 Xcode Command Line Tools；Linux 需要原生图形依赖与 display/GPU。裸构建的身份限制见 [构建打包与发布](build-and-release.md)。

```sh
go run ./cmd/water
# 独立测试实例：显式配置和 socket
water --config /tmp/water-test/config.json --control-socket /tmp/water-test.sock
# 保留 workspace、不创建初始终端；仅测试使用
water --no-initial-terminal
# 空模型；仅测试使用
water --empty-workspace
water --ssh build-box
```

普通启动、tab、split 使用真实配置 shell：优先 shell.program，再 WATER_SHELL、用户 SHELL（远端为远端账户），最后做 zsh/sh 发现。Zsh 启动集成不修改用户 startup 文件，显式 `-f` 保持隔离行为。

验证入口为 `scripts/go-ui-settings-smoke.py`、`go-ui-parity-smoke.py`、`go-ui-language-grid-smoke.py`、`go-ui-lifecycle-smoke.py` 和 `go-ui-multiwindow-smoke.py`；按 [测试与验证](testing.md) 选择匹配范围。

## 当前限制

- stale 视图恢复、几何、颜色和光标同步先尝试取得 pane 解析锁，忙时保留旧状态由后续 layout 重试；取得锁后仍同步制作快照。鼠标报告、滚动、选择和复制回调遇到忙 pane 时直接返回，不是全部排队重试；复制未取得文本时保留原剪贴板。不能保证洪泛 pane 的每次交互都被处理，也不能据此宣称全部帧路径无等待。后台快照构建已移出视图锁，使绘制和 pane 命中测试可以读取上一帧；构建仍持有解析/生命周期锁，不消除上述同步快照与忙时跳过交互的限制。
- GUI 必须有原生显示环境；交叉编译/headless 不证明窗口行为，隐藏测试不证明真实锁屏行为。
- 系统通知需要 bundle 身份及授权；拒绝权限时不崩溃不证明通知可见，直接调用 Objective-C 委托的测试也不证明通过 macOS 通知中心横幅点击的端到端投递。完整 ZWJ emoji 与缺失字体覆盖也不能由位置测试证明。
- 模态滚轮拦截与剪贴板测试保全的已知边界分别见 [界面布局与交互](ui-design.md) 和 [测试与验证](testing.md)。
