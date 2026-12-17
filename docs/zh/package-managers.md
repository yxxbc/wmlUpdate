# 包管理器兼容性

**从 v1.4.0 起支持。** 任何包管理器都能通过显式配置接管更新，包括开发者自建的分发工具。WML Update 本身不会代为执行升级命令，也不会请求提权；如果配置并启用了[包管理器适配器](adapters.md)且匹配检测到的归属，WML 会把范围受限的更新交给适配器，而不是覆盖安装文件。

[筛选包管理器](#lookup) · [自定义检测器](#custom-managers)

## 选择更新策略

| 分发方式 | `install.update_policy` | 行为 |
| --- | --- | --- |
| 独立下载 | `self`（默认） | 保留内置更新 |
| 已知包管理器 | `managed` | 允许检查和显式下载，禁止安装 |
| 多种渠道共用构建 | `auto` | 识别出管理器时阻止修改，未识别时允许 |
| 不使用更新功能 | `disabled` | 禁止检查、下载和修改 |

在本地配置中声明归属，例如：

```json
{
  "install": {
    "type": "file",
    "path": "/usr/bin/myapp",
    "update_policy": "managed",
    "manager": "APT"
  }
}
```

`manager` 是显示名称或稳定管理器 ID，不是命令。已知归属时优先用 `managed`：目录中的文件可能有包归属，而目录本身没有。

如果配置了 `manager_adapters` 且启用的适配器匹配该归属，`managed` 与 `auto` 会把检查和更新路由给适配器（失败时不会回退到 WML 覆盖安装）；没有匹配适配器时，下表行为保持不变。详见[包管理器适配器](adapters.md)。

## 如何阅读支持表 { #lookup }

- **数据库**：查询目标在本机包数据库中的归属。
- **路径或标记**：依据常见目录或本地标记推断，不代表已认证来源。
- **显式配置**：使用 `managed` 或 Go 自定义检测器，不自动判断。

`auto` 检查安装目标，在本机还会检查可解析的符号链接目标。非标准路径可能漏判，独立安装也可能因路径相同而误判。归属在执行安装前检测，不在 `Check` 时检测。

## Linux

| 管理器或生态 | 检测方式 | 判断依据 |
| --- | --- | --- |
| APT, aptitude, dpkg, nala | 数据库 | `/usr/bin/dpkg-query -S` → dpkg |
| DNF, YUM, Zypper, RPM, rpm-ostree 已登记到 RPM 的包 | 数据库 | `/usr/bin/rpm -qf` → RPM |
| pacman, yay, paru, Pamac (ALPM packages) | 数据库 | `/usr/bin/pacman -Qo` → pacman |
| Alpine apk | 数据库 | `/sbin/apk info --who-owns` |
| Void XBPS | 数据库 | `/usr/bin/xbps-query -o` |
| Snap | 路径或标记 | `/snap/`, `/var/lib/snapd/snap/` |
| Flatpak | 路径或标记 | `/var/lib/flatpak/app/`, `…/.local/share/flatpak/app/` |
| Nix, Guix | 路径或标记 | `/nix/store/`, `/gnu/store/` |
| Homebrew / Linuxbrew | 路径或标记 | Cellar, Caskroom 或 `/home/linuxbrew/.linuxbrew/` |
| Termux | 路径或标记 | `/data/data/com.termux/files/usr/` |
| Portage, Paludis, Slackware pkgtools, opkg, Entware, Solus eopkg, Clear Linux swupd, AppImage managers, 自定义 OSTree 部署 | 显式配置 | 无专用检测器 |

仅在本机 Linux 的自动模式下，路径未命中时按表中顺序查询。查询共用 15 秒超时，调用方指定更短时限时以调用方为准，不调用 shell、不搜索用户 PATH、不查远程索引。退出码 0 且有输出表示命中；工具缺失、退出码 1 或成功但无输出视为未命中。其他执行错误和超时阻止操作。包含通配符的路径跳过查询。Flatpak 的 `/app` 等沙箱路径请显式声明。前端工具按底层数据库报告。

## macOS

| 管理器或生态 | 检测方式 | 判断依据 |
| --- | --- | --- |
| Homebrew 软件包及 Cask | 路径或标记 | `/Cellar/` 或 `/Caskroom/` 路径片段 |
| MacPorts | 路径或标记 | `/opt/local/` |
| Fink | 路径或标记 | `/opt/sw/` 或 `/sw/` |
| Nix | 路径或标记 | `/nix/store/` |
| Mac App Store / mas | 路径或标记 | 常规文件 `Contents/_MASReceipt/receipt`（应用包内） |
| Installer PKG, Munki, Jamf, Kandji, MacUpdater, 复制安装的 Homebrew Cask | 显式配置 | 仅凭 `/Applications` 无法判断 |


## Windows

| 管理器或生态 | 检测方式 | 判断依据 |
| --- | --- | --- |
| WinGet 便携包 | 路径或标记 | `/WinGet/Packages/` |
| Microsoft Store / MSIX | 路径或标记 | `/Program Files/WindowsApps/` |
| Scoop | 路径或标记 | `/scoop/apps/` |
| Chocolatey | 路径或标记 | `/chocolatey/lib/` |
| MSYS2 | 路径或标记 | `/msys64/` 或 `/msys32/` |
| Cygwin | 路径或标记 | `/cygwin64/` 或 `/cygwin/` |
| MSI, EXE installers, Ninite, Intune, Configuration Manager, PDQ Deploy, UniGetUI | 显式配置 | 可识别底层包路径时按路径判断，否则声明归属 |

路径匹配不区分大小写。WinGet 或 Chocolatey 可能调用外部安装程序，仅凭 `Program Files` 无法识别归属。

## 开发工具 { #developer-tools }

| 管理器或生态 | 检测方式 | 判断依据 |
| --- | --- | --- |
| Conda, Mamba, Micromamba | 路径或标记 | 上级目录包含 `conda-meta/history` |
| npm, pnpm, Yarn, Bun | 路径或标记 | `node_modules` 路径片段，统一报告为 Node.js package manager |
| Cargo | 路径或标记 | `.cargo/bin` |
| pipx, uv | 路径或标记 | `pipx/venvs`, `uv/tools` |
| asdf, mise, SDKMAN! | 路径或标记 | `.asdf/installs`, `mise/installs`, `.sdkman/candidates` |
| pip, Poetry, PDM, Go install, RubyGems, Bundler, Composer, NuGet, dotnet tools, vcpkg, Conan, Spack, pkgsrc, FreeBSD pkg | 显式配置 | 共享路径或自定义环境 |

仅判断目标及其上级目录。应用内捆绑依赖不会自动阻止整个应用更新。

## 自定义管理器 { #custom-managers }

在 JSON 中设置 `managed` 和任意管理器名称，或使用 `auto` 并在 Go 中接入自己的归属查询：

```go
opts.DetectManager = func(ctx context.Context, target string) (string, error) {
    owned, err := companyRegistry.Owns(ctx, target) // 由宿主实现
    if err != nil { return "", err }
    if owned { return "Company Store", nil }
    return "", nil
}
```

回调优先执行。空名称继续内置检测；错误阻止修改。未配置路径的外部安装或命令安装可能传入空路径。

## 处理被阻止的更新

- `package_managed`：使用 `errors.As` 获取 `*wmlupdate.ManagedError`，读取 `Manager` 并提示用户通过该管理器更新。
- `manager_detection`：查询失败，修复后重试。
- `updates_disabled`：隐藏更新操作。

这些限制涵盖立即安装、延迟安装、强制更新、回滚和标记已安装。变更策略不会撤销已经安排的辅助进程。显式下载不会转移安装管理权。
