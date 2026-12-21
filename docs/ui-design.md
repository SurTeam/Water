# 界面布局与交互

本文区分各前端共享的交互原则与 Go 桌面的具体布局。Go 桌面技术边界见 [Go GUI](desktop-gui.md)，终端网格见 [终端规范](terminal-rendering.md)，资源与响应性见 [性能规范](performance.md)。开发中的候选视觉方案按 [工作约定](../AGENTS.md#文档更新时机) 留在上下文，用户确认实现并要求 commit 后再更新当前规范。

## 布局与信息层级

桌面由左侧 connection/workspace/Agent 导航、自绘标题栏内 tabs、主区域 split terminal、右侧可折叠聊天面板和按需打开的 Settings/弹窗组成。标题栏、tab、侧栏和字体度量可配置，不能把某次默认尺寸当作固定设计常量。窗口与终端几何分别使用其正确的逻辑/物理坐标，网格余量按现有布局规则处理；启动窗口在右侧聊天面板展开时预留其宽度，避免压缩配置的初始终端列数。

Go 桌面左侧栏在底部按钮以上的垂直空间中划分为三个独立可滚动分区（各自超出可视高度时独立裁剪滚动并在上/下方显示可点击的 ▲/▼ 溢出三角形），且各分区滚动偏移与拖拽调宽归属窗口级而非单连接视图，避免在 `All` 模式下跨主机点击 workspace 时列表跳动：顶部主机分区最多占 10% 高度并按实际内容收缩，包含 `All` / `Local` / 远端主机切换胶囊（按连接在 `Theme.SidebarWorkspaceLocalColor` 与 `Theme.SidebarWorkspaceRemoteColor1..4` 调色板中分配不同主机边框色，在线状态不显示冗余绿点，仅在离线或连接异常时显示红色状态圆点，点击远端 `×` 需经确认弹窗断开连接）；下方 `Workspaces` 与 `Agents` 采用类 VS Code 大纲的可折叠、可拖拽比例手风琴布局——两者均带可点击折叠/展开的 `▾`/`▸` 表头（折叠时在右侧显示计数），两者均展开时中间分隔线可上下拖拽调整并记住纵向占比（`Agents` 默认 44%）；无 Agent 时 `Agents` 不隐藏而是自动折叠停靠在底部，将剩余高度让给 `Workspaces`（手动展开显示 `No active agents` 提示），有 Agent 出现时自动展开恢复已记住的比例，全部退出后再自动停靠回底部。`Workspaces` 列表以 2 列圆角卡片网格展示 workspaces（中性底色、加粗高对比标题与主机色同心边框/首字母徽标，支持双击重命名、右键菜单含重命名/新建标签页/关闭工作区/断开远程主机，以及覆盖卡片间隙、边缘与 `All` 模式跨主机排序的拖拽重排并同步同主机 `workspace.reorder`）；点击 workspace 卡片不主动改写滚动位置，使用快捷键切换 workspace（`NextWorkspace`/`PreviousWorkspace`）时按当前侧栏可见顺序切换并按最小偏移自动滚动以显示目标卡片。`Agents` 在默认 `workspace` 模式下按 `Needs you`（`Paused`/`Error`）、`Working`（`Running`）与其余 Agent 分组展示（仅异常/离线显示红点并高对比展示所属 workspace 名称，同时兼容 `split` 底部 Agent 架模式）。标题栏 Tab 栏在总宽度超出可视区时支持左右边缘平滑部分裁剪，并在左右两端按需显示可点击的 ◀/▶ 溢出三角形。

右侧栏默认隐藏，显示/隐藏状态按 workspace 独立保存与恢复（切换 workspace 时自动还原各自的展开或折叠状态），可由快捷键（`Shortcuts.ToggleRightSidebar`，macOS 默认 `cmd-r`，在设置中与 `ToggleSidebar` 并列）、顶栏按钮或面板内 `×` 开关；顶部标题栏空白区域发射 `hitTitlebar` 与主标题栏保持一致的窗口拖拽与双击最大化行为，左边缘支持拖拽调宽，顶部提供 `Agent` / `Files` / `Preview` 三个分类标签：
- **Agent**：Claude Code、Pi 与 Codex 统一由 Water 托管 PTY（`gopty` + `govt`）运行各自交互式 TUI，并按精确会话路径监听结构化对话记录。默认对话 Provider 可在设置 `UI.ChatDefaultAgent`（`chat_default_agent`，默认 `pi`）中配置；客户端通过服务端只读命令 `agents.probe_providers` 探测目标主机上各命令是否可用，未安装的 Provider 在下拉菜单中置灰且不可选中，默认 Provider 不可用时自动回退到首个可用 Provider。新建或恢复 Agent 会话要求先设置所属 workspace 的默认目录（未设置时禁用 `+ New` / `Resume` 并提供引导与快捷设置入口）；顶部子栏提供 Provider 下拉、`>_` 按钮、`+ New` 新建会话与按需触发的 `Resume ▾` 历史会话恢复，显式新建或恢复前输入框禁用。已创建/恢复的托管会话按独立 ID 持久化保留在左侧栏 Agent 分组列表中，切换 provider、新建或恢复其他会话不会移除既有托管 Agent。点击 `>_` 在所属 workspace 的 tab 栏显示或隐藏对应的特殊可交互 Agent PTY tab（复用原生终端渲染、动态 resize、键盘/Kitty/IME 与选区复制，关闭按钮 `×` 仅隐藏 tab 不终止会话），在特殊 TUI tab 中输入并提交的用户消息会即时同步至 Agent 消息视图并与 JSONL 记录自动去重衔接形成双向显示。状态机基于底部屏幕区域识别就绪提示符、实时模型/思考强度、以及信任目录/权限审批/提问等交互弹窗（绝不静默代点同意，而是呈现可点击操作条并按实际光标位置发送方向键 + 回车）。在输入框或 TUI 中输入 `/exit` / `/quit`，或检测到 TUI 进程正常退出（exit code 0）时，自动关闭并清理该托管 Agent（从左侧栏移除、关闭其特殊 tab 并恢复活动选中）；异常非 0 退出保留错误提示供诊断。支持 Markdown 渲染、可点击展开/折叠的工具调用详情卡、可滚动且拦截滚轮穿透的下拉选项菜单，并与终端共用统一的焦点与光标形状/闪烁设置（聚焦右侧消息区或任何弹窗时终端失焦且不渲染背景 IME 预编辑文本；圆角高亮框使用同心内外半径避免 HiDPI 边角错位）。
- **Files / Preview**：在终端窗格右键菜单中（判断终端鼠标追踪模式时大小写无关地将空值与 `NONE`/`none` 视为未开启，避免应用复位鼠标追踪后拦截右键菜单）通过服务端 `pane.cwd`（与 `pane.split` 共用实时目录解析，macOS `lsof` 超时 1500ms；若服务端仅返回 `$HOME` 或父目录而实时 OSC 7 已报告其子目录则优先采用实时 OSC 7，并保留远端 POSIX 路径语义不被客户端本地路径规则改写）将当前目录设为工作区默认文件夹并自动以目录名重命名 workspace（`$HOME` 本身记作 `~` 而非系统用户名）；默认文件夹通过 `workspace.set_default_cwd` 持久化到服务端 `gomodel.Workspace.DefaultCWD`，随状态快照同步并纳入 `ExportLayout`/`RecoveryModel` 布局恢复；新建 Tab 由服务端优先继承该工作区默认目录（未设置或目录不存在时回退当前 pane 目录），Split Pane 仍沿用当前 pane 目录。`Files` 与 `Preview` 通过所属连接会话的只读 RPC（`fs.list`、`fs.stat`、`fs.read`，无会话时回退本地文件系统）异步访问目标主机目录与文件，支持本地与远端工作区，固定以工作区默认目录为根（不得上越根目录；未设置时展示引导），子栏提供 `Hidden`（中文：`隐藏`）开关按钮（默认关闭隐藏 `.` 开头条目，开启后显示隐藏文件/目录并以柔和前景色区分，跨连接/工作区保留开关状态，并对符号链接目录按目标类型展开进入），点击文件在 `Preview` 中渲染 Markdown、带行号文本、常见图片（PNG/JPEG/GIF/WebP/BMP/TIFF）或异步多页 PDF（远端 PDF 拉取至本地临时文件后依次探测 `pdftoppm`/`mutool`/`gs` 及 macOS `qlmanage` 渲染，无后端时显示降级提示）。图片与 PDF 预览支持 `Cmd/Ctrl+滚轮` 锚点缩放、macOS 触控板双指捏合缩放、放大后横纵向滚动及点击比例标签复位 100%；右侧栏展开且位于 `Files`/`Preview` 时每 400ms 自动检测目录与文件更新（比对目录签名与文件 `mtime`/`size`/SHA-256，并在空目录恢复时清除瞬态错误），自动重载最新产物并保留同文件的缩放比例与横纵向滚动位置。

导航操作必须路由到所属 connection；多窗口各自保留选择。Agent 使用前台进程和可用 OSC 信息呈现状态，不能把进程存活猜成任务正在工作，不能把 Paused 猜成正在等待审批。Web/TUI 使用同一模型边界，但各自具有明确的布局与设置限制。

当前入口：`internal/goui/ebiten_layout.go`、`ebiten_sidebar.go`、`ebiten_chat.go`、`agent_protocol.go`、`agent_sessions.go`、`tui_state_machine.go`、`right_panel_files.go`、`chat_markdown.go`、`ebiten_window.go`；Web/TUI 分别见 [Web](browser-access.md)、[TUI](terminal-ui.md)。

## 视觉与弹窗规则

- 颜色与字号使用配置主题及字体度量，按钮和输入框按实际字体垂直居中；避免用含混的字段名称描述不同对象的颜色。
- 窗口内弹窗无投影，背景只压暗一次；叠加 Settings、更新或其他面板时不重复叠加遮罩。
- 模态交互应明确捕获底层输入，异步结果核验对象与面板生命周期；这是一项设计要求，当前滚轮拦截的缺口见下文。
- 保存、预览和丢弃具有明确语义。Go GUI Settings 使用草稿并在保存后保持打开；Web 的本站设置即时写入 localStorage，不套用同一草稿流程。
- 设置长内容使用连续像素滚动，保留小数输入；滚动条比例、拖动范围和边界以实际内容及视口计算。绘制裁剪与点击裁剪必须一致，底部操作区保持可达，不能让视口外字段遮挡或接收操作。
- 设置的信息层级由主题表面、对齐的标签/字段列和主操作按钮表达。Agent 的 profile 导航与编辑区分开，Web 服务状态与操作集中呈现；视觉统一不能混淆本地外观草稿和所选 server 的配置归属。
- macOS 自绘窗口控制按钮失焦时变灰，不显示悬停符号；真实 OS 焦点状态与测试注入输入保持区分。
- Workspace 普通点击不显示拖动提示，超过现有 5dp 阈值才开始拖动反馈。侧栏不提供逐行 workspace 关闭按钮，关闭走快捷键/菜单及确认路径。

## 远程连接弹窗

远程连接错误按实际字体宽度完整换行，保留全部诊断文字；超出可视区域时允许滚轮查看，并显示当前行范围与总行数，不能用单行截断隐藏错误原因。成功连接的 SSH warning 也保留在对应远程 connection 的面板中，不能因连接成功立即关闭提示。

手动连接触发 SSH 认证交互时，弹窗显示 OpenSSH 的提示并切换为遮蔽输入，Continue/Enter 提交，Cancel/Escape 取消当前认证。凭据不写入 GUI 自动化快照或诊断文本。后台重连与命令行启动的认证边界见 [服务端与远程连接](remote-connections.md)。

## 选择与破坏性操作

拖选按字符格中线确定插入边界，正反向一致。Shift 点击保留锚点更新另一端，允许跨锚点；双击选词结果不能被松开位置覆盖。高亮、复制、光标与宽字符共享终端列宽语义。

关闭含任意 tab 的 workspace 必须确认，目标固定为打开确认时的 UUID，不能因当前选择变化而关闭另一个对象。空 workspace 可直接关闭。断开远程主机连接同样需要弹窗确认（Enter 确认、Escape 取消）。GUI、TUI、Web 保持这个行为边界；各端输入和设置能力依自身契约。

## 一致性与验收

桌面、TUI 与 Web 共享模型归属、操作目标和确认语义，各端布局适应其输入设备与屏幕限制。TUI 使用自身主题和窄屏导航，不能假设具备 GUI 的像素、原生窗口或设置能力。

每项可配置功能必须具有可发现的入口、清晰的对象名称和生效范围；验证同时覆盖控件可达、修改与持久化。视觉验证覆盖正常、失焦、弹窗叠加和最小可用布局，避免只验证默认截图。

视觉断言需要真实 Draw 截图与几何，交互断言检查相应模型/PTY/viewport 结果。GUI snapshot 的 `overlay_bounds` 提供当前最上层面板的实际物理像素边界，无面板时为空矩形；弹窗测试用该边界校验控件归属及面板外像素，不复制易过时的弹窗高度常量。设置覆盖必须同时验证控件、可达入口和保存往返。物理输入/IME 与真实设备行为不能由 control 注入测试替代，详见 [测试策略](testing.md)。

## 当前实现边界

`internal/goui/ebiten_input.go` 的 wheel 路径拦截更新、Settings、remote 面板以及展开的右侧下拉/右键菜单，但未同样检查 workspace 关闭确认和 rename；这些弹窗仍可能让滚轮作用于底层。标题栏和窗口控制保持可用，关闭整个窗口不触发 Settings 面板的脏草稿确认。因此不能将“所有模态全面阻止一切底层输入”作为现有实现保证。
