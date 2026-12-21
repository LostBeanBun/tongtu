# 变更记录（CHANGELOG）

本项目遵循[语义化版本](https://semver.org/lang/zh-CN/)。版本号的**唯一权威来源**是仓库根目录的
[`VERSION`](VERSION) 文件，改版本请执行：

```powershell
.\bump.ps1 patch   # 0.0.1 -> 0.0.2   修 bug、小改动、文档整理
.\bump.ps1 minor   # 0.0.2 -> 0.1.0   新增功能、行为有变化
.\bump.ps1 major   # 0.4.0 -> 1.0.0   达到可发布状态
```

`bump.ps1` 会同时改写 `VERSION` 与 `cmd/tongtu/root.go`（`cli_test.go` 会检查两者没有漂移），
`build.ps1` 会读取 `VERSION` 并用 `-ldflags -X main.Version=...` 写进 exe。

### Git 标签约定

**只为重要更新版本打 tag**，即功能成型、对外发布、配置或命令行为有里程碑变化的版本（如 `v0.1.0`、`v1.0.0`）；
`0.0.x` 的日常迭代**只提交推送、不打 tag**。打标签用 annotated 形式：`git tag -a vX.Y.Z -m "通途 vX.Y.Z"`。
（`v0.0.2` / `v0.0.3` / `v0.0.4` 是早期「每版都打」留下的，保留即可；从 `v0.1.0` 起只在重要版本打 tag。）

## 版本阶段

| 阶段 | 规则 | 承诺 |
| --- | --- | --- |
| `0.0.x` | 开发期。每次有实质变更就抬一位 | 配置格式、命令行为、界面布局都可能随时变，不保证兼容 |
| `0.x.y` | 功能成型但未定稿 | 新增功能抬 minor，修复抬 patch；配置版本号（`config.yaml` 的 `version`）变更时会先备份、再保留用户设置升级 |
| `1.0.0` | 可发布 | 配置格式与命令行为向后兼容；破坏性变更必须抬 major 并在本文件写明迁移方法 |

## [1.4.1] - 2026-12-21

> 主题：**稳定性加固、热路径优化与代码瘦身**——修复多包 TLS 分片失效、MITM 绝对 URI 校验与通配监听规范化，
> 降低每连接内存与 Windows 面板重绘开销，清理过期抽象与死代码，并补齐 macOS 面板「检查更新」与文档一致性。

### 安全与稳定性修复

- **TLS ClientHello 多包拼装与有界休眠**：`fragmentConn` 支持跨多次 `Write` 缓冲拼装大号 ClientHello（如后量子 ML-KEM 握手包 >1460B 或拆分记录头），消除静默退化为不分片的问题；单次分片累计休眠加 2s 上限防止极端配置阻塞协程。
- **MITM 绝对 URI 越权与首包超时修复**：MITM 隧道处理器校验绝对 URI 主机名与 `Host` 一致并强制覆盖出站目标，杜绝借绝对 URI 绕过反代白名单；`serveMITMOrPassthrough` 在首包 `Peek(2)` 失败时立即关闭返回，不再跌入二次 15 秒握手超时。
- **PAC `Host` 头校验与混合监听关闭排水**：`servePAC` 严格校验 `r.Host` 拒绝空白与 `;` 注入并回退到规范化本地监听地址；`mixedListener.Close()` 排空关闭队列中尚未消费的连接防止 FD 泄漏。
- **通配监听地址跨端一致规范化**：统一通过 `app.LocalDialAddr` 处理 `0.0.0.0:port` / `:port` / `[::]:port`，修复 `tongtu test`、`tongtu pac`、更新检查代理与托盘/面板「复制代理地址」在通配监听下的失效问题。
- **配置与解析边界修复**：`tongtu config check` 补齐 `dns.endpoints: []` 与 `fragment.size: 0` 检查并与 `Validate()` 校验口径对齐；`LookupAllUncached` 在调用方取消时不再把残缺/仅静态 hosts 结果写入缓存；`start` 在控制服务绑定成功后再写回换口后的 `control` 配置。
- **跨平台界面、自启与资源修复**：
  - macOS 玻璃面板补齐「检查更新」操作行，修复开启「无 SNI 反代」后取消证书安装导致开关视觉卡死在开启态的问题；
  - Windows 修复 `tongtu --config <path> start` 误附加父控制台的问题，日志窗口按钮操作错误不再静默吞错；
  - Linux 自启 `.desktop` 读取反转义 `%%`，与写入转义对称；
  - 优雅退出时关闭日志文件句柄，为 `guard.log` 增加 1MB 轮转上限；`update.WithProxy` 临时客户端在检查完成后释放空闲连接；`HostAlert` 与 `windowActionsHook` 补齐并发锁保护。

### 性能优化

- **单端口连接内存瘦身**：`mixedListener` 改用栈上 1 字节窥探 + 16 字节 `firstByteConn`，并配合 `drainBuffered` 在排空后释放 `bufio.Reader`，消除每条 HTTP/HTTPS/MITM 活跃连接常驻 4KB–8KB 缓冲。
- **解析器热路径读写锁优化**：`negativeFromCache` 与 `unionOrder` 改用 `RLock()` 快路径，`remoteHosts` 改用 `sync.RWMutex`，`mergeRemote` 在无静态/远程覆盖时零分配直返；DoH 非 200 响应排空少量响应体以复用 keep-alive。
- **Windows 快捷面板零分配重绘**：缓存 DWM 系统强调色、按 DPI 缓存 4 个 `HFONT`、复用持久超采样 `ssCanvas` 并在退出时释放，消除鼠标悬停切换行时反复读取注册表与分配 11–25MB 位图。
- **降低 `App.mu` 锁竞争与巡检开销**：`Status()` 与 `CheckHealth()` 将外部系统代理查询与 TCP 探活移出 `a.mu`；`watchGuard` 改用轻量 `SystemProxyActive()`，不再每 1.5s 拷贝排序 2000 条主机流量；`selfcheck` 预编译反代规则、`rules.Matcher` 缓存 PAC 规则体、`sysproxy_linux` 缓存桌面后端检测结果。

### 精简与文档

- **清理死代码与重复抽象**：移除未接线的 `CustomSite` CRUD、`NormalizePattern`、`SaveConfig`、`PauseDeadline`、`Probe`、`LookupPublic`/`ResolveSet`、`Set.Services`、未渲染过的 `logStyle`/`logSpan` 富文本日志抽象、全平台不可达的托盘 `onWindow`/`toggleLogWindow` 分支及冗余 `httpsViaProxy`；收敛 Windows / macOS 面板共用的 `panelHooks` 编排逻辑（移入 `cmd/tongtu/panel_ui.go`）、`config.Load`/`LoadReadOnly` 公共解析、`sysproxy.deadLocalProxy`、`mitm/ca_darwin` 钥匙串查询、`control` JSON 错误响应与配置热重载逻辑。
- **CI 与文档对齐**：`.github/workflows/ci.yml` 三平台常规检查补入 `staticcheck`；同步更新 `README.md` 与 `USAGE.md`（修正托盘统一面板、Windows 静默驻留、补全 Linux 平台说明，清理过时 `:443` 与失效锚点）。

## [1.4.0] - 2026-12-20

> 主题：**混合代理、免证书 TLS 分片、PAC 分流与全平台安全质量加固**——同端口新增 SOCKS5 与 `/proxy.pac`，
> 引入零证书 TLS ClientHello 分片与规则排除语法，新增 CLI 运维子命令，并全面修复跨平台安全、并发与交互缺陷。

### 新增

- **单端口混合协议（HTTP/HTTPS + SOCKS5）**：同一个 `listen` 端口（默认 `127.0.0.1:19180`）通过首字节窥探自动支持 HTTP/HTTPS 代理与 RFC 1928 SOCKS5（无认证 `CONNECT`，支持域名/IPv4/IPv6），共享白名单 DoH 解析、流量统计与 TLS 分片能力，Steam 客户端、Git SSH 与 `ALL_PROXY=socks5h://` 开箱即用。
- **免证书 TLS ClientHello 分片**：新增 `fragment` 配置段（`enabled`、`size`、`interval_ms`、`domains`，支持热重载），对命中域名且未走 MITM 的加密隧道将首包 ClientHello 按 RFC 5246/8446 拆分为多个标准 TLS Handshake 记录发送，无需安装根证书、完整保留端到端证书校验。
- **动态 PAC 自动代理端点**：本地代理端口与控制端口均提供 `GET /proxy.pac`，根据当前服务组、自定义域名与排除规则实时生成 `FindProxyForURL` 脚本；新增 `tongtu pac`（`--print`）命令。
- **CLI 与控制 API 运维命令**：控制 API 新增 `POST /pause`、`POST /resume`、`POST /reload`、`GET /proxy.pac`；CLI 新增 `tongtu pause [时长]`、`tongtu resume`、`tongtu reload`、`tongtu pac`。
- **规则排除与服务组补全**：域名规则支持 `!sub.example.com` / `!*.sub.example.com` 排除语法；补全 Steam Akamai CDN（`steamcdn-a.akamaihd.net`、`steamuserimages-a.akamaihd.net`、`steamstore-a.akamaihd.net`、`steambroadcast.akamaized.net`）及 `githubcopilot.com` / `*.githubcopilot.com`。
- **跨平台版本脚本与常规 CI**：新增 Unix 版 `bump.sh` 与三平台 `.github/workflows/ci.yml`（Linux / macOS / Windows 自动执行 `gofmt`、`go vet`、`go test -race`）。

### 安全与稳定性修复

- **MITM 出站证书链校验与非 TLS 回落**：无 SNI 反代出站连接新增 `VerifyConnection` 校验上游证书链与有效期（不再接受任意自签/伪造证书）；隧道首包非 TLS 流量（如 `github.com:22` SSH）自动平滑回落为普通透传。
- **控制 API 与代理回环隔离加固**：`control` 端口在 `config.Validate` 与 `control.Server.Start` 双重强制回环监听，`guardLoopback` 新增 `RemoteAddr` 回环 IP 校验与 CSRF / DNS Rebinding 防护；非回环客户端经代理访问 `localhost`/回环地址统一拦截返回 403；`isSelfTarget` 拦截 `0.0.0.0`/`::` 自环；外部 `remote_hosts` 过滤私网 IP。
- **解析器并发与负缓存修复**：修复 `Resolver.Reset()` 与并发 `Lookup`/`LookupAllUncached` 的数据竞争，引入代际号 `gen` 丢弃跨代在途回写；修复 `LookupAll` 旁路负缓存与纯 hosts 命中时 `TTL=0` 写入即过期的问题；DoH 直连绕过环境代理、支持多别名 hosts 并跳过非法记录。
- **代理连接复用与半关闭语义**：修复 `handleConnect` 中 `*net.TCPConn` 绕过 `bufPool` 的问题，并透传 `CloseWrite()` 保留 TCP 半关闭语义；`countingTransport` 保留 `http.NoBody` 与 101 WebSocket 升级。
- **根证书管理跨平台修复**：macOS `security add-trusted-cert` 移除 `-d` 真正装入当前用户登录钥匙串，卸载加 `-t` 清理信任设置并修正 CommonName 匹配；Linux 移除命令注入隐患、`pkexec` 失败回退 `sudo -n`、`certutil` 增加超时；`mitm.Uninstall` 不再吞错或因失信跳过清理；校验 CA 公私钥匹配与叶证书有效期。
- **App 状态机、自愈与系统代理修复**：通配监听地址（`0.0.0.0` / `::` / `:port`）在探活与系统代理写入时规范化为回环地址，消除 Windows 15 秒误判假死循环；`App` 独立跟踪已写入系统的 `sysAddr` 防止换口失败后无法还原；修复 `SetMode` 外部接管状态清理与失败错误落盘、`resumeLocked`/`autoResume` 失败重试失效与 `pauseGen` TOCTOU 竞态、`PauseFor(0)` 未清定时器；`sysproxy` 状态文件改用 `os.CreateTemp` 原子落盘，修复 `Retarget` 写回旧端口与损坏状态永不清理问题，新增短 TTL 缓存消除 macOS `networksetup` 风暴，Linux 合并绕过列表并补齐 HTTPS-only 检测。
- **自启、剪贴板、更新与自检修复**：修复 macOS 关闭自启/清理自愈时 `launchctl bootout` 误杀当前运行进程的问题，修正 LaunchAgent 不立即 `bootstrap` 拉起重复实例；Linux `.desktop` 原子写入并转义 `%`；Windows 剪贴板改用原生 Win32 Clipboard API（摆脱 PowerShell 阻塞），Linux `wl-copy`/`xsel`/`xclip` 全部脱离管道防 5s 超时；更新检查按 SemVer 2.0.0 逐段比较预发布版本、严格校验 `github.com` 仓库链接、运行时自动优先经本地代理检查；`selfcheck` 并行测直连与经代理，避免直连超时饿死代理测试预算。
- **Windows / macOS / Linux CLI 与桌面交互修复**：
  - Windows 恢复 CLI 子命令终端输出（`ensureConsole` 仅在 CLI 子命令时挂载，双击 GUI 静默驻留托盘不弹黑框）；`certutil` 补充 `CREATE_NO_WINDOW` 消除控制台闪烁；快捷面板与日志窗口统一采用 Windows 11 Fluent 风格、系统强调色、DWM 圆角窗口与 **4×/2× 自适应超采样 GDI+ 双三次抗锯齿绘制**（彻底消除圆角与开关边缘毛刺/棱角）；托盘左右键完全统一弹出同一个快捷操作面板并覆盖系统默认右键菜单；日志窗口设置 `EM_SETLIMITTEXT` 修复 30KB 截断卡死、改为 `PostMessageW` 异步刷新日志并修复 `renderAll()` 自死锁；`openPath` 改用 `ShellExecuteW` 消除 `cmd /c start` 注入风险；
  - macOS 修复 `--no-tray` 主队列泄漏、`NSGlassEffectView` KVC 加 `@try/@catch`、退出清零 `gUIReady` 防 `tt_alert` 死锁、`gModal` 嵌套计数、面板 `y` 坐标钳位、状态更新去重、AppleScript `\r` 转义与取消误判；Linux `zenity` 增加 `--no-markup` 与错误图标区分；
  - `tongtu config check` 改为只读加载（不创建缺失文件、不原地迁移、完整检出非法 DNS 参数，且 `--json` 失败不污染 stderr）；`tongtu stop` 10 秒超时返回明确错误；`guard` 原子写状态、启动失败回滚与退避重启；`openLogFile` 自动创建父目录；
  - 修复 `bump.ps1` / `tools/release-notes.ps1` UTF-8 BOM 问题，改进 `build.sh` / `build.ps1` 支持非根目录执行并为 `Tongtu.app` 生成 `AppIcon.icns`，Release 打包设置 `COPYFILE_DISABLE=1` 并补齐多平台下载校验说明。

## [1.3.0] - 2026-12-14

> 主题：**运行期稳健性**——自检并发、缓存有界、日志级别热生效，并提醒非回环监听风险。

### 性能

- **自检并发**：界面自检与 `tongtu test` 现在最多同时体检 4 个域名，返回顺序保持不变；
  界面自检直接复用运行中的解析器与 DNS 缓存，不再另建一套 Resolver。域名较多或部分站点超时时，
  整体耗时从「逐个累加」降到接近最慢的那几个域名。

### 变更

- **非回环监听提醒**：`listen` 指向 `0.0.0.0`、局域网地址或省略主机名（`:19180`）时，
  启动日志与 `tongtu config check` 都会明确提醒「代理没有认证，同一网络的其他设备可能借此上网」。
  这仍然算合法配置（方便临时共享），但不再静默暴露。
- **日志级别热生效**：运行中把 `log.level` 改成 `debug` / `info` / `warn` / `error` 并保存，
  新的级别立即应用到控制台、日志文件与界面日志，不必重启。热加载提示也会明确写出
  「端口与 DNS 端点仍需重启」，避免误以为所有字段都已生效。
- **缓存有界**：无 SNI 反代的叶证书缓存上限 256 条、优选 IP 缓存上限 1024 个主机。
  两者都按需签发 / 记录，通配反代域名下即使出现大量子域，内存也不会随访问量无界增长。

## [1.2.0] - 2026-12-13

> 主题：**解析性能、诊断与精简**——并发解析合并、端点按实测延迟排序、缓存有界，
> 补上配置检查与按主机流量统计，并合并跨平台重复实现。

### 新增

- **并发解析合并**：同一域名、同一种查询的并发 `Lookup` / `LookupAllUncached` 现在会合并成一次上游探测，
  页面同时加载多个同域资源时不再重复打满 DoH；发起方取消时等待方会自行重试，不会跟着失败。
  （`internal/resolver` 新增按主机名合并的 in-flight 表，`Reset` 会一并清空。）
- **端点延迟感知**：解析器记录每个 DoH 端点成功请求的指数滑动平均耗时，健康端点优先使用更快的那个；
  未测过的端点仍按配置顺序排在其后。`tongtu status` 的端点行会显示「平均 xxms」。
- **解析诊断统计**：`status` / `status --json` 新增 `dns_stats`（缓存命中、负缓存命中、未命中、
  并发合并、回退系统解析），CLI 在 DNS 端点列表后打印一行摘要，便于判断是缓存、端点还是系统回退的问题。
- **短时负缓存**：所有 DoH 端点都明确回答无记录、且系统 DNS 也解析失败的域名，会缓存 10 秒失败结果，
  避免浏览器反复请求无效域名时每次都重扫全部端点；瞬时端点故障不进入负缓存，换网 / 自愈 `Reset` 会清空。
- **配置检查命令**：新增 `tongtu config path` 与 `tongtu config check`（支持 `--json`）。
  不启动服务即可检查端口格式（控制端口必须回环）、服务组、DoH 端点 URL、日志级别、静态 IP
  与自定义 / 反代域名写法，问题逐条列出并以非 0 退出；通过时退出码为 0。
- **按主机流量 Top**：代理按目标主机（不含端口）累计请求数、隧道数与上下行字节，`status` / `status --json`
  与界面状态数据里带出流量最大的 10 个主机，CLI 打印前 5 个；统计表限制 2000 个主机，满了淘汰流量最小的，
  长时间运行不会无界增长。

### 变更

- **普通 HTTP 转发也计入流量**：此前只有 CONNECT 隧道统计上下行字节，非隧道 HTTP 转发显示为 0；
  现在请求体与响应体都计入 `bytes_in` / `bytes_out`。

### 性能

- **白名单匹配预编译**：域名模式在加载 / 追加自定义站点时只规范化一次，编译成「精确域名集合 +
  后缀列表」，之后每个请求只做一次 host 规范化和哈希查找。`Set.Match` 微基准从约 375ns 降到 35ns
  （约 10 倍）；无 SNI 反代名单在装配时编译一次，每次 CONNECT / SNI 握手不再重新分配并规范化模式切片。
- **DNS 缓存有界**：正缓存上限 4096 条、负缓存上限 1024 条。满了先限量清理过期条目，若仍然满就
  淘汰一条；长时间访问大量长尾域名时缓存表不再只增不减，也不会因为全表扫描拖慢解析。
- **转发缓冲区复用**：`httputil.ReverseProxy` 未配置缓冲区池时每个响应都要新分配 32KB；
  普通 HTTP 与无 SNI 反代现在共用一个上限 128 块（约 4MB）的缓冲区池。本地基准里单次转发
  分配量从约 58KB 降到 20KB，耗时约降三成。

### 重构

- **跨平台重复实现收敛**：`sysproxy` 的接管 / 还原状态机与 `autostart` 的读写流程
  合并为共享实现，平台文件只保留路径、安装、卸载、读取等钩子；Windows 与 Unix
  两套系统代理逻辑不再各写一遍。
- **转发与解析复用公共骨架**：普通 HTTP 转发与无 SNI 反代共用 Transport / ReverseProxy
  装配、流量累加与错误兜底；解析器把 `Lookup` 与 `LookupAllUncached` 的 in-flight
  结构合并成一套，静态 hosts 与远程 hosts 共用同一条解析路径。
- **应用与命令层去样板**：app 内系统代理接管 / 还原、代理监听启动、控制服务的方法校验
  各自收敛为一组 helper。本轮净减约 390 行代码，行为与配置格式不变。

### 修复

- **无 SNI 反代的流量方向反了**：本地解密路径按「客户端连接」统计字节，导致上传被记成下载、
  下载被记成上传（界面上的 ↓/↑ 在反代域名上正好相反）。现在与 CONNECT 隧道统一为
  `bytes_in = 下载`、`bytes_out = 上传`，并补了 4KB 上传的回归用例。
- **调用方取消不再误伤 DoH 端点**：之前客户端断开导致的上下文取消会把端点记成故障并降到队尾；
  现在只有在调用方仍存活时才会把端点的真实失败计入熔断。

## [1.1.0] - 2026-12-06

> 主题：**界面收敛**——Windows 窗口改回原生控件，macOS 增加控制中心式玻璃面板。

### 新增

- **macOS 菜单栏玻璃面板**：左键或右键点菜单栏图标均可开 / 关。面板顶部是总开关
  （暂停 / 恢复）与运行状态、服务组 / 隧道 / 流量摘要；下面依次是系统代理、无 SNI 反代、
  Steam、GitHub、开机自启五个开关，以及自检、打开配置、复制代理地址、退出。
  macOS 26 起直接使用系统的 Liquid Glass（`NSGlassEffectView`，随背后内容折射），更早的系统
  回退到 `NSVisualEffectView` 的深色 HUD 玻璃；16pt 圆角，开关与文字都用系统控件；`Esc`
  或点面板外自动收起，带淡入淡出；开关失败与自检结果用原生 `NSAlert`，复制地址成功则安静收起。
- **macOS 面板与 Windows 窗口共用 `windowActions`**：开机自启、服务组切换、复制地址、退出
  都只有一份实现，界面层只负责「点了什么」。
- **macOS 面板的系统级细节**：动作行悬停 / 按下高亮、开关带辅助功能标签、自检并发保护，
  与系统控制中心的交互手感一致；菜单里的错误提示与装证书确认也改用原生 `NSAlert`。

### 变更

- **Windows 窗口收敛为原生控件**：一行状态 + 六个按钮（系统代理 / 无 SNI 反代 / 自检 /
  暂停·恢复 / 配置 / 清空）+ 日志框，跟随系统深浅色；保留 `Ctrl+A` / `Ctrl+C` 与右键菜单。
- 移除自绘 Dashboard（概览 / 站点 / 诊断 / 吞吐图 / 待办 / 窗口几何快照 / 调色板测试），
  界面只保留核心操作；随之删除未使用的待办模型、窗口快照、`/ui/layout` 控制端点与相关测试。
- 托盘的服务组切换改为明确的目标状态（`SetService(a, id, on)`），开机自启抽成
  `AutostartOn` / `SetAutostart`，托盘与面板行为一致。
- macOS 左键 = 开 / 关面板，Windows 左键 = 显示窗口（保持原行为）。
- 文档同步：README / USAGE 的界面说明改为当前的窗口与面板，删除已移除的 Dashboard 描述。

## [1.0.0] - 2026-11-24

> 主题：**1.0.0 首个正式发布**——1.0.0 硬门槛（契约守护、方向 C 13 条关键路径隐患
> 逐条核实与修复、实测缺陷 12/13 修复），另记累积的修复与测量工具。
> 本条目由原「未发布」段合并而来。

### 新增

- **MITM 信任链端到端测试**（`internal/proxy/mitm_test.go`）：客户端把本地 CA 放进信任根
  （不跳过校验）→ CONNECT → 校验本地签发的叶证书 → 发出 HTTPS 请求，断言
  `VerifiedChains` 非空、响应正确、出站握手不带 SNI；另加反向用例证明没装 CA 时必须握手失败。
  之前所有 MITM 用例都用了 `InsecureSkipVerify`，无法证明「证书链本身可信」。
- **`tools/verify-release.ps1`**：发布后核验。从 GitHub API 取 Release，下载线上附件，
  逐项比对大小、`SHA256SUMS.txt`、资产 digest 与 exe 自报版本；任意一项不一致以非零退出。
  只信线上字节，不依赖本地构建产物。Release 流水线在发布完成后会自动跑一次，
  核验不通过就让本次发布变红；CI 里用 `GITHUB_TOKEN` 避免匿名 API 配额。
- **`tools/start-soak.ps1`**：通过计划任务（默认）或 WMI（`-ViaProcess`）在后台启动浸泡，
  不挂在当前终端 / 控制台下；stdout / stderr 落文件，等第一份 CSV 样本出现才返回。
  实例副本放 `%LOCALAPPDATA%\tongtu-soak\<版本>`。
- **加速效果三层测量工具**：`tools/speed-test.ps1`（直连 / 经代理 / 系统代理通道三路
  TTFB+吞吐对照，多轮取最好，不通非零退出）、`tools/accel-matrix.ps1`（系统DNS / 干净IP /
  经通途 / 无SNI出站四路归因矩阵，代理回归时非零退出）、`tools/nosni-probe`（无 SNI 出站
  探针，单目标按退出码判定，供矩阵 D 路与反代出站能力复验）。
- **DoH 增加 AAAA 兜底查询**：A 记录为空（NODATA）时对同一端点继续查 AAAA，
  只有 AAAA 记录的域名（此前只能回退系统 DNS，见 README「已知限制」）现在能拿到
  干净解析；NXDOMAIN 不再往下查（名字不存在，其它类型必然也是空的）。
  有 A 记录的域名行为完全不变（仍只查一次 A、只用 IPv4 候选），预热 / 自检的
  `LookupPublic` 取址口径也保持 IPv4。
- **`tools/ui-smoke-intent.ps1`**：方向 C 口径的真机冒烟（非交互，与 `ui-smoke.ps1` 分工——
  后者管「点得到、点得准」，这里管「说的对不对」）。用控制端口与注册表断言：意图与实际持有
  分离（`want_system_proxy` / `system_proxy`）、系统代理被顶掉时归因「已被其他程序接管」且
  CLI 同口径、待办「重新接管」出现并回落、`--no-sysproxy` 不误报待办也不改动系统代理、
  收尾干净。过程中会临时改写 HKCU 系统代理，结束按快照还原。
- **1.0 兼容性承诺变成 CI 可执行的契约守护测试**：README「1.0 兼容性承诺」此前只是
  文档。`cmd/tongtu/contract_test.go` 钉住命令树（含 `cert` / `autostart` 子命令）、
  全局标志（`--config` 与四个启动开关在根命令、`--json` 在 `status`、`--check` 在 `version`）、
  退出码（子进程真跑 `Execute()`，验证成功 0 / 失败非 0）、数据位置
  （`%APPDATA%\tongtu` 下的配置 / CA / 日志）与「不上传遥测」的出网白名单
  （非测试源码里每个 http(s) 主机名都必须在 `allowedOutboundHosts` 点名留档）；
  `internal/config/contract_test.go` 钉住配置 `version: 5`（代码 / 契约段 / 配置说明样例
  三处一致）、「配置说明」样例的键集合与 `Config` 结构体 yaml 标签逐层相等、
  未知键按契约「被忽略、下次保存时丢失」。改坏任何一条 CI 直接红；
  README 契约段同步注明守护位置，并澄清 `--json` / `--check` 归属的子命令。
  顺带把 `--config` 的注册从 `Execute()` 挪进 `init()`（cobra 惯例，且契约测试
  不执行 `Execute()` 也要能断言该标志存在）。

### 修复

- **监护进程的回退分支永远起不来**：第一次 `cmd.Start()` 失败后，代码在同一个 `exec.Cmd`
  上再调一次 `Start()`，只会得到 `exec: already started`，于是「无法脱离作业对象时退回普通启动」
  这条兜底形同虚设——日志里表现为 `拉起监护进程失败 err="exec: already started"`，
  崩溃防护在计划任务 / 作业对象环境里实际是关闭的。现在每次尝试都新建 `exec.Cmd`，
  并把第一次失败的原因（如 `fork/exec ...: Access is denied.`）写进日志与启动摘要。
- **冷解析固定 2s 税**：宽限期到点后由后台协程消费在途结果，晚到的失败现在会记入端点
  熔断账（90s 冷却）；并查出站与调用方取消解耦（`context.WithoutCancel`），否则代理请求
  拿到结果即 `cancel()`，在途失败全变成 `context.Canceled` 无法记账。实测 `tongtu test`
  的 DNS 列从 15/15 全是 ~2000ms 降到除首个域名外 5-90ms。回归测试
  `TestGraceWindowAccountsLateFailures`。
- **「域名没有记录」不再被算作 DoH 端点故障**：此前「无 A 记录」与 NXDOMAIN（rcode 3）
  都会记入熔断账，把健康端点降权、在冷却期内跳过——一个打错的自定义站点域名、
  或只有 AAAA 记录的域名，就能让全部 DoH 端点「集体阵亡」90 秒，
  `tongtu status` 的 DNS 端点也误报 `[fail]`。现在端点正常应答（rcode 0 / 3）
  即保持健康，只有传输失败、HTTP 错误与 rcode 2/5 之类才进熔断账；
  两侧分类都有回归测试固定（`TestNXDOMAIN*` / `TestSERVFAILStillMarksEndpointFailure`）。
- **`tongtu test` 摘要在解析全失败时误报「本地代理未运行」**：域名全部解析失败时
  （本地代理其实开着），结尾后缀会打出「本地代理未运行，只测了直连」，把排查方向带偏。
  现在区分「本地代理未运行，只测了直连」与「解析失败，未测经代理」两种原因。
- **关键路径隐患排查（方向 C，13 条逐条核实）修复**，分批落地：
  - **接管状态的真值来源**：`Status.SystemProxy` / `proxyLossNote` 改由注入的
    `sysLive`（`sysproxy.LiveState`）读注册表实况归因——代理还开着才是「已被其他程序
    接管」，代理本身关着报「已被关闭」，读不出状态报「状态读取失败」，不再一律栽给
    「别的程序」；健康降级原因（`issueSystemProxy`）同口径。接管与否仍以实例回报
    优先（`probeTargets` / `runningStatus` 收敛成纯函数，用 `cfg.MITMPatterns()` 全集）。
  - **还原失败不再丢状态**：Disable 失败不清 `sysOn` / `sysSaved`（否则原值永久丢失、
    还原链被毒化），`stopAll` 失败时 `p.sys` 不记为已暂停；暂停中再次 `StopAll` 幂等
    （不会把暂停记录重算抹掉）。注入缝 `sysHeld` / `sysEnable` / `sysDisable` / `sysRetarget` /
    `sysLive` 让这些失败分支可测，全程不碰测试机注册表。
  - **Disable 绑本轮接管地址**：还原只在「还原成功且注册表仍是本轮地址」时删状态记录
    （`planDisable` 纯函数），不抢被其他程序接管的系统代理；Enable 检测到同袍实例持有
    时返回 `ErrHeldByPeer` 不抢回（`peerHoldsSystemProxy` 三条件 + 回环监听探测）。
  - **控制端口四态探测**：`control.ProbeControlState` 区分 `PortFree` / `PortTongtu` /
    `PortForeignHTTP` / `PortUnknown`，删掉「探测失败就当通途」的旧语义——端口被别的
    程序占用时 start 报实话（不换口）、stop 不误发 `/shutdown`（改警告 + 继续遗留清理）、
    `test` 只对通途实例测。
  - **DNS 降级不再被藏起来**：健康报告与自愈冷却分离（`actionOnly`）——所有 DoH 端点
    失败必报降级，`dnsResetCooldown` 只限流「重置动作」，动作做完也不算「已修复」
    （恢复与否等下一次真实查询）；此前断网期间界面一路显示正常。
  - **意图与配置不串味**：`Status` 新增 `WantSystemProxy`（启动意图含 `--no-sysproxy`
    + 运行时切换合成），状态条与待办清单改按意图对比实际持有——不再拿配置文件当意图
    把 `--no-sysproxy` 永远报成「部分生效」、误催「重新接管」；接管待办按 `ProxyNote`
    归因分文案（没接管过→「点击重试」，被顶掉→「当前已被其他程序接管」）。
  - **运行期改配置不再被回滚**：`saveConfigLocked` / `SaveConfig` 改为磁盘为底、只覆盖
    五个运行时权威字段（SystemProxy / MITM / Services / Custom）——整份回写内存快照
    会把用户运行期间改的端口、DNS 端点悄悄改回去。
  - **定时暂停不再死暂停**：到期自动恢复失败（CA 读不出 / 根证书被移除 / 注册表写失败）
    后按 `autoResumeRetry`（1 分钟）重挂定时器重试；此前失败即倒计时消失、暂停记录还在，
    用户只能干等手动恢复。
- **监护进程把「打不开句柄」误判成「主进程已退出」**（实测缺陷 12）：`waitProcessExit`
  对 `OpenProcess(SYNCHRONIZE)` 失败一律返回 false，随即走「还原」收尾；`RecoverStale`
  的 `staleOwnerAlive` 虽然守住了系统代理，收尾却仍无条件撤 RunOnce、删 `guard.json`——
  持有实例的监护令牌被静默清除，它之后崩溃时监护进程读到空令牌，以「优雅退出」为由
  放弃还原，系统代理残留在死端口上。现在拿不到句柄时按 `processAlive` 的口径复核
  （ACCESS_DENIED 按活着处理并轮询等待），收尾也只在状态文件确实清掉后才撤 RunOnce、
  回收令牌；`__recover` 与优雅退出的撤项同样加了「无待还原状态」门控。
- **第二个实例破坏在跑实例的崩溃/掉电防护**（实测缺陷 13）：`--no-sysproxy` 的第二实例
  每 1.5s 无条件撤掉持有实例登记的 RunOnce（掉电兜底出现空窗、双方互抢），启动时还无条件
  `claimGuard` 覆盖 `guard.json`，让持有实例的监护进程令牌失效、被强杀后无人还原
  （实测 `taskkill` 后 `ProxyEnable=1` 残留）。现在撤项只在「系统里没有待还原状态」时进行
  （巡检与优雅退出两处），另一个实例活着时不占令牌；若它随后退出、本轮实际接管成功，
  启动完成后补占令牌并拉起监护，保证「持有系统状态 ⇒ 有监护」。

### 变更

- **浸泡改用计划任务承载**：2026-11-02 与 2026-11-04 两次浸泡都恰好跑到 28 分钟
  （`t=1680s`）就被外部 `Ctrl+C` 打断，说明「WMI 拉起」仍可能受某个控制台/会话的清理影响。
  计划任务由任务计划服务托管，短时验证已通过；`-ViaProcess` 保留给调试脚本本身用。
- **浸泡会保存主进程的启动输出**（`*.start.out.log` / `*.start.err.log`）：之前
  `Start-Process` 没有重定向，启动失败的原因打在隐藏控制台里直接丢失，只剩一句
  「主进程启动后就退出了」。
- **浸泡收尾优先走控制端口 `/shutdown`**：不再为了停止实例而再启动一次 exe——
  副本被杀软隔离时 `Start-Process` 会直接抛错，收尾从此断掉。系统代理、hosts、RunOnce
  各自独立 `try`，任一步失败都不影响后面的还原。
- **`start-soak.ps1` 从 `VERSION` 读版本**，不再执行 `tongtu.exe version` 取版本号：
  少一次进程启动，少一次被杀软行为启发式盯上的机会。
- README 补充 `verify-release.ps1` / `start-soak.ps1`、发布后核验命令、Defender 误报的排查说明，
  以及「1.0 兼容性承诺」：命令 / 标志 / 退出码 / 配置键 / 数据位置 / 系统状态边界中哪些属于对外契约、
  哪些明确不在契约内（内部命令、控制端口形状、界面几何、日志措辞、验收脚本参数）。
- **`.gitattributes` 固定行尾**：统一 LF（`*.ps1` / `*.bat` 保留 CRLF），防止 Windows 上
  提交带 CRLF 的 `.go` 文件让 ubuntu CI 的 gofmt 红灯。

### 验证

- `verify-release.ps1` 实跑 v0.11.0：Release 存在、latest 指向本版本、附件大小、
  资产 digest、`SHA256SUMS.txt`、exe 自报版本共 7 项全部一致。
- `tools/crash-test.ps1` 通过：`taskkill /F` 强杀主进程后，系统代理与 hosts 由监护进程还原，
  无 `guard.json` 与进程残留。
- `tools/recover-test.ps1` 通过：模拟断电后 `__recover` 还原系统代理、清除 RunOnce、
  回收 `guard.json`；重复执行幂等。
- `go test ./internal/proxy -run TestMITM` 全部通过（含新增的正 / 反向信任链用例）。
- CI 实跑全绿：`41755180661`（`689a9bb`）、`41755423346`（`46f0f33`）、
  `41755607636`（`a0219fe`）——格式与静态检查、Linux 测试、Windows 完整测试均通过。
- 真机界面冒烟（2026-11-04）12 项全部通过，见 `[0.11.0]` 段的说明。
- 短时浸泡（0.02 小时 / 10 秒采样）通过：内存与句柄无增长，结束时系统代理还原、
  无进程与 `guard.json` 残留，副本未被隔离。
- 2026-11-04 09:34 的 24 小时浸泡在 `t=1680s`（28 分钟）被外部 `Ctrl+C` 打断
  （`*.err.log` 只有 `^C`，不是通途崩溃；系统代理与 hosts 已由监护进程还原），不计为通过。
- 计划任务方式短时浸泡（0.02 小时）通过：`guards=1`；监护进程在无法脱离作业对象时
  成功退回普通启动（日志写明 `fork/exec ...: Access is denied.`），结束时系统代理还原、
  无进程与 `guard.json` 残留。
- 24 小时浸泡已改用计划任务重新启动（2026-11-05），结果待补记。
- **浸泡口径说明（2026-11-24，新增，不改写上一条）**：24 小时浸泡已确认**不再执行**
  （维护者否决）。上述「结果待补记」按此口径关闭——长时稳定性改由组合替代验证覆盖：
  短时浸泡（`soak-test.ps1 -Hours`，内存/句柄/连接采样）+ `crash-test.ps1`（强杀还原）+
  `recover-test.ps1`（断电自愈）+ 真机冒烟（`ui-smoke.ps1` 12 项、`ui-smoke-intent.ps1`
  7 项，2026-11-24 全过）。后续不再追记 24 小时浸泡结果。
- **无 SNI 反代全链路实跑（2026-11-09）**：开启反代并安装本地根证书后 `tongtu test`
  15/15 可用——SNI 阻断的 steamcommunity 系 / avatars / gist / raw 直连失败、经反代全部
  拿到响应；`accel-matrix` 代理回归 0、通途救回 3、全败 0；`speed-test` 经代理 5/5、
  系统代理通道 5/5。测试后 `tongtu stop` 还原：无进程残留、`ProxyEnable=0`、
  `ProxyServer` 还原为接管前值、无 `guard.json`。
- **AAAA 兜底与端点记账修复（2026-11-18）**：新增 resolver 回归 6 例
  （NODATA→AAAA 兜底、NXDOMAIN 不降权不冷却的顺序 / 并查两条路径、rcode 2 仍降权、
  A+AAAA 双空不记失败、预热口径拒绝纯 v6）与 selfcheck 摘要归因用例；全门槛
  （gofmt / vet / staticcheck / go test -count=1）全绿。
- 实机复验：`tongtu test` 15/15 无回归（DNS 列除首域名外 10–53ms）；
  纯 AAAA 域名 `ipv6.google.com` 经真实端点拿到 `[垃圾合成A, 2404:6800:4012:6::200e]`
  双候选（doh.pub 的 CNAME→AAAA 路径，阿里系端点会合成漂移的假 A，竞速中落选），
  三个可达端点全程 `[ok]`；查询不存在的域名后端点保持 `[ok]`（修复前会被误判
  `[fail]` 并降权 90 秒）。
- **契约守护测试（2026-11-18）**：新增 `cmd/tongtu/contract_test.go` 6 例
  （命令树、全局标志、退出码子进程三例、数据位置、出网白名单）与
  `internal/config/contract_test.go` 3 例（配置版本三处一致、键集合逐层比对、
  未知键忽略且保存时丢失）；全门槛全绿。守卫的「能报错」也做了负向探针验证：
  故意缺键 / 多键的样例与未登记的出网目标都被逐条报出（带文件:行号）后删掉探针。
- **方向 C 各批次修复（2026-11-20）**：每条修复都配回归测试，并用临时负向探针
  （撤掉修复跑测试）逐一确认「真能报红」后恢复——批次 1 四项、批次 2 接管不抢、
  批次 3 控制端口四态（2 探针）、DNS 降级（3 探针）、意图口径（4 探针）、
  配置回滚（1 探针）、定时暂停重试（1 探针）、接管归因（3 探针）全部报红符合预期；
  恢复后全门槛（gofmt / vet / staticcheck / go test -count=1）全绿。
- **可疑 12/13 实机复现与修复复验（2026-11-22）**：修复前用探针脚本实测——伪造
  `guard.json` 指向「活着但 `OpenProcess(SYNCHRONIZE)` 被拒」的系统进程，`__guard`
  立即退出并删掉令牌；双实例（第二实例 `--no-sysproxy`）实测 RunOnce 20 次采样中
  14 次被撤、`guard.json` 被覆盖、强杀持有实例后 `ProxyEnable` 残留 1。修复后同一脚本
  复跑：探针 `__guard` 持续等待、RunOnce 全程为 1、`guard.json` 保持属于持有实例，
  强杀后系统代理自动还原、环境恢复干净；五个负向探针（分别撤掉轮询兜底、收尾门控、
  撤项门控、占令牌决策、补占令牌）逐一确认回归测试报红后恢复。
- **真机冒烟（2026-11-24）**：`tools/ui-smoke.ps1` 12 项全部通过（暂停/恢复、定时暂停、
  按钮标签翻转、右键复制代理地址、配置热生效、诊断面板开关与结论、`×` 只隐藏）；
  新增的 `tools/ui-smoke-intent.ps1` 7 项全部通过（意图口径、被顶掉归因、CLI 同口径、
  待办出现与回落、`--no-sysproxy` 不误报、收尾干净）。

### 已知风险

- **Windows Defender 行为检测误报**：接管系统代理 + 登记 RunOnce + 开机自启的组合行为
  会被判成 `Behavior:Win32/Impact.A!ml`（ID `2147776683`，严重），未签名的 exe 在接管瞬间可能被隔离。
  本机验收已通过 Defender 排除项绕开；面向用户的发布仍需提交误报并向用户说明处理方式，
  详细步骤见 README「故障排查」。

## [0.12.0] - 2026-11-13

### 变更

- **移除 hosts 模式与提权全链路（A 组减负）**：通途收敛为「系统代理 + 可选无 SNI 反代」的
  最小侵入形态，**全链路不再需要管理员权限**。删除内容：
  - 写系统 `hosts` 托管块的整条链路（`internal/hosts` 包、hosts 刷新定时器、
    `hosts_refresh_minutes` 配置、托管块原子写与还原）；
  - 提权相关的命令与自启方式：`tongtu start --no-hosts`、`autostart on --elevated`、
    「最高权限」计划任务（schtasks）创建/删除/查询、`--elevated` 重启提示与
    窗口「以管理员重启」待办；
  - 窗口 / 托盘 / 启动摘要 / 状态 JSON 中的 Hosts 开关与 `hosts` 字段：
    状态条胶囊由三项减为两项（系统代理、无SNI反代），控制端口 `/mode` 只收 `sysproxy`。
- **配置升 `version: 5`**：migrate 只丢弃 `hosts` / `hosts_refresh_minutes` 两个键，
  其余设置（含 `mitm`）原样保留；升级前照旧备份为 `config.yaml.vN.bak`。
- **不走系统代理的程序（如 Steam 客户端）改为显式接入**：在程序自身设置里把代理指向
  `127.0.0.1:19180` 即可，不再承诺 hosts 覆盖，也不再要求管理员。
- **保留不变**：系统代理接管与还原、无 SNI 反代（opt-in，根证书装当前用户存储）、
  监护进程 + RunOnce 断电自愈、DoH 干净解析与优选、健康自愈、HKCU Run 普通自启、
  窗口 / 托盘 / 自检 / 诊断 / 待办、检查更新。
- 验收脚本（crash / recover / soak / ui-smoke / uninstall / add-defender-exclusion）与
  README、USAGE、THIRD-PARTY 文档同步对齐；`uninstall.ps1` **保留** hosts 托管块清理，
  但明确标注为「0.11 及更早版本残留兜底清理（需管理员）」。

### 验证

- 全门槛绿：`gofmt -l .` 空、`go vet ./...`=0、`staticcheck ./...`=0（v0.8.2，GOOS=windows）、
  `go test ./... -count=1` 全部通过。
- `tongtu test` 15/15 可用（代理运行时；直连 9/15 属预期，SNI 阻断域名靠反代救回）。
- `tools/accel-matrix.ps1`：代理回归 0、通途救回 2（steamcommunity / raw.githubusercontent）。
- `tools/speed-test.ps1`：经代理 5/5 全通、系统代理通道 5/5 全通。
- 启停还原断言：`stop` 后进程 0、`ProxyEnable=0`、无 `guard.json`、无 RunOnce 残留。
- `tools/crash-test.ps1` 通过（强杀后监护进程毫秒级还原）；
  `tools/recover-test.ps1` 通过（模拟断电 `__recover` 还原且幂等）；
  `tools/ui-smoke.ps1` 12/12 通过（两项胶囊、暂停/恢复、热加载、诊断、× 只隐藏）。
- 配置迁移实测：本机 `version: 4` + `mitm.enabled: true` 升到 `version: 5`，
  `hosts` 键丢弃、`mitm` 保留，备份 `config.yaml.v4.bak` 就位。
- `ui-smoke.ps1` 的剪贴板断言由固定 sleep 改为轮询：`clipboard.Copy` 要起一次 PowerShell
  写剪贴板（约 0.3 秒，冷启动更久），固定 500ms 在冷启动时会读到旧值。

## [0.11.0] - 2026-11-02

> 主题：**让诊断可行动**。0.10.0 的 `诊断` 会把问题说清楚，这一版把「说清楚」接到「解决它」：
> 结果能一键复制，结论是 `仅直连` / `不通` 时旁边直接出现 `加入站点` / `打开反代` / `打开配置`。
> 诊断本身仍然只读——按钮不点，就不会改任何配置。

### 新增

- **复制结果**：诊断面板底部第一颗按钮，把屏幕上的六行结果与「下一步」建议按同一套文字
  （含 CRLF 换行）复制到剪贴板，方便贴给别人排查。没有结果 / 正在诊断时按钮仍然在位、只是弱化，
  点了会说明原因，面板不会因为状态变化而跳动。
- **失败时的下一步动作**：只有结论为 `仅直连` 或 `不通` 才出现改配置的按钮，成功时不诱导用户动配置。
  - `加入站点`：把当前诊断的域名加入自定义白名单并立即生效；已经在列表里时只提示，不重复写入。
  - `打开反代`：加入站点并开启无 SNI 反代；缺根证书时先确认、支持一键安装，和开关反代同一套前置检查。
  - `打开配置`：直接打开 `config.yaml`，适合需要手改高级选项的情况。
  - `查看待办`：确实有未处理事项（装证书、以管理员重启…）时才出现，点开就是可执行的处理入口。
- **动作不自动重跑诊断**：改完配置只提示「再点诊断可复查」，避免把「刚才那次的结果」和
  「又测了一次的结果」混在一起；想确认是否生效，再点一次 `诊断` 即可。
- **诊断面板说明更明确**：底部改为「诊断只读；下面的按钮只有点了才会改配置。结果按当前运行状态计算。」
  把「诊断」和「点了才发生的动作」分开说清楚。

### 变更

- **动作按钮复用既有交互层**：动作行与其它自绘控件走同一份几何（`uiLayout.Regions`），
  悬停、手型光标、悬浮说明、Tab / Shift+Tab 焦点与键盘激活都自动可用；窄或矮窗口放不下时
  先放弃动作行，保证 6 行结果、建议与底部说明仍然可见。
- **快照补充诊断进度**：`/ui/layout` 新增 `probe_busy` 与 `probe_verdict`，真机脚本不必去猜
  「诊断什么时候结束」或从一闪而过的状态条提示里读结论；两者同时进入布局缓存键，
  保证诊断中 → 完成的瞬间快照会刷新。
- **`ui-smoke.ps1` 覆盖复制结果**：诊断出结论后点 `复制结果`，校验剪贴板里确实有
  「通途诊断：<域名>」与「建议：」，失败时列出实际剪贴板内容。
- README / USAGE 同步补充动作按钮、复制结果、失败动作与 FAQ（诊断与自检的区别）。

### 验证

- 新增测试：动作列表（未诊断 / 诊断中 / 输入错误只有弱化的复制；成功不出现改配置按钮；
  失败时给出加入站点 / 打开反代 / 打开配置；有待办才多一个查看待办）、复制文本与界面一致
  （六行 + 建议、CRLF、暂停提示）、动作行几何（与建议 / 说明不重叠、窄窗口可放弃、中心点命中自己）、
  窗口交互（失败后加入站点、已在站点时不重复添加、打开反代调用 `SetSiteMITM`、打开配置、
  无结果时点击复制给出原因）。
- 本地通过：`gofmt`、`go vet ./...`、staticcheck、`go test ./... -count=1`、
  `GOOS=linux go build ./...`、`.\build.ps1`；`dist\tongtu.exe version` 输出 `tongtu 0.11.0`。
- `-race` 与 Linux 测试由 CI 覆盖（本机无 gcc / WSL）。
- CI 实跑全绿（run `41395145776`，提交 `51d6b23`）：格式与静态检查、Linux 测试、
  Windows 完整测试均通过。
- Release 实跑成功（run `41395319667`，tag `v0.11.0` → `51d6b23`）：质量门、构建、
  exe 版本自检、打包与发布全部通过。`releases/latest` 已指向 v0.11.0；
  `tongtu-0.11.0-windows-x64.exe`（10,156,544 字节）SHA-256 为
  `d80ae1d6129f80f211c22167dd2c92097d2970867ef8020eca1bb6b2f7effafa`，
  与 Release 附件 `SHA256SUMS.txt` 及资产 digest 一致；下载后 `tongtu version` 输出
  `tongtu 0.11.0`。
- 真机界面冒烟（`tools/ui-smoke.ps1`）于 2026-11-04 补跑通过：12 项断言全绿，
  含暂停 / 恢复、复制代理地址、热加载、诊断结论与「复制结果」、× 只隐藏窗口。
  详细结果见下面的 `[未发布]` 段。


## [0.10.0] - 2026-11-02

> 主题：**不用开终端也能查清一个域名卡在哪**。窗口第二行新增 `诊断`：输入（或粘贴）一个域名，
> 固定 6 行显示干净解析、TCP:443、直连 HTTPS、经代理与无 SNI 反代命中，失败时直接给出
> 「下一步做什么」。诊断只读，不修改任何配置。

### 新增

- **窗口内域名诊断面板**：点 `诊断` 把卡片区换成诊断面板，输入域名后点「诊断」或按 `回车`。
  结果分六行：`结论 / 解析 / TCP:443 / 直连 HTTPS / 经代理 / 无SNI反代`；下面一段「下一步」
  说明卡在哪、该做什么（换优选 IP、检查代理、为该站打开反代、先启动通途……）。
  输入可以直接粘贴完整网址，协议 / 路径 / 端口 / 末尾的点都会自动去掉。
- **固定行数，结果不跳动**：面板行数与位置在诊断前、诊断中、诊断后完全一致，结果只替换值；
  窗口窄或矮时按可用高度裁剪行数，但「下一步」与底部说明始终可见。
- **`App.Probe`**：`internal/app/probe.go` 复用当前实例已经建好的解析器与运行状态
  （`selfcheck.Prober` + 当前配置的 `mitm_domains`），窗口只负责展示；`cmd/tongtu`
  不自己拼探测逻辑，与 `tongtu test <域名>` 共用 `internal/selfcheck`。
- **输入校验只接受具体域名**：复用 `config.NormalizePattern`，但明确拒绝通配写法
  （诊断需要一个具体目标），非法输入只把原因写在面板与提示里，不派发探测。
- **暂停时也诚实**：暂停后仍可诊断「经代理」这一列，但建议文案会说明系统流量并未经过本地代理，
  不会把「本地代理还通」说成「正在加速」。
- **与站点面板互斥**：诊断与 `站点` 共用卡片区，打开一个会关掉另一个；打开诊断时焦点直接
  进入输入框，关闭后交回窗口，不会停在隐藏控件上。

### 变更

- **面板状态从「有没有站点输入框」改为显式类型**：`uiLayout` 记录 `PanelOpen` / `PanelKind`，
  `uiPanelState` 增加 `Kind` 与 `ProbeHost`，快照 `/ui/layout` 新增 `probe_open` / `probe_host`，
  脚本能直接判断当前是日志、站点还是诊断视图（`sites_open` 语义不变）。
- **`诊断` 按钮行为与 `站点` 一致**：打开时保持选中态，再点一次回到日志；输入为空或诊断进行中
  按钮只弱化、不隐藏，点了会说明原因（「请先输入域名」「诊断正在进行」）。
- `windowActions.Probe` 缺失时面板仍可打开，并在建议区写「当前实例不支持诊断」，不会 panic。
- README / USAGE 同步补充诊断面板、动作按钮、键盘（诊断输入框回车 = 诊断）与 FAQ
  （诊断与自检的区别）。

### 验证

- 新增测试：诊断行文案与语气（可用 / 仅直连 / 解析失败 / TCP 不可达 / 代理未运行 / 暂停）、
  下一步建议、输入规范化（含拒绝通配）、几何（固定 6 行、窄窗口裁剪、按钮计数 9）、
  窗口交互（打开与运行、回车、进行中重入、与站点互斥、非法输入、无 `Probe` 实现）、
  快照 `probe_open` / `probe_host`，以及 `App.Probe` 在已取消 ctx 下仍返回明确失败行。
- 本地通过：`gofmt`、`go vet ./...`、staticcheck、`go test ./... -count=1`、
  `GOOS=linux go build ./...`、`.\build.ps1`；`dist\tongtu.exe version` 输出 `tongtu 0.10.0`。
- `-race` 与 Linux 测试由 CI 覆盖（本机无 gcc / WSL）。
- CI 实跑全绿（run `41382596415`，提交 `55ec58c`）：格式与静态检查、Linux 测试、
  Windows 完整测试均通过。
- Release 实跑成功（run `41382742726`，tag `v0.10.0` → `55ec58c`）：质量门、构建、
  exe 版本自检、打包与发布全部通过。`releases/latest` 已指向 v0.10.0；
  `tongtu-0.10.0-windows-x64.exe`（10,141,184 字节）SHA-256 为
  `4498217378542cef3d3e2c600668271943f6214f4b412406d0da08b6f44eb321`，
  与 Release 附件 `SHA256SUMS.txt` 及资产 digest 一致；下载后 `tongtu version` 输出
  `tongtu 0.10.0`。

## [0.9.0] - 2026-11-01

> 主题：**默认方式不需要任何额外准备**。新安装只接管系统代理——不需要管理员权限、不需要
> 安装根证书；Hosts 模式与无 SNI 反代改为用户自己打开，需要时才做那些准备。

### 变更

- **默认只开系统代理**：`Default()` 现在是 `system_proxy: true`、`hosts: false`、
  `mitm.enabled: false`。首次启动不会改写系统 hosts，也不会生成或安装本地根证书，
  更不会弹「是否安装根证书」的询问框——装好 exe 双击就能用。
- **Hosts 与反代改为显式开启**：在窗口开关或托盘菜单里打开后会立即生效并写回
  `config.yaml`，下次启动沿用；打开反代时若缺根证书，窗口与托盘都会先问一次并支持一键安装
  （装完继续开启），不需要用户去终端执行 `tongtu cert install`。
- **反代名单与 `auto_cert` 仍然预置**：`mitm.domains` 的默认域名保持不变，`auto_cert: true`
  也保留——用户打开反代的那一刻即可用，不必再补配置。
- **旧配置不受影响**：升级只补缺失字段，用户显式写着的 `hosts: true` / `mitm.enabled: true`
  不会被改掉；`config.yaml` 的 `version` 仍为 4，不触发额外的迁移备份。
- **不新增正向标志**：开启是持久选择（托盘 / 窗口 / 配置），`--no-sysproxy`、`--no-hosts`、
  `--no-mitm` 仍然只做本次启动的临时减法，不写回配置。
- 帮助文本、README、USAGE 同步改写：默认行为、场景 A/B/C、托盘菜单默认勾选、自启说明、
  配置样例与 FAQ（「默认会装证书 / 改 hosts 吗」）。

### 验证

- 新增测试 `TestDefaultOnlySystemProxy`：默认必须开系统代理、关 Hosts 与反代，同时反代名单
  与 `auto_cert` 仍预置；`TestLoadUpgradesOldConfig` 断言旧配置缺失字段取新默认值，
  用户显式开关不被改写；`TestOneShotFlagsNotPersisted` 显式打开 hosts 后仍验证一次性标志不落盘。
- 本地通过：`gofmt`、`go vet ./...`、staticcheck、`go test ./... -count=1`、
  `GOOS=linux go build ./...`、`.\build.ps1`；`dist\tongtu.exe version` 输出 `tongtu 0.9.0`。
- 冒烟（临时 `APPDATA`，不碰本机真实配置）：`tongtu status` 生成的新配置为
  `version: 4`、`system_proxy: true`、`hosts: false`、`mitm.enabled: false`，
  数据目录里只有 `config.yaml`，没有生成 `ca.crt` / `ca.key`。
- `-race` 与 Linux 测试由 CI 覆盖（本机无 gcc / WSL）。
- CI 实跑全绿（run `41272959308`，提交 `18be528`）：格式与静态检查、Linux 测试、
  Windows 完整测试均通过。
- Release 实跑成功（run `41272965529`，tag `v0.9.0` → `18be528`）：质量门、构建、
  exe 版本自检、打包与发布全部通过。`releases/latest` 已指向 v0.9.0；
  `tongtu-0.9.0-windows-x64.exe`（10,108,928 字节）SHA-256 为
  `7e1346255cddc93e9c26dcae5cc8114c9aac5058026435c1df91d41d870ebe9e`，
  与 Release 附件 `SHA256SUMS.txt` 及资产 digest 一致；下载后 `tongtu version` 输出
  `tongtu 0.9.0`。

## [0.8.0] - 2026-10-31

> 主题：**窗口不摸鼠标也能走完**。这一版把自绘控件接进键盘焦点顺序（Tab / Shift+Tab /
> 回车 / 空格 / Esc），并给日志区补上空状态提示——清空日志或刚打开窗口时不再是一片空白。

### 新增

- **键盘可达性**：窗口维护一份「逻辑焦点」，`Tab` / `Shift+Tab` 在全部可交互控件之间按几何
  顺序（从上到下、从左到右）循环，`回车` / `空格` 激活当前控件，`Esc` 收起焦点。焦点用
  控件内侧两圈 1 像素的中性文字色环表示（强调色仍只给标题，不新增语义）；窗口失焦时环收起，
  回来时还在原处。鼠标点过的按钮就是键盘的出发点，点完直接按 `Tab` 会从它继续。
- **输入框不再困住键盘**：过滤框、站点输入框与日志区通过 `SetWindowSubclass` 把 `Tab` / `Esc`
  交回窗口，`Tab` 因此能从输入框继续循环而不是被系统截住；站点输入框里按 `回车` 等于点「添加」。
  取不到 `SetWindowSubclass` 时静默退化，鼠标操作与其余键盘行为不受影响。
- **日志空状态**：没有任何日志时（刚打开窗口 / 清空之后）日志区显示一行
  「（暂无日志 · 新的运行记录会显示在这里）」，与「没有匹配」的提示分开表述；
  第一条真实日志到达时提示自动让位。

### 变更

- **清空日志走整体重画**：「清空窗口日志」不再只清控件文本，而是连缓冲区一起清空并重画，
  空状态提示与后续新日志的样式因此不会错位。

### 验证

- 新增测试：Tab 停靠点顺序与循环（含空列表 / 回绕 / 来源失效）、键盘 Tab 循环与 Esc 收起、
  回车激活焦点控件、点击按钮取得键盘焦点、输入框 Tab 交回窗口、站点输入框回车添加、
  焦点环绘制（无焦点时不着色、有焦点时画在控件内侧）、清空日志后的空状态与新日志让位。
- 本地通过：`gofmt`、`go vet ./...`、staticcheck、`go test ./... -count=1`、
  `GOOS=linux go build ./...`。`-race` 与 Linux 测试由 CI 覆盖（本机无 gcc / WSL）。
- CI 实跑全绿（run `41169320239`，提交 `4b084d1`）：格式与静态检查、Linux 测试、Windows 完整测试
  均通过。
- Release 实跑成功（run `41170814404`，tag `v0.8.0` → `4b084d1`）：质量门、构建、exe 版本自检、
  打包与发布全部通过。`releases/latest` 已指向 v0.8.0；`tongtu-0.8.0-windows-x64.exe`
  （10,108,928 字节）SHA-256 为
  `2a57214eb0242f8710df5630d770d3f5d0935e79d50f36dd5c55710e6fe4d756`，
  与 Release 附件 `SHA256SUMS.txt` 及资产 digest 一致；下载后 `tongtu version` 输出 `tongtu 0.8.0`。

## [0.7.0] - 2026-10-31

> 主题：**把「临时关一下」和「再加个站点」变成点两下的事**。这一版把暂停从
> 「一直停到手动恢复」扩展成按时长自动恢复，并把自定义站点从只能改 YAML 搬到窗口里；
> 顺带收尾了站点面板的行反馈与不可用态。

### 新增

- **定时暂停**：窗口「暂停」与托盘「暂停定时」子菜单提供 15 分钟 / 30 分钟 / 1 小时 / 2 小时
  四档，到点由 app 层自动恢复（窗口隐藏、只剩托盘也照常到期）；暂停后同一按钮变「恢复」，
  可随时提前恢复。剩余时间写进窗口状态条与托盘提示（「已暂停（12 分钟后自动恢复）」），
  `tongtu status` 也会输出「自动恢复: …」。
- **定时器语义**：暂停只有「手动暂停」与「定时暂停」两种，共用同一套撤销 / 装回逻辑；
  重复选择时长只改到期时间，不会重复还原系统设置；每次暂停 / 恢复 / 退出都会作废旧定时器
  （`pauseGen`），不会出现「手动恢复后旧定时器又把东西恢复一次」。
- **自定义站点面板**：窗口第二行动作区新增「站点」，卡片区在日志与站点面板之间切换。
  输入域名（可直接粘贴完整网址，自动去掉协议 / 路径 / 端口）→「添加」，每行显示域名、
  可单独开关「反代」、可「删除」；改动立即重建白名单并写回 `config.yaml`，hosts 与反代当场跟上。
- **站点列表合并展示**：`custom.domains` 与 `custom.mitm_domains` 合并成一行一条；
  只写在反代名单里的域名也会显示、可删，不必回去改文件。
- **输入校验复用配置规则**：新增 `config.NormalizePattern`，窗口与配置文件用同一套写法校验
  （通配位置、协议 / 端口 / 路径都会给出具体原因）。

### 变更

- **站点增删不卡窗口**：改配置 + 重建规则放到后台 goroutine，完成后用 `PostMessage`
  回到窗口线程刷新控件与几何；站点列表也在后台读取，窗口线程不碰 app 锁。
- **外观收尾**：站点行悬停时整行铺交互底色，行间与底部说明上方加发丝线；
  「添加」按钮在输入框为空时只弱化文字、不响应悬停（点了仍会说明原因），输入变化即时重画。
  绘制顺序固定为「卡片 → 面板 → 状态条与控件」，行底色不会盖住胶囊与按钮。
- **面板不做滚动**：窗口太矮时只画放得下的行；太窄时先放弃「反代」胶囊保住域名与「删除」，
  再窄才放弃「添加」按钮。

### 验证

- 新增测试：暂停定时（到期自动恢复、手动恢复作废旧定时器、重复暂停只改到期时间、
  无接管项不设定时器）、自定义站点生命周期与 MITM-only 合并、`NormalizePattern`、
  站点面板几何（空列表 / 窄窗口 / 行溢出）与交互（添加 / 删除 / 切反代 / 重复点击 / 失败）、
  快照；绘制层覆盖禁用态、整行反馈、状态点不被行底色盖住、分隔线完整。
- 本地通过：`gofmt`、`go vet ./...`、staticcheck、`go test ./... -count=1`、
  `GOOS=linux go build ./...`。`-race` 与 Linux 测试由 CI 覆盖（本机无 gcc / WSL）。
- CI 实跑全绿（run `41165746676`，提交 `acc09ab`）：格式与静态检查、Windows 完整测试、
  Linux `go test -race` 均通过。过程中修掉一个只在 Windows runner 暴露的测试竞态：
  `TestHoverAndLeave` 用 `SendMessage` 合成 `WM_MOUSEMOVE` 不会移动真实光标，系统可能补一条
  迟到的 `WM_MOUSELEAVE`，窗口也可能在 `show` 之后才收到最终尺寸调整，导致 `hoverID`
  偶发为空；用例改为每次重新取几何、重复发送并等待命中，读写 `hoverID` 时加锁。
- Release 实跑成功（run `41165749667`，tag `v0.7.0` → `acc09ab`）：质量门、构建、exe 版本自检、
  打包与发布全部通过。`releases/latest` 已指向 v0.7.0；`tongtu-0.7.0-windows-x64.exe`
  （10,096,640 字节）SHA-256 为
  `cb560e203e21e90f42e7530cdaa7e4506b4473e67d71749a9277716f569cb6ca`，
  与 Release 附件 `SHA256SUMS.txt` 及资产 digest 一致；下载后 `tongtu version` 输出 `tongtu 0.7.0`。

## [0.6.0] - 2026-10-26

> 主题：**跑着跑着坏了，能自己好**。0.5.0 解决了「能不能装、能不能升级」，
> 这一版处理更难缠的一类问题：进程还在、界面还显示「运行中」，但网络已经不通了。
> 同时补上睡眠唤醒、换 Wi-Fi / 插网线之后的自动恢复，以及无 SNI 反代的自动化测试安全网。

### 新增

- **假活自愈**：新增健康状态机（`ok` / `degraded` / `healing` / `paused` / `stopped`），
  每 15 秒检查一次「本地代理监听、hosts 托管块、本地 `:443` 监听、DoH 端点状态、系统代理归属」。
  发现可自愈的问题就当场修：重新绑定代理监听（端口被占用时自动换空闲端口并同步系统代理）、
  重写 hosts 托管块、重置 DNS 缓存与端点顺序并重新预热。
  系统代理若已被 Clash / v2rayN 等程序接管，**只标记降级并写明原因，不抢回、不覆盖**。
  `tongtu status`、复制诊断与窗口状态条都会显示健康度、自愈次数与降级原因。
- **睡眠 / 换网恢复**：窗口收到 `WM_POWERBROADCAST` 的自动恢复 / 用户恢复 / 严重休眠恢复
  事件时立即触发；跨平台侧另有网络指纹轮询（接口名、状态、MTU、非回环地址的哈希），
  换 Wi-Fi、插网线、VPN 开关、DHCP 换地址都会触发同一套恢复。恢复动作串行化并做 3 秒防抖，
  同一次事件引发的多个消息只真正执行一遍；DNS 全失败时的重置另有 2 分钟冷却，避免断网期间空转。
- **MITM 自动化测试安全网**：为 `internal/mitm` 补齐 CA 生成/加载/损坏恢复、证书链与
  DNSNames、指纹、并发签发缓存、安装确认与拒绝路径测试；为 `internal/proxy` 补齐
  无 SNI 反代的 CONNECT + 本地解密、SNI 缺失/名单外拒绝、Host 头路由、请求透明转发、
  上游 502、IPv6 候选、候选过滤/去重、优选缓存与 HTTP/2 禁用测试。全部使用本地 TLS
  upstream 与假解析器，不依赖真实外网。

### 变更

- **网络状态可整体作废**：`resolver.Reset()` 清 DNS 缓存、恢复端点顺序、清故障标记、
  失效远程 hosts；`proxy.ResetNetwork()` 清优选 IP 缓存并关闭空闲连接。远程 hosts 增加
  generation 机制，换网前发出、换网后才返回的旧抓取结果会被丢弃，不会把旧 IP 写回来。
- **系统代理换口**：新增 `sysproxy.Retarget()`，代理监听换端口时只在本实例仍持有系统代理的
  前提下更新注册表与状态文件，并保留接管前的原值；`Enable` / `Disable` / `Retarget` / `Held`
  统一串行化，避免健康自愈与退出流程交错执行留下半成品。
- **健康检查不访问外网**：只查本地监听、hosts 托管块、DNS 端点状态与系统代理归属，
  不会因为健康检查本身产生对外流量；hosts 重写失败（如非管理员）或 `:443` 长期被占用时，
  同类自愈动作有 1 分钟冷却，避免每 15 秒重试并刷日志。

### 验证

- 新增测试：健康状态机、监听丢失后自动重绑、恢复防抖与重复触发、未启动时恢复为空操作、
  DNS 全失败判定、网络指纹稳定性与地址变化敏感性；`resolver.Reset` 清缓存/恢复端点顺序、
  远程 hosts 失效后重新抓取、`proxy.ResetNetwork` 清优选缓存、`sysproxy.retargetPlan`
  只改仍由本实例持有的注册表值、窗口电源消息触发与去重。
- 本地通过：`gofmt`、`go vet ./...`、staticcheck、`go test ./... -count=1`、
  `GOOS=linux go build ./...`；关键包 `go test ./internal/app ./internal/proxy ./internal/resolver
  ./internal/sysproxy ./cmd/tongtu -count=30` 无 flake。
- MITM 测试全部使用本地 TLS upstream 与假解析器，CI 的 Windows 完整测试与 Linux `-race`
  覆盖本机无法运行的部分（本机无 gcc / WSL）。
- CI 实跑全绿（run `40257927262`，提交 `1d3b56d`）：格式与静态检查、Windows 完整测试、
  Linux `go test -race` 均通过。过程中修掉一个只在 Windows CI 暴露的测试竞态：
  `healthLoop` 的首次健康检查可能先于用例断言完成自愈，前置条件改为接受
  「端口已释放」或「后台已完成自愈」两种路径。
- Release 实跑成功（run `40258184336`，tag `v0.6.0` → `4275ab4`）：质量门、构建、exe 版本自检、
  打包与发布全部通过。`releases/latest` 已指向 v0.6.0；`tongtu-0.6.0-windows-x64.exe`
  （10,026,496 字节）SHA-256 为
  `c8b9172af52d92cc032d0b80559d8da5891636c73a4ee98762780139b1dae4a2`，
  与 Release 附件 `SHA256SUMS.txt` 一致（通过 GitHub 资产 digest 交叉核对）。

## [0.5.0] - 2026-10-23

> 主题：**把「能升级」做成闭环**。0.4.0 做了检查更新，但仓库里没有任何 Release，
> 点了也只能看到「仓库还没有发布版本」。这个版本补上发布流水线，并顺手修掉一个
> 以后一定会咬人的问题：配置版本升级会把用户设置整体重置。

### 新增

- **CI 质量门**（`.github/workflows/ci.yml`）：每次 push / PR 自动跑
  gofmt、`go vet`、staticcheck、Windows/Linux 交叉编译；测试分两个平台——
  Windows 跑完整测试（窗口、注册表、证书相关），Linux 跑 `go test -race`。
  在此之前这些检查全靠「记得在本地跑一遍」。
- **Release 流水线**（`.github/workflows/release.yml`）：推送 `vX.Y.Z` tag 后自动
  校验 tag 与 `VERSION` 一致 → 跑质量门 → `build.ps1` 构建 → 生成
  `tongtu-X.Y.Z-windows-x64.exe` 与 `SHA256SUMS.txt` → 用 CHANGELOG 条目生成发布说明 →
  创建 GitHub Release。重复执行会覆盖附件与说明，不会因为 Release 已存在而红掉。
  发布前还会运行一次构建出的 exe 并核对版本号，防止「tag 对了、exe 里版本没进去」。
- **`tools/release-notes.ps1`**：从 CHANGELOG 提取指定版本条目，并在开头附上下载与
  校验说明；本地也能先预览发布说明。
- README 增加 CI 徽章与「发布与升级」一节：下载、`Get-FileHash` 校验、退出后覆盖 exe 的完整步骤；
  USAGE 增加「升级」小节。

### 变更

- **配置升级不再重置用户设置**：旧版配置仍会备份为 `config.yaml.vN.bak`，但升级方式从
  「按新默认值重建」改为「新默认值打底、旧文件覆盖」——你改过的端口、服务组、
  自定义站点、日志设置都会保留，只有缺失字段取新默认值。语义确实变化的值由新增的
  `migrate` 逐版本定点修正（本次修正了 `223.5.5.5` 的 DoH 路径 `/dns-query` → `/resolve`）。
- **配置文件版本高于程序时明确拒绝**：用旧版程序打开新版配置会直接报错并提示升级通途，
  而不是按旧结构读一遍再写回去、悄悄丢掉新字段。
- **配置写入改为原子写**（临时文件 + 改名）：写一半被强杀或蓝屏时不会留下半截 YAML，
  避免下次启动因为配置损坏直接失败。

### 验证

- 新增配置测试：无版本号旧配置、带版本号旧配置、未来版本配置、覆盖写入与临时文件清理；
  确认用户端口 / 服务组 / 自定义站点 / 日志级别保留，错误端点被定点修正，缺失字段取新默认值。
- `gofmt` / `go vet` / `staticcheck` / `go test ./...` / `GOOS=linux go build ./...` 全绿。
- 两个 workflow 用 YAML 解析器校验通过；`release-notes.ps1 -Version 0.4.0` 本地预览正常。
- CI 实跑全绿（run `39882488577`）：格式与静态检查、Windows 完整测试、Linux `go test -race` 均通过。
  过程中修掉两处只在 CI 暴露的问题：staticcheck 在 Linux 下把 Windows 专用符号误报为 U1000
  （改为按 Windows 目标平台检查）；非 Windows 的 `processAlive` 恒为 false，导致监护令牌
  回收测试误判（改为按 Unix 的 signal 0 语义判断进程存活）。
- 首次 Release 实跑成功（run `39885561462`，tag `v0.5.0` → `6023468`）：质量门、构建、
  打包与创建 Release 全部通过。`releases/latest` 已指向 v0.5.0；下载的
  `tongtu-0.5.0-windows-x64.exe`（9,973,248 字节）SHA-256 为
  `a4c21b41d921d30f62e4bda71b00f0122b2af2be464d68d274c6c5daf877f31f`，
  与 Release 附件 `SHA256SUMS.txt` 一致。
- 修掉两个 Windows UI 测试 flake：合成 `WM_MOUSEMOVE` 时真实光标在窗口外，
  `TrackMouseEvent` 会立刻投递 `WM_MOUSELEAVE` 把悬停状态清掉（改为只在真实光标位于
  客户区时跟踪离开）；`TestWindowProcHandlesSessionEnd` 未清理关机去重时间戳，
  会让后续用例在 3 秒内被误判成「同一次关机」。

## [0.4.0] - 2026-10-22

> 主题：**跑得久、坏得少、能升级、能卸干净**。前三个版本在解决「能不能用、好不好用」，
> 这个版本回答的是难听但更重要的问题：突然断电/蓝屏之后，系统代理、hosts 会不会被丢在半路？
> 连续跑一天会不会越吃越多？装完怎么干净地拿走？

### 新增

- **断电自愈**：接管系统期间，在 `HKCU\...\RunOnce` 登记 `TongtuRecover`，值就是
  `"<exe>" __recover`；监护进程每 1.5 秒巡检一次，被别的东西删掉就补回来（值相同不写注册表，
  避免无意义的磁盘写入）。下次登录时 `__recover` 会把上一次没有正常退出而残留的系统代理、
  hosts、`guard.json` 收干净，然后**自己清掉 RunOnce**——只兜底一次，不留常驻项。
  暂停、手动关掉接管、正常退出（含 `tongtu stop`、监护进程还原）都会立即撤销它。
  `__recover` 是幂等的：如果检测到还有活着的持有者（例如只是界面崩了、服务还在跑），
  它什么都不做。
- **检查更新（只查不下载）**：托盘菜单新增「检查更新」，命令行是 `tongtu version --check`。
  走 GitHub Releases API，显示「已是最新 / 发现新版本 vX.Y.Z」；有新版本时问一句，
  点是就用浏览器打开 Release 页面。**不做自动下载替换**：通途是绿色单文件，
  在 Windows 上替换正在运行的 exe 不可靠，悄悄失败比不升级更糟。
  遇到「仓库还没有发布版本」、限流、网络错误都会单独说明，不会笼统报「检查失败」。
- **`GET /ui/layout`**（控制端口）：返回自绘控件（尤其是动作区按钮）的矩形与 `id`、`label`。
  这是给 `tools/ui-smoke.ps1` 用的：像素坐标悬停会被状态条流量计数刷新带偏
  （实测确实会点到空白处），改成「先读几何、再按 `id=pause` 精确点击」。
  顺带让脚本能断言按钮文案在 `暂停` / `恢复` 之间翻转，而不只是看日志。
- **`tools/soak-test.ps1`**：长时间运行浸泡测试（默认 24 小时）。按固定间隔采样
  内存 / 句柄 / 线程 / CPU / 本地代理连接数 / 日志轮转情况 / 接管状态与 RunOnce，
  边跑边写 CSV，结束时判断「有没有异常增长」，并正常停止实例、还原系统代理与 hosts。
  `-NoHosts` / `-NoMITM` 可只浸泡部分路径。
- **`tools/uninstall.ps1`**：按顺序撤销进程、开机自启、RunOnce、本地根证书、
  系统代理残留、hosts 托管块；`-Purge` 删数据目录、`-RemoveExe` 删 exe。
  默认只撤销系统改动、保留 exe 与配置（误删配置的代价比多点一次高）。

### 修复

- **卸载脚本误报「移除根证书失败」**：通途是 GUI 子系统程序（双击不弹黑框的前提），
  用 `& $exe ...` 调用时 PowerShell 不会等它结束、`$LASTEXITCODE` 也不会被赋值，
  于是「证书其实已经删掉了」被当成失败。改用 `Start-Process -Wait -PassThru`
  重定向输出到临时文件，同时拿到真实退出码与输出，失败时也能把原因打出来。

### 验证

- 真机 `tools/recover-test.ps1`：启动 → 杀监护进程 → 杀主进程 → 执行 `__recover` →
  断言系统代理已关、RunOnce 已清、`guard.json` 已回收、hosts 无托管块、无进程残留；
  重复执行幂等，一次通过。
- 真机 `tools/ui-smoke.ps1` 全绿：按 `/ui/layout` 点 `暂停` → `ProxyEnable 1→0`、托管块 `2→0`、
  RunOnce 撤下、按钮文案变 `恢复`；再点 → 反向恢复、RunOnce 重新登记；右键「复制代理地址」、
  配置热生效、`×` 只隐藏窗口均通过。
- `tools/soak-test.ps1 -Hours 0.05 -IntervalSec 10` 短跑通过：18 个样本，内存约 +2.5 MB、
  句柄 +54 后走平（启动期预热，不是线性增长），CSV 正常落盘，结束时系统状态干净。
- `tools/uninstall.ps1` 真机跑了两轮（无实例 / 有实例接管中），第二轮起全绿：
  正常停止实例、还原系统代理与 hosts、移除证书；随后 `cert install` 恢复本机证书。
- `tongtu version --check` 真机连通 GitHub API（仓库暂无 Release，正确显示「仓库还没有发布版本」）。
- `gofmt` / `go vet` / `staticcheck` / `go test ./...` / `GOOS=linux go build ./...` 全绿；
  新增测试覆盖更新检查（新版本 / 同版本 / 404 / 403 限流 / 5xx / 坏 JSON / 版本比较）、
  `/ui/layout`（正常、405、nil 时 404）、暂停后的几何快照（`id=pause` 文案翻转）。

## [0.3.0] - 2026-10-22

> 主题：**能加速自己的站点**。往 `config.yaml` 里加一行域名、保存，就生效——不用重启，
> 也不用动代码；想临时全关也只点一下。

### 新增

- **自定义站点**（配置里的 `custom:` 段）：

  ```yaml
  custom:
    domains: ['my.site.com', '*.example.com']   # 走系统代理模式（白名单）
    mitm_domains: ['blocked.site.com']          # 额外走无 SNI 反代
  ```

  规则在加载时规范化（转小写、去空白、去重）；写错（带 `https://`、端口、路径，
  或通配位置不对）会直接报错告诉你哪条不对，而不是存进去以后永远匹配不上。
  通配只进系统代理白名单——hosts 没法枚举通配，硬写进去只会得到一个无意义的主机名。
- **改完保存即生效**：每 2 秒看一次 `config.yaml`（修改时间 + 大小），变了就重新加载，
  把「服务组 / 自定义站点 / 反代域名」应用到正在运行的实例，日志里写一条「配置已热生效」。
  端口、DNS 端点、日志级别这些要重建组件的字段仍需重启——文档里写明，界面不撒谎。
  编辑器正在写文件时会等文件稳定再读；读出来的配置有错只报一次、继续用原来的规则。
- **一键暂停 / 恢复**：窗口动作区最左的 `暂停` 按钮、托盘菜单最上方的「暂停全部加速」，
  把系统代理、hosts、无 SNI 反代一次全撤掉，进程与窗口继续运行；再点一次按**原来的配置**
  原样恢复（不是「重新猜」）。暂停时状态条写「已暂停」、托盘提示同步，
  并且不会再拿「重新接管系统代理」这类待办催你——刚关掉的东西不该被当成故障。
- **复制代理地址**：日志区右键与托盘菜单各一项，复制 `http://127.0.0.1:19180` 形式的地址，
  方便填进别的程序。
- **运行时长**：状态条第二行末尾、托盘悬停提示与「复制诊断信息」里都能看到「已运行 3 小时 20 分」。
- `tongtu status` 遇到暂停中的实例写「已暂停 (… 可恢复 …)」，脚本里 grep 状态不会把暂停误判成停止。
- 剪贴板实现抽到 `internal/clipboard`，窗口与托盘共用一份。

### 修复

- **日志区右键菜单从来没弹出来过**（0.2.0 起的隐患）：`WM_CONTEXTMENU` 的子窗口句柄在
  `wParam`、坐标在 `lParam`，代码却拿 `lParam` 去比子窗口，判定永远不成立。真机右键一次就露馅。
  顺带改用 `lParam` 里的坐标定位菜单（键盘唤起时为 -1，退回鼠标位置）。
- **结果提示会被上一条提示的定时器吞掉**：`SetTimer` 用同一个 id，旧提示的 `WM_TIMER`
  如果正好落在新提示发出之后，会把新提示一起清掉（「正在暂停…」之后那句「已暂停」偶发消失，
  6 次全量测试挂 1 次才被抓到）。现在只清真正到点的那条，没到点就按剩余时间重挂。
- **自检结果晚于「体检结束」**：原来先清「体检中」标记、再写结果，按钮已经回到「自检」
  而结果还没出现；现在写完结果才收尾，两个信号是同一件事。

### 验证

- 真机：点 `暂停` → 注册表 `ProxyEnable 1→0`、hosts 托管块 `2→0`、日志
  「已暂停加速：系统代理、hosts 与反代均已还原 可恢复=true」；再点 `恢复` →
  `ProxyEnable 0→1`、托管块 `0→2`、日志「已恢复加速」。
- 真机：日志区右键 → 菜单 → `复制代理地址`，剪贴板得到 `http://127.0.0.1:19180`。
- 真机：往 `config.yaml` 加 `custom.domains: ['example.com']` 并保存 →
  日志「配置已热生效 services="[steam github]" 自定义域名=1 反代域名=6」，hosts 条目 27→28。
- 浅 / 深两套快照 PNG 复核布局（7 个动作按钮，`暂停` 在最左，不与详情行重叠）。
- `gofmt` / `go vet` / `staticcheck` / `go test ./...` / `GOOS=linux go build ./...` 全绿；
  新增测试覆盖自定义规则（规范化 / 拒绝非法写法 / 匹配与 hosts）、热加载（变更与幂等）、
  暂停记录（部分恢复、无接管时的空操作）、暂停按钮（执行 / 重复点击 / 失败反馈 / 文案切换）、
  提示定时器竞争、日志区右键目标、待办在暂停中保持安静、`humanUptime`、托盘提示。

## [0.2.0] - 2026-10-22

> 主题：**不用命令行**。装证书、体检、看「还差什么」、找日志，全在窗口里点得动。

### 新增

- **窗口自检**：动作区新增 `自检`，点一下就在日志卡片里逐个列出加速域名的**干净解析 / 直连 /
  经代理**三项结果，末尾一行合计（可用 / 仅直连 / 不通），结论同时显示在状态条；体检进行中
  按钮进入按下态、重复点击只提示不会再起一次。逻辑抽到新包 `internal/selfcheck`，
  与 `tongtu test` 共用同一份判定（结论列、失败原因、汇总），窗口只负责渲染
  （`cmd/tongtu/selfcheck_view.go`）。
- **根证书一键安装**：开启「无SNI反代」前先查证书，没装就问一句，点「是」装好后**直接打开反代**。
  窗口与托盘两个入口走同一段代码（`internal/mitm.EnsureInstalled`），
  「去终端执行 `tongtu cert install`」不再是必经之路。文案统一用 `mitm.InstallPrompt`。
- **待办**：动作区最左侧出现 `待办 N`（`>0` 才出现），点开是本机确实没配好的事——
  装根证书 / 以管理员身份重启（让 Hosts 生效）/ 开启开机自启 / 夺回被别的程序接管的系统代理，
  每条都带一句「为什么」，点一下即处理，处理完数字立刻重算。判断要问证书存储与计划任务
  （起进程），因此放在后台按 30 秒兜底刷新，不进 3 秒一次的状态轮询。
- **日志默认落盘**：默认写 `%APPDATA%\tongtu\tongtu.log`，超过 5 MB 轮转、保留 3 份
  （`cmd/tongtu/logfile.go`）—— 双击启动遇到问题时有东西可查，不必先改配置。
- **`日志 ▾` 菜单**：`打开日志文件`（资源管理器里定位到该文件；还没生成时打开数据目录）、
  `复制诊断信息`（版本、配置要点、服务组、端口、证书与自启状态）、`清空窗口日志`。
  原先露在动作区的「清空日志」收进这里，动作区因此精简为
  `待办 / 自检 / 服务组 / 打开配置 / 日志 / 退出`。
- **菜单统一实现**：新增通用 `popupMenu(hwnd, anchor, items)`（`menuBase=100`、
  `ClientToScreen` 锚点），服务组 / 待办 / 日志三个菜单共用——位置换算与关闭处理只有一份。

### 修复

- **托盘「退出」可能不生效**：窗口状态刷新原先与主流程抢同一个 `quit` 通道（容量 1），
  多一个接收者就可能让主流程永远等不到退出信号；改为独立的 `watchStop` 关闭信号。
- **缺证书不再只躺在日志里**：`--hidden` 启动时若反代因缺根证书起不来，
  现在会把这件事变成「待办」里的一条，点一下就能装好，而不是让用户自己去翻日志。

### 变更

- `log.file` 的语义：留空 / 未设置 = 写数据目录下的 `tongtu.log`；`off` / `none` / `-` = 不写文件
  （窗口与控制台不受影响）。老配置里为空串时会在校验阶段自动回填默认值，其它设置不动。

### 验证

- 真机：窗口 `自检` 跑完把结论写进卡片与状态条；`日志 ▾` 弹出 3 项、`待办` 弹出当前唯一一项
  （开机自启），按实际配置生成。
- 真机：`tongtu test` → 15 个域名：15 可用；日志文件正常写入并按 5 MB 轮转。
- 浅 / 深两套快照 PNG 复核布局（含 `待办 1`）。
- `gofmt` / `go vet` / `staticcheck` / `go test ./...` / `GOOS=linux go build ./...` 全绿；
  新增测试覆盖自检渲染与反馈、待办按钮的出现/位置、自检期间重复点击、清空日志菜单项、
  `log.file` 的路径与 `off` 语义、`Validate` 回填。

## [0.1.2] - 2026-10-21

### 修复

一次「异常退出会不会把网络搞坏」的专项审计，修掉 5 个在特定条件下会留下错误网络配置的问题：

- **状态文件可能被写成半截**（`internal/sysproxy/sysproxy_windows.go`）：`sysproxy.json` 是崩溃后
  还原原值的唯一依据，原来用"先截断再写"，断电 / 强杀正好撞上就会留下空文件或半截 JSON，
  原值从此找不回来。现在改为"临时文件 + 改名"（原子写）。
- **状态文件损坏后无路可走**：新增兜底——若系统代理仍指向一个**没人监听的本地端口**
  （崩溃遗留的典型形态），直接关掉代理、让系统回到直连，日志说明"原值无法恢复"；
  若端口上还有人在听（可能是用户自己的 Clash）或指向外部地址，则不猜、不动。
  新增 `TestDeadLocalProxy` / `TestStateRoundTripAndAtomic` / `TestReadStateCorrupt`。
- **接管只成功一半会留下半成品**：`Enable` 现在在写注册表失败时按原值回滚（回滚也失败才保留
  状态文件，留给退出时的还原逻辑）。
- **刚启动就崩溃没人还原**：监护进程改为在**接管之前**拉起（原来要等启动流程走完），
  消掉"注册表已经改了、监护还没起来"这段无人守护的窗口。
- **hosts 残留不再静默**：上一轮提权运行留下的托管块，如果这一轮没权限清理，启动摘要里直接显示
  「Hosts 残留：需以管理员身份运行一次」，而不是让相关域名悄悄连不上（新增 `hosts.Managed`）。
- **停用「无 SNI 反代」的顺序错误**：原来先关本地 `:443`/`:80` 监听、再改写 hosts，中间（以及改写
  失败时）hosts 仍指向 `127.0.0.1` 而没人监听，那些域名会连不上。现在先改写 hosts，失败则整体回滚、
  保持"反代仍开着"，并把原因显示在界面上。

### 验证

- 真机：`Stop-Process -Force` 强杀主进程 → 监护进程 **5 ms** 内把系统代理还原到原值，
  `sysproxy.json` / `guard.json` 均清理、无残留进程。
- 真机：造出"半截 JSON + 系统代理指向死端口"的现场 → `tongtu stop` 自动关闭代理并清理状态文件。
- 真机：`start`（运行中 `ProxyEnable=1`）→ `stop` → 完全回到启动前状态。
- `gofmt` / `go vet` / `staticcheck` / `go test ./...` / `GOOS=linux go build ./...` 全绿。

## [0.1.1] - 2026-10-19

### 修复

- **「服务组」菜单弹错位置**（`cmd/tongtu/ui_interact_windows.go`）：菜单锚点取的是几何层的
  **客户区**坐标，而 `TrackPopupMenu` 认的是**屏幕**坐标——少了一次换算，菜单就弹到窗口
  左上角附近而不是按钮下方。现在做 `ClientToScreen` 换算，并在弹出前把窗口设为前台窗口
  （否则菜单可能不跟随点击自动消失）。
- 新增 `TestServicesMenuPointIsScreenCoords`：断言菜单锚点换算回客户区正好是按钮左下角，
  且落在窗口的屏幕矩形内（把客户区坐标当屏幕坐标用会立刻被这条测出来）。

## [0.1.0] - 2026-10-19

本轮是「界面与交互」版本：窗口从「只能看」变成「能操作」，并补上悬停/过滤/轻量反馈这些
让日常使用顺手的东西。视觉语言（GDI 自绘、圆角卡片、冷灰 + 语义色）保持不变。

### 新增

- **窗口里直接操作**（`cmd/tongtu/ui_layout_windows.go`、`ui_interact_windows.go`、`ui_actions.go`）：
  状态条的三个开关胶囊可以直接点（`系统代理` / `Hosts` / `无SNI反代`），第二行右侧新增
  `服务组 ▾` / `打开配置` / `清空日志` / `退出` 四个动作按钮。`服务组` 菜单与托盘菜单共用同一套开关
  （`internal/tray/api.go` 导出复用入口，`internal/rules` 新增 `Name(id)`）。
- **悬停反馈与悬浮提示**：可点控件在常态下不铺底（幽灵控件），悬停/按下才浮出一层底色，
  光标变手型；同时用系统 `tooltips_class32` 给每个区域一句说明（过滤框是固定说明），
  提示条限制最大宽度、自动换行。命中判定与绘制共用同一份几何，不会出现「看着能点、点不到」。
- **轻量反馈**：切换成功后在状态条第二行显示「系统代理已开启」之类的短提示，约 3.2 秒后自动消失；
  失败则把原因显示在同一位置**并**写进日志——不弹模态框，不打断正在看的日志。
- **日志过滤**：卡片顶部新增过滤框（关键字不区分大小写、按整行匹配、续行跟随正文行，
  没有命中时给出提示行）与「只看警告」开关；输入 180ms 防抖，连续打字只重排一次。

### 变更

- **布局改为三层栅格**：第一行 = 小图标 + 标题 + 状态词（左）／三个胶囊（右，右对齐）；
  第二行 = 详情或轻量提示（左）／动作按钮（右）；卡片内 = 工具条（过滤框 + 只看警告）
  + 1 像素发丝线 + 日志区。右对齐控件从右往左排，增删按钮不会让左边内容跳动。
- **窗口最小尺寸 460×260 → 620×320**：状态条两行、三个胶囊与工具条都要放得下；
  更窄时按降级顺序先丢过滤框，最后才压缩标题（状态词与开关始终完整）。
- **父窗口改为双缓冲绘制**（内存 DC + BitBlt）：缩放窗口或状态刷新时不再看到
  「铺底色 → 画卡片 → 画状态条」的中间态。
- **交互底色改为「悬停才亮」**：常态不铺底色，悬停/按下才浮出（深色 16%、浅色 10% 与文字色混合），
  状态点因此始终落在窗口底色上，对比度不随交互状态变化。
- **exe 清单请求 comctl32 v6**（新增 `cmd/tongtu/tongtu.manifest`，重新生成 `rsrc_windows_amd64.syso`）：
  过滤框的空内容提示（`EM_SETCUEBANNER`）、提示条与滚动条才用现代外观——没有清单时
  v5 不支持该消息，过滤框会是一个没有说明的灰框。
- **开关切换不再阻塞窗口**：切换动作放到后台执行（hosts 接管要拉远程 hosts 源、无 SNI 反代要重新预热，
  慢的时候有好几秒），窗口线程先给一句「正在切换…」，做完再换成结果。切换期间再点开关不会发起
  第二次请求——状态还没回读，连着点只会得到与期望相反的结果（托盘菜单本来就是这个行为）。
- **日志追加不再在 `WM_SETREDRAW(FALSE)` 期间滚动**，并在追加后立刻 `UpdateWindow`：
  避免控件搬动屏幕像素却不重画被露出的那一条，导致旧文字与新文字短暂重叠。
- 服务组菜单、打开配置、清空日志、退出这些动作与托盘菜单走同一条代码路径，行为保持一致。

### 测试

- 新增 `ui_layout_windows_test.go`：几何与命中（胶囊右对齐不重叠、按钮右对齐、详情不压按钮、
  工具条/发丝线/日志区的上下关系、窄窗口丢过滤框、无状态项时的默认项）。
- 新增 `ui_filter_test.go`：过滤规则（大小写、续行跟随、只看警告保留警告+错误、空条件原样返回）。
- 新增 `ui_interact_windows_test.go`：把真实鼠标消息发给窗口过程，断言动作被正确触发
  （胶囊切换/失败提示/在别处松开不触发/空白处点击无动作/清空日志/只看警告/过滤防抖/toast 过期），
  并用一个可卡住的后台开关验证「切换中再点不重复发请求」。
- 新增 `window_stale_windows_test.go`：比较日志控件自己 DC 上的墨量与重新渲染的墨量，
  防止滚动搬像素留下的残影（`WM_PRINTCLIENT` 渲染看不出来的那类问题）。
- `ui_snapshot_windows_test.go`：设 `TONGTU_UI_SNAPSHOT=<目录>` 时导出深浅色与悬停/提示共四张 PNG
  （连子控件一起画），做视觉自查。
- `palette_windows_test.go` 扩展：正文对悬停底色 ≥7:1、状态点 ≥3:1、过滤框文字 ≥7:1 / ≥4.5:1，
  并把悬停/输入底色纳入「冷灰同色相」检查。

### 验证记录（本机实测）

- 非管理员启动：hosts 降级为「未生效（需要管理员身份运行）」，状态词显示「部分生效」，符合预期。
- 点「无SNI反代」胶囊，`tongtu status` 依次显示 `关 → 开（仅系统代理路径）→ 关`，来回切换正常。
- 悬停胶囊与过滤框：浮出底色、光标变手型、提示条正常弹出（截图存档）。
- `tongtu stop` 后进程正常退出，`ProxyEnable` 回到启动前的 0，hosts 未被改动。


## [0.0.5] - 2026-10-18

### 修复

- **hosts 模式不再被「IPv6 优先」绕过**（`internal/proxy`、`internal/hosts`、`internal/app`）：
  之前反代域名在 hosts 里只写 `127.0.0.1`，而**域名自己的 AAAA 记录仍然生效**——Windows / Chromium 走
  Happy Eyeballs 时优先 IPv6，于是客户端连的是真实 IPv6 边缘：既不经过本地 `:443` 接管，又可能正好撞上
  SNI 封锁（`raw.githubusercontent.com` 就是这种域名）。现在本地监听除了 `127.0.0.1:443/:80` 还会尽力绑一份
  `[::1]:443/:80`，绑上时反代域名在 hosts 里**同时写 `::1`**，把该域名的 AAAA 也指向本地；
  绑不上（本机没有 IPv6 回环）就退化为只写 IPv4，行为与之前完全一致。
- **候选 IP 归一化不再把 IPv6 变成空地址**（`internal/proxy`）：`mitmCandidates` 里直接写了 `ip.To4()`，
  而它对 IPv6 返回 `nil`——一旦有 IPv6 候选就会去拨 `"<nil>:443"`。现在只把 4-in-6 压成 IPv4，
  真正的 IPv6 原样保留。

### 变更

- **DoH 全部失败时的系统解析兜底放宽到 IPv4+IPv6**（`internal/resolver`）：`Lookup` 的回退从 `ip4` 改为 `ip`，
  只有 AAAA 记录的域名在系统代理路径上也能拿到可用地址走 IPv6 直连（此前会直接报解析失败）。
- **hosts 模式的「指向优选 IP」条目仍然只写 IPv4**（`LookupPublic` 现在显式滤掉 IPv6）：写进 hosts 的地址
  会成为客户端**首选**（IPv6 优先），而我们没有干净来源校验 AAAA（DoH 查询只取 A 记录），写错比不写更糟。

### 测试

- `internal/hosts`：`TestApplyLocalHostsIPv6`（开 / 关 IPv6 时本地主机名的写入与清理，非本地主机名不受影响）。
- `internal/proxy`：`TestNormalizeCandidateKeepsIPv6`、`TestListenLocalIPv6MarksFlag`。
- `internal/resolver`：`TestPublicV4DropsIPv6AndPrivate`。

### 验证记录（本机实测）

- 非管理员启动（`hosts: true`，写入 hosts 预期被拒），本地监听起在了四个地址上：
  `127.0.0.1:80`、`127.0.0.1:443`、`[::1]:80`、`[::1]:443`；日志 `hosts 直连 MITM 已就绪 domains=8 ipv6=true`。
- 从 PowerShell 对 **`[::1]:443`** 发起真实 TLS 握手（`SslStream.AuthenticateAsClient("steamcommunity.com")`）：
  握手成功（TLS 1.3），证书 `Subject=CN=steamcommunity.com`、`Issuer=CN=Tongtu Local Root CA`；同一条连接上发
  `GET /` 得到 `HTTP/1.1 200 OK`（出站走了无 SNI 反代，日志 `预热完成（无 SNI 反代优选）`）。
  即「IPv6 回环 → 本地解密 → 无 SNI 出站」整条链路可用。
- 收尾：`stop` 后 0 个 tongtu 进程、0 个 443/80 监听、无 `sysproxy.json` / `guard.json`，注册表回到原值。

## [0.0.4] - 2026-10-18

### 新增

- **系统代理被外部接管时如实上报，且退出不覆盖对方的设置**（`internal/sysproxy`、`internal/app`）：
  - 新增 `sysproxy.Held(addr)`；`Status.SystemProxy` 现在表示「**实际仍由本实例持有**」（注册表地址还是我们写入的、
    且代理是开启状态），新增 `Status.ProxyNote` 说明原因。`tongtu status` 显示
    「系统代理: 关（已被其他程序接管）」，窗口状态条 / 托盘 tooltip 同源同步。
  - `sysproxy.Disable` 在还原前先确认「是否还由通途持有」：已被 Clash / v2rayN 之类顶掉、或用户手动关掉了代理时
    **不还原**（返回 `takenOver`），避免把对方的设置覆盖成我们接管前的旧值；退出时在日志里明确说明。
    崩溃恢复（`RecoverStale`）同样走这条判断。
  - 被顶掉后想拿回来：托盘「系统代理」开关点一下就重新接管（以当前值作为新的"原值"），
    不会出现「菜单显示已关、点了却没反应」（`SetMode` 现在比较的是实际持有状态）。
- **端口被占用自动换口**（`internal/control`、`internal/app`、`cmd/tongtu`）：
  - `listen` 被占用 → 改用同主机的空闲端口，系统代理指向实际端口，启动摘要与 `tongtu status` 显示实际端口。
  - `control` 被**别的程序**占用 → 换空闲端口并**写回 `config.yaml`**（否则 `status` / `stop` 连不上本实例）。
  - 新增 `control.ProbeControl`：控制端口上的「占用」不再等同于「tongtu 已在运行」——只有当
    端口被一个形状不对的 HTTP 服务占住时才判定为「别的程序」；被非 HTTP 程序占住时保守按通途处理
    （宁可误报也不误起第二个实例）。`Running` 保持原样（它还被用来探测**代理端口**的存活，
    那里没有 HTTP 控制 API，改成 HTTP 探测会打到自己身上）。

### 变更

- **hosts 默认刷新周期 30 分钟 → 10 分钟**（`internal/config`、`internal/hosts`），且**刷新失败后改为每分钟重试**，
  成功再回到正常周期——一次 DoH 抖动不再让托管块陈旧一整个周期。已有 `config.yaml` 里的
  `hosts_refresh_minutes` 保持不变（只影响新配置），想改小请手工编辑。

### 测试

- `internal/sysproxy`：`TestHeldIn`（接管地址 / 别的程序 / 用户关掉 / 字段缺失 / 空值）。
- `internal/control`：`TestProbeControlNoListener`、`TestProbeControlForeignHTTP`、`TestProbeControlTongtu`、
  `TestProbeControlNonHTTP`、`TestFreeLoopbackAddr`、`TestFreeLoopbackAddrBadInput`。
- `internal/hosts`：`TestRunRetriesQuicklyAfterFailure`（失败后短周期重试，且随 ctx 退出）。
- `internal/proxy`：修掉 `TestWarmHonorsCancel` 的偶发失败——`select` 在两个 case 都就绪时随机挑，
  已取消的预热可能仍派发一个 goroutine 出去；`Warm`/`warmOne` 现在先看 `ctx.Err()`，取消后不发任何请求。

### 验证记录（本机实测）

- 占用 `127.0.0.1:19180`（裸监听）与 `127.0.0.1:19181`（另一个程序的 HTTP 服务）后启动：
  - 日志：`控制端口已被其他程序占用，改用空闲端口 配置=127.0.0.1:19181 实际=127.0.0.1:65410`、
    `代理端口被占用，已改用空闲端口 配置=127.0.0.1:19180 实际=127.0.0.1:65411`；启动**没有**失败，
    也没有误报「tongtu 已在运行」。
  - `config.yaml` 里 `control` 被写回 `127.0.0.1:65410`；`tongtu status` 显示 `代理监听: 127.0.0.1:65411`、
    `系统代理: 开`（即系统代理指向实际端口），`stop` 照常找得到实例。
- 运行期用 `reg add` 把 `ProxyServer` 改成 `127.0.0.1:7890`（模拟别的工具接管）：
  - `tongtu status` → `系统代理: 关（已被其他程序接管）`；
  - `tongtu stop` → 日志 `系统代理已被其他程序接管，退出时未还原（避免覆盖对方的设置）`，
    注册表仍为 `ProxyEnable=1 ProxyServer=127.0.0.1:7890`（**未被**还原成接管前的值）；
  - 收尾：无残留进程、无 `sysproxy.json` / `guard.json`，注册表恢复原值。

## [0.0.3] - 2026-10-18

### 修复

- **系统代理的「跳过代理」列表不再被整段替换**（`internal/sysproxy`）：接管期间改为把
  `localhost;127.0.0.1;::1;<local>` **合并**进用户原有的 `ProxyOverride`。此前运行期间用户配置的
  内网绕过项（如 `192.168.*;10.*;*.corp.local`）会被顶掉，这些流量被硬塞进本地代理绕一圈。
- **剥离上游 `Alt-Svc` 响应头**（`internal/proxy`）：hosts 模式下反代域名指向 `127.0.0.1`，而本地只
  监听 TCP；浏览器读到 `Alt-Svc` 会去尝试注定失败的 QUIC(UDP:443)，白等几秒。

### 新增

- **启动预热**（`internal/proxy.Warm` + `app.Start`）：启动后在后台对 hosts 名单与反代域名做
  预解析/预拨号，命中结果写进与真实请求**共用**的优选缓存；预热与真实请求复用同一套候选来源与
  优选缓存（`dialOneNoSNI`），因此结果直接生效。预热尽力而为、可随退出取消，失败只记日志。
- **反代未启用的原因会直接显示**：新增 `app.Status.MITMNote`，`tongtu status`、启动摘要都会写明
  「缺根证书，执行 `tongtu cert install` 后重启」。此前开机自启（非交互）时证书装不上只会留一条
  日志，用户看到的是「反代莫名不工作」。

### 测试

- `internal/sysproxy`：`TestMergeBypassKeepsUserEntries`、`TestMergeBypassDedupes`、
  `TestMergeBypassAllPresent`、`TestMergeBypassNil`、`TestSplitBypass`。
- `internal/proxy`：`TestWarmPrefillsGoodIP`、`TestWarmNonMITMHostWarmsResolver`、
  `TestWarmHonorsCancel`、`TestPlainHTTPStripsAltSvc`、`TestMITMStripsAltSvc`。

### 验证记录（本机实测）

- 系统代理：运行期 `ProxyOverride` = 用户原值（`localhost;127.*;192.168.*;10.*;172.16.*…;<local>`）
  + `127.0.0.1;::1`；停止后逐字还原，无 `sysproxy.json` / `guard.json` 残留、无残留进程。
- 预热：`log.level=debug` 下 27 个主机名全部完成预热；反代域名写入优选 IP
  （`github.com` → 20.205.243.166、`gist.github.com` → 140.82.114.3、`store.steampowered.com` → 23.x）。
- 延迟：`store.steampowered.com` 冷启动首次 3.4 s → 预热后 0.89 s；`steamcommunity.com` 0.77 s（均 200）。
- 响应头：反代路径已无 `Alt-Svc`。
- 非交互缺证书：独立 `%APPDATA%` 启动 → 日志给出「执行 tongtu cert install 后重启通途」，
  `tongtu status` 显示「无SNI反代: 关（缺根证书，执行 tongtu cert install 后重启）」。

## [0.0.2] - 2026-10-18

### 新增

- `tools/crash-test.ps1`：崩溃防护验收脚本——快照当前网络设置 → 启动 → `taskkill /F` 强杀主进程 →
  断言系统代理 / hosts / `guard.json` / 残留进程都在时限内清理干净 → 打印检查表并还原快照。
  它会区分「环境限制」（监护进程被作业对象一起带走）与「代码问题」，后者才需要改代码。
- 单测：`TestReleaseGuardOnlyOwnToken`、`TestRecycleStaleGuard`、`TestGuardRow`、
  `TestMarkBreakawayFailed`、`TestTooltipText`、`TestShortBytes`。

### 验证记录（本机实测）

- 崩溃防护：启动后 `taskkill /F` 强杀主进程 → 监护进程约 1 秒内完成还原（`guard.log` 依次记录
  「父进程已退出，检查是否需要还原」「开始还原系统代理与 hosts」「还原完成」），
  无残留进程、无 `guard.json`；优雅退出时本轮令牌被正常回收。
- Steam：`store.steampowered.com` 经反代 HTTP 200（0.8s，整页 987KB）；
  `steamcommunity.com` / `www` / `help.steamcommunity.com` 分别 200 / 302 / 400；
  `login.steampowered.com` 保持隧道 302（未被通配误伤）；`avatars.steamstatic.com` 反代后正常。

## [0.0.1] - 2026-10-18

首个纳入版本管理的版本。此前的工作（双模式接管、无 SNI 反代、自绘窗口与彩色日志、崩溃防护等）
已包含在本版基线内。

### 新增

- 托盘「以管理员身份重启」：先还原系统代理与 hosts 再退出，随后弹 UAC 以管理员权限重启，
  Hosts 模式随之生效（免去「手动退出 → 右键以管理员身份运行」）。
- 托盘悬停提示改为实时状态：`运行中 · 系统代理✓ · Hosts✗ · 反代✓ · ↓↑ 流量`，不打开窗口也能看状态。

### 修复

- **Steam 商店与社区打不开**：`store.steampowered.com` 在境内直连会被 SNI 阻断
  （实测超时，或只收到十几 KB 就断流），而它原先不在无 SNI 反代名单里。
  现在服务规则自带「必须走反代」的域名与实测可用兜底 IP：
  `store.steampowered.com`、`steamcommunity.com`（含 `www`/`help`）、`avatars.steamstatic.com`
  （头像直连会被 RST）。注意**不能**直接写 `*.steampowered.com`：
  实测 `login.steampowered.com` 剥离 SNI 后握手直接失败，会被一起拖下水。

### 改进

- 崩溃防护：优雅退出时主动回收监护令牌，不再在数据目录里留下陈旧的 `guard.json`。
- 崩溃防护：启动时自动回收「主人已经不在」的陈旧令牌，并写进 `guard.log` 便于排查。
- 崩溃防护：监护进程因作业对象限制而无法脱离主进程（异常退出时会被一起带走）时，
  日志与启动摘要都会明确告警「崩溃防护受限」，不再让人误以为有保护。

### 工程

- 版本管理：新增 `VERSION`、`bump.ps1`、本变更记录；`build.ps1` 自动读取版本号；
  新增 `version_test.go` 防止 `VERSION` 与代码里的默认值漂移。
- 反代名单与兜底 IP 补充进 `config.Default()`：老配置在加载时会自动合并新增的内置项
  （保留用户已有值），因此不需要手动改配置文件。
- `tongtu test` 新增「直连HTTPS」与「无SNI反代」两列，并补上 `www`/`help`/`avatars`/`login`
  等域名：以后遇到「某个页面打不开」，一条命令就能看出是解析、直连还是反代的问题。
