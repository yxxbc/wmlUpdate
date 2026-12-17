# 包管理器适配器（WUAP v1）

**可选、纯本地。** 当 `install.update_policy` 表明安装目标由其他包管理器拥有时，WML Update 可以通过 `manager_adapters` 把检查与安装路由给外部适配器。适配器默认关闭；未配置 `manager_adapters` 时行为与原来完全一致，不增加所有权检测或网络开销。

协议名为 `wml-update-adapter/v1`（**WUAP v1**）。WML 继续负责配置、归属路由、应用锁、检查快照、进度事件和结果模型；适配器负责通过原生管理器自身的权限、依赖、签名与事务规则完成发现和执行。走到适配器路由后，WML 不会下载或覆盖安装制品。

设计记录：[ADR 0008](https://github.com/yxxbc/wmlUpdate/blob/main/docs/adr/0008-package-manager-adapter-protocol.md) · JSON Schema：[`schema/adapter-protocol.schema.json`](https://github.com/yxxbc/wmlUpdate/blob/main/schema/adapter-protocol.schema.json)。

## 配置

在严格 `updater.json` 中加入 `manager_adapters`（`schema_version` 仍为 `1`）：

```json
{
  "install": {
    "type": "file",
    "path": "/usr/bin/myapp",
    "update_policy": "managed",
    "manager": "spark.aptss"
  },
  "manager_adapters": [
    {
      "id": "org.example.spark-aptss",
      "enabled": true,
      "transport": "exec",
      "command": "/usr/libexec/wml-adapters/spark-aptss",
      "args": [],
      "timeout": "30m",
      "env": {}
    }
  ]
}
```

| 字段 | 必填 | 默认 | 说明 |
| --- | --- | --- | --- |
| `id` | 是 | — | 带命名空间的稳定适配器 ID（至少含一个点），唯一且必须等于 `describe.id` |
| `enabled` | 否 | `false` | 显式 opt-in；未启用的适配器不会被启动 |
| `transport` | 否 | `exec` | v1 仅支持 `exec` |
| `command` | 是 | — | 可执行文件绝对路径；不经过 shell/PATH，不接受相对路径、换行或 NUL |
| `args` | 否 | `[]` | 参数数组（最多 64 项，每项 ≤ 2048 字符） |
| `timeout` | 否 | `30m` | 正的 apply 超时；describe/status/cancel 与 discover/plan/refresh 使用更短协议上限 |
| `env` | 否 | `{}` | 显式变量；值支持 `${VAR}`，未设置时配置失败 |

最多配置 16 个适配器。完整 Schema 见 [`schema/config.schema.json`](https://github.com/yxxbc/wmlUpdate/blob/main/schema/config.schema.json)，模板见 [`examples/config/adapters.json`](https://github.com/yxxbc/wmlUpdate/blob/main/examples/config/adapters.json)。

`manager_adapters` 是 v1 的**加法字段**。旧版客户端会因严格字段校验拒绝包含该字段的配置，因此应先升级客户端/SDK 再下发适配器配置；新客户端仍可读取所有旧配置。

## 路由与归属

所有权检测区分稳定的**管理器 ID** 与既有显示名。已知目录布局和查询结果映射为固定 ID，如 `homebrew`、`snap`、`flatpak`、`dpkg`、`rpm`、`pacman`、`apk`、`xbps`、`winget`、`chocolatey`、`scoop`、`cargo`、`pipx`、`uv`、`node-package-manager`。适配器只有在其 `manager_ids` 精确包含该 ID 时才匹配；例如 `dpkg` 不会推断出 `spark.aptss`，只有 `install.manager` 或 `DetectManager` 显式给出 `spark.aptss` 才会路由到 Spark 适配器。

| `install.update_policy` | 无启用适配器 | 有启用适配器 |
| --- | --- | --- |
| `disabled` | 以 `updates_disabled` 阻止 check/fetch | 相同 |
| `self` | 原 WML 路径 | 仍走原 WML 路径（适配器不会自动接管） |
| `managed` | 既有 `package_managed` 行为 | 按 `install.manager` 确定 owner 并匹配适配器；不匹配则保持既有行为 |
| `auto` | 零新增检测，完全沿用现有路径 | 需要路由时才检测归属（Check 也可检测）；匹配走适配器，不匹配保持既有行为 |

**不回退：** 一旦选中适配器路由，任何失败都不会回退到 WML 覆盖安装。若已知归属、已启用适配器但匹配适配器缺失、describe 失败或冲突，修改操作安全失败为 `adapter_unavailable`/`adapter_conflict`，检查也不会给出误导结果。未配置适配器时，既有检测与错误语义保持不变。

| 操作 | 适配器路由行为 |
| --- | --- |
| `Check` | 只读 `discover` + `plan`；返回 `update_available`/`up_to_date`，可带 backend/plan 字段 |
| `Update` / SDK `Apply` | 使用检查时的 plan；`Update` 在同一把锁内 discover + plan + apply |
| `Fetch` | `adapter_unsupported`（原生管理器没有 WML 制品可下载） |
| `Rollback` | 仅 `capabilities.rollback=true` 时执行；否则 `adapter_unsupported`，绝不使用 WML 备份 |
| `MarkInstalled` | `adapter_unsupported`（不得伪造原生管理器状态） |
| `Defer` / `WaitPIDs` | `adapter_unsupported`（WML helper 仅用于 WML 事务） |
| `refresh` | 协议已定义；v1 不隐式触发 |

## 检查快照与计划安全

`Check` 调用 `discover`，有候选时再调用 `plan`；两者必须只读。候选与**原始 plan** 保存在检查快照中，`Apply` 重新校验同一路由，并把原 plan 原样传给 `apply`。plan 含 RFC 3339 的 `expires_at`，且只能消费一次：

- 已过期 → `plan_expired`，不会静默重新规划；
- 对同一检查结果重复 `Apply` → `plan_consumed`，不会再次调用适配器 `apply`；
- 适配器/路由/管理器变化 → `adapter_conflict`；
- 未声明 `scoped_update` 能力 → `adapter_unsupported`。

计划范围采取保守策略：目标变更必须匹配候选的 `target_id` 与 `available_version`；额外包变更仅允许 `upgrade` 或 `install` 且带有效 `required_by` 归属；出现 `remove`、`downgrade`、`replace` 或无法归属的额外目标返回 `plan_invalid`。所有变更、`download_size`、`requires_privilege` 和 `warnings` 都会交给宿主展示与确认。

`native_reference` 是不透明 JSON，原样往返（≤ 64 KiB）；WML 不解释、不执行、不记录其内容。

## 协议

WML 以参数数组（不经过 shell）启动配置的可执行文件，使用行分隔 JSON：

- **stdin**：每行一个请求对象；
- **stdout**：每行一个事件对象，单行最多 1 MiB；
- **stderr**：有界诊断，只转为日志/警告，绝不作为协议解析。

未知字段在 v1 中忽略以保持加法兼容；空行、非法 JSON、超限行、未知 `type`/`operation`、缺必填字段、未知 `request_id` 事件以及重复终止事件都属于协议错误。每个请求恰好一个 `result` 或 `error` 终止事件；请求按 `request_id` 多路复用，因此 `apply` 进行中可以并发发送 `status`/`cancel`。

```json
{"protocol":"wml-update-adapter/v1","request_id":"r1","operation":"discover","input":{"app_id":"com.example.myapp","current_version":"1.4.2","targets":["com.example.myapp"],"channel":"stable"}}
```

```json
{"type":"progress","request_id":"r2","phase":"download","percent":45}
{"type":"log","request_id":"r2","level":"info","message":"running native transaction"}
{"type":"warning","request_id":"r2","message":"package index is 12 hours old"}
{"type":"result","request_id":"r2","data":{"status":"updated","operation_id":"op-1","warnings":[],"state_modified":"yes"}}
{"type":"error","request_id":"r1","error":{"code":"dependency_conflict","message":"held packages: libfoo","retryable":false,"state_modified":"no"}}
```

### 操作

| 操作 | 输入 | 结果 `data` |
| --- | --- | --- |
| `describe` | `{}` | `Descriptor`（`protocol`、带命名空间的 `id`、`name`、`version`、`manager_ids[]`、`capabilities`） |
| `discover` | `{app_id, current_version, targets[], install_path?, channel?}` | `{candidates:[{target_id, name, current_version, available_version, channel, manager_id, summary?, native_reference?}]}` |
| `plan` | `{target_id, current_version, candidate, native_reference?}` | `{plan_id, expires_at, targets[], changes[{package_id, action, from?, to?, required_by?, reason?}], download_size, requires_privilege, warnings[]}` |
| `apply` | `{operation_id, plan}` | `{status:"updated"|"up_to_date", operation_id, target_id?, package_id?, previous_version?, version?, warnings[], state_modified}` |
| `status` | `{operation_id}` | `{operation_id, status:"running"|"succeeded"|"failed"|"cancelled"|"unknown", error?}` |
| `cancel` | `{operation_id}` | `{operation_id, accepted}` |
| `rollback` | `{target_id?, package_id?, current_version?, requested_version?}` | `ApplyResult` |
| `refresh` | `{}` | `{refreshed, warnings?}` |

`describe` 必须返回全部 9 个能力布尔值：`discover`、`plan`、`apply`、`progress`、`status`、`cancel`、`rollback`、`batch`、`scoped_update`。`batch` 为未来保留；v1 只路由单个应用且要求最多一个候选。校验上限与 [JSON Schema](https://github.com/yxxbc/wmlUpdate/blob/main/schema/adapter-protocol.schema.json) 一致：消息 ≤ 4096 字符，warnings/targets/manager_ids/args 最多 64，plan changes 最多 256。

## 结果、事件与状态

适配器路由的 `Result`/CLI `result.data` 保留全部既有字段，并追加可选字段：

- `backend`：`{"type":"package_manager","id":"org.example.spark-aptss","manager_id":"spark.aptss"}`；
- `target`：`{"target_id":"...","package_id":"...","version":"..."}`；
- `plan`：经过校验的 plan（id、过期时间、目标、变更、下载大小、提权需求、警告）；
- `operation_id`：原生操作使用的稳定 ID。

原生（非适配器）结果不填这些字段；状态字符串仍为 `update_available`、`up_to_date`、`updated`，失败通过错误码表达。

适配器的 `progress`/`log`/`warning` 映射到现有 NDJSON/SSE 事件外形，不改变外层信封；错误事件可带加法字段 `adapter_id`、`adapter_code`、`retryable`、`state_modified`。

适配器成功后在状态中记录新版本、通道与 `LastUpdate`（`Strategy: "package_manager"`，附可选 backend/adapter/manager/package/operation 元数据）。不会把 plan 或安装授权持久化为可复用凭据。

## 错误码

| 条件 | 错误码 | CLI exit | HTTP |
| --- | --- | --- | --- |
| 适配器无法启动、describe 失败或请求中途退出 | `adapter_unavailable` | 3 | 502 |
| 非法 JSON/超限行、协议版本错误、响应结构错误、重复终止或未知 `request_id` | `adapter_protocol` | 3 | 502 |
| 操作超时 | `adapter_timeout` | 3 | 504 |
| 能力/操作不支持（`scoped_update=false`、`fetch`、`mark`、`defer`、无 rollback 能力） | `adapter_unsupported` | 3 | 400 |
| 适配器 ID/`manager_ids` 冲突，或 Apply 时后端不一致 | `adapter_conflict` | 3 | 409 |
| 计划过期 | `plan_expired` | 3 | 409 |
| 计划已消费/重复 Apply | `plan_consumed` | 3 | 409 |
| 计划结构/范围/版本错误或破坏性变更 | `plan_invalid` | 3 | 409 |
| 适配器返回 `error` 事件或 apply 失败 | `adapter_failed` | 5 | 502 |
| 所有权检测失败 | `manager_detection` | 既有 | 既有 |

原生归属失败继续使用 `package_managed` 与 `updates_disabled`。参见[包管理器兼容性](package-managers.md) 与[接入错误码表（英文）](../integration.md#error-codes-and-exit-codes)。

## 安全与限制

- 绝对 `command`、argv 数组、不经过 shell/PATH；适配器 `stdout` 视为不可信输入并做边界校验。
- 最小继承环境：不传递 `GITHUB_TOKEN`、`WML_UPDATE_TOKEN` 等宿主秘密；`env` 必须显式配置，`${VAR}` 未设置时配置失败。
- 操作超时上限：`describe`/`status`/`cancel` 15 秒，`discover`/`plan`/`refresh` 2 分钟，`apply` 使用配置超时（默认 30 分钟），且始终受调用方 context 更短期限约束。
- 超时、取消或 `Close` 时终止适配器进程组/进程树，有界等待后强制杀死并回收；`Close` 幂等且并发安全；失败的 apply 绝不自动重试。
- stderr 有界并转为诊断，不作为协议解析，不污染 stdout。
- 适配器是本地配置的可执行文件，按用户权限运行；WML 无法沙箱化原生包管理器，也不替代其授权与依赖规则。

## 编写适配器

1. 先实现 `describe`：返回协议版本、配置的 ID、全部能力和精确 `manager_ids`。`discover`/`plan` 必须只读。
2. 为单个 scoped 目标实现 `discover` → `plan` → `apply`。`apply` 必须校验传入的 `plan_id`、过期时间与目标，不得执行计划外操作。
3. 每个 `request_id` 最多一个终止 `result`/`error`；诊断写 stderr；把原生失败映射为稳定错误码、`retryable` 与 `state_modified`。
4. 尊重原生权限与依赖；除非原生管理器本身如此，不要在适配器里自行提权，而是在 plan 中报告 `requires_privilege`。
5. 使用真实 `wml-update` 二进制与仓库内的一致性测试/Mock 适配器验证成功、已是最新、错误、超时、非法协议、计划过期、重复消费、依赖冲突、权限拒绝、取消和进程崩溃/退出等场景。

仓库一致性测试会同时驱动 Go 与 Python Mock 适配器走真实引擎：

```bash
go test ./internal/engine -run 'TestAdapterConformanceMocks' -v
go test ./internal/engine -run 'TestAdapterIntegration|TestAdapterPythonMock' -v
```

v1 不包含：系统级/批量自动升级、自动刷新索引或后台调度、把远程元数据变成本地命令，以及内置 APM/amber-pm 参考适配器。Spark Store/APTSS 示例适配器位于 [`examples/adapters/spark_aptss/`](https://github.com/yxxbc/wmlUpdate/blob/main/examples/adapters/spark_aptss/README.md)，已在 Linux Mint 27 + Spark Store 5.3.9 上完成真机验证，声明不支持回滚并拒绝非 SemVer 的 Debian 版本；APM 适配器尚未实现。源码级接口研究记录在仓库专用文档 [Spark Store / APTSS / APM 接口研究](https://github.com/yxxbc/wmlUpdate/blob/main/docs/adapters/spark-research.md)（不发布到在线手册）。
