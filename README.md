# 通途（Tongtu）

[![Release](https://img.shields.io/github/v/release/LostBeanBun/tongtu?label=release)](https://github.com/LostBeanBun/tongtu/releases/latest)

> 天堑变通途 —— 轻量的 Steam / GitHub 网络加速工具（Windows x64 / macOS / Linux）。

通过 **干净 DoH 解析 + 系统代理接管 + 可选无 SNI 反代** 绕过 DNS 污染与 SNI 阻断，无需修改系统 hosts，退出时自动还原系统代理设置。

- 📖 完整使用教程：[USAGE.md](USAGE.md)
- 📝 版本变更记录：[CHANGELOG.md](CHANGELOG.md)
- 📦 下载最新版：[GitHub Releases](https://github.com/LostBeanBun/tongtu/releases/latest)

---

## 核心特性

- **开箱即用**：默认仅接管系统代理，无需管理员权限、无需安装证书；同一本地端口（`127.0.0.1:19180`）同时原生支持 **HTTP/HTTPS 与 SOCKS5**，并提供动态 `/proxy.pac` 自动分流脚本。
- **干净解析与优选**：多端点 DoH 并查 + 静态/远程优选 IP，启动后台预热候选连接。
- **免证书 TLS 分片 & 可选无 SNI 反代（MITM）**：支持通过 `fragment.enabled: true` 启用标准 TLS ClientHello 分片以无证书绕过部分 SNI 阻断；也保留本地根证书无 SNI 反代（默认关闭，按需开启），出站强制校验上游证书链。
- **原生交互体验**：Windows 提供 Win11 Fluent 快捷面板与按需日志窗口（托盘左右键统一唤出面板，默认静默驻留托盘）；macOS 提供菜单栏玻璃面板（左右键统一唤出）；Linux 提供完整托盘菜单；CLI 支持 `pause` / `resume` / `reload` / `pac` / `config check`。
- **安全可还原**：异常退出或断电后可自动清理残留的系统代理设置，不覆盖第三方代理工具（如 Clash / v2rayN）接管后的配置。
- **自定义加速与排除规则**：支持在 `config.yaml` 中配置 `custom.domains` / `mitm_domains`（含 `!sub.example.com` 排除规则），保存即生效。

---

## 快速开始

1. 前往 [Releases](https://github.com/LostBeanBun/tongtu/releases/latest) 下载对应平台压缩包/可执行文件。
2. 直接运行程序（默认监听本地代理 `127.0.0.1:19180` 并接管系统代理）。
3. **Steam 客户端**等不走系统代理的程序，可在其代理设置中手动指向 `127.0.0.1:19180`。
4. 若部分站点仍无法访问，可在界面或托盘菜单中开启 **无 SNI 反代** 并按提示安装本地根证书。

更多命令行参数、配置项与故障排查见 **[USAGE.md](USAGE.md)**。

---

## 本地构建与测试

环境要求：**Go 1.27+**（见 [go.mod](go.mod)）。

```powershell
# Windows 构建（输出 dist\tongtu.exe，自动读取 VERSION）
.\build.ps1
```

```bash
# macOS / Linux 构建
./build.sh
```

```bash
# 运行测试与静态检查
go vet ./...
go test ./...
```

---

## 版本发布

项目遵循语义化版本，版本号以根目录 [VERSION](VERSION) 为准。

1. 更新 [VERSION](VERSION)、[cmd/tongtu/root.go](cmd/tongtu/root.go) 中的 `Version` 变量，以及 [CHANGELOG.md](CHANGELOG.md) 中的版本条目。
2. 提交变更并推送 `vX.Y.Z` 标签，[release.yml](.github/workflows/release.yml) 将自动完成测试、多平台构建并发布 GitHub Release：

```bash
git tag -a v1.4.0 -m "通途 v1.4.0"
git push origin main --tags
```

---

## 免责声明与许可证

- **使用范围**：本项目仅供个人学习与技术研究使用，请遵守当地法律法规及相关网站服务条款；使用造成的后果由使用者自行承担。
- **许可证**：基于 [GPL-3.0](LICENSE) 协议开源，第三方依赖声明见 [THIRD-PARTY.md](THIRD-PARTY.md)。
