# WML Update 使用手册

为桌面应用或命令行工具接入自动更新。WML Update 负责选择版本、校验文件和安装，应用负责检查时机、用户确认与重启。

## 第一步：接入应用

=== "Go SDK"

    安装模块，然后按[快速接入指南](start.md)创建更新器，检查版本并安装已确认的快照。

    ```sh
    go get github.com/yxxbc/wmlUpdate@v1.4.0
    ```

=== "其他语言"

    [下载命令行工具](https://github.com/yxxbc/wmlUpdate/releases)，通过 [JSON 事件](start.md#cli) 或[本地 HTTP 接口（英文）](../integration.md)集成。配置更新源后，先只检查，不安装：

    ```sh
    wml-update --config updater.json --json check
    ```

## 第二步：配置更新源

选择 [GitHub Releases](../github-releases.md) 或[自托管清单](../self-hosting.md)，在 [updater.json](start.md#updaterjson) 里指定应用 ID、当前版本、更新源和安装目录。

## 第三步：验证一次更新

用低于发布版本的应用发起检查，核对选中的版本与文件，在独立测试目录试装。正式接入前，确认用户拒绝、下载失败、退出和重启时的处理方式。

## 常用任务

- [WML Identity 设计草案](https://github.com/yxxbc/wmlUpdate/blob/main/docs/zh/identity.md)（仓库设计文档，仅文档）
- [接入生态](ecosystem.md)
- [查询包管理器兼容性](package-managers.md)
- [通过外部包管理器适配器路由更新](adapters.md)
- [迁移到其他更新器](../migration.md)
- [配置字段（英文）](../configuration.md)
- [安装安全（英文）](../security.md)
- [故障排查（英文）](../troubleshooting.md)

## 关于 WML

WML 最初取自 Windows、macOS、Linux 的首字母，如今是独立的开源软件品牌，专注于跨平台软件维护与更新工具；它不局限于这些平台，也不局限于 Go——WML Update 诞生于 Go，并通过 SDK、发布 CLI、Sidecar 与多语言适配器服务更广泛的宿主生态。WML Update 是目前的核心产品。
