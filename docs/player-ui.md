# 播放器界面

mpv 窗口里的控制条、右键菜单、屏幕提示由 nagare 自己画，样式照方案 B「影院」：底部大区域、居中的
白色大播放键、两端带时间的粗进度条，无边框窗口由界面自己画标题与窗口按钮。颜色、字号、圆角、间距、
转圈的时长全部来自设计系统（仓库根目录的 `DESIGN.md`，数值在 `design/tokens.json`，生成到
`scripts/nagare/tokens.lua`），见下面「样子」。

## nagare 一律用自己的 mpv 配置目录

`mpv.PrepareUIConfig` 把内置的 `internal/mpv/ui/` 同步到 `<配置目录>/runtime/mpv-config/`，起播时
用 `--config-dir` 指过去。用户自己的 `mpv.conf`、`input.conf`、脚本一概不读（2026-10-22 用户定
「始终用 nagare 界面」）。这样做还消掉了两处冲突：

- 用户配置里常见的 `autocreate-playlist`：mpv 播完会自己接同目录的下一集，而 nagare 的会话以为
  还在播第一集——下一集的位置写成上一集的进度，弹幕也还是上一集的（命令行的 `--sub-file` 对播放列表
  里每个文件都生效）。
- `save-position-on-quit`：mpv 自己记的续播位置和 nagare 传的 `--start` 打架。

每次起播都同步一遍：内容没变的不重写；被改过的改回去；旧版本留下、这一版已经没有的文件删掉
（mpv 会加载 `scripts/` 下的每一个文件）。只清理内置配置自己占的顶层路径，mpv 往配置目录里写的
其他东西不碰。准备失败不阻断播放，mpv 退回它自带的控制条。

`border=no` 与关掉 mpv 自带的控制条（`script-message osc-visibility never`）都由界面脚本在加载时做，
不写进 `mpv.conf`：万一脚本没加载起来，窗口还有系统边框，手上还有 mpv 自带的控制条。界面配置本身
没准备好时（写不出文件），nagare 带 `--no-config` 起 mpv：退回自带的控制条，但也不读用户自己的配置。
窗口归 nagare 的桌面窗口时界面不碰 `border`，见「嵌进 nagare 的桌面窗口」。

## 文件

| 文件 | 内容 |
|---|---|
| `internal/mpv/ui/mpv.conf` | 关掉 mpv 自带的进度提示与屏幕文字（`osd-level=0`，界面用自己的提示）；硬件解码 `hwdec=auto-safe`；关掉 mpv 自己的续播 |
| `internal/mpv/ui/input.conf` | 快捷键（见下表），没列出的键保留 mpv 默认 |
| `internal/mpv/ui/scripts/nagare/main.lua` | 控制条布局、自动隐藏、鼠标与按键分区、缓冲提示、屏幕提示、与 nagare 的消息 |
| `internal/mpv/ui/scripts/nagare/core.lua` | 各模块共用的状态表、按平台取字体、字号阶梯（`text_style`）、可点区域的登记、重绘调度、屏幕提示 |
| `internal/mpv/ui/scripts/nagare/tokens.lua` | 设计 token（颜色、字号阶梯、字体、间距、圆角、时长），由 `go generate ./...` 从 `design/tokens.json` 生成，不要手改 |
| `internal/mpv/ui/scripts/nagare/tracks.lua` | 认出弹幕轨、弹幕开关、字幕与音轨菜单 |
| `internal/mpv/ui/scripts/nagare/seekbar.lua` | 进度条：缓冲范围、章节缝、悬停时间与缩略图、拖动跳转 |
| `internal/mpv/ui/scripts/nagare/upnext.lua` | 上一集 / 下一集的请求，播完时的「下一集」卡片与下一集没能打开时的出错卡片（见「同一个窗口里切集」） |
| `internal/mpv/ui/scripts/nagare/embed.lua` | 嵌进 nagare 桌面窗口时与宿主之间的 `user-data` 约定、边框、屏幕缩放（见「嵌进 nagare 的桌面窗口」） |
| `internal/mpv/ui/scripts/nagare/menu.lua` | 右键菜单与控制条按钮弹出的菜单（子菜单、悬停展开、键盘上下选择） |
| `internal/mpv/ui/scripts/nagare/draw.lua` | 圆角矩形、渐变遮罩、文字、矢量图标 → ASS 绘图指令（颜色选项直接收 token 的颜色项） |
| `internal/mpv/ui/scripts/thumbfast.lua` | 进度条缩略图的生成（[po5/thumbfast](https://github.com/po5/thumbfast)，MPL-2.0，原样未改） |
| `internal/mpv/ui/script-opts/thumbfast.conf` | thumbfast 的设置：192 宽、网络流不生成、闲置 10 分钟收掉缩略图进程 |
| `internal/mpv/ui.go` | 内置配置的同步 |
| `internal/player/ui.go` | 界面消息的处理、推给界面的状态、截图 |

写 Lua 时要记住的几件事：

- 不用 `utf8` 库：macOS 上的 mpv 多半配 LuaJIT（Lua 5.1），没有它。字宽靠估算（CJK 记 1em，其余 0.58em），
  ASS 没有量字宽的接口。折行（`draw.wrap`）也按这个估算：比实际字宽保守（`\fs` 是行高，PingFang 下一个汉字实际约 0.73 个 `\fs`），折出来右边会留空，但不会出界。
- ASS 绘图只会填充。图标全部画成填充形状；只要边框的地方用 `\bord` 描边、填充设成全透明
  （`Canvas:stroke_rect`）——叠一层透明形状盖不掉下面的填充。
- 左键只在光标落在按钮、进度条上（或菜单开着、正在拖）时才接管；其余时候交还 mpv，拖动窗口与双击全屏
  才照常可用。
- 进度条缩略图：thumbfast 广播 `thumbfast-info` 告诉界面尺寸和能不能用，界面在悬停 / 拖动进度条时
  发 `script-message-to thumbfast thumb <秒> <x> <y>`、离开时发 `clear`，边框由界面自己画。thumbfast 另起
  一个 mpv 去解码：它默认找 PATH 里的 mpv，Windows 包里的 mpv 是内置的、不在 PATH 里，所以 nagare 起播时用
  `--script-opts-append=thumbfast-mpv_path=<这次用的 mpv>` 把路径给它。网络流（磁力、在线）上它是关的：
  生成缩略图要读流里别的位置，磁力下等于多一个读位置和播放抢带宽。
- 坐标是 OSD 像素（`osd-dimensions`），尺寸乘 `display-hidpi-scale`（读不到时用宿主给的 `user-data/nagare/hidpi`，都没有按 1）。窗口逻辑宽度不到 760 时进入窄窗口模式，收起音量条、快退快进、倍速与 ⏮ ⏭。宽一些的窗口里 ⏮ ⏭ 放不下（会压到右边那一组按钮）时也不画；右键菜单与 Shift+N / Shift+P、PgDn / PgUp 照样能用。
- 模块之间共用的状态都在 `core.lua` 的 `S` 里：各模块 `require 'core'` 拿到的是同一张表。可点区域每次重绘重新登记，后登记的在上层（「下一集」卡片的按钮压在控制条之上）。
- 界面是目录脚本（`scripts/nagare/main.lua`），mpv 把脚本目录放进 `package.path`，所以 `require 'tokens'`、`require 'draw'` 都从这个目录找 —— 命令行 mpv 自动加载与 libmpv 下 `scripts=<配置目录>/scripts/nagare` 点名加载是同一条路。**各模块里不写颜色值**：颜色、字号、圆角从 `tokens.lua` 取（`core.T`），缺什么先加进 `design/tokens.json` 再 `go generate ./...`。按钮的点击区、控件位置这类只属于播放器的几何尺寸留在各模块里（点击区不小于 `T.layout.touch_min`）。
- 字号阶梯的字重直接写进 ASS 的 `\b`（`\b500`、`\b600`，libass 认 100–900 的字重），不再是粗 / 不粗两档。

## 样子

照 `DESIGN.md` 的规则落到画面上。播放器与网页不同的地方是：控制条底下是画面，不是固定的底色，
所以有几个只给播放器的 token（`player-*`，只输出到 Lua）。

| 部分 | 怎么画 |
|---|---|
| 顶部、底部的渐变遮罩 | `player-scrim-top`（0.75 黑，往下到透明）、`player-scrim-bottom`（0.85 黑，往上到透明） |
| 标题 / 副标题 | `h2`（24 / 600）主文字色；副标题 `label`（14 / 500）次要文字色；都带 `player-text-halo` 描边（弹幕密、画面亮时也看得清） |
| 图标按钮（音量、窗口按钮、字幕、更多、全屏、快退快进、上一集下一集） | 主文字色（白）的图标；悬停垫一个 `bg-fill-hover` 的圆 / 圆角面（`radius-sm`） |
| 大播放键 | 白色实心圆 + 黑色（`bg`）图标，悬停时图标变 `accent` |
| 开着的开关 | 画质增强的图标变 `accent`；「弹」字开关开着是 `accent-fill` 底 + 白字（白字在 `accent` 上不到 4.5:1），关着是次要文字色的描边框 + 字 |
| 进度条 | 底轨 `player-track`，能直接拖过去的部分 `player-buffered`，已播 `accent`，章节缝 `bg`，圆点白 |
| 时间 | 两端与悬停提示的时间用等宽字体（`font-mono` 的播放器那一列：macOS Menlo、Windows Consolas、Linux monospace）—— 界面主字体的数字是比例宽的，每秒一跳会左右抖；`caption` 一档，播到哪是主文字色，总长是次要文字色，带描边。悬停提示是 `badge-scrim` 胶囊 |
| 右键菜单与按钮弹出的菜单 | 浮层：`bg-elevated` 底、`radius-md`、`popover-border` 描边；字 `label`（14 / 500），右边的快捷键 `caption` 次要文字色；悬停是 `bg-fill-hover` 底；选中是 `accent-dim` 底 + `accent-on-elevated` 的对勾（字仍是白的）；「弹幕 开」的小字是 `accent-on-elevated` |
| 「下一集」卡片 | 浮层卡：`bg-elevated`、`radius-md`、`popover-border`；小标题 `label` —— 「下一集」「正在准备」是只读信息 `teal`，出错是 `warning`；标题 `h2`；小字 `caption` 次要文字色；主按钮 `accent-fill`（悬停 `accent-fill-hover`）+ 白字，次按钮是三级描边按钮（`separator` 描边、次要文字色，悬停变 `accent-on-elevated`）；倒数的弧 `accent` |
| 屏幕提示 | 全局提示的胶囊：`toast` 底 + `toast-border`、`radius-full`；主文字 `label`，小字 `caption` 次要文字色 |
| 缓冲转圈 | 整圈 `player-track`、转的那段白；一整圈 `spin`（1 秒）；「正在缓冲」`body-sm`，速度 `caption` 等宽次要文字色 |

字体按平台取（`fonts` 里的 `player` 一列）：macOS PingFang SC、Windows Microsoft YaHei UI、Linux Noto Sans CJK SC。
ASS 的 `\fn` 只认一个字体名，没有回落链；系统里没有这个字体时 libass 退到系统默认字体。

## 和 nagare 之间的消息

| 方向 | 消息 | 含义 |
|---|---|---|
| 界面 → nagare | `ready` | 脚本加载好了，要一次状态（脚本可能比 IPC 连接晚） |
| 界面 → nagare | `anime4k off\|fast\|hq` | 在播放器里换了画质增强：存进设置，套到当前窗口 |
| 界面 → nagare | `danmaku shown\|hidden` | 弹幕开关：存进设置，下一集起播照旧 |
| 界面 → nagare | `volume <0–130>` | 调完音量一秒后发：存进设置，下次起播带 `--volume` |
| 界面 → nagare | `screenshot` | nagare 建好截图目录、起好文件名再让 mpv 截（mpv 的 `screenshot-to-file` 不建目录） |
| 界面 → nagare | `prev` / `next` | 上一集 / 下一集（⏮ ⏭、Shift+P / Shift+N、PgUp / PgDn、媒体键、右键菜单）。只在 `nav` 说有的时候发，没有时界面就地提示「没有下一集了」/「没有上一集了」 |
| 界面 → nagare | `upnext-now` | 「下一集」卡片上点了「立即播放」，或卡片倒计时中按了 Enter |
| 界面 → nagare | `upnext-cancel` | 卡片上点了「取消」，或卡片显示时按了 Esc（倒计时、准备中、出错时都会发） |
| 界面 → nagare | `upnext-retry` | 出错卡片上点了「重试」，或出错卡片显示时按了 Enter |
| 界面 → nagare | `upnext-close` | 出错卡片上点了「关闭窗口」（嵌进桌面窗口时这个按钮叫「返回」） |
| nagare → 界面 | `state <json>` | `title`、`info`（第几集 · 来源）、`anime4k`、`nav`；起播、切集、弹幕编排完、网页上改了画质增强时各推一次。`nav` 每次都带：`{"prev": true, "next": true, "prevLabel": "第 3 集", "nextLabel": "第 5 集"}`，没有的那一边是 `false` 且不带 label |
| nagare → 界面 | `toast <文字> <小字>` | 屏幕提示（截图的结果、切集失败的原因） |
| nagare → 界面 | `upnext <json>` | 显示「下一集」卡片：`{"phase":"countdown","label":"第 5 集","seconds":5}` 是倒计时，`{"phase":"preparing","label":"第 5 集"}` 是正在准备，`{"phase":"error","label":"第 5 集","title":"下一集没能打开","reason":"原因与恢复办法"}` 是下一集没能打开 |
| nagare → 界面 | `upnext-clear` | 收起卡片 |

界面发 `script-message nagare-event <名字> [参数]`，nagare 经 JSON IPC 收到 `client-message` 事件
（`internal/mpv/events.go`，只认 `nagare-event` 前缀）；nagare 发 `script-message-to nagare …`。

弹幕轨按标题 `nagare-danmaku` 认：有对白字幕时它挂在第二字幕轨（开关是 `secondary-sub-visibility`），
没有对白字幕时直接占主字幕轨（开关是 `sub-visibility`）。字幕菜单里不列弹幕轨。

## 嵌进 nagare 的桌面窗口

桌面程序里 mpv 的画面画在 nagare 自己的窗口里：macOS 是进程内的 libmpv（render API），Windows 是外部
`mpv.exe --wid=<子窗口>`。两种情况下窗口都归 nagare（宿主），不归 mpv。界面还是这一套 Lua，宿主与界面
之间多了几个 `user-data/nagare/*` 属性（`embed.lua`）：

| 方向 | 属性 | 类型 | 含义 |
|---|---|---|---|
| 宿主 → 界面 | `user-data/nagare/embedded` | 布尔（也认字符串 `yes`） | 嵌在 nagare 的窗口里 |
| 宿主 → 界面 | `user-data/nagare/titlebar-inset` | 数字，逻辑像素 | 顶栏左边让出的宽度：macOS 全尺寸内容的窗口里红绿灯在左上角，「返回」与标题从它后面开始。全屏时要不要让由宿主决定（改成 0 即可） |
| 宿主 → 界面 | `user-data/nagare/hidpi` | 数字 | 屏幕缩放。render API 下 `display-hidpi-scale` 读不到，不补的话 Retina 上界面只有一半大。mpv 自己读得到时（命令行 mpv、Windows 的 `--wid`）以 mpv 的为准 |
| 界面 → 宿主 | `user-data/nagare/capture` | 布尔 | 光标落在界面上能点的东西上（按钮、进度条、「返回」、卡片按钮），或菜单开着、正在拖：这一下按下归界面。为假时宿主可以开始拖动窗口（render API 下 mpv 自己的拖窗不生效） |
| 界面 → 宿主 | `user-data/nagare/shown` | 布尔 | 控制条露着没有：宿主据此让系统的窗口按钮跟着一起淡入淡出 |

嵌入时界面的变化：

- 不画自己的最小化 / 最大化 / 关闭（同全屏时），窗口按钮是宿主的，同一个窗口里不要两套。
- 不设 `border=no`：Windows 的 `--wid` 下它会让 mpv 子窗口的边缘变成拖动改大小的把手。`--wid` 在脚本加载时
  就看得到（`wid > 0` 时一开始就不碰）；`embedded` 是宿主连上之后才设的，到那时把加载时关掉的边框还回去
  （render API 下 `border` 只是个没人读的选项）。
- 顶栏左上角多一个「返回」（回到媒体库），全屏时也在。右键菜单最后一项「关闭 · Q」换成「返回 · Esc」，
  出错卡片上的「关闭窗口」叫「返回」。
- Esc：右键菜单开着时关菜单、「下一集」卡片显示时是取消（与以前一样）；都没有时，全屏下退出全屏，不全屏 = 返回。
  按住不放的重复不算，退出全屏的那一下不会接着连成返回。
- 「返回」就是 `quit`：mpv 的这次会话结束，宿主据此换回网页。nagare 这边与命令行下关掉 mpv 窗口完全是同一条路
  （关窗本来就是 `quit`）：结束原因 `quit`、最后一次进度落盘、看完回写、`OnSessionEnd`（磁力停做种删分片），
  不需要新的事件。嵌入的 libmpv 没有子进程，会话结束靠 IPC 上的 `shutdown` 事件（`mpv.Attach` 那条路）。

宿主要做到的（界面这边做不了）：

- **Esc 用 `keydown` / `keyup` 发**，系统的按住重复丢掉：mpv 对已经按下的键会丢掉重复的按下，`keypress` 却没有这层保护，
  按住 Esc 会在退出全屏之后接着连成返回。
- **媒体键由宿主转发**：libmpv 的默认配置里 `input-media-keys=no`，mpv 不接管系统的上一曲 / 下一曲，宿主收到后发
  `keypress PREV` / `keypress NEXT`（`input.conf` 绑的就是这两个键）。
- **`capture` 是提示，不是同步结果**：它在 30ms 去抖的重绘里更新，光标刚移到控件上就立刻按下，读到的可能还是上一次的值
  （命令行 mpv 下鼠标分区有同样的延迟）。
- **缩略图的尺寸**：thumbfast 按 `display-hidpi-scale` 定缩略图大小，render API 下读不到；宿主经 `script-opts` 传按
  缩放算好的 `thumbfast-max_width` / `thumbfast-max_height`（`thumbfast.conf` 的 192 × 窗口所在屏幕的
  `backingScaleFactor`，起播时取一次；thumbfast 只在加载时读设置，播放中把窗口拖到另一块屏幕上尺寸不跟着变）。
  thumbfast 本身不改。
- **「全部松开」写成 `keyup ""`**：mpv 0.41 的 `keyup` 不带参数时键名是 NULL、直接解引用，mpv 段错误退出（进程内就是整个
  nagare；命令行 mpv 经 IPC 发 `["keyup"]` 也一样崩，实测）。
- **会话结束看 IPC 断开**：mpv 的 IPC 从不把 `shutdown` 发给客户端（`input/ipc-unix.c` 收到就断开）。命令行 mpv 靠进程退出码判
  正常；进程内没有进程，`mpv.AttachEndpoint` 把报过 `end-file` 之后的干净断开判为正常结束。

macOS 的宿主在 `internal/desktop`（构建标签 `libmpv`，开发期 libmpv 见 `scripts/macos/libmpv-dev.md`）：一个窗口两层，
网页（WKWebView）与画面（libmpv render API 画进 CAOpenGLLayer）。播放时画面盖满窗口，会话结束（q、返回、Esc、最后一集
播完、关窗）换回网页。嵌入时配置目录里的脚本不自动加载（`load-scripts=no`），点名加载 nagare 的界面；thumbfast 只在
有一个命令行 mpv 交给它时才点名加载 —— `Nagare.app` 里是 `Contents/MacOS/mpv`（与 libmpv 同一次构建），开发时是探测到的
那个（比如 Homebrew 的），经 `thumbfast-mpv_path` 传过去；路径不是绝对路径、不是普通文件、或者就是 nagare 自己时一律不加载。
没有命令行 mpv 就不出缩略图：thumbfast 在 macOS 上找不到 mpv 的兜底是用 `ps -o comm=` 找「自己这个进程」，那就是 nagare，
会把 nagare 当 mpv 拉起来。

Windows 的宿主也在 `internal/desktop`（默认构建就有，纯 Go）：一个顶层窗口两个子窗口，网页（WebView2）与黑底的画面层，
内置的 `mpv.exe` 以 `--wid=<画面层>`（外加 `--no-window-dragging`、`--drag-and-drop=no`）把自己的窗口挂进来，仍是独立
进程，thumbfast 照常。几件只有 Windows 才有的事：

- mpv 在 `--wid` 下把自己的子窗口建成 disabled（`w32_common.c`），宿主找到它（窗口类 `mpv`、属于这个 mpv 进程）后
  重新启用并给焦点，悬停、光标隐藏、按键、滚轮、双击、媒体键都由 mpv 原生处理。这不是 mpv 官方支持的用法：设
  `NAGARE_DESKTOP_INPUT=ipc` 时宿主不启用它，改由画面层收输入、经 IPC 发 `mouse` / `keydown` / `keyup` / `keypress`
  （上面那几条规矩照样适用）。
- 宿主另开一条 IPC 连接：设 `embedded=yes`、`titlebar-inset=0`（v1 保留系统标题栏，左上角没有要让的），**不设
  `hidpi`**（`--wid` 下 mpv 自己按所在显示器读得到 `display-hidpi-scale`）；观察 `fullscreen` / `window-maximized` /
  `window-minimized` / `ontop` 落到顶层窗口上，用户在标题栏上的操作写回去。`window-maximized` 只认「要最大化」：mpv
  的子窗口每被改一次大小就把它改成假，宿主还在最大化时听到假就写回真。
- mpv 的属性通知会合并（报取通知那一刻的值，与上次报的一样就不报）：宿主写过去的值与紧跟着的另一次改动（还原时写假、
  紧接着有人请求最大化写真；或宿主写真、子窗口的 WM_SIZE 紧接着把它改成假）常常一个通知都不发（CI 冒烟偶发失败的根因）。
  所以宿主窗口每变一次（及刚写过值），等 mpv 的子窗口跟上客户区，再用同一条连接 `get_property` 读回全屏 / 最大化 / 置顶
  对一遍（读到没报到的请求就照做，读到最大化被盖成假就写回真），一直读到 mpv 把宿主认为的值报回来为止（最多 3 秒）；读的
  这段时间里来过通知或宿主又写过，这次读到的不算。`window-minimized` 是一次性的请求，不读回来对。
- 进出全屏的中途不往 mpv 写：宿主换样式、挪位置时系统当场发 `WM_SIZE`，第二次进全屏起，去掉标题栏的那一下就来一个
  半路上的（客户区先变成整个窗口那么大，宿主还不算全屏）。照它写的话是先写 `fullscreen=no`、到位后又写 `yes`，mpv 的
  通知取在两下之间时那个 `no` 晚到，被当成 mpv 要退出全屏，窗口来回弹（CI 冒烟偶发失败的另一个根因）。所以切换中途只
  排版，切换完成后按最终状态写一次；mpv 请求的进出全屏，两边本来就一致，一个值都不写。
- mpv 每试一种 GPU 上下文就重建一次子窗口（d3d11 起不来退到 OpenGL，每个新窗口都是 disabled 的）：宿主每秒核对一次，
  接上的窗口没了或又被禁用了就重新找、重新启用。重新启用（`EnableWindow`，跨进程等 mpv 处理 `WM_ENABLE`）放在单独的
  goroutine 里、同一时间只有一个：mpv 卡住时它回不来，看门狗照常每秒核对、照样能判出卡死。
- mpv 的窗口线程卡住超过 15 秒，宿主结束 mpv 进程（跨进程父子窗口的输入队列是连着的，它卡住会拖住宿主）。mpv 进程放在
  KILL_ON_JOB_CLOSE 的作业里：nagare 被强行结束、崩溃时 mpv 也跟着结束。
- 播放时单按 Alt 不进「菜单模式」：mpv 的子窗口把它跨线程发给宿主，宿主若进菜单的模态循环，mpv 的窗口线程就一直等着
  （CI 实测：8 秒后被看门狗当卡死结束）。别的从 mpv 线程发来的系统命令推迟到宿主自己的消息队列里处理。
- 关窗口（× / Alt+F4）= 发 `quit` 停播、窗口藏到托盘；会话结束跟着 mpv 进程退出走，与命令行下关掉 mpv 窗口同一条路。

**命令行 mpv 下一切照旧**：这些属性一个都没设时（Linux、浏览器模式、今天的所有平台），界面的行为与以前一字不差，
`capture` / `shown` 也只在嵌入时才发布。0.36 之前的 mpv 没有 `user-data`：观察不存在的属性只会一直是空，不报错。

起播参数同一份清单两种渲染（`internal/mpv/options.go`）：命令行 mpv 是 argv，与以前逐字节一致；libmpv 不认
`script-opts-append` / `glsl-shaders-append` / `http-header-fields-add` 这类后缀，改成整表设（`script-opts` 是
`MPV_FORMAT_NODE_MAP`，`glsl-shaders` / `sub-files` / `http-header-fields` 是 `MPV_FORMAT_NODE_ARRAY`），值里的逗号、
冒号、等号原样保留。分两段：`Init` 在 `mpv_initialize` 之前设（全局选项，外加抵消 libmpv 默认值的
`config=yes`、`input-default-bindings=yes`、`osc=yes`；带文件时 `idle=once`，播完即退出，与命令行播完关窗一致）；
`BeforeLoad` 在渲染上下文建好之后、第一个 `loadfile` 之前以属性设（只属于这一个文件的 `start`、`title` /
`force-media-title`、`sub-files`、`http-header-fields`，以及要等渲染上下文的 `force-window`）。

**优先级与命令行相反**：libmpv 下 `mpv.conf` 在 `mpv_initialize` 里才解析，会盖过启动前设的 Init 选项；命令行 mpv 则是 argv 盖过 `mpv.conf`。所以 `ui/mpv.conf` 里不能写与启动选项同名而取值不同的选项，否则那一项只在 macOS 上变样（`TestUIConfigDoesNotOverrideLaunchOptions` 守着）。

### 宿主与网页、第二次启动

两件与 mpv 无关、但每个平台的宿主（macOS 的 `internal/desktop`、Windows 的同一个包）都要做到的事：

- **User-Agent 末尾追加 ` NagareDesktop`**（可以带 `/<版本>`，按空白分词整词比较；不要替换 WebKit / WebView2 默认的那段，发现页的
  YouTube 预告片会看它）。网页据此知道自己开在 nagare 的窗口里（`frontend/src/lib/desktopWindow.ts`）：后台提示条与设置页
  「退出 nagare」说「关闭窗口」而不是「关闭标签页」。同一个界面开在外部浏览器里（托盘「在浏览器中打开」）时没有这个记号，
  照旧说标签页。它只决定措辞，不参与任何鉴权。`/api/settings` 的 `background.mode` 在用桌面窗口时是 `window`（另外四个值
  `dock` / `menubar` / `tray` / `none` 含义不变）。
- **第二次启动把已有窗口提到前面**：nagare 已在运行时再启动一次（终端里再敲一遍、双击另一份二进制），新进程探到已有实例后
  `POST /api/window/show`（`internal/httpserver/window.go`，在 `/api/*` 的鉴权链之内：Host 白名单 + `X-Nagare-Token`，
  token 从同一个配置目录读），已有实例调 `desktop.Show()` 并回 `{"shown": true}`；没有桌面窗口（浏览器模式、旧版本 404、
  请求失败）时新进程照旧开浏览器。`desktop.Show()` 要能把关掉（⌘W / 红钮只是藏起来）、最小化、隐藏的窗口都提到前面，
  第一次调用时建窗口，且不能阻塞调用方（HTTP 处理器）。`--no-window` 的第二次启动只开浏览器，`--no-browser` 什么都不弹。
  macOS 上从访达 / 启动台再开一次 .app 不会起第二个进程：系统把「重新打开」交给已有实例（`applicationShouldHandleReopen`），
  走的是与点 Dock 图标同一条路。

## 同一个窗口里切集

- 上一集 / 下一集在同一个 mpv 进程、同一个窗口里切（`loadfile … replace`），全屏、窗口大小、音量、画质增强、倍速都保住。nagare 在 `state` 的 `nav` 里告诉界面有没有上一集 / 下一集，有才画 ⏮ ⏭、右键菜单才列「上一集 · Shift+P」「下一集 · Shift+N」（小字带上是第几集，例如「第 5 集 · Shift+N」）。
- 本地媒体库里切的是同一个作品分组里的相邻集；磁力合集里切的是同一个种子里的相邻视频文件。两边挑法一样（`internal/episodenav`）：只在认出集号的正片之间走，必须是同一部作品、同一季，合集或文件夹里混着两部番时不会切到另一部。
- 单集种子、在线播放没有上一集 / 下一集：按钮不出现，行为与以前一样。
- 播到结尾：nagare 照旧用 `--keep-open=no` 起 mpv；运行时只有界面脚本已经发过 `ready`、而且确实有下一集时，才把 `keep-open` 设成 `yes`。这样播完停在最后一帧（暂停），界面弹出「下一集 · 第 5 集 · 5 秒后自动播放」卡片，带「立即播放」与「取消」。最后一集 `keep-open` 改回 `no`，播完照旧关窗；没有下一集就关窗。
- 倒计时归 nagare（Go 的定时器）：界面只照着 `seconds` 自己倒数给人看，数到 0 也不会自己切，只显示「即将播放…」，等 nagare 切过去。卡片什么时候收起也听 nagare 的（`upnext-clear`）；新文件开始播放（`start-file`）时界面自己也收一次。
- 「取消」/ Esc：nagare 停掉定时器、收起卡片，窗口停在最后一帧不关。往回拖进度条也会取消倒计时。
- 下一集要先准备时（准备超过 0.4 秒才发，本地文件通常不出）nagare 发 `phase: preparing`：卡片换成「正在准备 · 第 5 集」加一个转圈，只有「取消」。
- 磁力合集里切集就要准备：下一集的文件先下到能起播（头 8MB），这期间正在播的这一集照常能播、能拖进度条（它的流地址一直有效）。点「取消」、或下一集缓冲不上来时，种子回到这一集，按它当前的读位置接着下载；没切成的原因（例如「下一集缓冲太慢，分享者太少」）照常出在屏幕提示或出错卡片上。细节见 [m3-torrent-streaming.md](m3-torrent-streaming.md) 的「合集里换集」。
- 停在最后一帧自动接下一集却没打开时，nagare 发 `phase: error`：卡片换成出错卡片，不倒数、一直留着。小标题是 `title`（「下一集没能打开」，警示色 `warning`），下面是第几集和 `reason`（原因与恢复办法）；`reason` 按卡片宽度折行，最多 5 行，窗口矮时更少（卡片不压到进度条），再长以「…」结尾。按钮是「重试」（`upnext-retry`）与「关闭窗口」（`upnext-close`）；Enter 是重试，Esc 发 `upnext-cancel`：nagare 收起卡片，窗口停在最后一帧（暂停）不关。失败时如果已经没有下一集了，窗口照最后一集的规矩关掉。
- 卡片放在右下角、进度条上方，右边与进度条对齐，窄窗口时收窄；卡片显示期间控制条一直露着。卡片上只有两个按钮接管左键，点卡片别处照旧能拖窗口。卡片显示时接管 Esc（取消）与 Enter（倒计时是立即播放，出错是重试；准备中不接管 Enter，Enter 照旧是全屏），右键菜单开着时让给菜单。

## 跨平台原生弹幕渲染协议（RenderPayload v1）

除 ASS 外挂字幕轨外，`internal/danmaku` 通过 `Layout` 与 `BuildRenderPayload` 导出纯标准库、跨平台一致的 `RenderPayload`（v1）载荷，供各平台原生合成层直接绘制弹幕。`Convert`（ASS 输出）与 `BuildRenderPayload` 共用同一套解析、稳定排序与防碰撞排轨核心，两边的坐标与时间区间不会分叉。

### JSON 结构

```json
{
  "version": 1,
  "playResX": 1920,
  "playResY": 1080,
  "style": {
    "fontName": "PingFang SC",
    "fontSize": 48,
    "opacity": 0.75,
    "displayRatio": 0.72,
    "scrollDuration": 12,
    "stillDuration": 5
  },
  "visible": true,
  "events": [
    {
      "start": 0,
      "end": 12,
      "mode": 1,
      "color": 16777215,
      "text": "前方高能预警！",
      "width": 336,
      "y": 0
    }
  ]
}
```

- `version`：协议版本，当前固定为 `1`（`danmaku.RenderPayloadVersion`）。
- `playResX` / `playResY`：逻辑画布分辨率，固定 `1920` × `1080`（`danmaku.PlayResX` / `PlayResY`）。
- `style`：已填充默认值的呈现参数（`Options.withDefaults` 保持与操作系统无关，默认字体为 `PingFang SC`，确保各平台测试与载荷输出确定）。
- `visible`：弹幕当前是否可见。
- `events`：按 `start` 升序排列的事件数组；空输入恒序列化为 `[]` 而非 `null`。单条字段含义：
  - `start` / `end`：出现与消失时间（秒）。
  - `mode`：`1` 右→左滚动（`ModeScroll`）、`4` 底部固定（`ModeBottom`）、`5` 顶部固定（`ModeTop`）。
  - `color`：24 位 RGB 整数（`0xRRGGBB`）。
  - `text`：已清洗的单行文本。
  - `width`：基于逻辑画布与字号估算的像素宽度。
  - `y`：逻辑纵坐标；滚动与顶部模式为文本上缘，底部模式为文本下缘（贴可用区底边自下而上排轨，底部留白给内嵌字幕）。
  - `overlapped`：可选布尔（`omitempty`），仅在所有轨道均满、被迫重叠放置时输出 `true`。

### 坐标映射与无状态位置公式

- **逻辑画布到视口**：原生层将 1920×1080 逻辑画布映射到实际视口 `(viewW, viewH)`——等比缩放或按视口高度映射到纵轴（字号与描边按同一缩放因子计算，不拉伸字形）；顶部与底部模式水平居中于视口中轴。光栅化字形时乘以所在显示器的像素缩放比（如 `backingScaleFactor` / DPI scale），按物理像素绘制以保证高分屏清晰度。
- **无状态位置计算**：渲染层不累加帧间位移，而是每帧用当前播放时钟 `t` 直接求坐标，天然兼容暂停、拖动跳转与倍速变化。对 `mode = 1`（滚动）弹幕，在 `start <= t < end` 且 `end > start`（必须做 `end <= start` 防除零保护，非法区间直接跳过）时：

  ```
  x(t) = W - (W + width) * ((t - start) / (end - start))
  ```

  其中 `W = playResX`（映射到视口后对应视口宽度与缩放后文本宽度）。`mode = 4` / `5` 在 `start <= t < end` 内水平居中固定显示。

### 有界渲染约束

- **防重叠与同屏上限**：排轨层采用空轨优先铺满显示区域、再按安全水平间距无碰撞复用的策略，轨道全满时仅标记 `overlapped: true` 而不覆盖已有占位；原生层默认开启严格防重叠，跳过 `overlapped: true` 的溢出弹幕（不在已有弹幕上强行堆叠），单帧最多绘制 120 条活跃弹幕，超出时按顺序截断，避免高密度弹幕拖垮帧率。
- **字形/位图缓存**：单条弹幕的文本光栅化结果放入上限 256 项的 LRU 缓存复用；Android 端在此基础上额外设置显式字节上限，限制位图内存峰值。
- **活跃窗口检索**：`events` 按 `start` 单调不减排序，每帧用二分查找定位当前时刻的活跃窗口，时间复杂度 `O(log N + K)`（`K` 为当前活跃条数），不逐帧全量扫描。
- **空闲停 VSync**：处于暂停（`pause`）、缓冲等待（`paused-for-cache`）、弹幕隐藏（`visible == false`）、事件列表为空，或窗口/视图被遮挡与最小化时，立即停止 VSync 回调循环，待状态恢复后再重启。

### 各平台时钟与 VSync 映射

| 平台 | 渲染与 VSync 驱动 | 说明 |
|---|---|---|
| macOS | `CVDisplayLink` | 跟随显示器刷新率（含 ProMotion）驱动原生合成层与时钟插值 |
| Windows | DirectComposition + `hostIPC` | 宿主经 `hostIPC` 同步载荷与播放时钟，在 DirectComposition 叠层绘制 |
| iOS | `CADisplayLink` + `preferredFrameRateRange` | 适配可变刷新率屏幕，空闲时暂停 display link |
| Android | `Choreographer` | 通过帧回调驱动绘制，位图缓存受条数与显式字节双上限约束 |
| Linux / 命令行 mpv | ASS 外挂字幕轨回落 | 继续由 `danmaku.Convert` / `danmaku.WriteFile` 生成 ASS 交 mpv 渲染 |

## 快捷键

| 操作 | 键 |
|---|---|
| 播放 / 暂停 | 空格 · p（小写，mpv 默认） |
| 快退 / 快进 5 秒 | ← / → |
| 音量 | ↑ / ↓ · 滚轮 |
| 静音 | M |
| 弹幕开关 | D |
| 全屏 | Enter · 双击画面 |
| 退出全屏 | Esc（嵌进桌面窗口、不全屏时 Esc 是返回媒体库） |
| 上一集 / 下一集 | Shift+P / Shift+N · PgUp / PgDn · 媒体键（上一曲 / 下一曲）。小写 p 仍是暂停，小写 n 不切集 |
| 「下一集」卡片：立即播放 / 取消 | Enter / Esc（只在卡片显示时；平时 Enter 是全屏、Esc 是退出全屏） |
| 出错卡片：重试 / 收起卡片 | Enter / Esc（收起后停在最后一帧） |
| 截图 | S |
| 窗口置顶 | T |
| 倍速 −0.25 / +0.25 / 复位 | [ / ] / Backspace |
| 右键菜单 | 右键 · Tab |
| 关闭（嵌进桌面窗口时 = 返回媒体库） | Q |

## 测试

- `internal/mpv/ui_test.go`：同步、清理旧文件、改回被改过的文件、启动参数。
- `internal/mpv/options_golden_test.go`：命令行 mpv 的启动参数逐字节钉死；`options_test.go`：libmpv 的渲染；
  `options_integration_test.go`：整表的值交给真 mpv 后原样读回（经 JSON IPC 设，与 `MPV_FORMAT_NODE` 同一条转换）。
- 看嵌入模式：照下面「看样子」起一个 mpv，经 IPC 设 `user-data/nagare/embedded`、`titlebar-inset`、`hidpi`，
  截图看顶栏；把光标移到播放键上与空白画面上，分别读 `user-data/nagare/capture`；Esc 在不全屏时 mpv 应以
  `quit` 退出，全屏时只退出全屏。命令行 mpv 下 `display-hidpi-scale` 读得到，宿主给的 `hidpi` 不生效 ——
  要看 2 倍，得在配置副本里让 `embed.lua` 观察一个不存在的属性来代替 `display-hidpi-scale`。
- `internal/mpv/integration_test.go` 的 `TestIntegration_RealMPVLoadsNagareUI`：真 mpv 用内置配置目录启动，
  触发截图快捷键，界面脚本要把消息发回来——脚本没加载起来或 Lua 报错就收不到。没装 mpv 时跳过。
- `internal/player/ui_test.go`：标题与副标题、界面消息改设置、截图文件名。
- 看样子：用 ffmpeg 造一段带章节的测试视频，`sub-add <ass> auto nagare-danmaku` 挂上弹幕，用 IPC 的
  `mouse <x> <y>` 移鼠标、`screenshot-to-file <path> window` 截带界面的窗口。`mouse` 只是模拟坐标：
  真实光标不在窗口上时，系统随后会报告鼠标离开，界面就会收起；要模拟点击，移过去 0.1 秒内就点。
- 看「下一集」卡片：IPC 发 `script-message-to nagare state <带 nav 的 json>` 与 `script-message-to nagare upnext <json>`，截图；`keypress ESC` / `keypress ENTER` 或点卡片上的按钮之后，从 IPC 读 `client-message` 事件，应收到 `nagare-event upnext-cancel` / `upnext-now`。出错卡片（`phase: error`）上 Enter 与「重试」应收到 `upnext-retry`，「关闭窗口」收到 `upnext-close`，Esc 收到 `upnext-cancel`。
- 看切集键：`keypress N` / `PGDWN` 收到 `next`，`keypress P` / `PGUP` 收到 `prev`；`keypress p` 只切换 `pause` 属性、不发 `nagare-event`，`keypress n` 什么都不发。
