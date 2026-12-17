# WML Showcase 演示应用

> **仓库演示文档**：本页不发布到在线手册；公开的 `/showcase/` 页面只展示证据运行器（`cmd/wml-showcase`）的记录结果，交互演示应用只在本机运行。

WML Showcase 有两个互补的运行方式：

- **交互演示应用**（`showcase/app`）：一个独立的本机 Web 应用，展示 WML Kit 五个模块与完整更新状态机，并用真实 WML Core Go SDK 对临时签名更新源执行检查、下载校验与安装。
- **可复现证据运行器**（`cmd/wml-showcase`）：面向 CI 与发布页的场景运行器，记录每个场景的输出与观察结果。说明见 [Showcase 证据运行器（英文）](../showcase.md)；公开页面由 `scripts/assemble-site.py` 根据 `showcase/catalog.json` 与 `showcase/results.json` 生成。

本页重点说明**交互演示应用**。它只使用 WML Core 的公开 Go SDK（`New`、`Check`、`Apply`、`Close`），不导入内部包，不引入新的运行时依赖。

## 启动

需要 Go 1.26+。在仓库根目录执行：

```bash
go run ./showcase/app
```

启动后终端会打印带临时会话令牌的地址，例如：

```text
WML Showcase · 交互演示应用
地址: http://127.0.0.1:52341/?token=...
工作目录: <系统临时目录>/wml-showcase-app-...
按 Ctrl+C 结束；临时工作目录会自动清理
```

浏览器默认会自动打开；`-no-open` 可关闭。也可用参数调整：

| 参数 | 默认值 | 含义 |
| --- | --- | --- |
| `-addr` | `127.0.0.1:0` | 本机监听地址；端口 `0` 由系统分配 |
| `-scenario` | `normal` | 初始演示场景 |
| `-no-open` | `false` | 不自动打开浏览器 |
| `-keep` | `false` | 退出后保留临时工作目录供检查 |

演示应用只监听回环地址，不需要外部网络、外部服务或预先配置的更新源。Ctrl+C 会取消进行中的任务、停止本机服务器并清理临时目录（使用 `-keep` 时保留）。

## 界面总览

页面分成四个区域，对应 WML Kit 的模块与设计文档：

1. **更新演示与状态机**：当前版本、目标版本、场景选择、当前状态、状态路径历史、进度条、更新说明和操作按钮；下方是完整状态机地图与转换说明。
2. **WML Kit 五个模块**：Update Controller、Scheduler、UI Adapter、Lifecycle Adapter、Integration Adapter 的职责说明与实时状态；调度器默认关闭，可在卡片内显式开启。
3. **事件与日志**：按时间列出状态转换（如 `Idle → Checking`）、SDK 日志/警告、安装与恢复事件。
4. **生态接入优先级**：展示 Go、Rust、Python、Node.js、C#、Tauri、Electron、Wails、Qt/GPUI 的接入方式、优先级（P0/P1/P2）与仓库当前状态；可按优先级筛选。

状态机地图按[WML Kit 设计说明](kit.md#state-machine)绘制，当前状态高亮，历史路径始终保留；预览时请以实际界面为准。

## 演示场景

场景可在页面下拉框切换；切换会结束当前会话并重置为全新的临时目标与状态目录。

| 场景 ID | 界面名称 | 实际执行 | 预期状态路径 |
| --- | --- | --- | --- |
| `normal` | 正常更新（v1.0.0 → v2.0.0） | 真实 SDK：`Check` 签名静态清单；`Apply`（external）下载并校验；`Apply`（directory）复用缓存并事务安装，保留 `data/**` | `Idle → Checking → UpdateAvailable → AwaitingConsent → Downloading → Verifying → ReadyToInstall → ... → Installing → Completed` |
| `uptodate` | 已是最新 | 真实 SDK：更新源发布 1.0.0，当前也是 1.0.0 | `Idle → Checking → UpToDate` |
| `integrity` | 制品校验失败 | 真实 SDK：清单正确签名且哈希指向正常制品，但更新源提供的字节被篡改；下载完成后 SHA-256 不匹配 | `Idle → Checking → UpdateAvailable → AwaitingConsent → Downloading → Verifying → Failed`（`integrity`） |
| `rollback` | 安装失败，恢复旧版本 | 真实 SDK 下载校验；第二阶段使用 `install.type=command` 的故障命令，命令直接失败且不修改目标；控制器在恢复阶段读取目标版本标记，确认旧版本仍完整 | `... → ReadyToInstall → Installing → Recovering → RolledBack` |
| `recovery_failed` | 安装失败，无法确认旧版本 | 故障命令先改写目标版本标记再以非零状态退出；控制器恢复时无法确认旧版本 | `... → ReadyToInstall → Installing → Recovering → Failed` |

在 `ReadyToInstall` 状态可以选择两条生命周期路径：

- **立即安装**：`ReadyToInstall → Installing`；
- **等待退出后安装**：`ReadyToInstall → WaitingForExit`，随后点击“模拟应用退出”进入 `Installing`。

### 哪些是真实的，哪些是演示模拟

**真实执行**：

- 临时 Ed25519 密钥对与分离签名清单；WML Core 对清单原始字节验签后才解析；
- 真实回环 HTTP 静态更新源与真实 `wmlupdate.New / Check / Apply` 调用；
- 真实 SHA-256 校验、下载缓存、目录归档解压、事务安装、备份保留与 `install.preserve`；
- 真实错误码与状态转换历史。

**演示模拟**：

- 页面上的“模拟应用退出”与“确认新版本”用于驱动 `WaitingForExit` 和 `Completed`，不会退出或重启演示服务器；真实宿主应调用进程退出、Windows 延迟 helper 或重启后的版本确认。
- `rollback` / `recovery_failed` 使用故意失败的 `command` 安装器演练恢复分支；目标位于临时目录，不会影响真实应用。它们验证控制器的恢复判定，不替代 Core 的真实进程中断与崩溃恢复测试（见 [`docs/stability-lab.md`](../stability-lab.md) 与 `cmd/wml-lab`）。
- 更新源的制品下载被限速，让进度状态在界面中清晰可见；这不代表真实网络性能。
- 演示只使用 `stable` 通道与当前平台制品；通道策略与跨平台适配由真实宿主配置决定。

## 与 WML Kit 五个模块的对应

| WML Kit 模块 | 演示中的代码位置 | 演示中的行为 |
| --- | --- | --- |
| Update Controller | `showcase/app/controller.go` | 持有并校验状态机、会话快照、转换历史、取消与错误映射；串行化检查/下载/安装任务 |
| Scheduler | `showcase/app/scheduler.go` | 默认关闭；支持手动检查、可选启动检查、定时间隔与通道显示；仅在 `Idle` 触发 |
| UI Adapter | `showcase/app/server.go`、`showcase/app/web/index.html` | 同源 JSON 快照、SSE 实时状态、确认按钮、进度、日志与失败提示；回环地址 + 会话令牌 |
| Lifecycle Adapter | `showcase/app/controller.go`（生命周期决策与恢复判定） | 立即安装或等待退出两条路径、模拟退出、安装后读取目标版本标记确认新版本；失败后确认旧版本是否可用 |
| Integration Adapter | `showcase/app/integration.go`、`showcase/app/workspace.go` | 实际接入面为 Go 原生 SDK（P0）；界面通过本机 HTTP + SSE 桥接；生态面板声明各语言优先级与现状 |

代码保持分层：控制器不直接写 HTTP，UI 只消费快照并发送动作；生命周期与调度策略可通过替换适配器调整，而不改动状态机或 Core 的调用方式。

## 架构

```text
浏览器界面（单页 HTML/CSS/JS，无外部资源）
   │  JSON 动作 + SSE 状态快照（同源，会话令牌）
   ▼
showcase/app 本机服务器
   ├─ UI Adapter ─────────── SSE / 快照 / 确认与取消
   ├─ Scheduler ──────────── 默认关闭；启动/定时/手动检查
   ├─ Lifecycle Adapter ──── 立即安装 / 等待退出 / 版本确认
   └─ Update Controller
        │  状态机 + 单飞任务 + 检查快照 + 稳定错误码
        ▼
   WML Core 公开 Go SDK（New / Check / Apply / Close）
        ├─ 本机回环签名静态源（临时 Ed25519 签名清单、限速制品、支持 ETag/Range）
        └─ 临时安装目标 / 状态目录（install.preserve: data/**）
```

一次正常更新中，演示把 WML Core 的公开能力组合为两个可观察阶段：

1. **下载与校验阶段**：使用 `install.type=external` 的 `Updater` 调用 `Check` 与 `Apply`，得到真实下载进度、`verify` 事件和 `StatusDownloaded` 的已验证制品路径；对外状态为 `Downloading → Verifying → ReadyToInstall`。
2. **安装阶段**：使用 `install.type=directory` 的第二个 `Updater` 对同一状态目录调用 `Check` 与 `Apply`。制品按 SHA-256 缓存在状态目录中，因此不会重复下载；Core 执行暂存、保留 `data/**`、备份旧目录、事务交换并记录状态，对外状态为 `Installing → Completed`。失败场景使用 `install.type=command` 的故障命令来触发 `Installing → Recovering`。

这种拆分只使用公开 SDK，不依赖 Core 内部阶段回调来实现暂停；真实宿主也可以用 `install.type=external`、`ApplyOptions{Defer: true}` 或自己的安装器实现相同的 Lifecycle 策略。

## 演示更新源与安全

- **临时签名密钥**：每次启动在内存中生成 Ed25519 密钥对；私钥不写盘，公钥以 base64 内联写入 SDK 的 `Security.PublicKey`。清单签名覆盖 `manifest.json` 的精确字节，`.sig` 为分离签名。
- **临时工作目录**：目标目录、状态目录与更新源文件位于系统临时目录下的独立工作目录；退出时删除（`-keep` 可保留）。不读取或修改仓库文件和真实安装目录。
- **目录安装边界**：目标位于工作目录内，且与状态目录不重叠；`install.preserve: ["data/**"]` 用于演示用户数据保留。
- **本机服务器**：默认只绑定 `127.0.0.1`；所有页面与 `/api/*` 请求都必须携带启动时生成的随机令牌（`X-Showcase-Token` 头或 `?token=` 查询参数），比较为常量时间。没有 CORS 放行；响应包含 `Cache-Control: no-store`、`X-Content-Type-Options: nosniff` 和限制性 CSP。
- **不打印秘密**：启动时只打印一次带令牌的本机地址，供浏览器打开；不把令牌写入日志、页面快照或错误消息。演示应用不接收外部网络请求，也不包含遥测。
- **错误展示**：界面按稳定错误码展示失败原因；取消保留 `cancelled` 错误码。

## 本机接口（调试用）

页面自身使用的接口也可用于脚本调试。所有 `/api/*` 请求都需要令牌：

```http
X-Showcase-Token: <token>
```

或 `?token=<token>`（`EventSource` 使用查询参数）。

| 方法与路径 | 作用 |
| --- | --- |
| `GET /` | 返回交互界面（需要令牌查询参数） |
| `GET /api/state` | 当前完整快照：状态、历史、进度、日志、模块状态、可用动作 |
| `GET /api/meta` | 场景说明、状态机说明、五个模块信息、生态优先级表 |
| `GET /api/events` | SSE；连接时先发送当前快照，之后每次变化推送 `event: state` |
| `POST /api/action` | 发送控制器/调度器动作，见下表 |

`POST /api/action` 的 JSON 字段按动作选择：

| `action` | 附加字段 | 说明 |
| --- | --- | --- |
| `check` | — | `Idle → Checking`，手动检查（等同 UI“检查更新”）；调度器也通过同一入口触发 |
| `consent` | `approve`（布尔） | `AwaitingConsent → Downloading` 或 `→ Idle` |
| `install_now` | — | 仅 `ReadyToInstall → Installing` |
| `wait_exit` | — | 仅 `ReadyToInstall → WaitingForExit` |
| `simulate_exit` | — | 仅 `WaitingForExit → Installing` |
| `cancel` | — | 取消进行中的 `Checking` / `Downloading` / `Verifying` 任务 |
| `reset` | `scenario`（可选） | 仅空闲或终端状态；开始新的演示会话并重置目标/状态 |
| `scheduler` | `enabled`、`interval_seconds`、`startup_check` | 配置调度器；默认关闭；间隔有界 |

状态不允许动作时返回 HTTP 409 与 `{"error":{"code":"conflict","message":...}}`。

## 测试与验证

```bash
go test ./showcase/app -count=1
go test -race ./showcase/app -count=1
go vet ./...
go run ./showcase/app -no-open
```

测试覆盖：状态机合法/非法转换、正常更新与 `data/**` 保留、立即安装与等待退出两条生命周期路径、拒绝确认回到 `Idle`、已是最新、篡改制品的 `integrity` 失败、恢复为旧版本与恢复失败、调度器默认关闭与触发、HTTP 令牌鉴权与 SSE 首帧。

演示运行后可在终端 `Ctrl+C`，确认服务器已停止且临时目录被清理（除非使用 `-keep`）。完整仓库检查仍按仓库根目录的 `make check`、`go test ./...`、`go test -race ./...` 与文档构建执行。

## 相关文档

- [WML Kit 设计说明](kit.md)（五个模块、状态机、生态接入优先级）
- [接入生态](ecosystem.md)（当前适配器与目录）
- [Go SDK](../sdk.md) · [接入指南](../integration.md) · [接入 cookbook](../cookbook.md)
- [Showcase 证据运行器（英文）](../showcase.md) · [稳定性实验室（英文）](../stability-lab.md)
