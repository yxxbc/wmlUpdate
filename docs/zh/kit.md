# WML Kit 设计说明

> **仓库设计文档**：本文不发布到在线手册，也不进入站点搜索索引；配套的本机交互演示见 [WML Showcase 演示应用](showcase.md)。

**WML Kit 不是另一个更新引擎，而是建立在 WML Core 之上的可选集成工具包。**

WML Core（公开 Go SDK、发版 CLI、sidecar NDJSON、本机 HTTP API 和底层引擎）解决更新本身：选版本、下载、校验、事务安装、备份与恢复。WML Kit 解决宿主侧的重复工作：开发者不想为每个应用重新设计一套更新流程，只想调用一个接口、接入少量适配器，就获得完整的应用更新体验。

本文定义 WML Kit 的定位、五个模块、更新状态机以及与 WML Core、各语言生态的边界。文中的交互式参考实现见 [WML Showcase 演示应用](showcase.md)；Core 的安全与兼容规则以[架构](https://github.com/yxxbc/wmlUpdate/blob/main/docs/architecture.md)、[安全模型](../security.md)和[版本策略](https://github.com/yxxbc/wmlUpdate/blob/main/docs/versioning.md)为准。

## 定位与边界

```text
宿主应用（UI、事件循环、进程、重启策略）
        │
        ▼
WML Kit（可选集成工具包，宿主可只选需要的模块）
  ├─ Update Controller     更新流程状态机
  ├─ Scheduler             检查时机与通道策略（默认关闭）
  ├─ UI Adapter            确认、进度、日志、通知
  ├─ Lifecycle Adapter     等待退出、安装、重启、确认版本
  └─ Integration Adapter   宿主语言与接入面适配
        │
        ▼
WML Core（Go SDK / sidecar NDJSON / 本机 HTTP/SSE / 引擎）
```

WML Kit 遵守 WML Core 的既有约束：

- **可选**：不进入核心库的必需依赖，不要求所有宿主使用同一套 UI、调度或生命周期实现。Go 宿主可以只用 SDK 的两个调用；WML Kit 只是站在上面的约定和样板实现。
- **不引入新的更新引擎**：版本选择、快照、签名、哈希、解压边界、安装事务、应用锁和恢复日志始终由 WML Core 负责。WML Kit 不复制、不绕过这些逻辑。
- **不常驻、不全局注册**：没有守护进程、全局单例、应用基类或强制目录布局。调度器默认关闭；谁创建它，谁负责停止它。
- **宿主拥有决定权**：是否提示、何时检查、是否安装、何时退出、是否重启、是否回滚，仍由宿主决定。`Marked mandatory` 也只是 UI 提示。
- **不削弱安全默认值**：没有 SHA-256 的制品、未通过签名校验的清单、不安全的解压路径和危险安装目标不会因为使用 WML Kit 而被放行。

WML Kit 明确**不做**：

- 自带跨平台原生 UI 框架或 Web 前端组件库；
- 后台常驻更新服务、系统级定时任务、遥测或崩溃上报；
- 远程迁移脚本、自动执行任意命令；
- 把 `Update` 快照序列化后跨进程传递；
- 替代包管理器或接管由系统商店拥有的安装目录。

## 五个模块

| 模块 | 一句话职责 | 是否必需 | 默认状态 |
| --- | --- | --- | --- |
| Update Controller | 统一更新流程、状态转换、任务取消、错误处理 | Go 宿主可选用；演示与 Kit 层核心 | 按需创建 |
| Scheduler | 启动检查、定时检查、手动检查、通道策略 | 可选 | **默认关闭** |
| UI Adapter | 更新弹窗、进度、更新日志、通知和用户确认 | 可选（无界面宿主可自动确认或跳过） | 由宿主决定 |
| Lifecycle Adapter | 等待应用退出、安装、重新启动、确认新版本 | 可选（通常建议接入） | 由宿主决定 |
| Integration Adapter | Go、Rust、Python、Node.js、Java、Ruby、Deno、Perl、Swift、C# 等宿主接入 | 按语言选择一种接入面 | 每个宿主选一种 |

### 1. Update Controller

负责一次更新会话的唯一状态机：持有当前状态、已检查的更新快照、最近一次结果、进度与错误；接收宿主动作并驱动 WML Core 调用；向订阅者广播状态变化与事件。

职责：

- **状态唯一来源**：所有状态变化都经过同一转换函数校验；终端状态（`UpToDate`、`Completed`、`RolledBack`、`Failed`）结束本次会话。
- **动作串行化**：同一时刻只允许一个检查、下载或安装任务；重复请求返回冲突，而不是并发调用 `Apply`。WML Core 自身的应用锁仍是最后一道防线。
- **使用检查快照**：`Check` 得到的 `Update` 保存在控制器内存中，`Apply` 只能使用该实例、同一进程里产生的快照；不序列化、不跨进程传递、不复用过期快照。
- **任务取消**：检查、下载与校验阶段通过 `context.Context` 取消；取消后任务按失败路径结束，错误码保留为 `cancelled`。`AwaitingConsent` 阶段的“稍后再说”是正常拒绝，直接回到 `Idle`。
- **稳定错误映射**：对外只暴露 `wmlupdate.Code(err)` 的稳定错误码（如 `source`、`integrity`、`install`、`locked`、`cancelled`），UI 不解析错误文本作分支。
- **新会话而非隐藏重置**：`Reset` 丢弃旧快照与旧会话状态，回到 `Idle`；它不是状态图中的业务转换，而是创建一个新的更新会话。

控制器不负责：什么时候自动触发检查（交给 Scheduler）、用什么 UI 展示（交给 UI Adapter）、真实进程如何退出与重启（交给 Lifecycle Adapter）、如何把事件送到其他语言（交给 Integration Adapter）。

### 2. Scheduler

负责“什么时候检查”，不负责“如何更新”，不启动常驻服务。

- **默认关闭**：任何自动检查都需要宿主显式开启。
- **启动检查**：可选，在应用启动时触发一次；宿主可自行实现，也可交给调度器。
- **定时检查**：按宿主设定的间隔触发；仅在控制器处于 `Idle` 时发起，不能打断进行中的更新或终端结果。真实宿主通常用数小时级间隔并加抖动，避免集中请求。
- **手动检查**：用户点击“检查更新”永远可用，不受自动调度开关影响。
- **通道策略**：`stable`、`beta`、`preview` 等通道使用独立清单或独立更新源；切换通道不等于在单个清单里挑选版本。静态源按清单的 `channel` 校验，稳定客户端拒绝预发布清单；GitHub 源的预发布筛选另见 [GitHub Releases](../github-releases.md)。切回稳定通道时若正式版较低，Core 不会自动降级。
- **单飞与去重**：控制器保证一次只跑一个检查；同一 `Updater` 上重叠的宿主调用可开启 `CoalesceChecks`。调度器应复用 `Updater`，不要每次检查都新建实例。
- **生命周期**：宿主关闭时停止定时器；调度器不注册系统计划任务，不写系统服务。

### 3. UI Adapter

负责把控制器状态变成用户能理解与操作的界面，不规定具体 UI 技术。

- **用户确认**：进入 `AwaitingConsent` 后展示版本、更新说明、是否强制、制品信息；用户同意 → `Downloading`，拒绝或稍后 → `Idle`。`mandatory` 是提示字段，是否强制由宿主策略决定，Core 不会替宿主安装。
- **进度**：订阅下载进度（`bytes`、`total`、`percent`）；UI 线程应只保留最新进度，可丢弃过期帧，但不丢警告。
- **更新日志**：展示 `source`、`download`、`verify`、`install`、`recover` 阶段的事件；错误按稳定错误码分类展示，不要求用户读原始日志。
- **通知**：后台发现更新时由宿主决定是否通知；通知权限与频率归宿主。WML Kit 不内置遥测或推送服务。
- **事件桥接**：SDK 回调在更新器 goroutine 上同步执行，必须快速返回；复杂渲染应投递到宿主事件循环。浏览器/多窗口宿主适合通过本机 HTTP + SSE 或等价事件通道接收快照。
- **安全**：不把令牌写进日志或 URL 参数以外的持久位置；不渲染未信任的 HTML 更新说明；静态托管 UI 不因更新说明内容执行脚本。

### 4. Lifecycle Adapter

负责把“已准备好安装”变成“新版本真正可用”，处理应用运行时无法替换自身、等待退出、重启和安装后的确认。

- **准备就绪后的两条路径**：`ReadyToInstall → Installing`（立即安装）或 `ReadyToInstall → WaitingForExit → Installing`（等待应用退出）。选择哪条由宿主策略决定，例如 Windows 上目标正在运行时必须走延迟应用。
- **Windows 延迟应用**：调用 `ApplyOptions{Defer: true, WaitPIDs: [...]}`；Core 暂存更新、把 helper 复制到状态目录外并以独立进程启动，宿主收到 `StatusApplyScheduled` 后应尽快退出。helper 等待列出的 PID 退出，再按日志事务安装，并可在配置 `install.relaunch_path` 时重启。宿主不得在 helper 安装期间继续写目标目录。
- **立即安装**：macOS/Linux 上 `Apply` 返回 `StatusUpdated` 后可提示用户重启；由宿主决定何时调用 `os.Exit` 或等价流程，SDK 不会自行退出。
- **确认新版本**：`Completed` 应以“实际运行/磁盘上的版本”为准，而不是仅相信调用返回值。安装后检查目标版本标记、文件内容或启动后的版本上报，确认成功才进入 `Completed`。
- **失败与恢复**：`Installing → Recovering` 后，由 Lifecycle Adapter 配合 Core 的恢复结果确认旧版本是否仍可用：可确认旧版本保持完整 → `RolledBack`；无法确认或状态不明 → `Failed`。目录/文件安装由 Core 内部日志恢复备份；`command` 安装器由外部命令负责，Core 不承诺事务回滚，因此更适合按 `Failed` 处理，除非宿主自行验证目标仍可用。
- **外部安装器与包管理器**：`install.type=external` 时，Lifecycle Adapter 应把 `ArtifactPath` 交给宿主自己的安装器；在安装成功前不记录新版本。包管理器拥有的目标遵循[包管理器策略](package-managers.md)，不要绕过归属检测。
- **演示环境**：Web 演示应用无法真正退出自身进程，因此使用“模拟应用退出”动作来驱动 `WaitingForExit → Installing`，并读取临时目标中的版本标记作为“确认新版本”。真实宿主应替换为进程退出、helper 或重启后的版本确认。

### 5. Integration Adapter

负责把宿主语言和 WML Core 的接入面连接起来。它是最薄的一层：只做进程管理、事件解析、类型化错误和协议封装，不实现更新逻辑，不读取 WML 私有状态，不复用跨进程的 `Update` 快照。

五种接入方式：

| 接入方式 | 典型宿主 | 协议要点 |
| --- | --- | --- |
| Go 原生 SDK | Go 应用（包括 Wails） | 进程内 `New` / `Check` / `Apply` / `Close` |
| Sidecar NDJSON | Rust、Python、C#、Shell、Electron 主进程 | `wml-update --json`，参数数组，不拼 shell；stdout 每行一个 JSON 对象；stderr 诊断 |
| 本机 HTTP API | 常驻桌面壳、多窗口、Electron/Tauri 壳 | `serve` ready 行、Bearer token、异步任务、SSE 事件、取消；默认回环绑定 |
| 语言适配器 | Python、Node.js、Rust、Java、Ruby、Deno、Perl、Swift、C# 等 | 零依赖或薄依赖封装上述协议，暴露类型化 API |
| 可移植交接 | 迁移到自研更新器或其他库 | `ExportHandoff` / `handoff` 导出安装身份，不导出私有状态或授权 |

适配器通用要求：

1. 只用公开接入面；不链接 Core 内部包，不读取 `state.json` 的私有字段假设。
2. 逐行解析事件，把 `result` / `error` 终结事件和进程退出码都作为结果依据；标准输出不能混入诊断文本。
3. 错误保留稳定 `code`；取消通过 context、终止子进程或取消 HTTP 任务实现。
4. 不把 `Update` 快照序列化后跨进程传递；检查与安装由同一进程或同一 sidecar 任务完成。
5. 不记录令牌、请求头、带签名的下载 URL 或私钥。
6. 提供可单条命令运行的一致性测试；目录现状见[接入生态](ecosystem.md)。

## 更新状态机 {#state-machine}

WML Kit 的更新流程使用下面的状态机。它是宿主侧的控制流程，底层动作映射到 WML Core 的只读检查、下载校验和安装事务。

```mermaid
stateDiagram-v2
    [*] --> Idle
    Idle --> Checking
    Checking --> UpToDate
    Checking --> UpdateAvailable
    Checking --> Failed
    UpdateAvailable --> AwaitingConsent
    AwaitingConsent --> Downloading
    AwaitingConsent --> Idle
    Downloading --> Verifying
    Verifying --> ReadyToInstall
    Verifying --> Failed
    ReadyToInstall --> WaitingForExit
    ReadyToInstall --> Installing
    WaitingForExit --> Installing
    Installing --> Completed
    Installing --> Recovering
    Recovering --> RolledBack
    Recovering --> Failed
    Completed --> [*]
    RolledBack --> [*]
    Failed --> [*]
    UpToDate --> [*]
```

### 状态含义

| 状态 | 含义 | 终止 | 对应 WML Core 行为 |
| --- | --- | --- | --- |
| `Idle` | 空闲，等待检查请求 | 否 | 无网络、无写入 |
| `Checking` | 读取更新源、按平台选包、比较版本 | 否 | `Updater.Check(ctx)`，只读 |
| `UpToDate` | 当前版本不旧于发布版本 | 是 | `update.Available == false` 或状态 `up_to_date` |
| `UpdateAvailable` | 发现可安装版本，尚未进入确认 | 否 | `update.Available == true`，持有快照 |
| `AwaitingConsent` | 等待用户同意或拒绝 | 否 | 宿主 UI 决策；Core 不强制 |
| `Downloading` | 下载制品，可续传、可取消 | 否 | `Apply` 下载阶段，事件 `phase=download` |
| `Verifying` | 校验大小、SHA-256（以及签名来源） | 否 | 事件 `phase=verify`；完整性错误 |
| `ReadyToInstall` | 校验通过，等待生命周期策略决定 | 否 | 事件 `phase=install` 之前；外部下载时为 `StatusDownloaded` |
| `WaitingForExit` | 等待应用进程退出后再安装 | 否 | 宿主策略；Windows `Defer` + `WaitPIDs` |
| `Installing` | 暂存、备份、事务交换或执行安装器 | 否 | 事件 `phase=install`；`Apply` 或 helper |
| `Recovering` | 安装失败后的恢复与版本确认 | 否 | Core 内部恢复日志/备份；宿主复核实际版本 |
| `RolledBack` | 已确认旧版本仍完整可用 | 是 | 备份恢复成功或安装未改变旧版本 |
| `Completed` | 新版本已安装并确认 | 是 | `StatusUpdated` + 版本确认 |
| `Failed` | 检查、校验或安装失败，且无可确认结果 | 是 | 稳定错误码：`source`、`integrity`、`install` 等 |

### 转换表

| 从 | 触发 | 到 | 说明 |
| --- | --- | --- | --- |
| `[*]` | 新建控制器 | `Idle` | 新会话起点 |
| `Idle` | 手动/启动/定时请求检查 | `Checking` | 仅 `Idle` 接受；同一时刻只跑一个任务 |
| `Checking` | 无可用更新 | `UpToDate` | 结束会话 |
| `Checking` | 有可用更新 | `UpdateAvailable` | 保存检查快照 |
| `Checking` | 检查出错或被取消 | `Failed` | 保留错误码，如 `source`、`network`、`cancelled` |
| `UpdateAvailable` | 进入确认界面 | `AwaitingConsent` | 通常紧接着自动转换；快照仍保留 |
| `AwaitingConsent` | 用户同意 | `Downloading` | 调 `Apply` 使用同一快照 |
| `AwaitingConsent` | 用户拒绝或稍后 | `Idle` | 丢弃快照，可重新检查 |
| `Downloading` | 传输结束（成功、失败或取消） | `Verifying` | 下载阶段结束即进入校验/结果判定 |
| `Verifying` | 校验通过 | `ReadyToInstall` | 制品已验证，尚未修改目标目录 |
| `Verifying` | 校验失败、下载失败或取消 | `Failed` | 错误码如 `integrity`、`network`、`cancelled` |
| `ReadyToInstall` | 宿主选择等待退出 | `WaitingForExit` | 例如 Windows 目标仍在运行 |
| `ReadyToInstall` | 宿主选择立即安装 | `Installing` | 校验与安装之间不重新取元数据 |
| `WaitingForExit` | 应用进程退出 | `Installing` | Windows 由 helper 等待 PID；演示中模拟退出 |
| `Installing` | 安装完成且版本确认成功 | `Completed` | 结束会话；可提示重启 |
| `Installing` | 安装失败或版本确认失败 | `Recovering` | 进入恢复与状态确认 |
| `Recovering` | 确认旧版本仍可用 | `RolledBack` | 结束会话 |
| `Recovering` | 无法确认可用版本 | `Failed` | 提示人工检查或手动恢复 |
| `Completed` / `RolledBack` / `Failed` / `UpToDate` | 会话结束 | `[*]` | 再次使用需开始新会话（新的 `Idle` 控制器） |

### 与 WML Core 事件和错误码的映射

| 控制器状态 | Core 信号 | 说明 |
| --- | --- | --- |
| `Checking` | `Check` 返回 / `EventLog phase=source` | 只获取元数据，不下载，不写目标目录 |
| `Downloading` | `EventProgress phase=download` | `bytes`、`total`、`percent` 可直接驱动进度条 |
| `Verifying` | `EventLog phase=verify` 或下载结束后的判定 | `SHA-256 verified`、签名/大小错误归入 `integrity` |
| `ReadyToInstall` | `StatusDownloaded`（external）或校验结束 | 对目录/文件策略，SDK 在 `Apply` 内完成暂存后也会发出 `install` 日志；宿主应在需要暂停点时使用 external 或延迟策略拆分阶段 |
| `WaitingForExit` | `ApplyOptions.Defer` + `WaitPIDs` | 返回 `StatusApplyScheduled` 和 `PlanID`；helper 写 `.result` 文件 |
| `Installing` | `EventLog phase=install`、`StatusUpdated` | 目录/文件策略由 Core 写日志、备份、交换；命令安装器由命令负责 |
| `Recovering` | `EventWarning phase=recover`、`Apply` 返回错误 | 目录/文件安装失败时 Core 会尝试恢复备份；`command` 失败会清除日志并警告需人工核对 |
| `Completed` | `StatusUpdated` + 宿主版本确认 | 确认目标版本标记或重启后的实际版本 |
| `Failed` | `wmlupdate.Code(err)` | 使用稳定错误码：`config`、`source`、`source_incomplete`、`network`、`no_release`、`no_asset`、`integrity`、`install`、`rollback`、`locked`、`state`、`io`、`cancelled`、`no_update` |

### 边界语义

- **下载失败和取消**：状态图没有 `Downloading → Failed` 直接边；实现上，下载阶段一旦结束（成功、出错或取消）就进入 `Verifying`，由校验/结果判定决定去往 `ReadyToInstall` 还是 `Failed`。取消的失败码保持 `cancelled`，UI 可把它展示为“已取消”而不是普通错误。
- **终端状态与新会话**：`UpToDate`、`Completed`、`RolledBack`、`Failed` 结束一次更新会话；再次检查必须先创建一个新的 `Idle` 会话。不要把“重置”画成状态图中的业务边，否则容易掩盖旧快照和旧错误。
- **被拒绝的确认**：`AwaitingConsent → Idle` 是正常用户选择，不产生错误状态；旧快照应丢弃，下次检查重新验证更新源。
- **恢复判定**：`RolledBack` 的定义是“已确认旧版本可用”，不只是“安装调用返回失败”。目录/文件安装由 Core 恢复备份；`command` 安装器没有事务保证，除非宿主验证旧版本仍完整，否则应进入 `Failed`。
- **版本确认**：`Completed` 要求确认实际安装版本；仅凭 `StatusUpdated` 不够，尤其在延迟安装或重启用例中。

## 生态接入优先级

下列优先级来自 WML Kit 的接入规划。**优先级表示接入顺序与投入重点，不是发布日期或兼容性承诺**；仓库当前实际状态以 [`ecosystem/catalog.json`](https://github.com/yxxbc/wmlUpdate/blob/main/ecosystem/catalog.json) 和[接入生态](ecosystem.md)为准。

| 生态 | 接入方式 | 优先级 | 当前状态 | 说明 |
| --- | --- | --- | --- | --- |
| Go | 原生 SDK | P0 | 可用 | 主要接入面；Wails 也属于 Go 宿主 |
| Rust | Sidecar / NDJSON | P0 | 已验证 | ecosystem/rust 零依赖 NDJSON 适配器与一致性测试 |
| Python | Sidecar / NDJSON | P1 | 已验证 | 零依赖适配器与一致性测试已存在 |
| Node.js | Sidecar / HTTP / SSE | P1 | 已验证 | 同时支持 NDJSON 与 `serve` 任务/SSE；Electron 主进程可复用 |
| Java | Sidecar / NDJSON | P1 | 已验证 | ecosystem/java 零依赖 NDJSON 适配器与一致性测试 |
| Ruby | Sidecar / NDJSON / HTTP | P1 | 已验证 | ecosystem/ruby 适配器（NDJSON + HTTP/SSE）与一致性测试 |
| Deno | Sidecar / NDJSON / HTTP | P2 | 已验证 | ecosystem/deno 适配器（NDJSON + HTTP/SSE）与一致性测试 |
| Perl | Sidecar / NDJSON | P2 | 已验证 | ecosystem/perl 零依赖 NDJSON 适配器与一致性测试 |
| Swift | Sidecar / NDJSON | P2 | 已验证 | ecosystem/swift 零依赖 NDJSON 适配器与一致性测试 |
| C# | Sidecar / NDJSON | P1 | 已验证 | ecosystem/csharp 零依赖 NDJSON 适配器与一致性测试 |
| PHP | Sidecar / NDJSON | P2 | 已验证 | ecosystem/php 零依赖 NDJSON 适配器与一致性测试 |
| Tauri | Rust Adapter | P2 | 规划中 | 建立在 Rust 适配器之上，不另造引擎 |
| Electron | Node Adapter | P2 | 规划中 | 建立在 Node.js 适配器之上，主进程持有更新控制器 |
| Wails | Go SDK | P2 | 可用 | 直接使用 Go SDK，无需额外适配器 |
| Qt / GPUI | Sidecar Adapter | P2 | 规划中 | 通过 sidecar/NDJSON 或本机 HTTP，核心逻辑不进入 GUI 进程 |

优先级理由：

- **P0：Go 与 Rust**。Go 是 Core 的原生语言，必须保持最薄、最直接的体验；Rust 在 Tauri、GPUI 等桌面栈中使用广泛，且无法直接导入 Go，先以稳定的 NDJSON 协议作为通用边界；Rust 适配器已在 `ecosystem/rust` 中提供并通过真实 CLI 一致性测试。
- **P1：Python、Node.js、Java、Ruby、C#**。这些宿主已有明确需求与示例；Python/Node.js/Java/Ruby/C# 适配器已在 `ecosystem/` 中提供并通过真实 CLI 一致性测试（Deno、Perl、Swift 也已按已验证适配器维护）。
- **P2：框架适配器与扩展运行时**。Tauri、Electron 是在 Rust/Node 适配器之上的薄封装，不应复制流程逻辑；Wails 直接用 Go SDK 即可；Qt/GPUI 使用通用 sidecar 适配器；Deno、Perl、Swift 与 PHP 适配器已提供并通过真实 CLI 一致性测试。框架适配器只有在真实宿主演练通过后才标记为可用。

生态扩展要求：

1. 优先使用已有稳定接入面（Go SDK、NDJSON、HTTP/SSE），不要把语言运行时塞进 Core。
2. 适配器只封装协议、进程与错误类型；不实现状态机、签名校验或安装事务。
3. 每个适配器都要有真实 `wml-update` 二进制驱动的测试，可单条命令运行；没有真实测试的接入不宣称兼容。
4. 新增接入面或适配器时同步更新目录、文档和示例，遵循[版本策略](https://github.com/yxxbc/wmlUpdate/blob/main/docs/versioning.md)；破坏 NDJSON/HTTP 契约需要主版本迁移说明。
5. 社区适配器仅作索引，不代表官方背书；采用前核对许可证、维护状态与安全实践。

## 参考实现与验证

仓库中的 [`showcase/app`](https://github.com/yxxbc/wmlUpdate/tree/main/showcase/app) 是 WML Kit 的交互式参考演示：

- 用真实 WML Core Go SDK 完成签名源检查、下载校验与目录安装；
- 按五个模块组织代码（控制器、调度器、UI/SSE、生命周期、生态面板）；
- 可视化并实际驱动本节状态机，支持立即安装、等待退出、校验失败、恢复演练等路径；
- 只监听本机回环地址，使用临时目录与临时 Ed25519 密钥，不修改仓库或真实安装。

验证方式见 [WML Showcase 演示应用](showcase.md)。Core 的故障注入、真实进程中断与网络故障矩阵由稳定性实验室和常规测试覆盖，不由演示应用替代。

## 非目标与演进原则

- WML Kit 的接口可以随实际宿主需求演进，但新增能力必须能映射到 Core 的既有安全不变量，不能为了演示效果跳过校验或改变已检查快照。
- 不把 Scheduler、UI 或 Lifecycle 变成 Core 的强制依赖；不使用 WML Kit 的 Go 宿主应继续只调用 `Check` 与 `Apply`。
- 不为生态兼容而伪造“已验证”状态；实现、测试、目录和文档必须一起更新。
- 演示中的模拟部分（模拟退出、故障命令、临时目标）必须与真实宿主行为明确区分。
