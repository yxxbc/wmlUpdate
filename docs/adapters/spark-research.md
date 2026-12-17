# WUAP Phase 4 研究：Spark Store / APTSS / APM 真实源码接口取证

> **仓库专用设计/维护文档**：不发布到在线手册、不进入搜索索引、不随 mike 版本归档。
> 在线协议说明见 [Package manager adapters](../adapters.md) 与 [ADR 0008](../adr/0008-package-manager-adapter-protocol.md)。

研究时间：2026-12-17；环境：darwin/arm64，静态取证阶段**未在 Linux 上运行安装/更新，未访问线上仓库**。
研究阶段源码克隆在仓库外临时目录，未纳入版本控制；复核时按上表 clone 并 checkout 对应 commit。
研究阶段未修改 WML 源码；随后基于本报告实现了参考适配器并完成一次真机升级/回滚验证，见 §6。

## 0. 源码快照（非常重要：Spark Store 当前实现已迁移到 Electron）

| 项目 | 仓库 / 分支 | commit | 日期 | 研究时目录（仓库外） |
|---|---|---|---|---|
| Spark Store（当前，5.3.9） | `https://github.com/spark-store-project/spark-store.git` / `Erotica` | `73855274fb19cf6dbd5d19b050e7c494f91e01ae` | 2026-12-12 | `spark-research/spark-store-erotica/`（detached worktree） |
| Spark Store（旧 Qt 实现，仅历史参考） | 同仓库 / 默认分支 `dev` | `fc2ae7644ae00014e2b8e1db2233ae4dc448bb08` | 2026-03-29 | `spark-research/spark-store/` |
| APTSS（5.0.1-5） | `https://github.com/GXDE-OS/aptss.git` / `master` | `83b05914af4777131d80d35a24fd9fb84dbe3a04` | 2026-12-12 | `spark-research/aptss/` |
| APM（amber-pm，2.x） | `https://github.com/spark-store-project/amber-pm.git` / `master` | `55227925a1fdf4be1be6cbd535248d848781549f` | 2026-12-16 | `spark-research/amber-pm/` |

补充事实：
- 仓库默认分支 `dev` 仍是旧 Qt 代码；`Erotica`（5.3.9）已改为 Electron + Vue，删除旧 `spark-update-tool/`，更新中心由 TypeScript 原生编排。做接口研究应以 `Erotica` 为准；旧 Qt 代码仅用于解释历史行为和找出已规避的缺陷。
- `Erotica` 自带的 `tool/aptss` 与 `GXDE-OS/aptss` 的 `bin/aptss` 逐字一致（170 行）；但 `Erotica/tool/ssinstall` 比 `GXDE-OS/aptss` 里的 `ssinstall` 新（见 §2.2 的 `/var/lib/ssinstall` 副本与 TOCTOU 处理）。
- `openkylin/aptss` 是独立 fork（ls-remote `0f6dd225...`），本次未展开；研究以 Spark Store README 指向的 `GXDE-OS/aptss` 为准。
- `Erotica` 的 `debian/changelog` 自述已同步 aptss 5.0.1-5 与相关 ssinstall 改动（`debian/changelog:37-40,60`，行号见目录内文件）。

---

## 1. 结论速览（按计划 §5 的清单）

| 维度 | Spark Store 5.3.9（当前） | APTSS 5.0.1-5 | APM（amber-pm 2.x） |
|---|---|---|---|
| 可更新列表 | `apt ... list --upgradable`（Spark 源）+ `apm list --upgradable`；文本解析，LANGUAGE=en_US | 包装 apt：`aptss list --upgradable` 等价 apt 输出；更新仅 Spark 源用 `ssupdate`；安装委托 `ss-apt-fast` | `apm list --upgradable`，apt 风格单行；只读命令不要求 root |
| 包查询/元数据 | `apt download <pkg> --print-uris`（带 SHA512）与 `apm download <pkg> --print-uris`（**无 SHA512**）；再解析 `'url' path size` | 同上（apt 侧）；`aptss show/policy/list` 走 apt | `apm list/show/search/policy/download --print-uris`；`show` 输出 Packages stanza |
| 包 ID | Debian 包名；Spark 前端包名白名单 `/^[a-zA-Z0-9._+-]+$/` | Debian 包名（可带 `:arch`，shell-caller 额外允许 `:`） | Debian 包名（支持通配符 `* ? []`，建议引用） |
| 版本格式/比较 | Debian 版本；用 `dpkg --compare-versions`，失败时用 JS 实现的 Debian 版本比较回退 | 完全交给 apt/dpkg | Debian 版本；`apm_vercmp` 纯 awk 重实现 dpkg 比较 |
| 依赖解析 | 委托 apt（经 aptss / ssinstall） | 委托 `apt-get`（`ss-apt-fast` 最终执行 `$_APTMGR "$@"`），默认 apt 依赖策略 | 原生解析 Depends/Pre-Depends/Provides/Conflicts/Breaks/Replaces/Recommends；支持版本约束/替代依赖 |
| 事务/回滚 | Spark 自身无回滚；apt/dpkg 包管理语义；`ssinstall` 失败只报错 | 无应用层回滚；`dpkg -i` 失败后退 `aptss install -yfq`；apt 可能留下半配置状态 | **有真实事务**：staging → 路径/空间预检 → `.txn.*` 备份 → 应用 → 提交；整批 `.batch.*` 可回滚；崩溃后 `apm_txn_recover` 自动回滚 |
| 提权模型 | UI 通过 `pkexec /opt/spark-store/extras/shell-caller.sh ...`；`shell-caller` 只放行受限 `apm` / `aptss` / `ssinstall` 子命令；polkit 规则为 `allow_any=yes`（免密，见风险） | `aptss` 脚本非 root 只提示但仍运行；`ss-apt-fast` 对 install/upgrade 类命令尝试 `exec sudo`；`ssinstall` 强制 root；升级脚本用 `pkexec` | 写命令 `apm_require_root`（`id -u` 必须 0，直接失败）；无内置 pkexec/DBus 接口；Spark 通过自身 `shell-caller` 以 root 调 `apm`；APM 卸载器有单独 polkit 规则（`allow_any=yes`） |
| 进度/状态 | aria2c 输出解析百分比；`ssinstall` 文本输出 + 失败标记；无 JSON 状态接口 | 下载进度支持结构化 `#APM_PROGRESS {...}`（`APTSS_PROGRESS_FORMAT=json`），字段见 §2.2；安装阶段无结构化进度 | 仅 TTY 人读进度条（stderr），`APM_NO_PROGRESS=1` 关闭；无 JSON/机器接口；历史记录 `apm log` |
| 取消 | 下载：kill aria2c；当前 Electron 对正在运行的下载/安装发 SIGTERM，5s 后 SIGKILL；`installPackage` abort 直接 kill 子进程 | `ss-apt-fast` trap INT/TERM，下载返回 130/143/129 时取消安装；`ss-apt-fast-progress` 清理 aria2 RPC、退出 130；安装阶段无专门取消语义 | 安装事务 trap INT/TERM/HUP：清理并回滚，返回 130/143；下载子进程有 stall 超时；无外部取消 API，靠信号 |
| 并发 | 下载最多 5 个并发、安装串行（一次一个）；安装任务队列串行 | `flock` `/tmp/apt-fast.lock`（ACE 容器内为 `/tmp/apt-fast-in-container.lock`），最多等 180s，超时退出 1；仅 install/upgrade 分支创建锁 | 写操作对 `/var/lib/apm/.lock` 取 `flock` 排他锁；默认无限等待，`APM_LOCK_TIMEOUT=<秒>` 可限时；只读命令不拿锁；overlay 另有按挂载点锁 |
| 安装校验 | Spark 下载不校验 hash（依赖 `ssinstall`）；`ssinstall` 按仓库 `Packages` 中 SHA512 校验 | `ssinstall` 计算 sha512 后在 `Packages` 里 `grep -F`（**未绑定包名/stanza**，见风险）；校验前把 deb 复制到 root 专属目录 | 仓库 `InRelease`/`Release.gpg` 用 `gpgv` 验签；索引 SHA256；deb `Size`/`SHA256` 校验；`ssinstall` 严格校验并拒绝，`ssaudit` 校验失败仅警告继续 |
| 退出码/错误 | 子进程退出码；Spark 额外扫描中文/英文失败标记（`ssinstall` 存在退出 0 但放弃安装的历史问题） | 透传 apt/dpkg；`ssinstall` 失败打印 `OMG-IT-GOES-WRONG`；`ss-apt-fast-progress` 约定 0/1/2/130（2=调用方回退） | 0/1/130/143；`die` 通常 1；无稳定机器可读错误码表 |

### 对 WUAP Descriptor 的直接含义（建议，需协议 owner 定稿）
- **scoped_update**：按单包 ID 可以做到：aptss 侧 `aptss install <pkg> --only-upgrade`（Spark 5.3.9 当前改为“下载 deb → `ssinstall`”，不再直接走 `--only-upgrade`）；APM 侧 `apm upgrade <pkg>`（`apm_cmd_upgrade` 接受已安装包名/通配符）。但**两者写操作都需要 root/pkexec 提权**；只读查询可非 root。若适配器不能提供可用提权路径，`scoped_update` 应声明 `false`。
- **transaction/rollback**：APTSS 不能声明回滚；APM 仅可声明“自动失败回滚/崩溃恢复”，**没有**单独 `rollback` 命令/历史版本回退 API（降级要走 `install <pkg>=<ver>` 或 apt `--allow-downgrades`）。
- **progress**：APTSS 可声明“下载阶段可选 JSON（`#APM_PROGRESS`）”；APM 无结构化进度，不能声明进度能力。
- **cancel**：两者都只能通过信号取消；APTSS 安装阶段取消不等于回滚，APM 取消/终止会回滚当前事务。应把取消语义和清理责任写进 Descriptor/文档，不能假设“取消即恢复原状”。
- **输出协议**：list/plan/apply 均是**人类可读文本**，无稳定 JSON 契约；包名/版本/失败判定靠解析 + 本地化字符串（失败标记甚至依赖中文），适配器必须集中隔离解析与版本比较。不要承诺“结构化输出”。
- **提权安全边界**：Spark 的 polkit 规则对 `shell-caller.sh`、`/usr/local/bin/ssinstall` 设置 `allow_any=yes`（本机任意用户可免密执行），这是很大的特权面；适配器只能传经校验的包名/本地 deb 路径，不能透传 `-` 开头参数或未校验文件名（`shell-caller.sh` 已专门用 `PKG_ARG_PATTERN` 防 apt 选项注入）。

---

## 2. 详细证据（相对各自源码根目录）

### 2.1 Spark Store 5.3.9（`spark-store-erotica/`，当前实现）

**更新中心查询与解析**
- `electron/main/backend/update-center/index.ts:58-66`：Spark 可更新列表实际命令：
  `env LANGUAGE=en_US /usr/bin/apt -c .../aptss-apt.conf list --upgradable -o Dir::Etc::sourcelist=.../aptss.list -o Dir::Etc::sourceparts=/dev/null -o APT::Get::List-Cleanup=0 | awk 'NR>1'`
- `index.ts:400-419`：同时执行 `apm list --upgradable`、`dpkg-query -W -f=${Package}\t${db:Status-Want} ${db:Status-Status} ${db:Status-Eflag}\n`、`apm list --installed`；`which aptss`/`which apm` 先判源可用（`index.ts:366-395`）。
- `update-center/query.ts:9-13`：`print-uris` 正则注释明确 —— apt 输出带 `SHA512:<hash>`；**APM 2.0 的 `apm download --print-uris` 输出无 SHA512**。正则为 `/'([^']+)'\s+(\S+)\s+(\d+)(?:\s+SHA512:(\S+))?/`。
- `query.ts:187-233`：upgradable 行解析：跳过 `Listing`，取 `tokens[0]` 按 `/` 得包名、`tokens[1]` 新版本、`tokens[2]` 架构、从 `[upgradable from: x]` 或 `[from: x]` 取当前版本；**不再因为新旧版本相等而丢弃**。
- `query.ts:295-324`：`parsePrintUrisOutput` 清理 URL 引号、APM 目标路径只取 basename、size 转数字、有 SHA512 才带 `sha512` 字段。
- `index.ts:129-222`：元数据补齐：APM 用 `env LANGUAGE=en_US apm download <pkg> --print-uris`（`index.ts:74-80`）；aptss 用 `/usr/bin/apt download <pkg> --print-uris -c ... -o Dir::Etc::sourcelist=... -o Dir::Etc::sourceparts=/dev/null`（`index.ts:82-87`）；查询失败的项不进入更新列表，只记 warning。
- `query.ts:244-270`：版本比较优先 `dpkg --compare-versions`（`gt`/`lt`），失败回退到自实现的 Debian 版本比较（含 epoch、`~` 排序）。
- `query.ts:326-360`：已安装来源映射：dpkg 状态必须是 `install ok installed`；APM `list --installed` 行需匹配 `APM_INSTALLED_PATTERN`。
- `query.ts:364-416`：合并来源；当已装 aptss、未装 apm 且 APM 新版本更高时标记 `isMigration`（aptss→apm 迁移项）。
- `index.ts:507-552`：`apt-mark showhold` 标记 hold 的 Spark 包；APM 不经过 apt，无需标记。
- `index.ts:606-678`：刷新软件源：`pkexec /opt/spark-store/extras/shell-caller.sh aptss ssupdate` 与 `pkexec ... shell-caller.sh apm update`（`runCommandWithTimeout`，`index.ts:561+`）。

**下载**
- `update-center/download.ts:18-41`：更新中心下载走 `downloadPackage`，传入 `metalinkUrl = downloadUrl + ".metalink"`。
- `shared-installer.ts:62-77`：axios GET metalink，baseURL 固定为 `https://erotica.spark-app.store`；然后 `aria2c` 下载（`shared-installer.ts:99-140` 参数：`--connect-timeout=10 --timeout=15 --max-tries=3 --retry-wait=5 --max-concurrent-downloads=4 --min-split-size=1M --lowest-speed-limit=1K --auto-file-renaming=false -M <metalink>`）。
- `shared-installer.ts:142-215`：0% 卡住检测（逐步增大的 timeout 列表 3s→60s，共 10 次重试）；进度从 aria2 stdout 的 `xx%` 百分比提取；`AbortSignal` 触发 `child.kill()` 并 reject `"下载已取消"`。
- 旧 Qt 版本（`spark-update-tool/src/downloadmanager.cpp:22-49,100-115`）用 `aria2c --enable-rpc=false ... metalink`，取消 `process->kill()`；该客户端同样**不做本地 hash 校验**。

**安装与状态**
- `shared-installer.ts:234-291`：Spark 源执行 `ssinstall <deb> --delete-after-install --no-create-desktop-entry --native`；APM 源执行 `apm ssinstall <deb>`；`spawn(..., {shell:false})`。
- `install-manager.ts:470-560`：Spark 安装命令通过 `pkexec`（或 `shell-caller.sh`）包装；本地 deb 模式走 `ssinstall`，hold 包走 `force-ssinstall`（`apt-mark unhold → ssinstall → apt-mark hold` 合并一次 pkexec）；APM 本地 deb 用 `apm ssinstall <path>`（并做 `path.basename` 防路径遍历）。
- `install-manager.ts:1004-1033`：**Spark/ssinstall 的失败判定不能只看退出码**：`ssinstall` 在 dry-run 失败放弃安装时仍可能退出 0，所以扫描 `"放弃安装" / "dry-run测试仍然失败" / "包管理器以错误代码退出" / "Package manager quit with exit code"`；命中则判失败。
- `install-manager.ts:595-659`：取消：排队任务直接删；运行中先 `SIGTERM`，5s 后未退则 `SIGKILL`（下载与安装子进程都处理）；同时删除下载目录。
- `install-manager.ts:225-231`：`MAX_CONCURRENT_DOWNLOADS = 5`，安装一次只允许一个（`installIdle`）；下载/安装队列见 `processNextDownload`/`processNextInstall`（`install-manager.ts:660+`）。
- `install-manager.ts:18-25`：包名白名单 `/^[a-zA-Z0-9._+-]+$/`；deb 文件名白名单允许 `: ~`（epoch 冒号、`~` 预发布），由 basename/`..` 检查兜底。
- `install-manager.ts:275-295`：`which apm` / `which aptss` 能力探测；APM 源不可用时发送 `trigger-apm-install-dialog`（`install-manager.ts:478-495`）。

**提权与 polkit**
- `electron/main/backend/superuser.ts:5-7`：提权命令候选 `/usr/bin/pkexec`、`/run/wrappers/bin/pkexec`（NixOS）；`checkSuperUserCommand` 返回空表示找不到。
- `extras/shell-caller.sh:5,20-36,363-373`：仅 root 固定使用 `/usr/bin/apm`、`/usr/bin/aptss`、`/usr/bin/ssinstall`；包名参数白名单 `^[A-Za-z0-9._+:][A-Za-z0-9._+:-]*$`，注释明确防 `-o` 给 root apt 注入配置；退出码 `3 = 用户主动取消`（`shell-caller.sh:30-31`）。
- `extras/shell-caller.sh:390-466`：`apm` 分支**禁止 `apm debug` 和 `apm ssaudit`**（要求改用 `apm ssinstall`，提示 APM 1.2.2+）；`ssinstall` 分支统一追加 `--native`；`force-ssinstall` 处理 hold；`aptss` 分支只允许 `remove` / `install` / `ssupdate`（`shell-caller.sh:449-545`），且 `install` 前会 `aptss update`，`remove/install` 有确认框（可 `--assume-confirmed` 跳过二次确认）。
- `extras/store.spark-app.spark-store.policy:7-16`：`org.freedesktop.policykit.exec.path=/opt/spark-store/extras/shell-caller.sh`，`allow_any/allow_inactive/allow_active` 均为 `yes`（免密）。
- `pkg/usr/share/polkit-1/actions/store.spark-app.ssinstall.policy:7-16`：`exec.path=/usr/local/bin/ssinstall`，同样 `allow_any=yes`（免密）；`store.spark-update-tool.policy:8-13` 仅 `allow_active=yes`。
- 旧 Qt `spark-update-tool/src/mainwindow.cpp:314-344`：`sudo aptss ssupdate`，向子进程 stdin 写 `n\n`，30s 超时后直接 kill；会受 sudo 交互/超时影响。

**旧 Qt 实现（`dev` 分支，仅历史对照，不应作为当前接口）**
- `spark-update-tool/src/aptssupdater.cpp:16-75`：旧的可更新列表查询（apt + 正则 `\[upgradable from:`）；`:440-489` 用 `apm list --upgradable`；`:562` 用 `amber-pm-debug /usr/bin/apt ... download --print-uris`（APM 2.0 已移除该包装，当前 Erotica 改用 `apm download --print-uris`，见 `query.ts:9-10,74-80`）。
- `aptssupdater.cpp:593-655`：合并 aptss/APM 时用 `QString` 的 `>` 比较版本（`:642` 注释也承认“简化处理，实际应该使用版本比较函数”）——**字典序比较**，不是 Debian 版本语义（如 `1.10` < `1.9`）。
- `appdelegate.cpp:543-668`：旧安装失败“回退 APM”：先 `aptss install apm -y`（`:572`），再 `aptss remove --purge -y <pkg>`（`:599-600`）**之后**才取下载 URL/下载并 `apm ssaudit`（`:606-641`）；若后续下载或安装失败，旧包已被 purge 且没有回滚。当前 Erotica 已不再用这条破坏性回退路径。

### 2.2 APTSS（`aptss/`，5.0.1-5）

**命令入口与仓库源**
- `src/opt/durapps/spark-store/bin/aptss:14-23`：`IS_APM_ENV` 决定仓库分类 `sparkstore` 或 `apm`。
- `:40-66`：按 `arch` 选择 `amd64/arm64/loong64/riscv64` 的 `*-store` 或 `*-apm` 源。
- `:73-86`：`update_list` / `update_conf` 用 curl 从 `https://d.spark-app.store/` 拉 `*.list` 与 `apt-fast.conf`（带 UA）。
- `:88-96`：仅 root 时把 `/etc/apt/sources.list.d/*` 符号链接到 aptss 源目录并清理失效链接。
- `:128-140`：`install/upgrade/full-upgrade/reinstall/dist-upgrade` → `ss-apt-fast "$@" --allow-downgrades -c .../aptss-apt.conf`，透传退出码；失败时提示用 aptss 替代 apt。
- `:144-155`：`ssupdate` → 拉 list/conf 后执行 `/usr/bin/apt update ... -o Dir::Etc::sourcelist=.../aptss.list`（**只刷星火源**）。
- `:156-169`：`update` 与其它命令走 `ss-apt-fast`。

**提权、锁与事务边界**
- `src/opt/durapps/spark-store/bin/apt-fast/ss-apt-fast:157-176`：扫描参数决定是否需要 root；`root=$#`，遇到不识别参数就 `root=0`。
- `:201-225`：`[ "$root" -ne 0 ] && [ "$UID" != 0 ]` 时 `exec sudo ... "$0" "$@"`。
  - **源码观察（未运行验证）**：`aptss` 追加的 `--allow-downgrades` / `-c` 属于 `*) root=0` 分支，因此通过 `aptss install <pkg>` 进入时可能不会触发该 sudo 自提权；真正 root 运行场景（pkexec/ssinstall/旧 worker）不受影响。应作为风险记录，不宜据此假设 aptss 能非交互自提权。
- `:124-155`：`_create_lock` 用 `flock -xn` 轮询 `$LCK_FILE.lock`，每秒一次，`max_wait=180` 秒，超时打印 `timeout` 并 `exit 1`；`_create_lock` 只在 `option == install` 时调用（`:372-374`）。锁文件路径 `/tmp/apt-fast.lock` 或容器内 `/tmp/apt-fast-in-container.lock`（`:236-241`）。
- `:301-319`：`download_packages` 在 TTY 或 `APTSS_PROGRESS_FORMAT=json` 时调用 `ss-apt-fast-progress`；返回 2 表示进度脚本初始化失败，回退到原 aria2c 行为。
- `:326-330`：`is_interrupted` 认定 130/143/129 为中断；`:816-826` 下载被中断则直接退出、不进安装阶段。
- `:828-855`：下载完成后清理 `.aria2` 残留，把 `*.deb` 移入 APT cache，然后执行 `$_APTMGR "$@"`（`apt-get`）完成依赖解析和安装；**没有下载失败即整体中止的严格分支**（非中断失败会继续走 apt-get，由 apt 自己处理），也无应用层回滚。
- `:700-745`：按 aria2c 支持情况选择哈希算法（sha-512/sha-256/sha-1/md5）；没有哈希支持会告警禁用校验。

**进度协议（目前唯一可机读的进度）**
- `src/opt/durapps/spark-store/bin/apt-fast/ss-apt-fast-progress:2-18`：用法、退出码约定 `0 success / 1 download error / 2 setup failure (caller should fall back) / 130 interrupted`；环境变量 `APTSS_PROGRESS_FORMAT=json`、`APTF_TOTAL_SIZE`、`APTF_MAXNUM/MAXCONN/SPLIT/MINSPLIT/PIECEALGO`、`APTF_STALL_TIMEOUT`（默认 15s）。
- `:23-25`：JSON 模式不要求 TTY；非 JSON 模式要求 stderr 是 TTY，否则退出 2。
- `:265-290`：清理 `cleanup`，trap INT/TERM/HUP 置 `INTERRUPTED=1; exit 130`，并终止 aria2 RPC 辅助进程。
- `:522-540`：`render_json` 输出一行：
  `#APM_PROGRESS {"task":<no>,"tasks":<total>,"percent":<0-100>,"speed":<bytes/s>,"speed_human":".../s","servers":<n>,"connections":<n>,"done":<state>,"completed":<n>,"active":<n>,"failed":<n>}`
  其中 `percent` 是整批下载整体百分比；`done` 为状态枚举（0 进行中/1 完成/2 有失败）；条目在**stdout**，非 JSON 进度写 stderr。
- `:820-822`：中断退出 130。

**ssinstall（GXDE-OS 版；Erotica 打包版更新）**
- `aptss/src/opt/durapps/spark-store/bin/ssinstall:104-112`：参数 `--delete-after-install`、`--no-create-desktop-entry`、`--force-create-desktop-entry`、`--native`、ACE 环境参数、deb 路径。
- `:163-170`：`validate_user` 要求 `id -u == 0`，否则打印并 `OMG-IT-GOES-WRONG` 退出 1。
- `:172-189`：deb 不存在时尝试 `aptss update` 后按文件名解析 `package/version` 并 `aptss download`。
- `:192-213`：`hash_check` 计算单文件 `sha512sum`，然后在 `/var/lib/aptss/lists/..._Packages` 中 `grep -F "$DEB_SHA512SUM"`；**注意：只按摘要子串匹配整个索引，未校验该行属于哪个 Package/Version/Size stanza**；校验失败会 `aptss ssupdate` 后重试一次。
- `:402-422`：`install_in_host` 先 `aptss install --dry-run "$deb_path"`，失败则 `aptss update` 再试一次；通过后 `dpkg -i "$deb_path" || aptss install "$deb_path" -yfq`。
- `:515-618`：主流程：参数解析 → root 校验 → 文件校验/补下载 → `chattr +i` 锁文件 → hash_check → 主机/ACE/自动安装 → `post_install_cleanup`；成功后按 `dpkg -s` 判断是否真装上；失败打印 `OMG-IT-GOES-WRONG`。无回滚。
- `Erotica/tool/ssinstall:515-576`：新版本改用 `stage_deb_copy`：复制到 `/var/lib/ssinstall/.work.XXXXXX`（root-only，磁盘）并在副本上做 hash_check 和安装，降低验证后原文件被替换的 TOCTOU；失败清理；`hash_check` 仍是 `:202-223` 的 `grep -F`。
- `Erotica/tool/ssinstall:578-650` 与旧版一致：`install_in_host` 仍是 dry-run + `dpkg -i || aptss install`。

**旧更新脚本（仍在 `tool/update-upgrade/` / aptss 仓库中，Electron 已替代主 UI 流程）**
- `aptss/.../update-upgrade/ss-do-upgrade.sh:3-10`：非 root 时 ACE 环境走 `pass-auth.sh`，否则 `xhost +` 后 `pkexec "$0" "$@"`。
- `:73-90`：`ss-do-upgrade-worker.sh upgradable-list` 输出 `pkg new_ver cur_ver`；`:143-159` 逐包后台 `yes n | pkexec worker upgrade-app $PKG -yfq &` 再 `wait`，进度条仅按包数估算，无回滚。
- `ss-do-upgrade-worker.sh:17-31`：`apt ... list --upgradable` 解析列位置（`$6`）；`:33-45`：`aptss install "${@:2}" --only-upgrade`，错误检测靠 grep `"Package manager quit with exit code."` 写 `/tmp` 状态文件；日志/状态 `chmod 777`。
- `ss-update-notifier.sh:93-115`：`apm list --upgradable` 文本解析；`:228-278`：`apm update` 失败重试 12 次（间隔 15s），`apm clean`，用 `amber-pm-debug dpkg --compare-versions` 与 `amber-pm-debug dpkg-query ... Status-Want` 过滤旧版本和 hold 包（旧 APM 包装；当前 APM 2.0 已原生 `apm list`）。
- 注意：`Erotica/tool/update-upgrade/` 仍保留这些脚本，但主更新中心改走 Electron 的 TS 实现（`electron/main/backend/update-center/*`）。

### 2.3 APM（`amber-pm/`，2.x）

**命令面与查询/版本**
- `src/usr/libexec/apm/apm-main:25-140`：`install/remove/update/upgrade/list/search/show/policy/depends/rdepends/check/log/download/clean/hold/unhold/run/launch/ssinstall/ssaudit/reinstall/autoremove` 等；`--help-all` 输出高级命令；`:931-1125` 命令分发。
- `src/usr/libexec/apm/apm-install.sh:3445-3531`：`apm_cmd_list` 输出 apt 风格：
  - 第一行 `Listing...`；
  - `--upgradable`：`name/<repo> <cand> <arch> [upgradable from: <inst>]`（`:3508-3513`），跳过 `Held=1`；
  - `--installed`：`name/<repo>,now <ver> <arch> [installed(,automatic)]` 或本地包 `name/now <ver> <arch> [installed,local]`；
  - `--all` 支持已装/可升级/纯仓库包。
- `apm-install.sh:3574-3597`：`show <pkg>` 直接打印仓库 Packages stanza（选中最高版本，见 `apm-repo.sh:600-618`），已安装则追加 `Installed: yes（version，N 个文件）`；`:3599-3615` `policy` 输出已安装/候选。
- `apm-install.sh:3648-3704`：`download` 支持 `--dry-run`、`--print-uris`（输出 `'<url>' <dest> <size>`，**无 SHA**，见 `:3673-3676`）；`--directory=<dir>`。
- `src/usr/libexec/apm/apm-lib.sh:477-544`：`apm_vercmp` 用 awk 实现 Debian 版本比较（epoch、`~`、数字/非数字段）；`:547-548` `apm_vercmp_ge/gt`。
- `apm-repo.sh:580-592`：字段读取（Package/Version/Depends/Pre-Depends/Provides/Conflicts/Breaks/Replaces/Recommends/Suggests/Architecture/Filename/SHA256/Size/Description）；`:600-618` `apm_repo_stanza` 在多个版本中按 `apm_vercmp_gt` 取最高。

**依赖与事务**
- `apm-install.sh:890+` `apm_resolve_targets`：解析依赖、Provides、Pre-Depends、Conflicts/Breaks/Replaces、Recommends（可选阶段单独处理）；`apm-install.sh:2504-2534` 打印安装计划并 `_apm_install_confirm`（`-y` 跳过）。
- `apm-install.sh:2149-2181` `_apm_prefetch_targets`：**先把整批 deb 下载并校验 SHA256，再进入安装阶段**；下载失败/中断不会只装一半（`:2563-2570`、`:3323-3330`）。
- `apm-install.sh:1272-1347`：批量事务目录 `.batch.XXXXXX`、`apm_batch_commit`（写 history）、`apm_batch_rollback`（逆序回滚本批已提交事务）、`apm_batch_on_exit`。
- `apm-install.sh:1109-1147` `_apm_txn_begin` 创建 `.txn.*`（记录 pkg_existed/db_existed/staging/listfile 等）；`:1662-1800` `_apm_install_deb_transaction`：建 staging → 路径越界检查（`:1696-1711`；越界默认拒绝，`--force-outside-paths` 需显式确认）→ 磁盘空间预检（`:1723`）→ txn begin → 备份旧路径 → apply staging → base 初始化/写 db → 提交；EXIT trap + INT/TERM/HUP `_apm_install_abort` 回滚（`:1674-1687`、`:1801+`）。
- `apm-install.sh:1183-1255` `_apm_txn_rollback_dir`：删除新建文件/空目录/新 db → 恢复 backed 旧文件（同 FS rename，跨 FS copy+rename `.partial`）→ 新装删除包目录 → 清 staging/txn；恢复失败保留 backup 并报错（`:1248-1254`）。
- `apm-install.sh:1348-1420` `_apm_txn_commit` / `apm_txn_recover`：先写 `committed` 标记再删备份（避免断电把成功安装回滚）；恢复时处理 `.txn.*`、`.batch.*`、孤儿 `.stage.*`、`.ssinstall.*`。
- `apm-install.sh:3248-3404` `apm_cmd_upgrade`：root + lock + recover；跳过 held；解析目标；**整批预取后批量安装**，任一失败整体 `apm_batch_rollback`；推荐包单独一批，推荐包失败只回滚推荐包；中断返回 130（`:3333-3344`）。
- 依赖能力/行为还记录在 `amber-pm/README.zh.md`（2.0 原生安装器、事务、锁、离线/缓存/磁盘预检等），与源码一致。

**提权、锁、并发**
- `apm-lib.sh:317-322` `apm_require_root`：`id -u != 0` 直接 `die "需要 root 权限，请使用 sudo apm ..."`；`apm_cmd_install:2281`、`remove:2954`、`upgrade:3260`、`hold:3407`、`clean:3780`、`apm-repo.sh:273`（update）等均调用。无内建 pkexec/DBus/API。
- `apm-lib.sh:368-431` `apm_lock`：对 `$APM_STATE_DIR/.lock`（`/var/lib/apm/.lock`）用动态 fd `flock -n`；失败则读取锁文件 PID 并提示等待；`APM_LOCK_TIMEOUT=0` 无限等待，否则 `flock -w` 超时报错；锁 fd 故意被子进程继承；只读命令不拿锁。`apm_unlock` 提供显式释放但通常依赖进程退出。
- `apm-install.sh:2283-2288`：install 在 root 后立即 `apm_lock` → `apm_state_init` → `apm_txn_recover` → `apm_repo_ensure`；`apm-ss.sh:179-184`、`:235-241` 同样顺序；`apm-repo.sh:275` update 也取锁。
- `src/usr/libexec/apm/apm-main:303-430`：run/launch overlay 按 `$mount_dir.lock` 加锁，引用计数。
- `src/usr/share/polkit-1/actions/store.spark-app.apm-uninstaller.policy`：action `store.spark-app.apm-uninstaller`，`exec.path=/usr/bin/amber-pm-app-uninstaller`，`allow_any=yes / allow_inactive=yes / allow_active=yes`（宽免密，仅卸载器脚本；与安装事务无关）。

**仓库验证与 ssinstall/ssaudit**
- `apm-lib.sh:20-90`：状态路径：`/var/lib/apm`（`APM_STATE_DIR`）、`/var/lib/apm/apm-conf/{db,lists,cache}`；`Apm` 配置 `/etc/apm/apm.conf` 白名单键（`APM_REPO_MAX_AGE`、`APM_NO_AUTO_UPDATE`、`APM_CACHE_MAX_MB`、`APM_DISK_MARGIN_MB`、`APM_DISK_CHECK`、`APM_LOCK_TIMEOUT`、`APM_HISTORY_MAX_LINES`），优先级 环境变量 > 文件 > 默认（`:24-57`）；仓库默认 `https://d.spark-app.store`、keyring `/etc/apt/trusted.gpg.d/apm.gpg`、`APM_INSECURE=1` 可跳过验签（`:78-90`）。
- `apm-repo.sh:226-256`：`_apm_release_hash_for` 解析 Release `SHA256:` 段；`_apm_verify_release` 用 `gpgv --keyring ... InRelease` 或 `Release + Release.gpg`；无 keyring/gpgv 直接失败，除非 `APM_INSECURE=1`。
- `apm-repo.sh:314-395`：先拉 `InRelease`，失败回退 `Release + Release.gpg` 并要求签名；再选 `Packages.xz/gz`、校验索引 SHA256（`:383-388`）、原子写 `Packages.tmp`（`:400+`）。
- `apm-install.sh` 下载流程（`_apm_prefetch_targets` / aria2 部分 `:2020-2150`）对每个 deb 校验 SHA256，失败删文件改用 curl 重试；aria2 多连接/多镜像（`apt-fast.conf` 的 `_MAXNUM` 等，文档见 `amber-pm/README.zh.md`）。
- `apm-ss.sh:1-15`：明确语义：`apm ssinstall` 是外部安装器合规提权入口，只接受本地 `.deb`，按仓库 Size/SHA256 校验，**失败拒绝**；`apm ssaudit` 本地安装，校验失败**仅警告继续**。
- `apm-ss.sh:33-68`：`apm_ss_verify_deb` 按 **deb 文件名** 在 Packages 中找 stanza，取 SHA256/Size/Package/Version 比对实际 sha256 与字节数。
- `apm-ss.sh:78-96`：`_apm_ss_stage_deb` 把本地 deb 复制到 `$APM_STATE_DIR/.ssinstall.XXXXXX`（0700/0600 root 专属，`cp --reflink=auto`），后续只用副本，避免校验后替换（TOCTOU）。
- `apm-ss.sh:152-205`：`apm_cmd_ssaudit`：root、lock、recover、repo ensure；每个包验证，失败仅 `log.warn "校验失败，继续安装"` 后继续。
- `apm-ss.sh:208-271`：`apm_cmd_ssinstall`：离线且无 Packages 索引时拒绝（`:243-246`）；校验失败 `log.error "已拒绝安装"` 并丢弃副本退出（`:259-265`）。两者都支持从仓库补齐依赖。
- 旧 Spark 更新工具（dev 分支）调的是 `amber-pm-debug /usr/bin/apt ... --print-uris`，且用 `apm ssaudit` 安装 APM 回退包（`dev:appdelegate.cpp:606-641`）；当前 Erotica 已改为 `apm download --print-uris` 与 `apm ssinstall`（`query.ts:9-10,74-80`；`shared-installer.ts:255-266`；`shell-caller.sh:398-403` 禁止 ssaudit）。

**APM 进度/状态/取消**
- `apm-lib.sh:590-593` `_apm_dl_progress_enabled`：`APM_NO_PROGRESS=1` 或 stderr 非 TTY 时禁用；`:794-835` 下载进度渲染只写 stderr，无 JSON；`:811-838` 在 ss-apt-fast 类似逻辑里轮询文件大小/速度。没有机器可读进度或状态查询接口（`apm log` 是历史日志，`apm-main:1050+` 分发；`apm-install.sh:3761-3777` 实现）。
- `apm-install.sh:1667-1687`、`:1801+`：事务安装有 EXIT/INT/TERM/HUP trap，Ctrl+C/信号会回滚；`SS` 下载也受 trap；上层取消 = 向进程组/子进程发信号，退 130/143。

---

## 3. 已验证 / 未验证清单

### 已验证（静态源码 + 文档，指定 commit）
- 上述所有文件/行号级行为（命令、参数、输出格式、退出码约定、锁、事务、polkit 规则、路径）。
- 当前 Spark Store 5.3.9（Erotica）更新中心已改为 Electron TS 实现，不再使用旧 Qt `spark-update-tool`；旧分支的 `amber-pm-debug`、`ssaudit`、字典序版本比较、purge-before-install 均为历史代码。
- `Erotica/tool/aptss` 与 `GXDE-OS/aptss` 5.0.1-5 的 `bin/aptss` 一致；`tool/ssinstall` 含 `/var/lib/ssinstall` 副本与 TOCTOU 防护（比 GXDE-OS aptss 仓库内版本新）。
- APM 2.x 已原生安装器：不再依赖 dpkg/apt 管理 APM 包；`apm-ss.sh` 原生实现 `ssinstall/ssaudit`；`apm download --print-uris` 输出无 SHA512。

### 未验证（需要在 Linux 真机/容器补齐，建议 Phase 4 真实验证时记录）
> 以下为静态研究阶段的未验证项；2026-12-17 后续 Phase 4 实测仅覆盖 §6 记录的内容，其余仍未验证。
- 任何实际运行：未执行 `aptss`/`apm`/`ssinstall`/`spark-store`，未做真实安装/升级/回滚/取消；未验证 Linux 上的 polkit/pkexec 交互与免密行为（只读源码规则）。
- 未请求线上仓库（`https://d.spark-app.store`、`https://erotica.spark-app.store`、`https://cdn.d.store.deepinos.org.cn`），未验证当前线上 `Packages`/`InRelease`/`app.json` 格式、签名密钥、metalink 可用性。
- 未验证 Spark Store 实际安装包中 polkit 规则/路径与仓库源码是否完全一致（`debian/postinst` 与 `nix` 有不同安装路径/替换逻辑）。
- 未验证 APM 旧版本（1.2.x/1.3.x）行为与 2.x 的差异（例如旧版 `amber-pm-debug`、ACE 容器布局 `/var/lib/apm/apm/files/ace-env/var/lib/apm` 仅作为兼容回退路径被读取/探测，见 `apm-paths.ts`、旧 `aptssupdater.cpp:520,539`）。
- 未验证 `ssinstall` 的 `grep -F` hash 校验缺陷能否被实际利用或是否还有上游其他校验兜底（只确认源码层未绑定 stanza）。
- 未验证 `aptss` 通过 `--allow-downgrades`/`-c` 参数进入 `ss-apt-fast` 时 `root=$#` 被置 0 的运行时影响（源码观察，见 §2.2）。
- 未验证 ACE 容器安装路径（`install_in_ace_env`、`/host/var/lib/ssinstall` 重写）和桌面快捷方式副作用。
- 未验证 `openkylin/aptss` fork，以及 Spark Store `Erotica` 之外分支（`Flamescion`、`develop/qt6` 等）的接口差异。
- 未发现（不等于不存在）Spark/APTSS/APM 对外提供的 DBus/HTTP/机器可读 API；当前源码证据均为 CLI + 文本输出 +（aptss 下载阶段的）JSON 进度行。Spark Store 仅见 `DOCS/json-api-doc.md` 描述面向商店的静态 `app.json/applist.json` CDN 数据，不是本地管理 API。

## 4. 给适配器实现的注意事项（与计划 §5 对齐）

1. **`scoped_update`**：单包升级在两只管理器都存在，但必须经过提权；没有可直接使用的非交互 `pkexec` 语义保证（polkit 可能要求认证，`shell-caller` 的 `allow_any=yes` 是发行版配置决定的）。如果 WML 适配器以普通用户运行且不能获得 root，应声明 `scoped_update:false`，不要静默降级成“更新全部”。
2. **不要伪装事务/回滚**：APTSS/apt 侧不能声明 rollback；APM 仅可声明自动失败回滚+崩溃恢复；没有回滚到任意旧版本的命令。真正要做验证时，需检查 APM 事务完成后 dpkg/db 状态、包目录与文件恢复。
3. **不要依赖退出码唯一判断成功**：Spark 当前代码专门为 `ssinstall` 退出 0 但输出失败标记做了兜底（`install-manager.ts:1004-1033`）；适配器必须同时捕获 stdout/stderr 并做 locale/标记校验。
4. **进度/结果**：可把 aptss 的 `APTSS_PROGRESS_FORMAT=json` 作为可选下载进度；APM 没有结构化进度。不要从人类可读进度条推导状态机状态。
5. **取消**：信号可杀子进程，但 APTSS 安装阶段被 SIGKILL/SIGTERM 可能留下 dpkg 半配置状态（apt 无回滚）；APM 事务会尝试回滚，但 `SIGKILL` 依赖下次 `apm_txn_recover`。取消后的验证要读取真实包状态，不要假设回滚成功。
6. **安全**：解析/传参必须使用包名白名单和绝对路径校验（参考 `install-manager.ts:18-25` 与 `shell-caller.sh:363-373`），拒绝 `-` 开头参数、拒绝路径遍历；不要把 `ssinstall` 的 SHA512 grep 或 `ssaudit`（警告继续）当作严格校验；优先使用 APM 签名仓库校验路径，且记录 `APM_INSECURE=1` 的例外。
7. **并发**：APTSS 锁 `/tmp/apt-fast.lock`（180s 超时）；APM 锁 `/var/lib/apm/.lock`（默认无限等，可 `APM_LOCK_TIMEOUT`）。适配器自身若并行发起多次更新，应串行化并预期锁等待/超时。


## 5. 源码位置索引（供后续复核）
- 根目录：`/private/tmp/commandcode-501/-Users-mac-Projects-wmlUpdate/3cd3eb4c-a903-4bea-8b86-51c609622cae/scratchpad/spark-research`
- Spark Store Erotica：`spark-store-erotica/electron/main/backend/update-center/{index,query,install,queue,download,service,types}.ts`、`electron/main/backend/{shared-installer,install-manager,superuser,apm-paths}.ts`、`extras/shell-caller.sh`、`extras/store.spark-app.spark-store.policy`、`pkg/usr/share/polkit-1/actions/store.spark-app.ssinstall.policy`、`tool/ssinstall`、`tool/aptss`、`docs/superpowers/specs/2026-04-12-update-center-ssinstall-design.md`、`docs/superpowers/specs/2026-04-15-update-center-no-aptss-design.md`
- Spark Store dev（旧 Qt，历史）：`spark-store/spark-update-tool/src/{aptssupdater,appdelegate,downloadmanager,mainwindow}.{cpp,h}`、`DOCS/json-api-doc.md`、`DOCS/spk-doc.md`、`src/backend/downloadworker.cpp`、`src/widgets/common/downloaditem.cpp`
- APTSS：`aptss/src/opt/durapps/spark-store/bin/aptss`、`.../apt-fast/ss-apt-fast`、`.../apt-fast/ss-apt-fast-progress`、`.../ssinstall`、`.../update-upgrade/ss-do-upgrade*.sh`、`.../update-upgrade/ss-update-notifier.sh`
- APM：`amber-pm/src/usr/libexec/apm/{apm-main,apm-lib.sh,apm-install.sh,apm-ss.sh,apm-repo.sh,apm-deb.sh,apm-db.sh}`、`amber-pm/README.zh.md`、`amber-pm/AGENTS.md`、`amber-pm/src/usr/share/polkit-1/actions/store.spark-app.apm-uninstaller.policy`

---

## 6. Phase 4 真机验证记录（2026-12-17）

参考适配器位于 `examples/adapters/spark_aptss/`（Python 3，仅标准库），配置与限制见其
[README](../../examples/adapters/spark_aptss/README.md)。

### 环境

- 主机：`192.168.31.215`，Linux Mint 27（`adrien`），`x86_64`，`systemd-detect-virt = none`，根分区 ext4（14.4 GiB，约 2.7 GiB 可用）。
- Spark Store `5.3.9`（`install ok installed`）；`/usr/bin/aptss -> /opt/durapps/spark-store/bin/aptss`；`/usr/local/bin/ssinstall -> /opt/durapps/spark-store/bin/ssinstall`；`/opt/spark-store/extras/shell-caller.sh` 存在；**`apm` 未安装**。
- `/usr/share/polkit-1/actions/store.spark-app.spark-store.policy` 与 `store.spark-app.ssinstall.policy` 均为 `allow_any=yes`；`pkexec /opt/spark-store/extras/shell-caller.sh ssinstall --help` 在无 TTY SSH 下返回 0；而 `pkexec /usr/local/bin/ssinstall --help` 直接返回 127（无认证代理，且执行路径经过符号链接）。因此参考适配器只走 Spark 自己的 `pkexec ... shell-caller.sh ssinstall` 入口。
- Spark 源 `Packages` 在本机 `/var/lib/aptss/lists/d.spark-app.store_store_Packages`（1.2 MB，可读）；`aptss list --upgradable` 与 Spark 更新中心使用的带 `-c aptss-apt.conf`、单独 `sourcelist` 的 `/usr/bin/apt` 查询均只列出可更新项；后者在本次测试中只给出 `fastfetch/unknown 2.68.1 amd64 [upgradable from: 2.57.1+dfsg-1ubuntu1]`。

### 实测步骤与结果

1. **只读 discover/plan**：参考适配器对 `fastfetch` 返回 SemVer 兼容的候选 `2.57.1+dfsg-1ubuntu1 -> 2.68.1`；`apt download fastfetch=2.68.1 --print-uris` 返回 URL、`7,083,552` 字节与 SHA512（`e82f1e…600`）；计划为单目标 upgrade、`requires_privilege: true`、含“无回滚”warnings。
2. **只读 WML Check**：Linux 版 `wml-update --config ... --json check` 通过参考适配器返回 `update_available`、`backend.id=org.wml.spark-aptss`、`manager_id=spark.aptss` 与完整 plan；未写 `state.json`（仅写 metadata/health cache）。
3. **真实升级**：`wml-update --config ... --json update --current-version 2.57.1+dfsg-1ubuntu1` 退出码 0：
   - 从 Spark 仓库下载 deb 到临时目录，先校验大小与 SHA512，全部匹配后才进入安装；
   - 通过 `pkexec /opt/spark-store/extras/shell-caller.sh ssinstall <deb> --delete-after-install --no-create-desktop-entry` 安装；`ssinstall` 输出包含 Spark 包验证、dry-run、解压、设置和跳过桌面快捷方式；
   - `dpkg-query` 确认为 `2.68.1`、`install ok installed`；`fastfetch --version` 输出 `2.68.1`；
   - WML `result` 包含 `backend`、`target`、`plan`、`operation_id`；`state.json` 记录 `strategy: package_manager`、`adapter_id`、`manager_id`、`target_id`、`package_id`、`operation_id`。
4. **恢复主机**：升级前从 `mirrors.ustc.edu.cn` 下载并 SHA256 校验旧包 `fastfetch_2.57.1+dfsg-1ubuntu1_amd64.deb` 到主机 `/tmp`；升级验证完成后用 `dpkg -i` 恢复，`dpkg-query` 与 `fastfetch --version` 均回到 `2.57.1+dfsg-1ubuntu1`，随后删除主机临时配置/适配器/状态文件。

### 本次真机验证覆盖与未覆盖

- 已覆盖：真实 Spark APTSS 只读发现、计划生成、SHA512/大小校验、`pkexec shell-caller → ssinstall` 安装、结果/dpkg 版本校验、WML 后端/计划/状态映射、旧包恢复；APTSS 路径的本地可控假命令测试覆盖成功、`OMG-IT-GOES-WRONG` 伪成功、dry-run 失败和 pkexec 权限失败。
- 未覆盖：APM（主机未安装，不声明支持）、非 SemVer Debian 版本（适配器显式 `unsupported_version` 拒绝）、取消/超时真机注入（仅 mock 与代码路径验证）、ACE 容器安装、其他 Spark Store 版本、`ssinstall` 的 `grep -F` 摘要匹配缺陷实际利用测试。
- 安全观察：本次主机 polkit 对 `shell-caller.sh` 与 `ssinstall` 均设置 `allow_any=yes`，属于较宽的本机特权面；参考适配器只向固定的 `shell-caller.sh` 传递白名单包名/受控临时 deb 绝对路径，不使用 shell，不把远程元数据变成命令。
- 环境副作用观察（测试后已清理）：Spark 仓库版本可能与发行版不同（本机 Ubuntu `fastfetch 2.57.1+dfsg-1ubuntu1` 被 Spark 仓库升级为 `2.68.1`）；以 root 运行 `aptss`（`ssinstall` 的 dry-run 路径）会执行 `ln -sf /etc/apt/sources.list.d/* /opt/durapps/spark-store/bin/apt-fast-conf/sources.list.d`，在 Spark 自己目录生成指向系统源的 symlink；`ssinstall` 会创建 `/var/lib/ssinstall`。测试后已删除这两个测试残留、降级回旧包并删除临时文件；`/etc/apt/sources.list.d` 本身未被修改；`/var/log/dpkg.log` 仍保留升级/恢复审计记录。其他 Spark 相关状态若需严格还原，应先备份 `/opt/durapps/spark-store`、`/var/lib/aptss` 与 `/var/lib/ssinstall`。
