---
hide:
  - navigation
  - toc
  - footer
  - edit
  - view
title: WML Update 中文
---

<div class="launch" markdown>
<div class="pitch" markdown>

# 把更新接入应用，<br>把控制权留给你。

WML Update 负责检查、校验和安装新版本。何时更新、如何提示、是否重启，都由你的应用决定。

[快速接入 :material-arrow-right:](start.md){ .md-button .md-button--primary }
[其他语言](start.md#cli){ .md-button }

:material-microsoft-windows: Windows &emsp; :material-apple: macOS &emsp; :material-linux: Linux

</div>
<div class="console" markdown>

=== "Go SDK"

    ```go
    u, err := wmlupdate.New(wmlupdate.Options{
        ConfigPath: "updater.json",
        CurrentVersion: appVersion,
    })
    if err != nil { return err }
    defer u.Close()

    update, err := u.Check(ctx)
    if err != nil || !update.Available {
        return err
    }
    opts := wmlupdate.ApplyOptions{}
    _, err = u.Apply(ctx, update, opts)
    return err
    ```

=== "CLI"

    ```bash
    wml-update --config updater.json --json check

    wml-update --config updater.json --json update
    ```

=== "updater.json"

    ```json
    {
      "schema_version": 1,
      "app_id": "com.example.myapp",
      "current_version": "1.0.0",
      "source": {
        "type": "static",
        "manifest_url": "https://example.org/manifest.json"
      },
      "install": {
        "type": "directory",
        "path": "/opt/myapp"
      }
    }
    ```

</div>
</div>

<div class="install-line" markdown>

```bash
go get github.com/yxxbc/wmlUpdate@v1.3.0
```

</div>

<div class="route" markdown>

- :material-radar: **检查版本**

    从 [GitHub Releases](../github-releases.md) 或 [静态源](../self-hosting.md) 选择适合当前平台的版本和文件。

- :material-shield-check-outline: **校验文件**

    安装前核对检查时记录的 SHA-256，并按配置[验证签名](../release-signing.md)。

- :material-layers-triple-outline: **安装与恢复**

    先暂存，再替换文件或目录，保留[备份和恢复记录](../architecture.md)。Windows 可等到退出后再安装。

</div>

<div class="ownership-link" markdown>

## 通过包管理器分发？

查看哪些安装方式可以自动识别，以及如何让包管理器负责更新。

[查看包管理器支持列表 :material-arrow-right:](package-managers.md)

</div>

## 发布工具

```bash
wml-update keygen --out-dir keys
wml-update publish --spec publish.json --out public/stable --key keys/signing-key.pem
```

生成 `manifest.json`、`checksums.txt` 及两个文件各自的 Ed25519 签名。参阅[自托管](../self-hosting.md)和 [GitHub Releases](../github-releases.md)（英文）。

## Powered by WML Update

[![Powered by WML Update](https://wml.yxxbc.bid/badge/powered-by.svg)](https://wml.yxxbc.bid/)

可将下方 Markdown 复制到项目 README 中。徽章地址不随版本变化。

```markdown
[![Powered by WML Update](https://wml.yxxbc.bid/badge/powered-by.svg)](https://wml.yxxbc.bid/)
```
