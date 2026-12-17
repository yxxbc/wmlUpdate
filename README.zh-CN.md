<p align="center">
  <img src="assets/logo.png" width="120" alt="WML Update">
</p>

# WML Update

<p align="center">
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-Apache--2.0-blue.svg" alt="Apache-2.0"></a>
  <a href="https://wml.yxxbc.bid/"><img src="https://img.shields.io/badge/docs-online-0891b2.svg" alt="Docs"></a>
  <a href="https://pkg.go.dev/github.com/yxxbc/wmlUpdate"><img src="https://pkg.go.dev/badge/github.com/yxxbc/wmlUpdate.svg" alt="Go Reference"></a>
  <a href="https://github.com/yxxbc/wmlUpdate/releases/latest"><img src="https://img.shields.io/github/v/release/yxxbc/wmlUpdate?label=release" alt="Release"></a>
</p>

轻量的跨平台软件更新组件：提供原生 **Go SDK**、发版 CLI，以及供其他语言使用的可选 sidecar 与多语言适配器。

**WML** 最初取自 Windows、macOS、Linux 的首字母，如今是独立的开源软件品牌，专注于跨平台软件维护与更新工具；它不局限于这些平台，也不局限于 Go——**WML Update** 诞生于 Go，并通过 SDK、发布 CLI、Sidecar 与多语言适配器服务更广泛的宿主生态。**WML Update** 是目前的核心产品。

将它作为依赖嵌入，只向应用暴露两个操作：

```go
update, err := updater.Check(ctx)
if update.Available {
    result, err := updater.Apply(ctx, update, wmlupdate.ApplyOptions{})
}
```

没有守护进程、没有框架、没有全局注册、不要求应用架构。UI、生命周期和重启时机
始终由宿主应用掌握。

要换成自研更新器或其他库？从 `v1.3.0` 起可通过 `ExportHandoff` 或 `handoff`
[交接安装信息](docs/migration.md)，接收端不需要依赖 WML 或读取私有状态。

[English](README.md)

## 为什么做成库

更新器真正困难的是断点续传、篡改校验、三种文件系统模型、Windows 运行中文件、
回滚、崩溃恢复、签名和进度反馈。WML Update 把这些能力收在一个刻意很小的
Go API 后面：

```go
u, err := wmlupdate.New(wmlupdate.Options{
    ConfigPath:     "updater.json",
    CurrentVersion: appVersion,
})
if err != nil { return err }
defer u.Close()

update, err := u.Check(ctx)
if err != nil || !update.Available { return err }

result, err := u.Apply(ctx, update, wmlupdate.ApplyOptions{})
```

`Check` 只读；`Apply` 安装刚才检查到的确切版本，下载并校验后再落盘。进度通过可选
回调提供，最终结果是返回值。同一引擎还提供：

- **发版 CLI**：打包、签名、清单与校验文件；
- **可选 sidecar CLI + NDJSON + HTTP API**：给无法直接导入 Go 库的语言使用。

## 特性

- **Go 库**：公开 API 只有 `Check` 和 `Apply`。
- **低侵入**：无守护进程、无服务、无 UI 框架、无事件循环绑定。
- **Windows / macOS / Linux**，`amd64` / `arm64`；可选 sidecar 为单个 CGO-free 二进制。
- **GitHub Releases 或自托管静态清单**两种更新源，支持有序**多源链**、并发选新、
  带健康评分的自适应镜像池与同版本/同 SHA-256 的镜像故障切换。
- **所有安装包强制 SHA-256**，可选 **Ed25519 分离签名**、HTTPS 与域名白名单。
- **目录/单文件事务化安装**，保留备份、崩溃恢复和回滚数据。
- **安全解压**：路径穿越、符号链接逃逸、硬链接、特殊文件、条目/膨胀限制。
- **断点续传**、有界重试、大文件并行 Range 下载、停滞检测与显式代理配置。
- **Windows 延迟应用**：应用仍在运行时也可替换；可选 macOS 签名连续性、隔离清理与 ad-hoc 签名。
- **发版工具**：归档、哈希、签名、清单和校验文件生成。
- **可选外部包管理器适配器（WUAP v1）**：将 `managed`/`auto` 安装路由给本机适配器，使用受限的检查计划，失败时不会回退到 WML 覆盖安装（[包管理器适配器指南](docs/zh/adapters.md)）。
- **接入生态**：Python、Node.js、Rust、Ruby、Java、Deno、Perl、Swift、C#、PHP 零依赖适配器与机器可读目录（[生态文档](docs/zh/ecosystem.md)）；WML Update 诞生于 Go，但更新引擎不绑定 Go，可持续扩展更多宿主语言。
- **可复现案例**：[WML Showcase](https://wml.yxxbc.bid/showcase/)，`go run ./cmd/wml-showcase` 运行真实宿主与签名源并记录证据；交互演示应用 `go run ./showcase/app`（[WML Kit 设计](docs/zh/kit.md) · [Showcase 演示](docs/zh/showcase.md)）。
- **稳定性实验室**：真实子进程中断矩阵、网络故障注入、并发写入与长循环，`go run ./cmd/wml-lab --quick`（[说明](docs/stability-lab.md)）。
- **WML Identity（设计草案）**：[单设备优先的身份与恢复设计](docs/zh/identity.md)，目前仅为文档，不是 WML Update 的运行依赖。

## 平台范围

官方 Release 二进制面向 **Windows、macOS、Linux** 的 `amd64` / `arm64`：

| 后缀 | 含义 |
| --- | --- |
| `.tar.gz`、`.zip` | CLI 二进制归档 |
| `.deb`、`.rpm` | Linux 发行版安装包 |
| `.apk` | **Alpine Linux** 包，不是 Android APK |

不支持 iOS、iPadOS、Android、鸿蒙应用安装。这个 SDK 面向 Go 桌面端/服务端应用，
不处理移动商店或移动端安装模型。

自动发现可选择有序回退（`chain`），也可并发检查多个源选取最高适用版本（`newest`）。
若部分源失败且没有可用新版，后者返回 `source_incomplete`，不会误报已是最新。
详见[配置参考](docs/configuration.md)。

## 安装

```bash
go get github.com/yxxbc/wmlUpdate@v1.4.0
```

```go
import wmlupdate "github.com/yxxbc/wmlUpdate"
```

[下载最新稳定 CLI](https://github.com/yxxbc/wmlUpdate/releases/latest)，或从源码安装：

```bash
go install github.com/yxxbc/wmlUpdate/cmd/wml-update@latest
```

Release 的 `checksums.txt` 使用项目 Ed25519 密钥签名，可用
`signing/release-signing-key.pub.pem` 验证；详见
[signing/README.md](signing/README.md)。

## 配置

库支持完整 `updater.json`，也支持纯 Go 的 `wmlupdate.Config`。最小 GitHub 配置：

```json
{
  "schema_version": 1,
  "app_id": "com.example.myapp",
  "channel": "stable",
  "source": {
    "type": "github",
    "owner": "acme",
    "repo": "myapp",
    "tag_prefix": "v",
    "token_env": "GITHUB_TOKEN"
  },
  "asset_rules": [
    {"os": "darwin", "arch": "arm64", "match": "myapp-{version}-macos-arm64.zip", "format": "zip"},
    {"os": "windows", "arch": "amd64", "match": "myapp-{version}-windows-amd64.zip", "format": "zip"},
    {"os": "linux", "arch": "amd64", "match": "myapp-{version}-linux-amd64.tar.gz", "format": "tar.gz"}
  ],
  "install": {
    "type": "directory",
    "paths": {
      "darwin": "/Applications/MyApp.app",
      "windows": "C:\\Program Files\\MyApp",
      "linux": "/opt/myapp"
    },
    "preserve": ["data/**", "config/**"]
  }
}
```

或用 Go 直接配置：

```go
u, err := wmlupdate.New(wmlupdate.Options{
    CurrentVersion: appVersion,
    Config: &wmlupdate.Config{
        AppID: "com.example.myapp",
        Source: wmlupdate.SourceConfig{
            Type: wmlupdate.SourceGitHub, Owner: "acme", Repo: "myapp",
        },
        Install: wmlupdate.InstallConfig{
            Type: wmlupdate.InstallDirectory, Path: "/opt/myapp",
        },
    },
})
```

详见 [SDK 指南](docs/sdk.md) 和 [配置参考](docs/configuration.md)。

## 在 Go 中集成

```go
u, err := wmlupdate.New(wmlupdate.Options{
    ConfigPath:     "updater.json",
    CurrentVersion: appVersion,
    Events: func(e wmlupdate.Event) {
        if e.Type == wmlupdate.EventProgress {
            reportProgress(e.Percent)
        }
    },
})
if err != nil { return err }
defer u.Close()

update, err := u.Check(ctx)
if err != nil { return err }
if !update.Available {
    return nil
}

result, err := u.Apply(ctx, update, wmlupdate.ApplyOptions{})
if err != nil { return err }
log.Printf("updated %s -> %s", result.PreviousVersion, result.Version)
```

Windows 下目标正在运行时：

```go
result, err := u.Apply(ctx, update, wmlupdate.ApplyOptions{
    Defer:    true,
    WaitPIDs: []int{os.Getpid()},
})
// StatusApplyScheduled：应用退出后由独立 helper 完成替换。
```

库不会调用 `os.Exit`，也不会擅自重启进程；这始终是应用自己的决定。

## 打包发版

CLI 包含发版工作流，可发布到 GitHub Releases 或任意静态站点：

```bash
wml-update keygen --out-dir keys
wml-update publish --spec publish.json --out public/stable --key keys/signing-key.pem
```

`publish.json`：

```json
{
  "app_id": "com.example.myapp",
  "version": "1.3.0",
  "channel": "stable",
  "notes": "修复与改进",
  "assets": [
    {"dir": "dist/app-linux", "url": "myapp-1.3.0-linux-amd64.tar.gz", "os": "linux", "arch": "amd64", "format": "tar.gz"},
    {"dir": "dist/app-windows", "url": "myapp-1.3.0-windows-amd64.zip", "os": "windows", "arch": "amd64", "format": "zip"}
  ]
}
```

输出 `manifest.json`、`manifest.json.sig`、`checksums.txt` 和
`checksums.txt.sig`。先上传安装包，最后上传清单。详见
[自托管](docs/self-hosting.md) 与 [GitHub Releases](docs/github-releases.md)。

## 其他语言

Go 库无法被 Python、Node.js、Java、C# 直接导入。这些应用使用可选 sidecar：

```bash
wml-update --config updater.json --json update --current-version 1.0.0
```

stdout 每行一个 JSON 对象，stderr 用于诊断。同一引擎也可通过以下命令提供
带 token 的本机 HTTP API（异步任务与 SSE）：

```bash
wml-update --config updater.json serve --json
```

详见 [集成文档](docs/integration.md)、[接入 cookbook](docs/cookbook.md) 与 [示例索引](examples/README.md)，以及
[Python](examples/python)、[Node.js](examples/node)、[C#](examples/csharp)、
[Shell](examples/shell)、[Go SDK](examples/go)、[CLI Go](examples/go-cli) 示例。

## CLI 命令

对 Go 应用来说 CLI 是可选的，它包含发版工具与 sidecar 适配器。

| 命令 | 作用 |
| --- | --- |
| `publish` | 生成自托管清单、校验文件和签名 |
| `keygen` / `sign` / `verify` | Ed25519 发版签名工具 |
| `check` / `update` | sidecar 检查与应用；`--json` 输出 NDJSON |
| `update --defer --wait-pid <pid>` | 目标运行中时延迟应用 |
| `fetch --output app.zip` | 仅下载并校验 |
| `rollback` / `status` / `doctor` | 运维恢复与诊断 |
| `serve` | 本机 HTTP 集成 API |

## 安全默认值

- 没有 SHA-256 的下载会被拒绝；GitHub API digest 或 `checksums.txt` 提供哈希。
- 配置 `security.public_key_file` 后，自托管清单必须带有效签名，GitHub 校验文件
  必须带有效签名。
- 强制 HTTPS；明文 HTTP 只允许回环地址，或显式开启
  `security.allow_insecure_http`。
- 重定向会重新检查协议、域名白名单和跳转次数。
- 解压拒绝绝对路径、路径穿越、逃逸符号链接、硬链接、设备文件和超限膨胀。
- 目录安装采用暂存 + 事务交换；保留上一版本用于回滚，中断后由日志自动恢复。
- HTTP 适配器必须携带 token，默认只监听回环地址。

请阅读 [安全模型](docs/security.md)。目录安装会管理整个目标目录：新版本中不存在、
且未被 `install.preserve` 匹配的文件会被删除。请指向应用自管目录，不要指向用户主目录。

## 支持项目

### Powered by WML Update

如果你的项目使用了 WML Update，可以把这枚徽章放进 README，展示完全自愿。

[![Powered by WML Update](https://wml.yxxbc.bid/badge/powered-by.svg)](https://wml.yxxbc.bid/)

```markdown
[![Powered by WML Update](https://wml.yxxbc.bid/badge/powered-by.svg)](https://wml.yxxbc.bid/)
```

### 赞助

如果 WML Update 为你节省了时间，可以在
[爱发电](https://afdian.com/a/xynrin) 支持项目持续维护。

## 社区

- [LINUX DO](https://linux.do)

## 文档

[官网](https://wml.yxxbc.bid/) · [稳定版手册](https://wml.yxxbc.bid/latest/zh/) · [开发版手册](https://wml.yxxbc.bid/dev/zh/)

- [快速接入](https://wml.yxxbc.bid/latest/zh/start/) · [Go API](https://pkg.go.dev/github.com/yxxbc/wmlUpdate) · [其他语言](https://wml.yxxbc.bid/latest/integration/)
- [配置参考](https://wml.yxxbc.bid/latest/configuration/) · [GitHub Releases](https://wml.yxxbc.bid/latest/github-releases/) · [自托管更新](https://wml.yxxbc.bid/latest/self-hosting/)
- [包管理器支持列表与检测方式（v1.4.0）](https://wml.yxxbc.bid/latest/zh/package-managers/)

### 项目工程文档

[贡献者索引](docs/PROJECT.md) · [架构](docs/architecture.md) · [测试矩阵](docs/testing.md) · [工程路线图](docs/roadmap.md)

## 开发

需要 Go 1.26+。

```bash
make test
make check
make build
```

## 许可证

采用 [Apache License 2.0](LICENSE) 授权，署名信息见 [NOTICE](NOTICE)。
WML Update 名称与 logo 为项目标识；Apache-2.0 不授予商标权，也不允许暗示官方背书。
