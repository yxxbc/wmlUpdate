# 接入生态

WML Update 只有一个更新引擎，但提供多种稳定的接入方式。本页列出公开接入面、通过真实 CLI 一致性测试的官方适配器，以及可供工具读取的机器可读目录。

目录文件：[`ecosystem/catalog.json`](https://github.com/yxxbc/wmlUpdate/blob/main/ecosystem/catalog.json)。

## 接入面

| 接入面 | 适用场景 | 协议 | 文档 |
| --- | --- | --- | --- |
| **Go SDK**（`go-sdk`） | Go 应用 | 进程内库 | [Go SDK（英文）](../sdk.md) |
| **Sidecar NDJSON**（`ndjson`） | Python、Node.js、Rust、Java、Ruby、Deno、Perl、Swift、C#、PHP、Shell 等 | `wml-update --json` 参数数组 + 行分隔 JSON | [接入指南（英文）](../integration.md) |
| **本机 HTTP API**（`http-api`） | 常驻桌面壳、多窗口、SSE 进度 | 带令牌的 `serve` 进程 | [接入指南（英文）](../integration.md) |
| **可移植交接**（`handoff`） | 迁移到其他更新器或迁回 | 版本化 JSON 导出 | [迁移指南](../migration.md) |
| **发布 CLI**（`release-tooling`） | 发布清单、归档与签名 | `keygen`、`publish`、`verify` | [自托管（英文）](../self-hosting.md) |

所有接入面共用同一引擎、同一组稳定错误码和“检查快照”语义。`Check` 只读，`Apply` 只安装检查时选中的版本。不会引入常驻服务、全局调度器或替宿主重启进程。

## 官方适配器

适配器只是公开 sidecar 协议之上的零依赖薄封装：管理子进程、解析事件、提供带类型的错误，并避免把令牌写入日志。

| 适配器 | 语言 | 接入面 | 包路径 | 最低版本 |
| --- | --- | --- | --- | --- |
| Python | Python | `ndjson`、`http-api` | [`ecosystem/python/wml_update`](https://github.com/yxxbc/wmlUpdate/blob/main/ecosystem/python/wml_update/__init__.py) | Python 3.9+ |
| Node.js | JavaScript（ESM） | `ndjson`、`http-api` | [`ecosystem/node/wml-update.mjs`](https://github.com/yxxbc/wmlUpdate/blob/main/ecosystem/node/wml-update.mjs) | Node.js 18+ |
| Rust | Rust | `ndjson` | [`ecosystem/rust/src/lib.rs`](https://github.com/yxxbc/wmlUpdate/blob/main/ecosystem/rust/src/lib.rs) | Rust 1.70+ |
| Ruby | Ruby | `ndjson`、`http-api` | [`ecosystem/ruby/wml_update.rb`](https://github.com/yxxbc/wmlUpdate/blob/main/ecosystem/ruby/wml_update.rb) | Ruby 3.0+ |
| Java | Java | `ndjson` | [`ecosystem/java/WmlUpdate.java`](https://github.com/yxxbc/wmlUpdate/blob/main/ecosystem/java/WmlUpdate.java) | Java 17+ |
| Deno | TypeScript/JavaScript | `ndjson`、`http-api` | [`ecosystem/deno/wml_update.mjs`](https://github.com/yxxbc/wmlUpdate/blob/main/ecosystem/deno/wml_update.mjs) | Deno 2.0+ |
| Perl | Perl | `ndjson` | [`ecosystem/perl/WmlUpdate.pm`](https://github.com/yxxbc/wmlUpdate/blob/main/ecosystem/perl/WmlUpdate.pm) | Perl 5.20+（核心模块） |
| Swift | Swift | `ndjson` | [`ecosystem/swift/WmlUpdate.swift`](https://github.com/yxxbc/wmlUpdate/blob/main/ecosystem/swift/WmlUpdate.swift) | Swift 5.9+ |
| C# | C# | `ndjson` | [`ecosystem/csharp/WmlUpdate.cs`](https://github.com/yxxbc/wmlUpdate/blob/main/ecosystem/csharp/WmlUpdate.cs) | .NET 8+ |
| PHP | PHP | `ndjson` | [`ecosystem/php/WmlUpdate.php`](https://github.com/yxxbc/wmlUpdate/blob/main/ecosystem/php/WmlUpdate.php) | PHP 8.1+ |

Rust、Java、Perl、Swift、C# 与 PHP 目前以零第三方依赖封装 NDJSON 协议，HTTP/SSE 客户端仍在规划中；Python、Node.js、Ruby 与 Deno 同时提供 NDJSON 与本机 HTTP/SSE 客户端。

### Python 示例

```python
from wml_update import Server, WmlUpdateError, run

check = run("/path/to/wml-update", "updater.json", "check", current_version="1.0.0")
if check.status == "update_available":
    update = run("/path/to/wml-update", "updater.json", "update", current_version="1.0.0")
    print(update.result["current_version"])
```

`run()` 支持 `timeout`、以 `threading.Event` 传入 `cancel`，以及 `on_event` 回调；失败时抛出带 `.code`、`.exit_code`、`.events` 的 `WmlUpdateError`。`Server.start()` 可托管 `serve` 进程并调用检查、作业、SSE 与回滚接口。

### Node.js 示例

```js
import { ApiServer, WmlUpdateError, runUpdate } from "./ecosystem/node/wml-update.mjs";

const check = await runUpdate({
  binary: "/path/to/wml-update",
  config: "updater.json",
  command: "check",
  currentVersion: "1.0.0",
});
```

`runUpdate()` 支持 `timeoutMs`、`AbortSignal` 的 `signal` 和 `onEvent`；`ApiServer.start({ binary, config })` 启动 `serve` 并提供作业与 SSE 辅助方法。

## 验证生态

实验室的 `ecosystem` 套件会校验目录结构并运行所有官方适配器对真实 CLI 的一致性测试：

```bash
go run ./cmd/wml-lab --suite ecosystem
```

也可以单独运行适配器测试（先构建 CLI 或设置 `WML_UPDATE_BIN`）：

```bash
go build -o /tmp/wml-update ./cmd/wml-update
WML_UPDATE_BIN=/tmp/wml-update python3 -m unittest discover -s ecosystem/python -q
WML_UPDATE_BIN=/tmp/wml-update node ecosystem/node/test.mjs
WML_UPDATE_BIN=/tmp/wml-update cargo test --locked --manifest-path ecosystem/rust/Cargo.toml
WML_UPDATE_BIN=/tmp/wml-update ruby ecosystem/ruby/test_wml_update.rb
mkdir -p /tmp/wml-java && javac -d /tmp/wml-java ecosystem/java/WmlUpdate.java ecosystem/java/WmlUpdateTest.java \
  && WML_UPDATE_BIN=/tmp/wml-update java -cp /tmp/wml-java WmlUpdateTest
WML_UPDATE_BIN=/tmp/wml-update deno run --allow-run --allow-read --allow-write --allow-env --allow-net ecosystem/deno/test.mjs
WML_UPDATE_BIN=/tmp/wml-update perl ecosystem/perl/test_wml_update.pl
swiftc -swift-version 5 ecosystem/swift/WmlUpdate.swift ecosystem/swift/WmlUpdateTest.swift -o /tmp/wml-swift-test \
  && WML_UPDATE_BIN=/tmp/wml-update /tmp/wml-swift-test
WML_UPDATE_BIN=/tmp/wml-update dotnet run --project ecosystem/csharp/WmlUpdateTest.csproj -c Release
WML_UPDATE_BIN=/tmp/wml-update php ecosystem/php/test_wml_update.php
```

若本机没有对应工具链，适配器场景会标记为跳过。

## 目录格式与贡献

`ecosystem/catalog.json` 使用 `schema_version: 1`，包含：

- `surfaces`：共享接入面（`id`、`name`、`kind`、`status`、`languages`、`docs`、`entrypoint`、`examples`）；
- `adapters`：官方维护的适配器（`id`、`language`、`surfaces`、`status`、`package`、`tests`、`runner`、`minimum`、`description`）；
- `community`：使用公开接入面的第三方 SDK 或宿主。

状态允许值为 `stable`、`official`、`verified`、`experimental`、`planned`。

新增接入时：只使用公开接入面，不读取 WML 私有状态、不跨进程复用 `Update` 快照、不把凭据写入 URL；提供可用单条命令运行的真实 CLI 测试；更新目录后执行 `go run ./cmd/wml-lab --suite ecosystem`。社区条目仅作索引，不代表背书，采用前请自行核对许可证、维护状态与安全实践。

## 兼容性

目录中的 `version_line` 表示当前描述的发布线（`v1.4.0`）。适配器依赖文档化的 NDJSON 与 HTTP 契约；生产环境请将适配器版本与 `wml-update` 二进制一起固定。
