# 通途（Tongtu）

[![CI](https://github.com/LostBeanBun/tongtu/actions/workflows/ci.yml/badge.svg)](https://github.com/LostBeanBun/tongtu/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/LostBeanBun/tongtu?label=release)](https://github.com/LostBeanBun/tongtu/releases/latest)

> 天堑变通途 —— 轻量的 Steam / GitHub 网络加速。

面向境内网络的 **Steam 社区**与 **GitHub 及其附属站点**加速工具（Windows x64、macOS arm64/amd64）：
用「干净解析 + 系统代理接管 + 无 SNI 反代」绕过 DNS 污染与 SNI 封锁。

> 📖 面向使用者的完整教程见 **[USAGE.md](USAGE.md)**。本文档偏原理与开发。
>
> ⚠️ **仅供个人学习与技术研究使用**，请勿用作其他用途。详见文末[使用范围与免责声明](#使用范围与免责声明)。

---

## 特性

- **本地正向代理**：白名单域名经干净 DoH 解析后直连，避免系统 DNS 被污染。
- **两种接管方式**（默认只开系统代理：不需要管理员、不需要装证书）
  - *系统代理模式*（默认开启）：接管浏览器等走系统代理的程序，**无需管理员权限**。
  - *无 SNI 反代*（默认关闭，需要时自行打开）：为 SNI 被封锁的域名走本地 MITM，根证书装进
    **当前用户**存储，同样**无需管理员权限**（详见下一条）。
- **无 SNI 反代（本地 MITM）**（默认关闭）：对 SNI 被封锁的域名在本地解密，出站拨号**剥离 SNI**，靠 `Host` 头路由；
  打开时会提示安装本地根证书，属于用户显式选择才启用的能力。
- **多来源优选 IP**：静态优选 + 远程优选（GitHub520）+ 多端点 DoH 并查。
- **启动预热**：启动后在后台把反代域名的候选竞速做完，第一个真实请求直接走快路径
  （实测 `store.steampowered.com` 冷启动首次 3.4 s → 预热后 0.89 s）。
- **不替你猜「为什么没生效」**：反代没启用会把原因（如「缺根证书，执行 `tongtu cert install` 后重启」）
  写进启动摘要、`tongtu status` 与窗口状态条，而不是只躺在日志里；窗口里的 `自检`
  进一步把「发现问题 → 解决它」放进同一个入口。
- **不用命令行也能配好**：装根证书、跑自检、开自启、暂停/恢复、打开配置、复制代理地址，
  全在窗口、菜单栏面板和托盘里点得动。
- **能加速自己的站点**：`config.yaml` 里加一行 `custom.domains`（或 `mitm_domains`）**保存即生效**，
  不用重启；通配写法也支持（`*.example.com`，走系统代理模式）。写错了会直接告诉你哪条不对。
- **一键暂停 / 定时恢复**：临时不想让通途接管网络时，点窗口的 `暂停`（或菜单栏面板的总开关 /
  托盘「暂停全部加速」），系统代理与反代一次全撤掉，进程继续待命；可选 15 分钟 / 30 分钟 /
  1 小时 / 2 小时到点自动恢复，也可以点 `恢复` 提前开回来。
- **与别的代理工具并存不乱改**：系统代理被 Clash / v2rayN 之类改写时会如实报成
  「已被其他程序接管」，退出时**不覆盖对方的设置**；`listen` / `control` 端口被占用时自动改用空闲端口，
  不会因为端口冲突就起不来。
- **开机自启**：Windows 写 HKCU Run，macOS 写 LaunchAgent，均无需管理员；`--hidden` 不显示界面。
- **零参数即开**：双击 exe（或不带子命令运行）就等同于 `start`，显示界面；
  Windows 点 × 只隐藏窗口，macOS 点菜单栏图标开/关面板。
- **双击不出现 cmd 窗口**：exe 以图形子系统编译，双击时 Windows 根本不会创建控制台窗口；
  从终端启动则照常在终端里看到日志，界面就绪后进程主动脱离控制台，**关掉那个终端窗口不会结束通途**。
- **异常退出不留错配置**：接管系统代理期间会拉起一个同名「监护进程」，
  主进程一旦崩溃或被强杀，它立刻把系统代理还原成原来的样子；注销 / 关机由窗口消息触发还原
  （进程被强杀来不及还原时，下次启动也会自动清理遗留状态）。
- **断电之后也能自愈**：接管期间在 `HKCU\...\RunOnce` 登记一次性的 `TongtuRecover`，
  监护进程每 1.5 秒巡检补写；下次登录时先把上一轮残留的系统代理 / 锁文件收干净，
  然后自己撤掉——只兜底一次，不留常驻项。断电、蓝屏、长按电源键都属于这一类。
- **假活自愈**：进程还在、界面还显示「运行中」但网络已经不通时（本地代理监听丢了、
  所有 DoH 端点失败），健康检查会自动重绑监听、重置 DNS 缓存并重新预热；
  系统代理若已被别的程序接管，只标记「降级」并说明原因，**不抢回、不覆盖**。
- **睡眠 / 换网自动恢复**：从睡眠唤醒、换 Wi-Fi、插网线、开关 VPN 后，自动作废旧网络的 DNS 与
  优选 IP 缓存、关闭空闲连接并重新预热；恢复动作串行化并防抖，
  同一次事件只执行一遍。
- **检查更新（只查不下载）**：托盘「检查更新」或 `tongtu version --check` 查 GitHub Releases；
  有新版本就问一句，点是打开 Release 页面。绿色单文件不做自动替换——在 Windows 上替换
  正在运行的 exe 不可靠，悄悄失败比不升级更糟。
- **CLI + 系统托盘**：托盘右键菜单承载全部可配置项，点一下即开/关并写回配置。
- **原生界面，不抢戏**：Windows 是一个标准系统窗口——一行状态 + 六个按钮
  （系统代理 / 无 SNI 反代 / 自检 / 暂停·恢复 / 配置 / 清空）+ 日志框，深浅色跟随系统；
  macOS 是菜单栏玻璃面板——顶部总开关，下面依次是系统代理 / 无 SNI 反代 / Steam / GitHub /
  开机自启开关，再是自检 / 打开配置 / 复制代理地址 / 退出。左键点菜单栏图标开/关面板，
  右键菜单仍是完整入口；深色 HUD 玻璃 + 16pt 圆角，Esc 或点面板外自动收起。

---

## 加速原理（A + B + C）

### A．干净解析 + 系统代理接管

系统 DNS 对受污染域名会返回假 IP（例如把 `steamcommunity.com` 解析到 Facebook 的地址）。本工具改用 **DoH（DNS over HTTPS）** 并查多个端点，并把结果作为直连候选：

- **系统代理模式**：本地代理接到 `CONNECT host:443` 后，用干净 IP 直连（不走系统 DNS）。
- **不走系统代理的程序**（如 Steam 客户端）：在它自己的设置里**显式指向本地代理** `127.0.0.1:19180`，
  同样走上面这条路径（不再改写系统 hosts）。

### B．无 SNI 反代（MITM）

GFW 会对特定域名做 **SNI 阻断**：同一 IP 换 SNI 即被 RST。既然 ClientHello 里的 SNI 是触发点，工具就：

1. 本地自签 CA 为白名单域名签发证书，对客户端**本地解密**（仅在 HTTPS 上）；
2. 出站时 `tls.Config{ServerName: ""}`，**ClientHello 不携带 SNI**；
3. 用原始 `Host` 头让上游按域名路由。

仅对配置 `mitm.domains` 列出的域名解密，**其余流量端到端隧道、不解密**。

预置的反代域名（打开「无 SNI 反代」后生效）：`*.steamcommunity.com`、`store.steampowered.com`、`avatars.steamstatic.com`、
`raw.githubusercontent.com`、`gist.github.com`、`github.com`。

> 名单是按实测结果定的，只收「真 SNI 被阻断、剥离 SNI 后按 Host 头仍能正常响应」的域名：
> - `store.steampowered.com` 真 SNI 直连会超时、或只收到十几 KB 就断流，反代后实测 **200**；
> - `avatars.steamstatic.com`（Steam 头像）直连被 RST，反代后正常；
> - `api.steampowered.com`、`cdn.steamstatic.com`、`login.steampowered.com`、`checkout.steampowered.com`
>   等未封锁 SNI，**保持隧道**，更快也更稳。
>
> ⚠️ 不要图省事写 `*.steampowered.com`：`login.steampowered.com` 剥离 SNI 后握手会**直接失败**
> （实测 `tls: internal error`），登录页会被一起弄坏。要加域名请逐个确认。
>
> 另外，`www` / `help.steamcommunity.com` 的干净 DoH 答案会落在不可达的机房（TCP:443 全超时），
> 因此 `dns.static_hosts` 里给了实测可用的兜底 IP；没有它就只有「竞速全部失败 → 十几秒后 502」。

### C．启动预热

反代的第一次访问要现查干净 DoH、再对多个候选 IP 逐个做 TCP + 无 SNI TLS 探测（冷状态 2–5 秒）。
启动后通途会在后台对白名单主机与反代域名做一遍**同样的**探测，命中的结果写进与真实请求
**共用**的优选缓存——于是你点开商店时直接走快路径。实测 `store.steampowered.com`：

| | 首次访问耗时 |
|---|---|
| 冷启动（预热前） | 3.4 s |
| 预热后 | 0.89 s |

预热是尽力而为，失败只记日志、不影响服务。

反代与 HTTP 转发路径还会删掉上游的 `Alt-Svc` 响应头：本地反代只监听 TCP，
留着它只会让浏览器去试注定失败的 QUIC（UDP:443），白等几秒。

---

## 环境要求

- Windows 10/11 x64
- macOS 11+（Apple Silicon arm64 或 Intel amd64；菜单栏应用，左键开/关玻璃面板，右键是完整菜单）
- 构建需 Go 1.21+；运行只需 `tongtu.exe`

## 构建

**推荐**：使用自带脚本（自动设置工具链与代理，注入版本号）：

```powershell
.\build.ps1                 # 生成 dist\tongtu.exe（版本号自动读取 VERSION）
.\build.ps1 -Version 0.0.9  # 临时指定版本号（不改 VERSION 文件）
```

或手动（**注意 `-H windowsgui`**：没有它就会编译成控制台程序，双击时会出现一个 cmd 窗口）：

```powershell
$env:PATH = "$env:LOCALAPPDATA\Programs\Go\bin;$env:PATH"
$env:GOPROXY = "https://goproxy.cn,direct"
go build -trimpath -ldflags "-s -w -H windowsgui -X main.Version=$(Get-Content VERSION -Raw).Trim()" -o dist\tongtu.exe .\cmd\tongtu
```

测试（跨平台可跑：Windows 专属部分用 `_windows.go` / `_other.go` 成对桩隔离，因此 Linux CI 也能 `go vet` 与编译）：

```powershell
go test ./...
go vet ./...
```

界面部分：`window_test.go` 在任意平台验证状态模型、状态指纹与日志排版；Windows 专属的
控制台 / 进程等待逻辑由 `windows_test.go` 覆盖；macOS 面板的开关映射与忙闲保护由
`window_darwin_test.go` 覆盖（darwin + cgo 下运行）。`go vet` 在 CI 的三个平台都会跑。

### 代码结构

```
cmd/tongtu/            CLI 入口 + 界面/托盘装配 + 监护进程
  root.go              cobra 命令树（start / stop / status / test / version / cert / autostart）与日志装配
  start.go             启动生命周期、窗口状态与动作注入、配置热生效
  ui.go                跨平台状态模型、日志排版、启动/自检摘要
  window_windows.go    Windows 原生窗口（状态行 + 六个按钮 + 日志框）
  window_darwin.go     macOS 菜单栏面板的 Go/C 桥与开关映射
  window_darwin.m/.h   AppKit 玻璃面板（NSVisualEffectView / NSSwitch / 淡入淡出）
  window_other.go      其他平台桩（无窗口，只保留托盘）
  platform_other.go    非 Windows 的控制台、对话框与系统集成
  guard.go             监护进程：主进程异常退出时还原系统设置
  guard_windows.go / console_windows.go  Windows 专属实现
internal/app/         核心编排：本地代理 + 系统代理接管 + 无 SNI 反代
internal/proxy/       正向代理（HTTP 转发 + HTTPS CONNECT，按白名单分流；含无 SNI 反代）
internal/clipboard/   剪贴板写入（窗口、面板与托盘共用）
internal/resolver/    DoH 解析（多端点、缓存、熔断）
internal/rules/       各服务的域名白名单（含用户自定义站点）
internal/selfcheck/   自检逻辑（干净解析 + 直连 + 经代理），CLI 与界面共用
internal/sysproxy/    系统代理接管与还原（Windows 注册表 / macOS networksetup / Linux 环境）
internal/mitm/        无 SNI 反代所需的本地根证书（CA）
internal/control/     仅回环的本地控制 API（status / mode / shutdown）
internal/tray/        托盘图标、右键菜单与共享动作（服务组 / 自启 / 装证书）
internal/units/       时长与流量格式化（窗口、面板、托盘共用）
internal/update/      检查更新：GitHub Releases API 查询与版本比较
internal/autostart/   开机自启（Windows Run / macOS LaunchAgent / Linux autostart）
internal/icon/        应用图标（托盘与窗口共用）
tools/genicon/        把图标重绘成多尺寸 ICO（开发工具）
tools/crash-test.ps1  崩溃防护验收：强杀主进程，验证系统状态被自动还原
tools/recover-test.ps1 断电自愈验收：杀监护 → 杀主进程 → `__recover`，断言状态干净且幂等
tools/soak-test.ps1   长时间浸泡测试（默认 24 小时）：采样内存/句柄/连接，结束时给出结论
tools/start-soak.ps1  后台启动浸泡（脱离终端运行），并把实例副本放在 LOCALAPPDATA
tools/uninstall.ps1   卸载清理：撤销自启、证书、RunOnce 与系统代理残留（可选删数据与 exe）
tools/release-notes.ps1 从 CHANGELOG 提取版本条目，生成 Release 说明
tools/verify-release.ps1 发布后核验：下载线上附件，对齐大小 / SHA-256 / 资产 digest / exe 版本
tools/add-defender-exclusion.ps1 给本机开发目录加 Defender 排除项（需管理员，仅用于验收）
tools/speed-test.ps1  加速效果对照：直连 / 经代理 / 系统代理通道三路 TTFB+吞吐，多轮取最好
tools/accel-matrix.ps1 加速归因矩阵：系统DNS / 干净IP / 经通途 / 无SNI出站四路对照，代理回归非零退出
tools/nosni-probe/     无 SNI 出站探针（Go）：反代出站半边的独立复验，供矩阵 D 路调用
.github/workflows/    CI（格式/静态检查/跨平台测试）与 Release（打 tag 自动构建发布）
VERSION               版本号（唯一权威来源，见 bump.ps1 / CHANGELOG.md）
```


### 图标与清单资源

`cmd/tongtu/rsrc_windows_amd64.syso` 是编译进 exe 的 Windows 资源段：图标（资源管理器 / 任务栏 /
Alt+Tab 里显示的那个）与应用程序清单（`cmd/tongtu/tongtu.manifest`，请求 comctl32 v6）。
图标由 `internal/icon/icon.ico` 生成，已随仓库提供，**平时构建不需要任何额外工具**。

改了图标或清单后按下面两步重新生成（`rsrc` 只在重新生成时需要）：

```powershell
go run ./tools/genicon internal/icon/icon.ico      # 重绘 ICO（16/32/48 三档）
go install github.com/akavel/rsrc@latest           # 只需一次，安装资源编译器
rsrc -arch amd64 -ico internal/icon/icon.ico -manifest cmd/tongtu/tongtu.manifest -o cmd/tongtu/rsrc_windows_amd64.syso
```

---

## 版本与变更记录

版本号遵循[语义化版本](https://semver.org/lang/zh-CN/)，唯一的权威来源是仓库根目录的
[`VERSION`](VERSION)：

```powershell
.\bump.ps1 patch   # 修 bug、小改动       0.0.1 -> 0.0.2
.\bump.ps1 minor   # 新增功能、行为有变化  0.0.2 -> 0.1.0
.\bump.ps1 major   # 达到可发布状态       0.4.0 -> 1.0.0
```

`bump.ps1` 会同时改写 `VERSION` 与 `cmd/tongtu/root.go`（`cli_test.go` 保证两者不漂移），
`build.ps1` 自动读取 `VERSION` 并把版本号写进 exe（`tongtu version` 可见）。
每个版本的改动记在 [CHANGELOG.md](CHANGELOG.md)；`0.0.x` 属开发期，配置与命令行为都可能变，
到 `1.0.0` 才承诺向后兼容。

### 发布与升级

重要版本会打 `vX.Y.Z` tag，推上去后由 [`.github/workflows/release.yml`](.github/workflows/release.yml)
自动完成：跑质量门 → 构建 Windows、macOS 与 Linux 产物 → 生成 `SHA256SUMS.txt` 与发布说明 → 发布 GitHub Release。macOS 构建分别在 Apple Silicon 与 Intel runner 上执行。

macOS 发布默认生成未签名应用。需要给下载用户提供免手动绕过 Gatekeeper 的构建时，在仓库 Actions Secrets 中配置 `MACOS_CERTIFICATE_P12`（Developer ID Application 证书的 Base64）、`MACOS_CERTIFICATE_PASSWORD`、`MACOS_SIGNING_IDENTITY`、`APPLE_ID`、`APPLE_TEAM_ID` 与 `APPLE_APP_PASSWORD`。凭据完整时流水线会签名、验证、公证并装订票据；凭据未配置时保留未签名包，配置不完整时构建失败。
CI（[`ci.yml`](.github/workflows/ci.yml)）在每次 push / PR 时跑 gofmt、vet、staticcheck、跨平台编译与测试。

升级方式（绿色单文件，没有安装器）：

1. 托盘右键「检查更新」，或执行 `tongtu version --check`；有新版本时打开 Release 页面。
2. 下载 `tongtu-X.Y.Z-windows-x64.exe`，用 `SHA256SUMS.txt` 校验：

   ```powershell
   Get-FileHash .\tongtu-X.Y.Z-windows-x64.exe -Algorithm SHA256
   ```

3. 退出通途（托盘右键「退出」或 `tongtu stop`），用新 exe 覆盖旧的，再启动。
   `%APPDATA%\tongtu` 里的配置、证书与日志都会保留；配置版本升级时会先备份、再保留你的设置升级。

> 不做「自动下载替换」：在 Windows 上替换正在运行的 exe 不可靠，静默失败比不升级更糟。

发布后可以用一条命令核验线上附件（大小、`SHA256SUMS.txt`、资产 digest、exe 自报版本）：

```powershell
.\tools\verify-release.ps1                  # 核验 VERSION 对应的发布
.\tools\verify-release.ps1 -Version 0.11.0  # 核验指定版本
```

它会直接下载 Release 上的附件再比对，不依赖本地构建产物；任何一项不一致都以非零退出码结束。
Release 流水线在发布完成后也会自动跑同一个脚本，核验不通过就让本次发布变红。

### 1.0 兼容性承诺（从 1.0.0 起）

`1.0.0` 之后只做向后兼容的增量。下面这些是对外契约，改名、删除或改变语义必须抬 major 并写明迁移方法：

- **命令与全局标志**：`start` / `stop` / `status` / `test` / `cert install|status|uninstall` /
  `autostart on|off|status` / `version`，以及 `--config`、`--no-sysproxy`、
  `--no-mitm`、`--no-tray`、`--hidden`、`--json`、`--check`。`--config` 与四个启动开关
  是根命令的全局标志（`tongtu --hidden` 与 `tongtu start --hidden` 等价）；
  `--json` 属于 `status`、`--check` 属于 `version`。新增命令或标志不受限制。
- **退出码**：成功为 `0`，失败为非 `0`。脚本请只判断「是否为 0」，不要依赖具体的非零值。
- **配置文件**：`%APPDATA%\tongtu\config.yaml` 的 `version: 5` 与「配置说明」里列出的键。
  版本升级只补新键、修正已知错误值，不会重置你显式写过的设置；升级前会备份为
  `config.yaml.vN.bak`。未知键会被忽略，并在下次保存时丢失（不要用它存自己的数据）。
- **数据位置**：配置、CA、日志仍在 `%APPDATA%\tongtu`，覆盖 exe 不会删除它们；
  允许新增文件，但不会无故改名或搬走。
- **系统状态边界**：任何异常退出后不留下错误的系统代理；不抢回被其他程序接管的系统代理；
  不自动下载替换 exe；不上传任何遥测数据。

不在契约内（可随版本变化，不算破坏性变更）：

- `__guard` / `__recover` 等内部命令，以及控制端口 `/status`、`/mode`、`/shutdown` 的具体形状；
- 托盘菜单与窗口控件的具体位置、尺寸与绘制细节（只承诺功能可达、键盘可操作）；
- 日志与提示文本的具体措辞；
- `tools/` 下验收脚本的参数与输出格式。

上面的承诺由 `cmd/tongtu/contract_test.go` 与 `internal/config/contract_test.go`
在 CI 里逐条执行（命令树、全局标志、退出码、配置 `version` 与键集合、数据位置、
出网白名单）：改坏任何一条，测试直接变红。要改契约本身，先改本节并抬 major，
再改这两个文件。

## 快速开始

### 默认：系统代理模式（推荐，无需管理员、无需证书）

```powershell
dist\tongtu.exe start
```

默认**只接管系统代理**：浏览器等走系统代理的程序即可访问 GitHub 及其附属站点；
Steam 社区是 SNI 阻断，还需要打开下面的「无 SNI 反代」（系统代理救不回 SNI 阻断）。
不会提示安装根证书——反代需要你自己打开（见下）。
`--no-sysproxy` 可以临时关掉系统代理（本次启动有效，不改配置）。

查看状态 / 停止：

```powershell
dist\tongtu.exe status
dist\tongtu.exe stop             # 还原系统代理
```

### 不走系统代理的程序（如 Steam 客户端）

Steam 客户端这类不读系统代理的程序，可以在它自己的设置里**显式指向本地代理**：
代理地址 `127.0.0.1:19180`（例如 Steam 设置里的代理项）。指过去之后它与浏览器走同一条
「干净 DoH 解析 + 直连」路径，**不需要管理员、不改系统 hosts**。

> 若该域名的 SNI 也被阻断（`steamcommunity.com` 系），还需要打开下面的「无 SNI 反代」——
> SNI 阻断只有反代能解。

### 无 SNI 反代（默认关闭，需要根证书）

对 SNI 被封锁的域名（如 `store.steampowered.com`）做本地解密 + 出站剥离 SNI。
先在窗口里点 `无SNI反代`，或托盘右键 →「无 SNI 反代」；打开时会提示安装本地根证书
（安装到**当前用户** Root 存储，无需管理员）。也可以先手动执行：

```powershell
dist\tongtu.exe cert install
```

> 反代域名名单已经预置好，打开开关后立刻可用；不需要反代时保持关闭即可，其余流量端到端隧道、不解密。

### 验证效果

```powershell
dist\tongtu.exe test steamcommunity.com github.com
```

---

## 命令参考

| 命令 | 说明 |
|---|---|
| `tongtu`（不带参数） | 等同 `tongtu start`——双击 exe 即为此 |
| `tongtu start` | 启动服务（`--no-sysproxy` / `--no-mitm` / `--no-tray` / `--hidden`） |
| `tongtu stop` | 停止服务并还原系统代理 |
| `tongtu status` | 查看运行状态（`--json` 输出原始 JSON） |
| `tongtu test [域名...]` | 测试干净解析、TCP 连通性与经代理的 HTTPS 访问 |
| `tongtu cert install` | 生成（如不存在）并安装本地根证书 |
| `tongtu cert status` | 查看证书状态 |
| `tongtu cert uninstall` | 移除本地根证书（幂等） |
| `tongtu autostart on` | 开启开机自启（写入 HKCU Run 键，当前用户身份，无需管理员） |
| `tongtu autostart off` | 关闭开机自启 |
| `tongtu autostart status` | 查看开机自启状态 |
| `tongtu version` | 显示版本号（`--check` 联网检查是否有新版本，只查不下载） |

全局标志：`--config <路径>`（默认 `%APPDATA%\tongtu\config.yaml`）。
`--no-tray` / `--no-sysproxy` / `--no-mitm` / `--hidden` 挂在根命令上，
所以 `tongtu --no-mitm` 与 `tongtu start --no-mitm` 等价。

### 系统托盘

不带参数运行（或双击 exe）后，托盘右键菜单承载**全部可配置项**，点一下即开/关，
改动立即生效并写回 `config.yaml`：

```
通途 网络加速
────────────────
暂停全部加速
暂停定时              ▸
────────────────
系统代理模式          [✓]
无 SNI 反代            [ ]
────────────────
加速 Steam            [✓]
加速 GitHub           [✓]
────────────────
开机自启              [✓]
────────────────
显示/隐藏窗口（macOS 为面板）
打开配置文件
打开配置目录
复制代理地址
检查更新
────────────────
退出
```

- 最上面的「暂停全部加速」在暂停后变成「恢复全部加速」：撤掉系统代理与反代，
  进程继续运行；恢复时按**当前配置**原样开回来（不会重新猜你想开哪几项）。
- 「暂停定时」子菜单提供 15 分钟 / 30 分钟 / 1 小时 / 2 小时四档，到点自动恢复；
  剩余时间写在托盘悬停提示里（`已暂停（12 分钟后自动恢复）`），也可以随时点
  「恢复全部加速」提前恢复。
- 菜单中的勾选状态每 3 秒与运行时同步（也能反映控制 API 的改动与启动时的接管失败）。
- **新安装默认只勾选「系统代理模式」**：它不需要管理员、不需要证书，装好就能用。
  `无 SNI 反代`（需根证书）需要你主动点一下才开启，
  之后同样会写回配置；不需要时保持关闭即可。
- **鼠标悬停在托盘图标上**就能看到实时状态与流量，不用打开窗口：
  `通途 Tongtu · 运行中（已运行 1 小时 23 分）· 系统代理✓ · 反代✗ · ↓1.2M ↑340K`
  （体积用紧凑写法，提示行只有一行宽）。暂停时状态词写「已暂停」。
- **「检查更新」只查不下载**：联网查 GitHub Releases，结果用弹框告诉你（已是最新 / 发现 vX.Y.Z）；
  有新版本时点「是」打开 Release 页面，由你自己下载。查询失败会说清是网络问题还是仓库还没有发布版本。
- 所有菜单操作失败都会弹出提示框（开机自启没有界面时同样可见）。
- **双击 exe 启动后显示的是通途自己的窗口**（承载启动信息与运行日志，不是黑底控制台），
  **双击时不会出现 cmd 窗口**：exe 以图形子系统编译。**点窗口的 × 只是隐藏窗口**，
  服务与托盘继续运行。想再看界面：左键点托盘图标（只显示、不隐藏），或托盘右键 →「显示/隐藏窗口」。
  （控制台窗口做不到「只关窗口」：Windows 在控制台窗口被关闭时会直接结束该进程，
  `CTRL_CLOSE_EVENT` 拦不住；所以双击启动改用 GUI 窗口。）
- **退出**只能走托盘右键「退出」或 `tongtu stop`。
- **从终端启动**（`tongtu` 或 `tongtu start`）：日志先打在终端里；界面与托盘就绪后进程会
  **主动脱离控制台**，此后**关闭该终端窗口不再影响通途**（终端里也不再收到 `Ctrl+C`，
  请用托盘「退出」或 `tongtu stop`）。`--no-tray` 时刻意保留终端作为唯一界面。

### 通途窗口（界面）

Windows 窗口只做三件事：显示当前状态、提供六个常用动作、显示运行日志。

```
┌──────────────────────────────────────────────────────────────────────┐
│ 通途 Tongtu 1.0.0 · 运行中  (服务组 steam、github · 活跃隧道 0 …)   │
│ [● 系统代理] [○ 无SNI反代] [自检] [暂停] [配置] [清空]              │
│ 15:07:02  信息  已启用系统代理模式                                  │
│ …                                                                    │
└──────────────────────────────────────────────────────────────────────┘
```

- 六个按钮直接对应托盘菜单：`系统代理` / `无SNI反代` 是开关（`●` 开、`○` 关），
  `暂停` 会切成 `恢复`，`配置` 用系统默认程序打开 `config.yaml`，`清空` 只清窗口日志、不动磁盘文件。
- 打开无 SNI 反代时如果还没装根证书，会先问一次；取消就保持原样。
- 状态每 3 秒刷新；日志区支持 `Ctrl+A` / `Ctrl+C`，右键有「复制 / 全选 / 复制代理地址 / 清空日志」。
- 点 × 只隐藏窗口，服务和托盘继续运行；左键托盘图标重新显示。
- 窗口跟随 Windows 深浅色；没有自绘卡片或图表，系统控件是什么样就什么样。

macOS 不提供日志窗口，而是菜单栏上的玻璃面板：

```
┌──────────────────────────────┐
│ 通途                       ● │  ← 总开关（暂停 / 恢复）
│ ● 运行中                     │
│ steam、github · 0 隧道 · ↓…  │
│ ──────────────────────────── │
│ 系统代理                  ●  │
│ 无 SNI 反代               ○  │
│ ──────────────────────────── │
│ 加速服务                     │
│ 加速 Steam                ●  │
│ 加速 GitHub               ●  │
│ ──────────────────────────── │
│ 开机自启                  ○  │
│ ──────────────────────────── │
│ 自检                         │
│ 打开配置文件                 │
│ 复制代理地址                 │
│ 退出                         │
└──────────────────────────────┘
```

- 左键或右键点菜单栏图标均可开 / 关面板。`Esc` 或点面板外自动收起。
- 面板是跟随系统浅色/深色外观的玻璃面板 + 16pt 圆角：macOS 26 起直接用系统的 Liquid Glass（`NSGlassEffectView`，
  会随背后内容折射），更早的系统回退到 `NSVisualEffectView` 的弹出玻璃。开关与文字都是系统控件。
- 顶部总开关等于托盘「暂停全部加速 / 恢复全部加速」；操作完自动刷新。
- 自检结果与错误提示用系统原生对话框显示；复制代理地址成功后直接收起面板，不再多弹一个提示框。
- 日志仍写入 `~/Library/Application Support/tongtu/tongtu.log`。

### 开机自启

```powershell
tongtu autostart on              # 无需管理员：写入 HKCU Run 键，登录时以当前用户启动（系统代理模式）
tongtu autostart off
tongtu autostart status
```

- 自启命令为 `tongtu.exe start --hidden`（不显示界面窗口，只保留托盘图标）。
- `--hidden` 仍会创建一个**不可见的窗口**：注销 / 关机时系统通过它（`WM_QUERYENDSESSION`）
  通知通途先还原系统代理，避免「关机时留下指向本地代理的注册表项」。
- 若要在开机后自动为 **Steam 客户端**加速：在窗口 / 托盘里打开「无 SNI 反代」并装好根证书，
  再按「快速开始」里「不走系统代理的程序」的接入说明，把客户端的代理指向 `127.0.0.1:19180`
  （客户端设置只需做一次）。
- `--hidden` 是**非交互启动**，不会弹出任何询问框：反代只按配置里已打开的开关执行；
  若配置里开着反代而本机还没装根证书，反代不会启用（`tongtu status` 会写明原因，或手动执行一次 `tongtu cert install`）。

---

## 配置说明

`%APPDATA%\tongtu\config.yaml`（带版本号，升级时先备份为 `config.yaml.vN.bak`，再保留用户设置升级）：

```yaml
version: 5
listen: 127.0.0.1:19180        # 本地代理监听（被占用时自动改用空闲端口）
control: 127.0.0.1:19181       # 控制 API（仅回环；被别的程序占用时自动换口并写回本文件）
system_proxy: true             # 启动时接管系统代理（默认开启：无需管理员 / 证书）
services: [steam, github]      # 启用的服务组
dns:
  endpoints:                   # DoH 端点（境内可达者在前）
    - https://doh.pub/dns-query
    - https://223.5.5.5/resolve
    - https://dns.alidns.com/resolve
    - https://1.1.1.1/dns-query
    - https://8.8.8.8/dns-query
  timeout_sec: 5
  cache_min_sec: 60
  cache_max_sec: 600
  remote_hosts:                # 远程优选 IP 列表（hosts 格式）
    - https://raw.hellogithub.com/hosts
  static_hosts:                # 静态优选 IP，优先级最高
    gist.github.com:          [140.82.112.3, 140.82.113.3, 140.82.114.3]
    github.com:               [140.82.112.3, 140.82.113.3, 140.82.114.3]
    steamcommunity.com:       [104.89.103.51, 184.30.89.225]
    www.steamcommunity.com:   [104.89.103.51, 184.30.89.225]
    help.steamcommunity.com:  [104.89.103.51, 184.30.89.225]
mitm:
  enabled: false               # 无 SNI 反代（默认关闭；需先装根证书，按需打开）
  auto_cert: true              # 打开反代时提示安装本地根证书
  domains:                     # 需要本地解密的域名（支持 "*.example.com"）
    - '*.steamcommunity.com'
    - store.steampowered.com   # 真 SNI 直连被阻断
    - avatars.steamstatic.com  # 头像：直连 RST
    - raw.githubusercontent.com
    - gist.github.com
    - github.com
log:
  level: info                  # debug / info / warn / error
  file: ""                     # 空=默认写 %APPDATA%\tongtu\tongtu.log；off/none/- = 不写文件
custom:                        # 你自己的站点（改完保存即生效，不用重启）
  domains:                     # 走系统代理模式（浏览器等走系统代理的程序）
    - my.site.com
    - '*.example.com'          # 通配写法也进白名单
  mitm_domains:                # 额外走无 SNI 反代（SNI 被阻断的站点），也会自动进白名单
    - blocked.site.com
```

> 日志默认就落盘（`tongtu.log`，约 5 MB 一轮、保留 3 份），排查问题时不用先改配置。
> 界面窗口（通途自己的窗口）里**始终**能看到日志，与控制台、文件互不影响；
> 想关掉文件日志就把 `file` 设成 `off` / `none` / `-`。

> `custom` 里的规则会在加载时规范化（转小写、去空白、去重），写错（带协议 / 端口 / 路径、
> 通配位置不对）会直接报错说明哪一条不对。**改完保存即生效**：进程每 2 秒看一次配置文件，
> 变了就把「服务组 / 自定义站点 / 反代域名」重新应用一遍并写一条「配置已热生效」；
> 端口、DNS 端点、日志级别这类要重建组件的字段仍需重启。

> 新增的内置默认 `dns.static_hosts` 与 `mitm.domains` 会在加载时**合并**进已有配置（保留你的自定义项）。

> **默认只开系统代理**（`system_proxy: true`、`mitm.enabled: false`）：
> 新安装不需要管理员、不需要证书就能用。无 SNI 反代在托盘 / 窗口里打开后会写回这里，
> 下次启动沿用；旧配置里已经写明的开关**不会**被升级改动。

---

## 证书说明

- 证书与私钥：`%APPDATA%\tongtu\ca.crt` / `ca.key`。
- 安装目标：**当前用户**受信任的根证书存储（`certutil -user -addstore Root`），**无需管理员权限**。
- 仅用于本地 MITM；`tongtu stop` / `cert uninstall` 可移除。
- Firefox 使用独立证书库，需在「设置 → 隐私与安全 → 证书」手动导入 `ca.crt`。

---

## 系统状态的接管与还原

tongtu 会临时修改**系统代理**，因此会尽最大努力保证"停下来就干净"——
**无论进程怎么退出，都不会留下指向已停止代理的错误配置**：

| 退出方式 | 谁来还原 | 时机 |
|---|---|---|
| `tongtu stop` / 托盘「退出」 | 主进程自己 | 立即 |
| `Ctrl+C`（终端启动时） | 主进程自己 | 立即 |
| 点窗口的 × / Alt+F4 | **不退出程序**，只隐藏窗口 | — |
| 关闭启动它的终端窗口 | 界面就绪后进程已脱离控制台，**不受影响** | — |
| **注销 / 关机** | 窗口收到 `WM_QUERYENDSESSION` → 主流程还原（最多等 4 秒）后才放行结束会话 | 会话结束前 |
| **崩溃 / 被任务管理器强杀** | **监护进程**（同名 exe 的隐藏子进程）等到主进程退出后立即还原 | 毫秒级 |
| 断电 / 蓝屏 / 直接拔电 | 无法执行任何代码；接管期间登记的 `RunOnce` 自愈项会在**下次登录**时清理一次并自撤 | 下次登录或下次 `start` / `stop` |

细节：

- **监护进程**：一旦接管了系统代理，主进程就拉起 `tongtu.exe __guard --guard-pid <pid> --guard-token <token>`。
  它只做一件事——等待主进程句柄进入已通知状态，然后调用与「下次启动」相同的清理逻辑。
  清理是**幂等**的：如果主进程已经优雅还原过，它就是空操作（不会误动新实例的状态）。
- **令牌防误清**：`%APPDATA%\tongtu\guard.json` 记录「当前这轮接管」的令牌。新实例启动时会先改写令牌，
  于是上一轮残留的监护进程会发现"已经换人"而选择什么都不做。优雅退出时主进程会**回收自己的令牌**
  （比对 PID + 令牌，因此绝不会删掉刚启动的新实例写下的令牌）；若上一轮连令牌都没来得及回收
  （监护进程被一起带走），下次启动会识别出"主人已经不在了"并顺手回收、记进 `guard.log`。
- **监护进程也可能被限制**：某些启动方式（IDE、CI、任务计划、被作业对象包住的终端）下，
  子进程无法脱离作业对象，会随主进程一起被结束——此时崩溃防护实际失效。通途检测到这种情况会在
  日志里告警，并在启动摘要里显示「崩溃防护：受限（…异常退出要等下次启动才还原）」，不会让人误以为万无一失。
- **断电自愈（RunOnce）**：监护进程还活着才能兜住崩溃；连机器都断电了就没人执行清理。
  为此接管系统期间会在 `HKCU\Software\Microsoft\Windows\CurrentVersion\RunOnce` 登记
  `TongtuRecover = "<exe>" __recover`（当前用户权限，不需要管理员），监护进程每 1.5 秒巡检一次，
  被别的清理软件删掉就补回来（值相同不写注册表）。下次登录时 Windows 执行它：
  清理上一轮残留的系统代理 / `guard.json`，然后**自己删掉 RunOnce**，只兜底一次。
  暂停、手动关掉接管、正常退出、监护进程完成还原后都会立即撤销这一项。
  `__recover` 是幂等的——发现还有活着的持有者（例如只是界面崩了、服务仍在跑）就什么都不做。
- **自己验证一遍**：`.\tools\crash-test.ps1` 会快照当前网络设置 → 启动 → `taskkill /F` 强杀主进程 →
  断言系统代理 / guard.json / 残留进程都在规定时间内清理干净 → 打印检查表并还原快照。
  它还会区分「环境限制」与「代码问题」（前者会看到 `guard.log` 里提到作业对象）。
- **状态文件**：接管前的系统代理原值存在 `%APPDATA%\tongtu\sysproxy.json`，
  还原即"按文件里的原值写回"。
- **状态文件原子写 + 损坏兜底**：`sysproxy.json` 用"临时文件 + 改名"写入，不会出现半截内容。
  万一它还是损坏了（断电正好撞上写入、磁盘满），启动 / 停止时会做**安全兜底**：如果系统代理此刻
  指向一个**没人监听的本地端口**（崩溃遗留的典型形态），就把代理关掉、让系统回到直连，并在日志里
  说明"原值已无法恢复"——而不是留下一个永远连不上的代理。端口上还有人在听（可能是你自己的
  Clash）或指向外部地址时，通途不猜、不动。
- **接管失败会回滚**：写注册表只有一部分成功时，立刻按刚抓到的原值回滚，不留半成品状态。
- **监护进程在接管之前就位**：改注册表发生在启动流程里，监护进程提前拉起，
  连"刚启动就崩溃"这段窗口也有兜底。
- **不动你原有的「跳过代理」列表**：接管系统代理时，通途把 `localhost;127.0.0.1;::1;<local>`
  **合并**进你已有的 `ProxyOverride`（而不是整段替换），因此运行期间你配的内网绕过项
  （如 `192.168.*`、`10.*`、`*.corp.local`）照常生效；停止后再按 `sysproxy.json` 逐字还原。
- **被别人顶掉时不抢也不覆盖**：运行期间若有别的程序（Clash / v2rayN / 公司 VPN 客户端等）改写了系统代理，
  通途会把状态如实报成「系统代理：关（已被其他程序接管）」（窗口状态条、托盘 tooltip 与 `tongtu status` 同步），
  退出时**不动对方的设置**——只有当注册表里仍是我们写入的地址、且代理仍是开启状态时才按 `sysproxy.json` 还原。
  想重新拿回来：点一下托盘的「系统代理」开关即可（以当前值作为新的"原值"重新接管）。
- **端口被占用自动换口**：`listen` / `control` 被别的程序占住时不会启动失败——
  代理端口改用同主机的空闲端口（系统代理指向实际端口，对用户透明，摘要里显示的是实际端口）；
  控制端口同样换端口并**写回 `config.yaml`**（否则 `tongtu status` / `stop` 会找不到这个实例）。
  两种情况都会留一条 WARN 日志。控制端口的"这是别人"判断只对**确实是别的 HTTP 服务**生效：
  端口被非 HTTP 程序占住时，为安全起见仍按「tongtu 已在运行」处理，避免误起第二个实例。
- **遗留清理先确认"没人管了"**：清理（启动兜底与 `tongtu stop` 的兜底分支）之前先看两件事——
  状态文件里记的代理地址是否还连得上（还连得上就说明那轮接管的进程仍在跑，代理端口是它开的），
  以及 `guard.json` 里的主进程是否还活着。任一成立就整轮跳过：否则会把**另一个实例**正在用的
  系统代理静默清掉，而对方界面照旧显示「已启用」。多实例（换了控制端口/配置文件）时尤其重要。
- 监护进程只在**确实接管了系统状态**时才会存在（托盘里手动打开开关时也会自动补上），
  不接管时不会多一个进程。

因此：**不运行时不会残留任何接管状态**；进程退出后不占用 CPU/内存（监护进程完成还原后自行退出）。

## 卸载

通途是绿色单文件，但它在系统里留下过自启、证书、RunOnce 与接管状态，建议按顺序撤销，
而不是只把 exe 拖进回收站——否则可能出现「开机时冒出一个报错」或「浏览器还指着一个不存在的代理」。
仓库自带脚本把这些步骤按顺序做完，并逐条报告结果：

```powershell
.\tools\uninstall.ps1                    # 停实例 + 撤销自启、证书、RunOnce、代理残留（保留 exe 与配置）
.\tools\uninstall.ps1 -Purge             # 连 %APPDATA%\tongtu（配置 / 证书 / 日志）一起删
.\tools\uninstall.ps1 -Purge -RemoveExe  # 彻底删除
```

- 默认**不删** exe 与配置：误删配置的代价比多点一次高。
- 证书装在「当前用户」存储，撤销不需要管理员；唯一例外是清理 0.11 及更早版本写进系统 hosts 的残留（新版不再改写），权限不够时脚本会点明该怎么做。
- `-KeepCert` 可保留本地根证书（例如你还要用别的工具复用同一套 CA）。
- 手工卸载的顺序与每一步在做什么，见 [USAGE.md 的「卸载」](USAGE.md#卸载)。

## 已知限制

- **github.com 主站可能被限速**：这是网络层速率限制，非代理问题；可达性由无 SNI 反代保证。
- **个别域名的干净 DoH 答案不可达**：例如 `www` / `help.steamcommunity.com` 会解析到国内打不通的机房，
  这类域名由 `dns.static_hosts` 的实测兜底 IP 兜住；如果你的线路也打不通，换成自己实测可用的 IP 即可。
- **1.1.1.1 / 8.8.8.8 在境内通常不可达**：仅作后备；本工具有端点熔断，失败端点会在冷却期内被跳过。
- **SNI 封锁是间歇性的**：网络窗口可能变化，工具会按 DNS 污染/封锁情况自动选择候选 IP。
- **QUIC / HTTP-3（UDP:443）不在加速范围内**：系统代理只覆盖 TCP。反代路径已剥离
  上游的 `Alt-Svc`，避免浏览器去试注定失败的 QUIC；但浏览器仍可能对少数站点自行尝试 HTTP/3
  （表现为首次加载多几秒后回退 TCP），如需彻底关闭请在浏览器里停用 QUIC。
- **只有 AAAA 记录的域名依赖本机 IPv6 出口**：DoH 在查不到 A 记录时会继续查 AAAA，
  这类域名也能拿到干净解析（不再依赖系统 DNS）；但出站仍需本机 IPv6 路由可达，
  且预热 / 自检的取址口径只认 IPv4（`LookupPublic`），它们不参与预热。

---

## 故障排查

- **curl 报 `CRYPT_E_NO_REVOCATION_CHECK`**：schannel 对本地 CA 无吊销点。加 `--ssl-no-revoke`（浏览器与 Steam 客户端无此问题）。
- **某个站点失败**：在终端执行 `tongtu test <域名>`：`解析IP(干净)` 是否被污染、
  `TCP:443` 是否可达、`直连HTTPS`（真 SNI）是否被阻断、`经代理` 是否正常、`无SNI反代`（✓/–）有没有命中。
  典型结论：
  - 直连失败 + 经代理成功 + 反代为 ✓ → 正常，就是这个域名必须走反代；
  - 直连失败 + 经代理也失败 + 反代为 – → 该域名也需要反代，把它加进 `mitm.domains`（注意逐个验证，
    别用 `*.steampowered.com` 这种通配）；
  - TCP:443 不可达 → 候选 IP 不可用，加入 `dns.static_hosts` 固定一个实测可用的 IP。
- **改坏了配置**：删除/改名 `config.yaml`，下次启动会按默认重建；历史版本在 `config.yaml.vN.bak`。
- **状态显示「系统代理：关（已被其他程序接管）」**：说明运行期间有别的程序改写了系统代理（Clash / v2rayN /
  公司 VPN 客户端等）。此时通途的代理其实已经不在生效路径上，并且**退出时不会覆盖对方的设置**。
  要么关掉那个程序，要么点一下托盘的「系统代理」开关把接管拿回来（会以当前值作为新的"原值"）。
- **日志里出现「端口被占用，已改用空闲端口」**：`listen` / `control` 被别的程序占住了，通途自动换到了空闲端口
  并继续运行（控制端口的新值会写回 `config.yaml`，所以 `tongtu status` / `stop` 照常可用）。
  若想让端口固定下来，改 `config.yaml` 里的 `listen` / `control` 即可。
- **双击后没看到窗口？** 先看任务栏是否已经打开（点 × 只是隐藏）；也可能是启动失败：
  图形子系统下没有终端，失败信息会以**系统对话框**弹出，
  同时默认就有一份文件日志在 `%APPDATA%\tongtu\tongtu.log`。
- **关掉终端后进程还在？** 这是**预期行为**：界面就绪后通途会主动脱离控制台，避免"关终端＝被杀进程"。
  要退出请用托盘右键「退出」或 `tongtu stop`。
- **怎么确认没有残留？** 检查 `HKCU\Software\Microsoft\Windows\CurrentVersion\Internet Settings` 的
  `ProxyEnable` 是否为 `0`，以及 `%APPDATA%\tongtu` 下是否还有 `sysproxy.json` / `guard.json`。
  有残留时执行一次 `tongtu stop` 即可清理。
- **Windows Defender 报 `Behavior:Win32/Impact.A!ml` 并把 exe 隔离**：这是行为启发式的误报。
  通途会改写系统代理、登记断电自愈项（RunOnce）和开机自启，这些正是「改动系统设置」的典型组合，
  未做代码签名的 exe 更容易被判定。处理顺序：在 Defender 的「保护历史记录」里还原被隔离的文件 →
  把 exe 所在目录加入排除项 → 有条件时向 Microsoft 提交误报（附上 exe 与 Release 页的 SHA-256）。
  **不要**为了运行通途而关闭整个实时保护。仓库里提供了 `tools/add-defender-exclusion.ps1`
  （需管理员）用于本机开发验收时一次性排除仓库目录与浸泡目录。

---

## 使用范围与免责声明

**本项目仅供个人学习与技术研究使用，请勿用作其他用途。**

- 做这个项目的目的是学习 Go 网络编程、Windows 桌面程序开发，以及 TLS 反代（出口剥离 SNI）的原理与
  工程细节；代码里保留了大量「为什么这么做」的注释与回归测试，希望对你自学也有用。
- 请**不要**把它用于商业用途，也**不要**用它访问或传播违法内容；使用时请遵守当地法律法规，以及
  Steam、GitHub 等相关网站的服务条款。
- 它会在你的机器上**临时修改系统代理**，并在启用无 SNI 反代时**安装一张本地根证书**。
  这些行为都可查、可关，退出时会还原（见上文「系统状态的接管与还原」），但请确认你理解它们。
- 加速效果取决于你的网络环境与上游状态，作者不保证可用性；因使用本项目造成的任何直接或间接后果，
  由使用者自行承担，作者不提供担保与支持承诺。

---

## 致谢

代理、DoH 解析、系统代理接管、MITM 反代、窗口与托盘这些部分，都是直接调用 Go 标准库与 Windows API
实现的；而「能像正常桌面程序一样跑起来」这件事，靠的是这些开源项目：

- [fyne.io/systray](https://github.com/fyne-io/systray)（Apache-2.0）—— 系统托盘图标与右键菜单；
- [spf13/cobra](https://github.com/spf13/cobra)（Apache-2.0）+
  [spf13/pflag](https://github.com/spf13/pflag)（BSD-3-Clause）—— 命令行与子命令框架；
- [golang.org/x/sys](https://pkg.go.dev/golang.org/x/sys)（BSD-3-Clause）—— Win32 / 注册表 / 控制台的系统调用绑定；
- [gopkg.in/yaml.v3](https://github.com/go-yaml/yaml)（MIT + Apache-2.0）—— 配置解析；
- [godbus/dbus](https://github.com/godbus/dbus)（BSD-2-Clause）与
  [inconshreveable/mousetrap](https://github.com/inconshreveable/mousetrap)（Apache-2.0）—— 上述组件的间接依赖；
- [Go 语言及其标准库](https://go.dev/)（BSD-3-Clause）。

数据与工具：远程优选 IP 的默认数据来自 [GitHub520](https://github.com/521xueweihan/GitHub520)
（社区维护的优选 IP 列表，本项目只在运行时读取）；解析走公开的 DoH 端点；开发期用到
[akavel/rsrc](https://github.com/akavel/rsrc)（MIT，生成 exe 图标资源）与
[staticcheck](https://staticcheck.dev/)（MIT，静态检查）。

完整的版本 / 许可证 / 用途清单（分发二进制时请一并保留）见 **[THIRD-PARTY.md](THIRD-PARTY.md)**。

---

## 许可证

以 **GNU General Public License v3.0**（GPL-3.0）发布，版权归通途（Tongtu）贡献者所有
（`Copyright (C) 2026 Tongtu authors`），许可证全文见 [LICENSE](LICENSE)。

为什么选它：

- 本项目**静态链接**了 Apache-2.0 / BSD / MIT 等宽松许可的第三方库（清单见
  [THIRD-PARTY.md](THIRD-PARTY.md)）：这些协议都与 GPL-3.0 兼容，可以一起分发，条件是保留其声明；
- 它是**强著佐权**协议：任何人都可以免费使用、修改、再分发，但**再分发时必须同样以 GPL-3.0
  提供完整源码**，衍生作品不能闭源——代码始终公开可读，与本项目「仅供个人学习」的初衷一致；
- GPL-3.0 允许「用」而不允许「据为己有」：如果你想让别人也能闭源集成（例如做成商业产品），
  可把 License 换成 Apache-2.0 等宽松协议——本项目代码全部自写，换协议只需替换 `LICENSE` 与本节说明。

> 关于商标：文档中出现的 Steam、GitHub 等名称属于各自所有者，本项目与它们没有从属或背书关系。

