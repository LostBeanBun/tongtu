# 2026-12-30 每日优化记录：本地控制服务（`internal/control`）边界加固与端到端测试补齐

## 一、当日远程 Issues 巡检

- 仓库：`LostBeanBun/tongtu`
- 未关闭 Issues：`0`
- 近 24 小时动态：仅有已关闭的 `#1`（`Bug:托盘菜单卡顿、退出失效`），仓库维护者已回复并关闭，无新的待处理问题。
- 执行路径：进入分支二（自主选择低风险、高收益的健壮性加固与测试补齐方案）。

## 二、优化背景

对代码库各模块进行覆盖率与边界审计后发现，本地 HTTP 控制服务模块 `internal/control` 作为 CLI / GUI / 托盘与核心代理进程之间的关键控制入口：

1. **单元测试覆盖率偏低**：此前仅 `35.6%`，仅覆盖 `ProbeControlState`、`FreeLoopbackAddr`（部分）与 `guardLoopback`，控制服务的启动/关闭生命周期及全部 7 个 HTTP 控制端点（`/status`、`/mode`、`/pause`、`/resume`、`/reload`、`/proxy.pac`、`/shutdown`）和客户端调用函数 `Call` 均无自动化测试覆盖。
2. **回环地址退化边界不严**：`FreeLoopbackAddr` 在解析主机名后仅判断 `host == ""`，若传入 `0.0.0.0:19181` 或非回环地址，不会强制回退到 `127.0.0.1`，与 `Server.Start` 的回环强制校验存在不一致。
3. **并发关闭回调缺少幂等保护**：`handleShutdown` 直接 `go s.OnShutdown()`，若短时间内并发收到多次 `POST /shutdown`，可能重复触发关闭回调。

## 三、方案设计与修改清单

### 1. `internal/control/server.go`
- **回环校验加固**：`FreeLoopbackAddr` 改为使用 `!isLoopbackHost(host)` 校验，凡非回环地址统一回退至 `127.0.0.1` 分配空闲端口。
- **关闭回调幂等保护**：为 `Server` 新增 `shutdownOnce sync.Once`，确保并发 `/shutdown` 请求最多只触发一次 `OnShutdown`。
- **实际监听地址同步与读取**：`Server.Start` 绑定监听后将 `s.addr` 更新为 `ln.Addr().String()`，并提供 `Addr() string` 方法，便于 `:0` 动态端口监听与测试复用，完全向后兼容现有调用方。

### 2. `internal/control/server_test.go`
新增 6 组单元测试，覆盖控制服务全生命周期与全部 HTTP 端点：
- `TestFreeLoopbackAddrNonLoopbackFallback`：验证 `0.0.0.0`、局域网 IP、`[::]` 等非回环输入强制回退至 `127.0.0.1`。
- `TestParseBool`：验证布尔参数解析的真值、假值与非法输入边界。
- `TestServerStartValidationAndIdleShutdown`：验证非回环地址被 `Start` 拒绝、端口占用报错及未启动时 `Shutdown` 安全返回。
- `TestServerEndpointsEndToEnd`：通过真实 `Server.Start` 与 `Call` 端到端验证 `/status`、`/mode`、`/pause`、`/resume`、`/reload`、`/proxy.pac` 的正常响应、400/405/409/500 错误路径以及 `ProbeControlState` 对真实服务的识别。
- `TestServerUnsupportedOptionalEndpoints`：验证底层实现未提供可选能力或未注册 `OnReload` 时正确返回 `501 Not Implemented`。
- `TestServerShutdownCallbackRunsOnce`：并发发起 5 次 `POST /shutdown`，验证 `OnShutdown` 严格只触发 1 次。

## 四、验证结果

- `gofmt -l .`：通过（无未格式化文件）
- `go vet ./...`：通过
- `go test -race -cover -count=1 ./internal/control`：通过，覆盖率由 **35.6%** 提升至 **93.3%**
- `go test -race -count=1 ./...`：全仓库所有包通过，无竞态与回归
