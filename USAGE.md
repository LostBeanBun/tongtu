# 通途（Tongtu）使用文档

> 天堑变通途 —— 轻量的 Steam / GitHub 网络加速。

本文档面向**使用者**，讲清「怎么装、怎么用、怎么排查」。原理与开发细节见 [README.md](README.md)。当前提供 Windows x64、macOS（Apple Silicon）与 Linux（amd64 / arm64）版本；文中平台专用操作会注明平台。

---

## 1. 这是什么

通途是一个面向境内网络的 **Steam 社区**与 **GitHub 及其附属站点**加速工具（独立实现、绿色单文件），只做一件事：

> 在境内网络下，稳定访问 **Steam 社区** 与 **GitHub 及其附属站点**。

- ✅ 绕过 DNS 污染与 SNI 封锁
- ✅ 绿色单文件，无后台服务、无安装包
- ✅ 空闲时几乎不占资源（主进程约 35 MB、监护进程约 10 MB，CPU 接近 0%）
- ✅ 配置、证书、日志都放在 `%APPDATA%\tongtu`，卸载＝删掉 exe 与这个目录
- ❌ 不提供「中转节点」——只做本地解析优化与直连加速，**不需要任何服务器或账号**

> ⚠️ **本项目仅供个人学习与技术研究使用，请勿用作其他用途。**
> 请在遵守当地法律法规与相关网站服务条款的前提下使用；因使用本项目产生的一切后果由使用者自行承担。
> 详细说明见 [README 的「免责声明与许可证」](README.md#免责声明与许可证)。

---

## 2. 安装

### macOS

下载 `tongtu-版本-darwin-arm64.tar.gz`（Apple 芯片），解压后将 `Tongtu.app` 移到“应用程序”或其他固定目录，再双击打开。应用在菜单栏显示通途图标：**左键或右键点击均开/关同一个玻璃面板**（总开关、系统代理 / 无 SNI 反代 / Steam / GitHub / 开机自启，自检 / 打开配置文件 / 复制代理地址 / 检查更新 / 退出）。面板不显示滚动日志，日志保存在 `~/Library/Application Support/tongtu/tongtu.log`，配置位于同目录。

首次从网络下载时，macOS 可能提示无法验证开发者。当前发布包未签名/公证时，需在“系统设置 → 隐私与安全性”允许打开，或在终端对已确认来源的应用移除隔离标记：`xattr -dr com.apple.quarantine /Applications/Tongtu.app`。系统代理通过 `networksetup` 更新各网络服务的 HTTP/HTTPS 设置；如果组织策略或系统权限阻止修改，应用会报告失败并回滚已执行的更改。

无 SNI 反代需要将本地根证书加入当前用户登录钥匙串，macOS 会要求用户确认。卸载前先从面板退出并关闭开机自启；需要移除根证书时运行 `tongtu cert uninstall`，再删除 `Tongtu.app` 和 `~/Library/Application Support/tongtu`。LaunchAgent 自启项位于 `~/Library/LaunchAgents/com.tongtu.agent.plist`。

### Linux

下载对应架构的 `tongtu-版本-linux-amd64.tar.gz` 或 `linux-arm64.tar.gz`，解压后直接运行 `./tongtu`。桌面环境（GNOME / KDE）支持系统代理接管、托盘菜单与 XDG 开机自启（`~/.config/autostart/tongtu.desktop`）；无桌面或仅需命令行时可加 `--no-tray`（必要时再加 `--no-sysproxy`）。配置与日志位于 `~/.config/tongtu/`。

### Windows

Windows 安装步骤如下：

1. 取得 `tongtu.exe`（约 9 MB，Windows x64 单文件，无需 .NET / 运行时）。
2. 放到任意目录，例如 `D:\Tools\tongtu\`。
3. 无需安装。首次运行会自动在 `%APPDATA%\tongtu\` 生成配置文件；本地根证书（CA）只在
   你打开「无 SNI 反代」时才生成 / 安装（也可以手动执行 `tongtu cert install`）。

> 建议**不要把 exe 放在会随时移动的临时目录**：若使用「开机自启」，记录的是 exe 的绝对路径，移动后需重新设置。

---

## 3. 五分钟上手

打开 PowerShell，`cd` 到 exe 所在目录（下文以 `tongtu` 代指 `.\tongtu.exe`）。

### 最简用法：双击 exe（零参数）

直接双击 `tongtu.exe`，或运行不带任何参数的 `tongtu`，**就等同于 `tongtu start`**：
默认只接管**系统代理**（不需要管理员、不需要装证书），静默驻留在右下角**系统托盘**（不弹终端黑框）；
需要「无 SNI 反代」时再在面板里打开。

之后所有操作都在**托盘快捷面板**（Windows / macOS 左右键点击托盘图标均打开同一个面板；Linux 为托盘右键菜单）里完成，不需要记命令：

| 操作项 | 作用 |
|---|---|
| 总开关（暂停 / 恢复） | 一次撤掉系统代理与反代（进程继续运行）；再点一下按当前配置原样恢复（定时暂停可用 `tongtu pause 30m`） |
| 系统代理 | 接管浏览器与系统流量（**默认开启**，无需管理员） |
| 无 SNI 反代 | 本地解密被封域名（**默认关闭**，打开需先安装根证书） |
| 加速 Steam / 加速 GitHub | 选择要加速的服务组（至少保留一个） |
| 开机自启 | 登录时自动启动（当前用户；Windows 写 HKCU Run，macOS 写 LaunchAgent，Linux 写 XDG `.desktop`，均无需管理员） |
| 自检 | 并发体检全部内置域名并展示结果 |
| 日志窗口（Windows） | 按需打开原生日志窗口（点 × 仅隐藏，不退出程序） |
| 打开配置文件 | 快速查看 `config.yaml` |
| 复制代理地址 | 把 `http://127.0.0.1:19180` 复制到剪贴板，方便填进别的程序 |
| 检查更新 | 联网查 GitHub 上有没有新版本（只查不下载；有新版本时问你要不要打开 Release 页面） |
| 退出 | 停止加速并还原系统代理 |

- 开关改动立即生效并**写回 `config.yaml`**，下次启动沿用。
- **新安装默认只开启「系统代理」**（无需管理员、无需证书）；「无 SNI 反代」默认关闭，
  需要时点一下才开启，之后同样写回配置。
- **不走系统代理的程序**（例如 **Steam 客户端**）不会自动加速：在该程序自己的设置里
  显式指向本地代理 `127.0.0.1:19180`（面板 →「复制代理地址」可直接复制）即可，
  全程不需要管理员，也不改动任何系统文件。
- **Windows 双击时不会出现 cmd 窗口**（exe 以图形子系统编译），默认静默驻留托盘；
  左键或右键点击托盘图标即可弹出 Win11 快捷操作面板，需要看实时日志时点面板里的「日志窗口」
  （**点日志窗口的 × 只是把窗口隐藏，程序继续在托盘里运行**，不会退出）。
  - 日志窗口顶部一行状态（标题 · 状态 · 服务组 / 隧道 / 流量），下面六个按钮：
    `系统代理` / `无SNI反代`（`●` 开、`○` 关）、`自检`、`暂停 / 恢复`、`配置`、`清空`。
  - 自检结果写进日志区；清空只清窗口里的日志，不动磁盘文件。
  - 日志区支持 `Ctrl+A` / `Ctrl+C`，右键菜单有「复制 / 全选 / 复制代理地址 / 清空日志」。
  - 窗口是原生系统控件，跟随 Windows 深浅色与系统强调色。
- **macOS**：左键或右键点菜单栏图标打开 / 关闭玻璃面板，面板内有总开关、系统代理 / 无 SNI 反代 /
  Steam / GitHub / 开机自启开关，以及自检 / 打开配置文件 / 复制代理地址 / 检查更新 / 退出。
  `Esc` 或点面板外自动收起。
- **退出**：点击面板里的「退出」（或执行 `tongtu stop`）。
- 双击启动若**出错**（例如已经在运行），会弹出**系统对话框**说明原因——图形子系统没有终端，
  这样错误信息才不会一闪而过。
- 需要边运行边看实时日志时，可以在终端里执行 `tongtu start`：日志先打在终端里，
  **界面就绪后进程会主动脱离控制台**，此后**关掉这个终端窗口不会结束通途**（也不再响应终端的 `Ctrl+C`，
  请用托盘「退出」或 `tongtu stop`）；日志同时写入 `%APPDATA%\tongtu\tongtu.log`。

### 场景 A：只加速浏览器（推荐，无需管理员、无需证书）

```powershell
tongtu start
```

- **默认就是这一种**：只接管**系统代理**，Chrome / Edge 等走系统代理的程序即可访问 GitHub、Steam 社区。
- 不改写 hosts、不安装根证书，首次启动**不会**弹证书提示。
- 需要无 SNI 反代时（例如 Steam 商店页），在窗口或托盘里打开 `无SNI反代`，
  按提示安装一次本地根证书即可；不打开时其余流量端到端隧道、不解密。
- 保持这个窗口开着；按 `Ctrl+C` 或另开窗口执行 `tongtu stop` 结束。

### 场景 B：让不走系统代理的程序接入（无需管理员、不改写 hosts）

Steam 客户端这类程序默认不读系统代理，通途不会替它们改写任何系统文件。
做法很简单：**在该程序自己的设置里把代理显式指向本地代理**即可（托盘右键 →「复制代理地址」，
可直接复制 `127.0.0.1:19180`）：

- 例如 Steam 客户端：在其网络 / 代理设置里填 `127.0.0.1:19180`；
- 其他程序同理，凡是支持设置 HTTP 代理的地方都可以填 `127.0.0.1:19180`。
- 若该程序要访问被 SNI 阻断的域名（如 `steamcommunity.com`），再在窗口 / 托盘里打开
  `无SNI反代` 并按提示安装一次本地根证书（装到当前用户存储，无需管理员）。

### 场景 C：浏览器 + 不走系统代理的程序都要

配置里保持 `system_proxy: true`（默认即是），按上文把需要的程序指向 `127.0.0.1:19180`，
然后正常执行：

```powershell
tongtu start
```

- 浏览器走系统代理，显式指向本地代理的程序走同一套隧道；两者互不冲突，全程不需要管理员。

### 验证与停止

```powershell
tongtu test            # 测试内置域名清单（干净解析 / TCP / 直连 / 经代理 / 是否反代）
tongtu status          # 查看运行状态、DNS 端点健康度、流量
tongtu stop            # 停止并还原系统代理
```

`tongtu test` 输出示例：

```
结论    域名                  解析IP(干净)          DNS     TCP:443  直连HTTPS  经代理     无SNI反代
可用    steamcommunity.com    104.89.103.51 +4     2046ms  42ms     失败: ...  HTTP 200   ✓
可用    store.steampowered.com 23.63.226.116        2009ms  43ms     HTTP 200   HTTP 200   ✓
可用    login.steampowered.com 23.35.148.144 +5     2066ms  43ms     HTTP 302   HTTP 302   –
可用    github.com            140.82.112.3 +3      2009ms  249ms    HTTP 200   HTTP 200   ✓
...
```

- `直连HTTPS` 是**绕过代理、带真 SNI** 的结果：它失败而 `经代理` 成功，说明该域名正是被 SNI 阻断、
  必须走反代（`无SNI反代` 为 ✓）；两个都失败说明这个域名也该进 `mitm.domains`。
- `无SNI反代` 一列：`✓` = 走本地解密 + 出站剥离 SNI，`–` = 保持隧道（更快），`未启用` = `--no-mitm` 或关闭了反代。

---

## 4. 命令参考

| 命令 | 说明 |
|---|---|
| `tongtu`（不带参数） | **等同 `tongtu start`**——双击 exe 就是这个效果 |
| `tongtu start` | 启动服务（默认只接管系统代理；反代需先打开，见场景 A / B） |
| `tongtu stop` | 停止服务并还原系统代理（未运行时也会清理残留） |
| `tongtu status` | 查看运行状态（含 DNS 统计、按主机流量 Top）；`--json` 输出原始 JSON |
| `tongtu pause [时长]` | 暂停加速（可选自动恢复时长，如 `15m`、`1h`），进程继续驻留 |
| `tongtu resume` | 从暂停状态恢复加速 |
| `tongtu reload` | 立即热重载配置文件中的服务组、自定义域名、反代域名、TLS 分片与日志级别 |
| `tongtu pac` | 输出本地 PAC 自动代理地址（`--print` 直接打印 PAC 脚本内容） |
| `tongtu test [域名...]` | 测试解析与连通性；不带参数则测内置清单 |
| `tongtu config path` | 打印配置文件路径 |
| `tongtu config check` | 检查配置文件（不启动服务）；`--json` 输出机器可读结果 |
| `tongtu cert install` | 生成（如不存在）并安装本地根证书 |
| `tongtu cert status` | 查看证书状态 |
| `tongtu cert uninstall` | 移除本地根证书（幂等） |
| `tongtu autostart on` | 开启开机自启（写入当前用户的 HKCU Run 键，无需管理员） |
| `tongtu autostart off` | 关闭开机自启 |
| `tongtu autostart status` | 查看开机自启状态 |
| `tongtu version` | 显示版本号（版本规则与每次改动见仓库的 `VERSION` 与 `CHANGELOG.md`） |
| `tongtu version --check` | 联网检查 GitHub 上是否有新版本（只查不下载） |

**`start` 的可选标志**（这些标志挂在根命令上，因此 `tongtu --no-sysproxy` 与 `tongtu start --no-sysproxy` 等价）：

| 标志 | 作用 |
|---|---|
| `--no-sysproxy` | 本次不接管系统代理 |
| `--no-mitm` | 本次不启用「无 SNI 反代」（配置里已打开时用来临时关掉，不需要根证书） |
| `--no-tray` | 不显示系统托盘图标（此时终端就是唯一界面，保留 `Ctrl+C`） |
| `--hidden` | 不显示界面窗口（供开机自启使用），仅保留托盘图标；仍会创建一个不可见窗口用于接收注销/关机通知 |

**全局标志：** `--config <路径>` 指定配置文件（默认 `%APPDATA%\tongtu\config.yaml`）。

> 运行时的所有开关（加速模式、服务组、开机自启）都可以直接点**托盘右键菜单**切换，
> 无需改配置文件或重启。

### 升级

```powershell
tongtu version --check     # 只检查，不下载；有新版本会打印版本号与 Release 地址
```

托盘右键也有「检查更新」。查到新版本后：

1. 打开 Release 页面，下载 `tongtu-X.Y.Z-windows-x64.exe`；
2. 用同页的 `SHA256SUMS.txt` 校验（PowerShell）：

   ```powershell
   Get-FileHash .\tongtu-X.Y.Z-windows-x64.exe -Algorithm SHA256
   ```

3. 退出通途（托盘右键「退出」或 `tongtu stop`），用新 exe 覆盖旧的，再启动。

配置、证书与日志都在 `%APPDATA%\tongtu`，覆盖 exe 不会丢。配置版本升级时会先备份为
`config.yaml.vN.bak`，再**保留你的设置**升级（只补新字段、修正已知错误值）。
不做自动下载替换：绿色单文件在 Windows 上替换正在运行的 exe 不可靠。

---

## 5. 开机自启

```powershell
tongtu autostart on       # 当前用户，无需管理员
tongtu autostart off
tongtu autostart status
```

也可以直接点**托盘右键菜单**里的「开机自启」来开关（当前用户，无需管理员）。

| 平台 | 权限 | 开机后可用 |
|---|---|---|
| Windows | 当前用户 `HKCU\...\Run` | 系统代理 + 按配置已打开的无 SNI 反代 |
| macOS | 当前用户 `~/Library/LaunchAgents/com.tongtu.agent.plist` | 同上 |
| Linux | 当前用户 `~/.config/autostart/tongtu.desktop` | 同上 |

- 自启命令为 `start --hidden`：**不显示界面窗口**，只保留托盘图标
  （仍会创建一个不可见的窗口 / 面板，用于接收注销、关机等系统通知）。
- 自启是**非交互启动**，不会弹出任何询问框：反代只按配置里已经打开的开关执行。
  如果配置里开着反代、而本机还没装根证书，反代不会启用；`tongtu status` 会写明原因，
  执行一次 `tongtu cert install` 后重启即可。
- 想让**开机后不走系统代理的程序**（如 Steam 客户端）也自动可用：在该程序的设置里
  把代理指向 `127.0.0.1:19180`，配置一次即可，与自启方式无关。

---

## 6. 配置说明

配置文件：`%APPDATA%\tongtu\config.yaml`（带版本号；旧版本会先备份为 `config.yaml.vN.bak`，
再在**保留你已有设置**的前提下升级——只补新字段、修正已知错误值，不会把你改过的端口、
服务组、自定义站点重置掉）。

```yaml
version: 5
listen: 127.0.0.1:19180        # 本地混合代理监听地址（同时支持 HTTP/HTTPS 与 SOCKS5，并提供 /proxy.pac）
control: 127.0.0.1:19181       # 控制 API（仅本机；被别的程序占用时自动换口并写回本文件）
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
  static_hosts:                # 静态优选 IP（优先级最高）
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
    - store.steampowered.com   # 真 SNI 直连被阻断（一直转圈/断流）
    - avatars.steamstatic.com  # 头像域：直连被 RST
    - raw.githubusercontent.com
    - gist.github.com
    - github.com
fragment:                      # TLS ClientHello 分片（免装根证书绕过部分 SNI 阻断，与反代互补）
  enabled: false               # 设为 true 启用；保存即热生效
  size: 16                     # 单片最大字节数（1-512）
  interval_ms: 2               # 分片间微间隔（毫秒，0-500）
  domains:                     # 启用分片的域名（空则作用于全部白名单域名）
    - '*.steamcommunity.com'
    - store.steampowered.com
    - avatars.steamstatic.com
    - raw.githubusercontent.com
    - gist.github.com
    - github.com
log:
  level: info                  # debug / info / warn / error
  file: ""                     # 空=默认写 %APPDATA%\tongtu\tongtu.log；off/none/- = 不写文件
custom:                        # 你自己的站点：改完保存即生效（不用重启）
  domains:                     # 走系统代理模式（支持 "*.example.com" 通配与 "!sub.example.com" 排除规则）
    - my.site.com
    - '*.example.com'          # 通配符按域名匹配，直接进代理白名单
  mitm_domains:                # 额外走无 SNI 反代（SNI 被阻断的站点），同时自动进白名单
    - blocked.site.com
```

> 日志**默认就落盘**（`tongtu.log`，约 5 MB 一轮、保留 3 份），排查问题时不用先改配置；想关掉文件日志就设成 `off`。
> Windows 窗口里能看到滚动日志；macOS 面板不显示日志，直接看这个文件即可。

### 检查配置

不确定改得对不对时，不用启动服务也能先检查：

```bash
tongtu config path             # 配置文件在哪
tongtu config check            # 解析并检查字段，通过时退出码为 0
tongtu config check --json     # 给脚本用的机器可读结果
```

`check` 会逐条检查监听 / 控制端口格式（控制端口必须是回环地址）、服务组是否存在、DoH 端点 URL、
日志级别、`dns.static_hosts` 里的 IP、以及自定义 / 反代域名写法；发现问题会列出原因并以非 0 退出。
`listen` 指向非回环地址（如 `0.0.0.0:19180`）时仍算通过，但会额外打印一条安全提醒。

### 常见调整

- **只连 GitHub，不连 Steam**：`services: [github]`
- **加速自己的站点**（不用等内置服务组）：
  ```yaml
  custom:
    domains: ['my.site.com', '*.example.com']   # 走系统代理
    mitm_domains: ['blocked.site.com']          # 额外走无 SNI 反代
  ```
  **保存文件即生效**，日志里会出现一条「配置已热生效」；不用重启，也不用改代码。
  规则写错（带 `https://`、端口、路径，或 `*.a.*.com` 这类通配位置不对）会报错并说明哪一条不对，
  改动不会生效、也不会影响正在用的规则。`log.level` 也可以热生效；**端口、DNS 端点**这类
  要重建组件的字段仍需重启。
- **某站点解析不到或很慢**：找到可用 IP（可参考社区测速），加入 `dns.static_hosts`，例如
  ```yaml
  static_hosts:
    example.com: [1.2.3.4, 5.6.7.8]
  ```
- **不想装根证书**：默认就不装（`mitm.enabled: false`）。如果之前打开过反代又想关掉，
  把 `mitm.enabled` 设为 `false`，或在启动时加 `--no-mitm`。此时被 SNI 封锁的
  `steamcommunity.com`、`store.steampowered.com`、`github.com` 等将无法访问。
- **要加自己的反代域名**：加进 `mitm.domains`，但请**逐个实测**——只有「真 SNI 被阻断、
  剥离 SNI 后按 Host 头仍能正常响应」的域名才适合，别用 `*.steampowered.com` 这类通配
  （`login.steampowered.com` 会被弄坏）。
- **排查问题**：把 `log.level` 设为 `debug`（日志默认已在 `%APPDATA%\tongtu\tongtu.log`），或把 `file` 设成你想要的另一个路径。
  更快的办法：把 `tongtu status` 的输出和日志文件末尾贴给别人。

> 新增的内置默认 `dns.static_hosts` 与 `mitm.domains` 会在加载时**合并**进你已有的配置，不会覆盖你的自定义项。

> **默认只开系统代理**（`system_proxy: true`、`mitm.enabled: false`）：
> 新安装不需要管理员、不需要证书就能用。反代在托盘 / 窗口里打开后会写回这里，
> 下次启动沿用；旧配置里已经写明的开关**不会**被升级改动。

---

## 7. 根证书（无 SNI 反代）

> 反代**默认关闭**，默认安装不会生成或安装这张证书。只有你主动打开窗口 / 托盘里的
> 「无 SNI 反代」（或手动执行 `tongtu cert install`）时才需要它。

### 为什么需要

GFW 对 `steamcommunity.com`、`github.com` 等域名做 **SNI 阻断**：握手时只要带上这些域名的 SNI 就会被重置。通途的做法是：

1. 在本地用自签 CA 为这些域名签发证书，对客户端**本地解密**；
2. 出站时**不携带 SNI**，靠 `Host` 头路由到上游。

这一步需要把通途的 CA 装进系统信任列表，浏览器才不会报「证书不受信任」。

### 安装 / 查看 / 卸载

```powershell
tongtu cert install     # 生成并安装到【当前用户】存储（无需管理员；会弹一次确认框）
tongtu cert status      # 查看是否已安装、指纹与文件路径
tongtu cert uninstall   # 移除
```

- 证书与私钥：`%APPDATA%\tongtu\ca.crt`、`ca.key`（**私钥只在本机**）。
- 安装目标：**当前用户**受信任的根证书存储，无需管理员。
- 仅对 `mitm.domains` 列出的域名解密，**其余流量端到端隧道、不解密**。

### Firefox

Firefox 使用独立证书库，需在「设置 → 隐私与安全 → 证书 → 查看证书 → 证书颁发机构 → 导入」中选择 `ca.crt` 并勾选信任。

---

## 8. 系统状态的接管与还原

通途会临时修改**系统代理**，因此会尽最大努力保证「无论怎么退出都不留错配置」：

| 退出方式 | 谁来还原 | 时机 |
|---|---|---|
| 托盘右键「退出」、`tongtu stop` | 主进程自己 | 立即 |
| 终端里 `Ctrl+C`（未脱离控制台时） | 主进程自己 | 立即 |
| 点窗口的 ×（或 Alt+F4） | **不退出程序**，只隐藏窗口 | — |
| 关闭启动它的终端窗口 | 界面就绪后进程已**主动脱离控制台**，不受影响 | — |
| **注销 / 关机** | 窗口收到 `WM_QUERYENDSESSION` → 主流程还原（最多等 4 秒）后才放行 | 会话结束前 |
| **崩溃 / 被任务管理器「结束任务」强杀** | **监护进程**（同名 exe 的隐藏子进程，PID 可在任务管理器里看到）接手还原 | 毫秒级 |
| 断电 / 蓝屏 / 直接拔电 | **下次登录时的一次性自愈项**（`RunOnce`）清理并自撤；下次 `start` / `stop` 也会清 | 下次登录 |

- **主动暂停走的是同一套还原逻辑**：窗口的 `暂停`（或托盘「暂停全部加速」）会把系统代理与反代
  一起撤掉，但**进程继续运行**，点 `恢复` 按当前配置原样开回来——不必退出再启动。
- 「监护进程」平时只是等主进程退出，接管了系统代理时才存在；主进程一退出（含崩溃、强杀），
  它立刻把系统代理还原成原来那样，然后自己退出。
- **断电也不怕**：崩溃、强杀有监护进程兜底，可整台机器断电时谁也执行不了代码。接管系统期间，
  通途会在 `HKCU\...\RunOnce` 登记一次性的 `TongtuRecover`（监护进程每 1.5 秒巡检补写），
  下次登录时先把上一轮残留的系统代理 / 锁文件清干净，再把它自己删掉——只兜底一次。
  暂停、手动关掉接管、正常退出时都会立即撤销这一项。
- **清理是幂等的**：如果你已经用 `tongtu stop` 正常退出，监护进程再做一次也是空操作。
- 如果新实例已经接手（例如你马上又双击了一次），旧监护进程会识别出「已经换人」而不去乱动新状态。
- 系统代理的原值保存在 `%APPDATA%\tongtu\sysproxy.json`。
- **别人的接管不抢、也不覆盖**：如果运行期间有别的代理工具（Clash / v2rayN / 公司 VPN 客户端等）改写了系统代理，
  通途会把状态如实报成「系统代理：关（已被其他程序接管）」，并且**退出时不动对方的设置**
  （只有注册表里仍是我们写入的地址时才按 `sysproxy.json` 还原）。想重新拿回来：点一下托盘的「系统代理」开关。
- **端口被占用会自动换口**：`listen` / `control` 被别的程序占住时，通途改用同主机的空闲端口继续运行，
  不会启动失败（控制端口的新值会写回 `config.yaml`，所以 `tongtu status` / `stop` 照常找得到它）。

因此：**不运行时不会残留任何接管状态**；进程退出后不占用 CPU / 内存。

---

## 9. 常见问题（FAQ）

**Q：执行 `start` 后浏览器还是打不开 GitHub / Steam 社区？**
1. 确认服务仍在运行：`tongtu status`（或看托盘图标在不在）。
2. 执行 `tongtu test <域名>`，看它卡在哪一列
   （干净解析 / TCP / 直连 / 经代理 / 是否走反代）。
3. 若是浏览器走了独立代理插件，请关闭它或改为「使用系统代理」。

**Q：窗口里的「自检」和 `tongtu test` 有什么区别？**
`自检` 一次体检全部内置加速域名，结果写进窗口日志区，适合看整体是否生效；
`tongtu test <域名>` 只查一个域名，固定输出干净解析、TCP:443、直连 HTTPS、经代理与
无 SNI 反代命中，并给出建议。两者共用 `internal/selfcheck`，结论口径一致。

**Q：想让手机 / 其他电脑也用本机代理？**
把 `listen` 改成 `0.0.0.0:19180` 即可，但通途的本地代理**没有认证**，同一网络内的任何设备
都能借此上网或访问反代站点；仅在可信网络里短时使用，用完改回 `127.0.0.1`。启动日志和
`tongtu config check` 都会给出提醒。

**Q：`steamcommunity.com` / `github.com` 仍失败？**
这两个域名靠「无 SNI 反代」，需要先在窗口 / 托盘里打开 `无SNI反代` 并安装根证书
（反代默认关闭）。执行 `tongtu cert install` 后重启通途，浏览器（非 Firefox）应能访问；
Firefox 需按 §7 手动导入。

**Q：Steam 商店（`store.steampowered.com`）或社区页面仍打不开？**
商店页在境内直连会被 SNI 阻断（表现为一直转圈、或只下载了几十 KB 就断），因此它预置在反代名单里
（打开「无 SNI 反代」后生效）。
`tongtu test store.steampowered.com` 出现「直连失败、经代理 200、反代 ✓」即为正常。若经代理仍失败，依次检查：
1. 根证书是否装了（`tongtu cert status`）；
2. `mitm.enabled` 是否为 `true`（托盘菜单里的「无 SNI 反代」）；
3. 是否把域名加成了 `*.steampowered.com` —— **不要这样写**：`login.steampowered.com` 剥离 SNI 后握手会直接失败，
   登录页会被一起弄坏。要加域名请逐个实测。

**Q：第一次点开商店要转好几秒，之后很快？**
这是反代的「冷启动」：第一次要现查干净 DoH、再逐个候选做 TCP + 无 SNI 探测。启动后通途会在后台
**预热**（做完同样的探测并把结果缓存起来），所以正常使用中第一次访问就已经很快
（实测 `store.steampowered.com`：冷启动首次 3.4 秒 → 预热后 0.89 秒）。刚启动的一两秒内属于预热窗口。

**Q：`tongtu status` 显示「系统代理: 关（已被其他程序接管）」？**
说明运行期间有别的程序改写了系统代理（Clash / v2rayN / 公司 VPN 客户端等最常见的三样）。
这时通途的接管已经不在生效路径上，所以状态如实报「关」；退出时通途**不会覆盖对方的设置**。
要重新拿回来：点一下托盘的「系统代理」开关（会以当前值作为新的"原值"重新接管），或者先关掉那个程序。

**Q：启动日志说「端口被占用，已改用空闲端口」？**
`listen`（默认 19180）或 `control`（默认 19181）被别的程序占住了。这不是错误：通途改用同主机的空闲端口继续启动，
系统代理指向的是**实际端口**（`tongtu status` 的「代理监听」显示的就是它），控制端口的新值会写回 `config.yaml`
（所以 `tongtu status` / `stop` 仍找得到这个实例）。想让端口固定，改 `config.yaml` 里的 `listen` / `control`。

**Q：合盖睡眠、换 Wi-Fi 或插网线之后，需要手动重启通途吗？**
不需要。通途会在系统唤醒时收到电源消息，并每 5 秒比较一次网络接口指纹（接口名、状态、MTU、地址）；
换 Wi-Fi、插网线、开关 VPN、DHCP 换地址都会触发自动恢复：作废旧网络的 DNS / 优选 IP 缓存与空闲连接，
再在后台重新预热。同一次事件引发的多个消息会合并成一次恢复。
如果恢复后仍不通，先看 `tongtu status` 的「健康度」与日志。

**Q：`tongtu status` 里的「健康度」是什么意思？**
`正常` 表示期望接管的都已生效；`降级` 表示还有没生效的项，括号里会写原因（例如「系统代理已被其他程序接管」）；
`恢复中` 表示正在执行一次睡眠 / 换网恢复；`已暂停` / `已停止` 对应暂停与退出。
可自愈的问题（监听丢失、DoH 全部失败）通途会自己修，并累计「自愈 N 次」；
系统代理被别的程序接管属于**不抢不覆盖**的情况，只会如实报降级，想拿回来请点托盘的「系统代理」开关。

**Q：我打开了「无 SNI 反代」，`tongtu status` 却显示「关（缺根证书…）」？**
本机还没安装根证书，而且**开机自启等非交互启动不会弹窗询问**。执行一次 `tongtu cert install`，
重启通途即可；Firefox 需按 §7 手动导入。

**Q：`tongtu status` 里的「DNS 统计」和端点后的「平均 xxms」怎么看？**
`缓存命中 / 未命中` 反映解析结果复用情况；`负缓存命中` 表示近期已确认解析失败的域名被快速短路
（只缓存 10 秒，端点临时故障不会进入负缓存）；`并发合并` 表示同一域名同时发起的多次解析被合并成了一次上游查询；
`回退系统解析` 偶发出现是正常的（DoH 无记录或全部不可达时兜底），持续增长才说明 DoH 端点在出问题。
端点行尾的「平均 xxms」是该端点最近成功请求的耗时，越小的端点越优先被使用；
数字只是趋势参考，首次启动还没测过的端点会按 `config.yaml` 里的顺序排列。

**Q：`tongtu status` 里的「流量 Top」怎么用？**
按目标主机（不含端口）聚合本次运行的请求数、CONNECT 隧道数与上下行字节，用来快速看出哪个站点在跑流量、
哪个域名被反复重试；`status --json` 的 `proxy.hosts` 是同一份数据（最多 10 条，CLI 默认打印前 5 条）。
统计只保存在内存里，退出后清零。

**Q：默认会安装根证书、改写系统文件吗？**
不会。默认只接管系统代理（`system_proxy: true`、`mitm.enabled: false`），
既不需要管理员，也不会往系统里装证书、不改写 hosts 等系统文件。反代要你在托盘 / 窗口里主动打开，
打开后才会写回 `config.yaml` 并在下次启动沿用。

**Q：curl 报 `CRYPT_E_NO_REVOCATION_CHECK`？**
这是 schannel 对本地 CA 无吊销点导致，加 `--ssl-no-revoke` 即可；浏览器与 Steam 客户端无此问题。

**Q：github.com 下载很慢？**
可能是网络层限速（非代理问题）。可达性由无 SNI 反代保证；速度取决于当前出口与 GitHub 的边缘节点。

**Q：Steam 客户端不走系统代理，怎么接入？**
在该程序自己的代理设置里把代理指向 `127.0.0.1:19180`（托盘右键 →「复制代理地址」可直接复制）
即可，不需要管理员，通途也不改写 hosts 等系统文件。若要访问 `steamcommunity.com` 这类被
SNI 阻断的域名，再打开「无 SNI 反代」并安装根证书（见 §7）。

**Q：我这条线路有 IPv6，还能正常加速吗？**
能。本地代理监听与出站连接都不依赖特定的地址族，内置加速域名都有 A 记录、走的都是 IPv4 候选，
本机 IPv6 不可用也不影响它们。只有 AAAA 记录的域名，通途会先查 A、查不到再用 DoH 查 AAAA
（干净来源，不依赖系统 DNS），DoH 全部拿不到时才回退系统解析（含 IPv6）。

**Q：`1.1.1.1` / `8.8.8.8` 显示 `[fail]`？**
境内通常不可达，仅作后备。通途有**端点熔断**，失败端点会在冷却期内被跳过，不影响正常解析。

**Q：点窗口的 × 之后程序还在跑吗？**
在的。双击启动后显示的是**通途自己的窗口**，点 ×（或 Alt+F4）只是把窗口隐藏，
服务与托盘图标都还在运行。想再看界面：**左键点托盘图标**，或托盘右键 →「显示/隐藏窗口」。
（黑底控制台窗口做不到这一点：Windows 在控制台窗口被关闭时会直接结束该进程，
所以双击启动改用 GUI 窗口。）**退出程序**请右键托盘图标 →「退出」，或执行 `tongtu stop`。

**Q：双击后没有出现 cmd 黑窗口，正常吗？**
正常，而且是有意为之：exe 以**图形子系统**编译，双击时 Windows 根本不会创建控制台窗口。
启动信息与运行日志都在**通途自己的窗口**里；从终端启动时才会把日志打到终端上。

**Q：关掉终端窗口后通途还在跑，是 bug 吗？**
不是。界面就绪后通途会**主动脱离启动它的控制台**，正是为了做到「关终端不影响加速」。
此后终端里也不再收到 `Ctrl+C`，退出请用托盘右键「退出」或 `tongtu stop`。

**Q：为什么任务管理器里有 tongtu.exe 但看不到窗口？**
可能你刚把窗口关掉（只是隐藏了，服务仍在跑），也可能是开机自启（`--hidden`）启动的实例。
左键点托盘图标就能把窗口调出来；要看状态也可以执行 `tongtu status`。
另外：接管了系统代理时会多出一个同名进程，那是**监护进程**（命令行里带 `__guard`），
用于在主进程崩溃时立刻还原系统设置。

**Q：任务管理器强杀 tongtu 后，会不会留下坏掉的网络设置？**
不会。监护进程在主进程退出的瞬间就把系统代理还原了（几毫秒内，几乎察觉不到）。
唯一需要「下次启动才恢复」的情况是断电 / 蓝屏——那种情况下没有任何代码能运行。

**Q：改了配置不生效？**
服务运行期间，`services`、`custom.domains` / `custom.mitm_domains`、`mitm.domains`、`fragment` 与 `log.level`
保存后会自动生效，日志里会出现「配置已热生效」；**端口、DNS 端点**等需要重建监听 / 解析器的字段
要 `tongtu stop` 再 `tongtu start`。若只是想**运行时开关**，直接用**托盘快捷面板**即可
（改动会即时生效并写回 `config.yaml`）。若配置被改坏，删除 `config.yaml` 后重启会按默认重建。

**Q：如何确认资源占用很低？**
任务管理器查看 `tongtu.exe`：空闲时主进程约 30 MB（含界面）、监护进程约 10 MB，CPU 接近 0%。
其中监护进程只在接管了系统代理时才存在，主进程退出后它还原完设置就自行消失。

---

## 10. 卸载

推荐用仓库自带的脚本：它按正确顺序撤销系统改动，并逐条告诉你结果。

```powershell
.\tools\uninstall.ps1                    # 撤销自启、证书、RunOnce、系统代理残留（并兜底清理旧版本 hosts 残留；保留 exe 与配置）
.\tools\uninstall.ps1 -Purge             # 连数据目录 %APPDATA%\tongtu（配置 / 证书 / 日志）一起删
.\tools\uninstall.ps1 -Purge -RemoveExe  # 彻底删除
```

默认**不删** exe 与配置：误删配置的代价比多点一次高。想保留本地根证书（例如还要复用同一套 CA），
加 `-KeepCert`。

手工卸载也可以，按这个顺序做（每一步都在撤销一类「卸载后才会发现还在」的东西）：

```powershell
tongtu stop                  # 1. 停止并还原系统代理（没在运行也执行，它会清残留）
tongtu autostart off         # 2. 关闭开机自启
tongtu cert uninstall        # 3. 移除当前用户存储里的本地根证书
```

4. 检查 `HKCU\Software\Microsoft\Windows\CurrentVersion\RunOnce` 里的 `TongtuRecover`
   （正常退出 / 上面第 1 步之后应该已经没有了；断电后没登录过才可能残留）。
5. 删除 `tongtu.exe` 与 `%APPDATA%\tongtu\`。

几点说明：

- **只删 exe 是不够的**：证书、自启与 `RunOnce` 还在系统里；若上次是被强杀的，
  系统代理还可能指着一个已经不存在的端口（表现为浏览器上不了网）。脚本会把这些一并兜底。
- **整个卸载过程不需要管理员**：证书装在「当前用户」存储，系统代理与 `RunOnce` 都在 `HKCU` 下。
  唯一的例外是**清理 0.11 及更早版本写进系统 hosts 的残留内容**——旧版本会改写 hosts，新版已不再改写，
  这一步只是给老版本兜底；脚本发现这类残留时会明确提示用管理员再跑一次。
- **已经删了 exe 才想起来卸载**：检查 `certmgr.msc` 的「受信任的根证书颁发机构 → 证书」里删掉
  `Tongtu` 条目；删除 `HKCU\...\Run` 里的 `Tongtu` 与 `RunOnce` 里的 `TongtuRecover`；
  若是 0.11 及更早版本留下的 hosts 残留（`# >>> tongtu managed block >>>` 到
  `# <<< tongtu managed block <<<` 之间的内容），整段删掉（需管理员，新版不再写入）；
  最后把系统代理关掉或改回原来的地址。
- 数据目录里没有任何「安装信息」，删掉就是删掉；下次运行会用默认配置重新生成。

---

## 11. 工作原理（一句话版）

系统 DNS 对受污染域名会返回假 IP，GFW 还会对特定域名做 SNI 阻断。通途用 **DoH 干净解析 + 多来源优选 IP**
拿到真实可用地址直连；对 SNI 被封锁的域名，则用**本地 CA 解密 + 出站剥离 SNI** 的方式反代过去。
启动后还会在后台**预热**一遍（反代域名先做完候选竞速），所以点开商店的第一次访问也不必等。
详见 [README.md](README.md) 的「核心特性」。

---

## 12. 使用范围、致谢与许可证

- **本项目仅供个人学习与技术研究使用，请勿用作其他用途**：请勿用于商业场景，并请遵守当地法律法规与
  Steam、GitHub 等相关网站的服务条款；使用风险由你自行承担。详见
  [README 的「免责声明与许可证」](README.md#免责声明与许可证)。
- 本项目以 **GPL-3.0** 发布（`Copyright (C) 2026 Tongtu authors`），许可证全文见
  [LICENSE](LICENSE)；用到的第三方开源组件（托盘、命令行、系统调用绑定、配置解析等）与数据来源
  （GitHub520、公共 DoH 端点）在 [THIRD-PARTY.md](THIRD-PARTY.md) 里逐条列出并致谢。
- 文档中出现的 Steam、GitHub 等名称属于各自所有者，本项目与它们没有从属或背书关系。

---

## 13. 兼容性承诺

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
