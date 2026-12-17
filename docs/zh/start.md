# 快速接入

Go 程序优先使用 SDK。其他语言可调用 [CLI](#cli)，也可以通过本机 HTTP 接口订阅进度。三种方式都由应用决定何时检查、何时安装和是否重启。

## 安装 SDK

```sh
go get github.com/yxxbc/wmlUpdate@v1.3.0
```

## 准备 updater.json

以下配置面向独立分发的程序。请替换应用 ID、版本、清单地址和安装路径。安装目录应仅包含可替换的程序文件，不要指向主目录或存放用户数据的目录。

```json
{
  "schema_version": 1,
  "app_id": "com.example.myapp",
  "current_version": "1.0.0",
  "source": {
    "type": "static",
    "manifest_url": "https://updates.example.com/stable/manifest.json"
  },
  "install": {
    "type": "directory",
    "path": "/opt/myapp"
  }
}
```

正式发布前，请配置公钥并验证清单签名。通过系统商店或包管理器分发时，先阅读[包管理器支持列表](package-managers.md)，避免两套更新机制同时替换文件。

## Go

在项目中导入 `wmlupdate "github.com/yxxbc/wmlUpdate"`。将下方代码放在返回 `error` 的函数中，传入调用方的 `ctx`。

```go
u, err := wmlupdate.New(wmlupdate.Options{ConfigPath: "updater.json"})
if err != nil { return err }
defer u.Close()

update, err := u.Check(ctx)
if err != nil || !update.Available { return err }

// 此处可展示版本信息，等待用户同意。
_, err = u.Apply(ctx, update, wmlupdate.ApplyOptions{})
return err
```

`Check` 不修改应用目录。`Apply` 使用同一个实例检查得到的快照，不会静默改装其他版本。不要把快照序列化后传给另一个进程。Windows 上可使用 `ApplyOptions{Defer: true}`，安排安装后由宿主退出。

## CLI

从 [GitHub Releases](https://github.com/yxxbc/wmlUpdate/releases) 获取适合平台的命令行工具。下面是两个独立操作，第二个会重新检查版本。

```bash
wml-update --config updater.json --json check
wml-update --config updater.json --json update
```

从程序调用时使用参数数组，不要拼接 shell 命令。逐行解析标准输出的 JSON 事件，诊断信息从标准错误读取。

## 深入阅读

- 中文：[迁移到其他更新器](../migration.md) · [工程路线图](../roadmap.md)
- 英文：[Go SDK](../sdk.md) · [配置字段](../configuration.md) · [其他语言与 HTTP 接口](../integration.md)
- 英文：[发布签名](../release-signing.md) · [安全模型](../security.md) · [常见问题](../troubleshooting.md)
