# 文档与在线文档拆分说明

本文是仓库内部的维护文档，**不发布到在线手册、不进入搜索索引、不随 mike 版本归档**。它定义：

1. 哪些内容属于在线文档（MkDocs 手册与公开网站），哪些只留在仓库；
2. 每个主题的权威来源与消费方；
3. 文档、站点生成器、交互演示应用之间的耦合点与显示逻辑不变量；
4. 新增内容时的检查清单。

背景：WML Showcase 同时包含「可复现证据运行器」（`cmd/wml-showcase`）与「本机交互演示应用」（`showcase/app`），WML Kit 是建立在 WML Core 之上的可选集成设计。如果把这些设计说明、优先级规划与本机演示直接混入在线用户手册，容易在公开站点上出现计划内容被当成已发布能力、旧版本手册导航悬空、状态机或生态状态显示互相矛盾等问题。因此按下面四层拆分。

## 分层模型

| 层 | 位置 | 是否在线发布 | 读者 | 内容 |
| --- | --- | --- | --- | --- |
| 在线用户文档 | `docs/` 中进入 `mkdocs.yml` nav 的页面 | 是（`latest` / `dev` / 版本归档） | 集成开发者 | 已发布的 SDK/CLI/协议、配置、安全、发版、当前接入生态、证据运行器与稳定性实验室 |
| 在线站点页 | `website/index.html`、`scripts/assemble-site.py` 生成的 `/showcase/` | 是（Cloudflare Pages） | 访客 | 首页、语言切换、可复现证据展示 |
| 仓库设计/维护文档 | `mkdocs.yml` 的 `exclude_docs` 页面、`showcase/catalog.json`、`results.json`、`ecosystem/catalog.json` 等 | 否（只在 GitHub） | 维护者、贡献者 | 架构/ADR、路线图、版本策略、测试矩阵、WML Kit 设计、交互演示应用说明、WML Identity 设计草案、文档拆分规范、机器可读目录 |
| 交互演示应用 | `showcase/app` | 否（本机回环运行） | 演示者 | 真实 WML Core 公共 Go SDK 驱动的状态机与五个模块演示 |

### 在线手册页面（允许发布）

- 英文：`index.md`、`sdk.md`、`integration.md`、`ecosystem.md`、`cookbook.md`、
  `showcase.md`、`package-managers.md`、`adapters.md`、`configuration.md`、
  `stability-lab.md`、`troubleshooting.md`、`github-releases.md`、`self-hosting.md`、
  `manifest.md`、`frequent-releases.md`、`delta.md`、`security.md`、`migration.md`
- 中文：`zh/index.md`、`zh/start.md`、`zh/ecosystem.md`、`zh/package-managers.md`、
  `zh/adapters.md`
  （中文导航中的「迁移指南」指向英文 `migration.md`）

### 仅仓库文档（必须排除在站点外）

- 既有：`PROJECT.md`、`architecture.md`、`adr/`、`testing.md`、`versioning.md`、
  `roadmap.md`、`release-signing.md`
- 本次拆分新增：
  - `zh/kit.md`：WML Kit 设计（五个模块、完整状态机、生态接入优先级规划、本机参考演示）
  - `zh/showcase.md`：交互演示应用指南（运行参数、场景、本机 API、真实/模拟边界）
  - `documentation-split.md`：本文件
- 后续设计文档：
  - `identity.md`、`zh/identity.md`：WML Identity 设计草案（单设备优先的身份与恢复设计，仅文档，不代表已实现）
  - `adapters/spark-research.md`：Spark Store / APTSS / APM 真实源码接口研究（WUAP Phase 4，仓库专用；含行号证据与已验证/未验证清单）

这些页面在 `mkdocs.yml` 的 `exclude_docs` 中逐项列出，并从 `nav` 移除。仓库 `README.md`、`README.zh-CN.md`、`showcase/README.md`、`docs/PROJECT.md` 直接链接 GitHub 路径，不生成在线路由。

### 在线与仓库边界内容

- `docs/showcase.md`（在线）只描述证据运行器与 `/showcase/` 页面；不再展开本机交互应用细节，只可用 GitHub 绝对链接指向仓库指南。
- `docs/zh/ecosystem.md`（在线）只描述当前真实存在的 surface 与适配器；**不包含** WML Kit 的 P0/P1/P2 规划表。规划只在仓库设计文档与交互演示中出现。
- 交互演示的生态面板显示「规划优先级 + 当前状态」。当前状态由 `ecosystem/catalog.json`（真实目录）约束，并受一致性测试检查；规划不等同于已发布能力。

## 关键点与权威来源

| 主题 | 权威来源 | 在线表现 | 交互应用表现 | 禁止事项 |
| --- | --- | --- | --- | --- |
| Go SDK / CLI / 配置 / 安全 | `sdk.go`、`config.go`、`docs/sdk.md` 等 | 用户手册 | 仅通过公开 SDK 调用 | 在线手册不得描述未实现 API |
| 证据场景与结果 | `showcase/catalog.json`、`showcase/results.json`、`cmd/wml-showcase` | `/showcase/` 与 `docs/showcase.md` | 不使用 | 不得把未验证场景展示成已验证 |
| 交互演示场景 | `showcase/app/integration.go` 的 `scenarios` | 不发布 | `/api/meta` 下拉框 | 文档场景表 ID 必须与 `scenarios` 完全一致 |
| 更新状态机 | `showcase/app/controller.go` 的 `allowedTransitions`；展示信息在 `showcase/app/integration.go` | 不发布 | `/api/meta` 的 states/state_groups/tones/diagram | UI 不得另存一份状态分组或色调表 |
| WML Kit 五模块 | `docs/zh/kit.md` + `showcase/app` 模块定义 | 不发布 | 五个模块卡片与实时状态 | 不把 WML Kit 写成新的 Core 引擎或已发布库 |
| 当前接入生态 | `ecosystem/catalog.json` | `docs/ecosystem.md`、`docs/zh/ecosystem.md` | 生态矩阵状态 | 目录变化后同步刷新文档与矩阵测试 |
| 生态接入优先级 | `docs/zh/kit.md` 表格 + `showcase/app/integration.go` | 不发布 | 生态矩阵优先级列 | 两处生态/接入方式/优先级/状态标签必须完全一致 |
| 旧版本手册 | `v1.3.0` git 文件 + 显式允许列表 | `latest`（当稳定版为 1.3.0 时） | 无 | 不得混入 main 的新页面、设计文档或新导航 |

## 耦合点、风险与对应处理

### 1. MkDocs 导航、排除列表与搜索索引

**耦合链**：`mkdocs.yml` nav → `docs/` 文件 → `exclude_docs` → `scripts/assemble-site.py` 的搜索索引检查 → mike 版本部署。

**风险**：导航引用被排除的文件会导致 `mkdocs build --strict` 失败；被排除页面进入搜索索引或站点目录会泄露仓库设计内容；只在顶层检查搜索路径会漏掉 `zh/kit/` 这类嵌套路径。

**处理**：

- 以 `exclude_docs` 精确前缀排除 `zh/kit.md`、`zh/showcase.md`、`documentation-split.md`、`identity.md`、`zh/identity.md` 及既有维护文档。
- `assemble-site.py` 对每个 `latest`/`dev`：
  - 检查必需在线路由存在（SDK、接入、生态、Showcase、稳定性实验室、包管理器、中文页面等）；
  - 检查被排除页面**没有**生成到站点目录（如 `zh/kit/index.html`、`zh/showcase/index.html`、`documentation-split/index.html`）；
  - 搜索索引按完整 location 前缀检查排除项，而不只取第一段路径。

### 2. 旧版本（v1.3.0）手册构建

**耦合链**：`legacy_manual()` 从 `v1.3.0` 读取旧正文，同时借用当前 `mkdocs.yml` 与当前 `zh/index.md`、`zh/start.md`。

**风险**：旧实现用字符串包含过滤 nav 行。新增 `zh/kit.md` 时可能残留指向未复制文件的导航项，或 `zh/showcase.md` 因包含 `showcase.md` 被误删；当前页面新增的链接也会在旧手册中悬空，导致严格构建失败或导航缺失。

**处理**：

- 旧手册使用**显式页面允许列表**与**显式 `LEGACY_NAV`**，不再从当前 nav 做子串过滤；
- 复制当前 `index.md` / `zh/index.md` / `zh/start.md` 后，扫描所有 Markdown，去掉指向不存在 `.md` 的链接（保留文字），并过滤掉旧手册不提供的列表行；
- 构建前断言 `LEGACY_NAV` 的每个 `.md` 目标都已复制到临时 docs；
- 构建后断言旧手册搜索索引不含任何被排除文档；
- 新增在线页面时，默认**不会**进入旧手册；如确需加入，必须显式修改允许列表与导航。

### 3. 首页语言切换与内部链接

**耦合链**：`website/index.html` 的 `href`（中文原链接）、`data-href`（英文切换链接）、`home.js` 的运行时替换 → 各版本手册路由。

**风险**：切换语言后跳到不存在的路由、链接到被拆分到仓库的页面、或中文/英文页面混链。

**处理**：

- `assemble-site.py` 部署前扫描首页和 `/showcase/` 页面的 `href`、`src`、`data-href`，解析 `/latest/...`、`/dev/...`、`/showcase/...`、`/brand/...` 并确认目标文件存在；
- 首页只链接在线页面，不链接 `zh/kit.md`、`zh/showcase.md`、`documentation-split.md`、`identity.md`、`zh/identity.md`；
- `/showcase/` 是英文页，导航链接统一指向英文在线文档（例如 `/latest/ecosystem/`，不得指到 `/latest/zh/ecosystem/`）。

### 4. Showcase 在线页的显示逻辑

**耦合链**：`showcase/catalog.json`（场景） + `showcase/results.json`（最新记录） → `render_showcase()` → `/showcase/` 页面。

**风险**：

- 场景失败/跳过时仍用 `spec.proves` 作为“已验证声明”展示 → 把失败说成成功；
- 结果新增 `observed` 字段时被固定 label 表静默丢弃；
- 结果缺少场景或状态枚举异常时页面显示误导；
- 链接、品牌资源路径不一致。

**处理 / 不变量**：

- 只有 `status == "verified"` 才展示已验证声明；`failed` / `skipped` 只显示错误与已有输出，不回退到计划声明；`pending` 明确标注“not recorded”并只列为计划检查；
- `observed` 按结果中的实际键顺序渲染，已知键用可读标签，新键原样显示，不静默丢弃；
- 状态徽章类别只允许预期值；页面链接经内部链接校验；
- `/showcase/` 与 `showcase/results.json` 中的平台、时间、计数来自记录本身，不写死在页面文案里。

### 5. 交互演示状态机的显示与实现一致

**耦合链**：`controller.go` 转换表 → `integration.go` 的 `stateInfos` / `stateGroups` / `stateTone` / `buildStateDiagram()` → `/api/meta` → `web/index.html` 状态地图与当前状态色调；以及 `docs/zh/kit.md` 的 Mermaid 状态图。

**风险**：JS 或文档里另存一份状态列表/分组/转换，新增或改名状态时界面高亮错位、节点缺失，或文档与控制器不一致。

**处理 / 不变量**：

- 唯一转换来源是 `allowedTransitions`；`state_order`、`state_groups`、`tone`、`next`、Mermaid 文本全部由 Go 生成/派生；
- 前端只消费 `/api/meta` 的 `states`、`state_groups`、`tone`，HTML/JS 中不再硬编码状态分组或色调表；
- Go 测试同时校验：
  1. `docs/zh/kit.md` 的 Mermaid 边集合 == `allowedTransitions`；
  2. 生成的 Mermaid 边集合 == `allowedTransitions`；
  3. 每个状态在分组中恰好出现一次，且具备标题、说明、分组、色调；
  4. 前端仍通过 `/api/meta` 读取这些字段。

### 6. 交互演示场景与文档

**耦合链**：`showcase/app/integration.go` `scenarios` → `/api/meta` 场景下拉框；`docs/zh/showcase.md` 场景表。

**风险**：文档列出不存在的场景、应用新增场景文档未同步、场景内置的“预期路径”与真实流程或生命周期选择不一致。

**处理**：

- 场景元数据只保留 ID、标题、说明、版本与内部执行配置，不再在 `/api/meta` 中携带可能与实际路径冲突的“期望状态列表”；
- 测试解析 `docs/zh/showcase.md` 的演示场景表，要求场景 ID 集合与 `scenarios` 完全一致；
- 文档中的路径说明区分 `WaitingForExit` 与立即安装两条分支，并与场景实际执行方式（真实 SDK / 故障安装器）一致。

### 7. 生态优先级矩阵、当前状态与真实目录

**耦合链**：`docs/zh/kit.md` 优先级表、`showcase/app/integration.go` `ecosystemMatrix()`、`ecosystem/catalog.json`（surfaces/adapters）、`examples/csharp`。

**风险**：规划表与演示界面状态不一致；目录中适配器已升级/新增，应用仍显示“规划中”或反之；在线生态页被写成路线图。

**处理 / 不变量**：

- 在线 `docs/zh/ecosystem.md` 与 `docs/ecosystem.md` 只写实际存在的 surfaces/adapters，并链接目录文件；
- 规划表保留在仓库设计文档；其「生态 / 接入方式 / 优先级 / 当前状态」四列与 `ecosystemMatrix()` 完全一致，用测试解析 Markdown 表格强制校验；
- 测试读取 `ecosystem/catalog.json`：
  - Go/Wails 依赖 `go-sdk` surface 状态；
  - Python/Node.js 依赖对应 adapter 的 `verified` 状态；
  - C# 在无 adapter 时必须有 `examples/csharp` 才能保持“示例可用”；
  - Rust/Tauri/Electron/Qt/GPUI 若目录出现适配器，测试失败并迫使更新页面。
- `examples/csharp` 或目录变化与文档更新属于同一变更。

### 8. 仓库文档与在线文档互相链接

**耦合链**：在线页面中的 Markdown 链接 → MkDocs 严格构建；仓库文档中的相对链接 → GitHub 阅读。

**处理 / 不变量**：

- 在线页面不写指向被排除章节的 `.md` 相对链接；确需引用时使用 GitHub 绝对 URL，并在正文中标注为仓库文档；
- 仓库只读文档（`zh/kit.md`、`zh/showcase.md`、`zh/identity.md`、`documentation-split.md`）可互相相对链接，也可链接在线页面；它们不会进入站点构建；
- `docs/PROJECT.md` 维护仓库文档索引；在线 `docs/index.md`、`docs/zh/index.md` 只导航在线手册。

## 变更检查清单

修改文档、站点或交互演示时逐项确认：

1. **新增在线页面**：更新 `mkdocs.yml` nav 与 `exclude_docs` 的边界；更新 `assemble-site.py` 的必需路由与旧手册显式允许列表（如适用）；检查首页/Showcase 链接是否需要新增。
2. **新增仓库设计文档**：加入 `exclude_docs`；加入 `docs/PROJECT.md` 索引；不要接入在线 nav 或首页；用 GitHub 链接从在线页面引用（如确有必要）。
3. **修改状态机**：只改 `allowedTransitions` / `stateOrder` / 标题说明；更新 `docs/zh/kit.md` Mermaid 与状态表；运行 `go test ./showcase/app` 让跨文件校验通过。
4. **修改演示场景**：更新应用元数据与 `docs/zh/showcase.md` 场景表；运行场景一致性测试。
5. **修改生态目录**：同步 `docs/ecosystem.md`、`docs/zh/ecosystem.md`（当前状态）、`docs/zh/kit.md` 与 `showcase/app/integration.go`（规划/状态标签）；运行 `go test ./showcase/app` 与 `go run ./cmd/wml-lab --suite ecosystem`。
6. **修改证据场景/结果**：运行 `go run ./cmd/wml-showcase` 更新 `results.json`；确认 `/showcase/` 渲染逻辑仍只展示真实证据。
7. **验证命令**：
   ```bash
   go test ./showcase/app -count=1
   go test -race ./showcase/app -count=1
   go run ./cmd/wml-showcase --no-write
   python3 -m py_compile scripts/assemble-site.py
   python3 -m unittest discover -s scripts -p 'test_assemble_site.py' -v
   mkdocs build --strict
   ```
   部署流水线还会运行 `scripts/assemble-site.py`，其内置检查覆盖必需路由、排除页缺失、搜索索引、旧手册导航/链接和首页/Showcase 内部链接。
