# ZMODEM 与 `rz`/`sz` 文件传输

当你已经用 `xops ssh` 或 `xops tui` 登录到一台远程服务器，突然想传个安装包上去、或者顺手把日志拉回本地，却懒得再开一个终端敲 `scp`——或者目标是一台**没有 `sftp-server` 的跳板机、极简容器、内网主机或嵌入式设备**——这时 ZMODEM 就派上用场了。

在远程终端里直接敲 **`rz`** 就能把本地电脑的文件传上去，敲 **`sz app.log`** 就能把远程文件下载到你的电脑里，全程就在当前 SSH 窗口内完成，不用切窗口，也不依赖 SFTP。

### 什么时候用 ZMODEM vs. SCP/SFTP？

| 你的需求 | 推荐方式 | 为什么选它 |
| --- | --- | --- |
| 已经在 `xops ssh` / `xops tui` 终端里，想顺手传几个文件 | 终端里直接敲 `rz` / `sz`（或 `xops rz` / `xops sz`） | 不用另开终端，弹窗或终端浏览器选文件就能传，按 `Ctrl+C` 可随时中断 |
| 远程主机**没有 `sftp-server`**（跳板机、精简容器、网络/嵌入式设备） | 交互内联 `rz`/`sz`，或单条命令 `xops zmodem send` / `recv` | 只要能连 SSH 就能传文件，支持断点续传、显式提权和 `--json` 输出 |
| 远程主机支持 SFTP，且要传**整个目录**、并发传大文件或修改文本 | `xops scp` / `xops sftp` | 支持递归目录、并发分片和文件补丁，见 [SFTP 与 SCP 文件传输](./sftp) |

## 1. 开始前要装什么？（本地零安装，远程二选一！）

ZMODEM 就像打电话，需要**本地**和**远程**两边都能听懂这个协议：

- **你的本地电脑：什么都不用装。** `xops` 已经自带完整的 ZMODEM 客户端引擎，开箱即用。
- **远程服务器：需要有一个能说 ZMODEM 的程序（下面二选一即可）。**

### 方案 A（推荐，有包管理器）：在远程安装 `lrzsz`

如果你在远程服务器上能用包管理器，直接装经典的 `lrzsz`（它会提供 `rz` 和 `sz` 两个命令）最省心。按远程系统复制对应命令执行即可：

```bash
# Debian / Ubuntu
sudo apt update && sudo apt install -y lrzsz

# RHEL / Rocky / Alma / Fedora（老版本 CentOS 7 把 dnf 换成 yum）
sudo dnf install -y lrzsz

# Alpine Linux（容器常见）
apk add lrzsz

# macOS
brew install lrzsz

# FreeBSD
pkg install lrzsz
```

装完在远程跑一下检查，能看到路径就说明准备好了：

```bash
which rz sz
```

### 方案 B（远程装不了 `lrzsz`？没 `root` / 离线内网 / 极简容器）：直接把 `xops` 传到远程，用 `xops rz` / `xops sz`！

很多时候远程机器压根没法装软件（没有 `sudo` 权限、纯内网断网、或者容器里连 `apt`/`apk` 都没有）。这时完全不用折腾 `lrzsz`——**直接把单个 `xops` 二进制文件放到远程服务器上，就能用 `xops rz` 和 `xops sz` 替代 `rz` 和 `sz`！**

按下面几步照抄就行：

1. **把对应平台（如 Linux `amd64`/`arm64`）的 `xops` 单文件放到远程，并加上可执行权限**：

   ```bash
   # 如果远程还能用 SCP/SFTP：在本地直接传到远程家目录（--perm 0755 顺手加上执行权限）
   xops scp --perm 0755 ./xops-linux-amd64 web-01:xops

   # 如果连 SFTP 都没有（纯内网 / 容器 / 跳板机）：
   # 通过内网镜像下载、容器挂载或离线介质把二进制放到任意目录（例如 ~/bin/xops），然后赋权：
   chmod +x ~/bin/xops
   ```

   > **重点**：远程这台机器上**完全不需要跑 `xops init`，也不用创建任何 `~/.xops/config.yaml`**！`xops rz` 和 `xops sz` 是零配置独立子命令，放上去直接就能用。

2. **登录远程后，直接敲 `xops rz` 或 `xops sz <文件>`**：
   - 如果 `xops` 已经放进 `PATH`（比如 `/usr/local/bin/xops` 或 `~/.local/bin/xops`），直接敲 `xops rz` / `xops sz app.log`。
   - 如果没放进 `PATH`，直接写路径就行，例如 `~/xops rz`、`~/bin/xops rz` 或 `./xops sz app.log`。

3. **（可选）习惯直接敲 `rz` / `sz`？在远程加一句别名**：

   把下面这行加到远程的 `~/.bashrc` 或 `~/.zshrc` 里（按实际路径调整）：

   ```bash
   alias rz='xops rz' sz='xops sz'
   # 如果 xops 不在 PATH 里，写成具体路径，例如：
   # alias rz='~/bin/xops rz' sz='~/bin/xops sz'
   ```

   > **注意：不要用 `ln -s xops rz` 建软链！** `xops` 是按子命令而不是按程序名（`argv[0]`）分发的，建软链不会变成 `rz`，请使用上面的 `alias`。

4. **（补充）如果你用单条命令行 `xops zmodem send` / `recv`**：
   只要加上 `--remote-cmd` 告诉 XOps 远程改调 `xops` 即可：

   ```bash
   # 上传（如需覆盖远程同名文件，把 -y 写在 --remote-cmd 里）
   xops zmodem send --remote-cmd "xops rz" web-01 ./release.tgz --remote-dir /tmp
   xops zmodem send --remote-cmd "~/bin/xops rz -y" web-01 ./release.tgz --remote-dir /tmp

   # 下载（recv 会自动把远程文件名以 -- <file> 拼在 --remote-cmd 后面）
   xops zmodem recv --remote-cmd "xops sz" web-01 /var/log/app.log -d ./downloads
   ```

## 2. 30 秒上手：在 `xops ssh` / `xops tui` 里直接传文件

只要你用的是 `xops ssh`（含 `xops ssh --sudo` / `--priv` 提权会话和 `xops mux` 多路复用会话），或者在 `xops tui` 里按 `Enter` 打开的交互式 SSH 终端，内联 ZMODEM **默认就是开着的**。

### 上传文件（你的电脑 → 远程服务器）

```bash
# 第 1 步：正常连上服务器
xops ssh web-01

# 第 2 步：在远程切到想放文件的目录，直接敲上传命令
cd /tmp
rz              # 远程装了 lrzsz 时敲这个
# 或：
xops rz         # 远程没装 lrzsz、放了 xops 二进制时敲这个（不在 PATH 则敲 ~/bin/xops rz）
```

敲下回车后，你的本地电脑会自动弹出文件选择器（桌面系统弹原生窗口，纯终端自动显示内置文件浏览器）。选中一个或多个文件确认，文件就会传到远程当前目录，传完自动回到远程命令行。

### 下载文件（远程服务器 → 你的电脑）

```bash
# 在远程终端里直接指定要下载的文件（可一次传多个）
sz /var/log/app.log               # 远程装了 lrzsz 时
# 或：
xops sz /var/log/app.log          # 远程放了 xops 二进制时
```

接下来你的本地终端会先问一句确认，防误触发也防安全风险：

- **下载确认提示**：`[y]es / [n]o / [a]ll / [c]ancel`
  - 按 `y` 下载当前文件，`n` 跳过这一个，`a` 这次剩下的全部放行，`c` 取消整次下载。
- **本地已有同名文件时**：`[o]verwrite / [r]ename / [u]resume / [s]kip / [a]ll / [c]ancel`
  - 依次对应：覆盖（`o`）、自动改名保存（`r`）、断点续传（`u`，仅当现有文件可续传时出现）、跳过（`s`）、覆盖本次及后续全部同名文件（`a`）、取消（`c`）。
- **传到一半不想传了？** 直接按 **`Ctrl+C`** 即可干净取消并恢复远程终端提示符，不用担心卡死或满屏乱码。

> 下载的文件默认保存在**你启动 `xops` 时的当前目录**；如果想固定存到 `~/Downloads`，可以在命令行传 `--zmodem-dir ~/Downloads`，或在 [第 6 节](#_6-配置文件默认值与安全保护) 的 `config.yaml` 中统一设好。

### 临时改本次会话的 ZMODEM 行为（`xops ssh` 与 `xops tui` 共用）

下面 6 个标志在 `xops ssh` 和 `xops tui` 里完全通用（传给 `xops tui` 时，会自动带入你在 TUI 里按 `Enter` 打开的每一次 SSH 会话）：

```bash
# 指定本地下载目录，并强制使用内置终端文件浏览器
xops ssh --zmodem-dir ~/Downloads --zmodem-picker tui web-01

# 下载时不逐个询问确认，遇同名文件自动重命名
xops ssh --zmodem-no-confirm --zmodem-overwrite rename web-01

# 本次会话临时关闭内联 ZMODEM
xops ssh --no-zmodem web-01

# 显式强制启用（若底层复用了原生 OpenSSH ControlMaster 会明确报错而不是静默跳过）
xops ssh --zmodem -S none web-01

# 配合 XOps 自带的 xops mux 多路复用同样完整支持内联 rz/sz
xops mux start -f -S /tmp/xops-mux-web01.sock web-01 && xops ssh -S /tmp/xops-mux-web01.sock web-01

# 启动 TUI 并为所有 Enter 打开的 SSH 会话预设下载目录与断点续传
xops tui --zmodem-dir ~/Downloads --zmodem-picker tui --zmodem-overwrite resume
```

| 标志 | 可选值 | 作用 |
| --- | --- | --- |
| `--zmodem` / `--no-zmodem` | 布尔（互斥） | 本次强制开启或关闭内联 ZMODEM；显式 `--zmodem` 在原生 `/usr/bin/ssh` ControlMaster 直连 TTY 上严格失败关闭（`zmodem_unsupported_direct_tty`） |
| `--zmodem-dir <dir>` | 路径（支持 `~/`） | 临时指定本地下载目录（同时也是上传选文件时的默认起始目录） |
| `--zmodem-picker <mode>` | `auto` \| `native` \| `tui` \| `prompt` | 指定远程 `rz` 触发时本机用哪种方式选文件 |
| `--zmodem-overwrite <mode>` | `ask` \| `no-clobber` \| `rename` \| `force` \| `overwrite` \| `resume` | 指定本地同名文件处理方式（`overwrite` 与 `force` 等价，连字符 `-` 和下划线 `_` 通用） |
| `--zmodem-no-confirm` | 布尔 | 跳过内联 `sz` 下载前的逐文件 `[y/n/a/c]` 确认提示 |

## 3. 选文件时为什么有时弹窗、有时是终端界面？（三级文件选择器）

远程执行 `rz` 时，XOps 默认（`file_picker: auto`）会根据你当前所处的环境自动挑最顺手的选文件方式：

- **在 Windows / macOS / Linux 桌面本机终端里**：直接弹出你熟悉的系统文件选择框。
- **通过 SSH 嵌套登录、无图形界面（headless）服务器、或某些无桌面环境**：XOps 会自动避开桌面弹窗，无缝切到内置的**终端 TUI 文件浏览器**——这样绝不会出现“窗口弹到看不见的桌面导致终端假死”的尴尬。
- **极简哑终端（`TERM=dumb`）**：再退一步，让你直接在终端里输入文件路径即可。

| 档位 | 模式值 | 什么时候触发与底层实现 |
| --- | --- | --- |
| **第 1 级：系统原生桌面弹窗** | `native` | 仅在检测到本地交互式桌面时启用：**Windows** 直接调用 `comdlg32.dll` 的 Win32 `GetOpenFileNameW`（无外部子进程）；**macOS** 调用 `/usr/bin/osascript` 静态 AppleScript；**Linux / FreeBSD** 依次尝试 XDG Desktop Portal（`org.freedesktop.portal.FileChooser.OpenFile`，经受验 D-Bus 会话总线）→ `zenity` → `kdialog`（全程零 Shell 拼接） |
| **第 2 级：终端 TUI 文件浏览器** | `tui` | 纯 Go Bubble Tea v2 交互式文件浏览器，适合无头主机、嵌套 SSH、`tmux`/`screen` 或纯键盘终端党（遇 `TERM=dumb` 或非 TTY 时跳过） |
| **第 3 级：极简路径输入提示** | `prompt` | 在 `TERM=dumb` 或极简终端里直接输入单个或多个本地文件路径（含空格路径可用引号包裹） |

几个贴心细节：

- **`auto` 自动回退顺序**：按 `native` → `tui` → `prompt` 依次尝试。**如果你在弹窗或浏览器里主动点了“取消”或按 `Esc`，XOps 会直接取消本次 `rz` 回到远程 Shell，不会烦人地再弹下一级选择器。**
- **远程与无头环境自动避坑**：只要检测到 `SSH_CONNECTION`、`SSH_CLIENT` 或 `SSH_TTY`（你是 SSH 连到这台机子上的），或者 Linux/FreeBSD 没有 `WAYLAND_DISPLAY` 和 `DISPLAY`，或者 Windows 处于 `SESSIONNAME=services` / 非可见窗口站，就会自动跳过第 1 级桌面弹窗。
- **手动指定档位绝不糊弄**：如果你显式传了 `--zmodem-picker native` / `tui` / `prompt`，而该档位在当前环境不可用，XOps 会直接提示原因并中止，不会悄悄回退。

### 第 2 级终端文件浏览器快捷键

| 按键 | 作用 |
| --- | --- |
| `↑`/`↓` 或 `j`/`k` | 上下移动光标 |
| `Enter` | 打开高亮目录，或直接选中当前常规文件开始上传 |
| `Backspace` 或 `h` | 返回上一级目录 |
| `Space` | 勾选 / 取消勾选多个常规文件（会显示 `[x]` 和已选数量） |
| `/` | 实时输入关键词过滤当前目录（`Enter` 确定，`Esc` 清空过滤） |
| `.` | 显示 / 隐藏以 `.` 开头的隐藏文件 |
| `g` | 手动输入目录路径快速跳转（`Enter` 前往，`Esc` 取消） |
| `s` 或 `Ctrl+D` | 确认多选列表并开始上传 |
| `Esc` | 取消选择并中止本次 `rz` |

> 浏览器里会用 `[目录]`/`[DIR]`、`[链接]`/`[LINK]`、`[特殊]`/`[OTHER]` 标出非普通文件，仅允许选择已存在的常规文件。

## 4. 不进交互终端，一条命令传文件（`xops zmodem send` / `recv`）

如果你不想进交互式 Shell，或者想在脚本、CI、提权场景里用一条命令完成 ZMODEM 传输（还支持 `--json` 输出结构化摘要），直接用 `xops zmodem send`（别名 `upload`）和 `xops zmodem recv`（别名 `download`）。

### 远程已经装了 `lrzsz`（默认）

```bash
# 上传本地文件到远程目录（默认走 8-bit 纯净 SSH exec 通道，远程自动调用 rz）
xops zmodem send web-01 ./release.tgz --remote-dir /opt/releases
xops zmodem send -y web-01 ./a.bin ./b.bin --remote-dir /tmp    # -y 覆盖远程同名文件

# 下载远程文件到本地目录，并开启带校验的断点续传（远程自动调用 sz）
xops zmodem recv web-01 /var/log/app.log -d ./downloads --resume
```

### 远程没装 `lrzsz`，只放了单文件 `xops`（加 `--remote-cmd`）

```bash
# 上传：指定远程调用 xops rz（如需覆盖远程同名文件或转义控制字符，把 -y / -e 写在 --remote-cmd 里）
xops zmodem send --remote-cmd "xops rz" web-01 ./artifact.tar.gz --remote-dir /tmp
xops zmodem send --remote-cmd "~/bin/xops rz -y" web-01 ./artifact.tar.gz --remote-dir /tmp

# 下载：指定远程调用 xops sz（位置参数里的远程文件会自动以 -- <quoted-files...> 追加在后面）
xops zmodem recv --remote-cmd "xops sz" web-01 /var/log/app.log -d ./logs
```

> **提示**：`xops zmodem recv` 指定 `--remote-cmd` 时，位置参数 `<remote-file...>` 是可选的（例如远程脚本自己决定要发哪些文件）；同时传入远程文件路径时，XOps 会安全地 POSIX 转义后以 `-- <files...>` 追加到自定义命令末尾。

### 常见进阶用法：PTY、显式提权与 `--json`

```bash
# 远程跳板机强制要求 PTY 或链路会吞控制字符时：--pty 会分配远程 PTY 并自动启用 ESCCTL 转义（可配 --term）
xops zmodem send --pty --term xterm-256color bastion ./patch.bin --remote-dir /tmp

# 显式提权读写受限路径，并输出 --json 摘要（含 operation_id / trace_id / files / bytes_transferred / remote_stderr）
xops zmodem recv --sudo web-01 /var/backups/db.dump -d ./backups --rename --json
xops zmodem send --priv --password-ref offline/web01-sudo web-01 ./app.conf --remote-dir /etc/app --json
```

### 默认行为与常用标志补充

- **默认通道 vs. `--pty`**：默认经 SSH `exec` 通道执行远端 `rz [-e] [-y]`（`send`）或 `sz [-e] -- <files...>`（`recv`），无需 PTY 即可保持 8-bit 纯净；若远端强制要求 PTY，传入 `--pty` 会分配远程 PTY 并自动开启控制字符转义（`ESCCTL`）。
- **确认与同名冲突默认值**：
  - 因为你是明确敲的下载命令，`xops zmodem recv` 默认跳过逐文件确认（等价 `--no-confirm`）；想逐文件确认可显式加 `--confirm`（与 `--no-confirm` 互斥）。
  - 在非交互环境（`--json`、`BatchMode=yes` 或非 TTY `stdin`）下，如果没有手动指定 `-f`/`--rename`/`--resume` 且配置为 `overwrite: ask`，会自动降级为安全的 `no_clobber`（跳过已有文件，不静默覆盖）。
- **上传软链策略**：`xops zmodem send`（及 `xops sz`）默认 `--symlink-policy reject`，按需可选 `contained_relative` 或 `follow_operator_source`。
- **完整标志支持**：涵盖常用 OpenSSH 选项（`-p`/`-P`/`--port`、`-l`/`--user`、`-i`/`--identity`、`-J`/`--jump`、`-o`、`-c`、`-4`/`-6`）、显式提权（`--priv`/`--sudo`/`--su`/`--doas`/`--privilege*`/`--password-ref`/`--prompt-password`）、`--remember`/`--no-remember`/`--alias`、调优与限额标志（`-w`/`--window`、`--block-size`、`--timeout`、`--no-progress`、`-v`/`-q`、`--json`；`recv` 另支持 `--max-bytes`、`--max-files`），完整语法见 [CLI 命令参考](../reference/#zmodem、rz、sz)。

## 5. 把 `xops rz` / `xops sz` 当成独立工具用（零配置替代 `lrzsz`）

`xops rz` 和 `xops sz`（也可写为 `xops zmodem rz` / `xops zmodem sz`）会直接通过本机标准输入输出（`stdin`/`stdout`）运行内置 ZMODEM 协议引擎：

```bash
# 在没执行过 xops init、没有任何 config.yaml 的服务器或容器上直接运行
xops rz -d ./incoming --resume
xops rz -y -e -d /tmp/drop
xops sz ./report.pdf
xops sz -e -w 65536 ./a.bin ./b.bin

# 接入自定义管道或外部传输通道时，关闭自动 raw TTY 切换
xops rz --no-raw-tty -d ./incoming < wire_in > wire_out
xops sz --no-raw-tty -q ./payload.bin < wire_in > wire_out
```

- **彻底免初始化、零配置**：**不读取也不要求 `~/.xops/config.yaml`**，不初始化引擎也不碰凭据库。把单个 `xops` 二进制丢到任意 Linux / macOS / Windows / FreeBSD 机器上，立刻就是一套免装 `lrzsz` 的 ZMODEM 服务端。
- **不挑客户端**：除了配合本地 `xops ssh` / `xops tui` / `xops zmodem` 使用，也完全兼容 **iTerm2、Tabby、SecureCRT、Xshell** 等任何支持 ZMODEM 的终端软件。
- **自动 raw TTY 与管道兼容**：连接交互式终端时自动切入 raw TTY，退出或中途异常也会可靠恢复终端设置；遇到管道重定向或传入 `--no-raw-tty` 时自动按纯二进制流运行。
- **协议流与进度彻底隔离**：`stdout` 只输出纯净的二进制 ZMODEM 协议字节，进度条和结果摘要全走 `stderr`（加 `-q`/`--quiet` 可完全静音 `stderr`）。正因为 `stdout` 承载二进制流，`xops rz` / `xops sz` 明确拒绝 `--json`（退出码 `2`）。
- **开箱安全默认值**：`xops rz` 默认保存到当前目录（`-d`/`--dir` 可改），默认 `overwrite: no_clobber`（遇到同名跳过，不从协议 `stdin` 读取交互确认；可用 `-y`/`-f`/`--overwrite`/`--force`、`--rename`、`--resume` 覆写）；接受 `-b`/`--binary` 作为 GNU `lrzsz` 兼容选项（ZMODEM 始终以 8-bit 二进制模式传输）；`xops sz` 默认 `--symlink-policy reject`。

## 6. 配置文件默认值与安全保护

### 为什么默认下载前会让我按 `y` 确认？

你在远程终端里执行 `cat` 看日志、或者连接一台不受信任的机器时，屏幕输出里万一混入一段伪造的 ZMODEM 起始帧头，没有保护的终端客户端就可能悄悄往你的电脑里写文件甚至覆盖现有文件。

所以 XOps 在交互式 SSH 里默认开启 **`confirm_download: true`** 和 **`overwrite: ask`**——任何远程发起的下载都必须你亲手确认，绝不偷偷落盘。

### 在 `~/.xops/config.yaml` 中设置个人默认值

如果你常用 ZMODEM（比如想默认把文件都下载到 `~/Downloads`），可以在 `~/.xops/config.yaml` 顶层加上 `zmodem:` 段（完整约束见 [配置参考](../reference/config#zmodem-顶层-zmodem-配置)）：

```yaml
zmodem:
  enabled: true
  download_dir: ~/Downloads       # 省略时默认当前目录 '.'；支持 ~/
  confirm_download: true          # 内联 sz 默认逐文件确认，防恶意输出注入
  overwrite: ask                  # ask | no_clobber | rename | force | resume
  file_picker: auto               # auto | native | tui | prompt
  escape_ctrl_chars: false
  max_file_size: 10737418240      # 10 GiB
  max_files: 1024
  window_size: 0                  # 0=流式，或 1024..1048576
  block_size: 0                   # 0=自适应，或 64..8192
  handshake_timeout: 30s          # [100ms, 10m]
  idle_timeout: 60s               # [100ms, 1h]
```

### 核心安全护栏与协议边界

1. **防恶意终端输出注入**：
   - 仅当完整的 `ZHEX` `ZRINIT`/`ZRQINIT` 帧头通过 CRC-16 校验后才会触发接管，且**拒收并绝不执行 `ZCOMMAND`** 远端命令帧。
   - 内联下载默认启用 `confirm_download: true` 与 `overwrite: ask`；展示未信任的远程文件名之前，会经 `DisplaySafeName` 剥离全部 ANSI/VT 转义序列、控制字符与 Unicode Bidi 欺骗字符。
2. **严格文件名净化与路径禁锢**：
   - 远程 `ZFILE` 发来的文件名一律净化为单段相对文件名并禁锢在 `download_dir` 内：拒绝空/空白名、`/` 与 `\` 路径分隔符、`.` 与 `..` 穿越段、非法 UTF-8、NUL/控制/格式/Bidi 字符、`> 255` 字节超长名，以及 Windows 保留设备名（`CON`、`PRN`、`AUX`、`NUL`、`COM1..COM9`、`LPT1..LPT9`）、非法字符与末尾点/空格；违规直接中止并报 `zmodem_invalid_filename`。
3. **接收零符号链接跟随（`ScopedRootFS`）**：
   - 本地写入全程通过不可越界的 `ScopedRootFS` 落盘到随机命名的暂存文件（`.xops-zmodem-<hex>.part`），校验完成后原子替换；若目标位置存在符号链接或非常规文件（目录、FIFO、设备文件等），直接拒绝并报 `symlink_rejected` / `not_regular_file`。上传侧默认 `--symlink-policy reject`。
4. **门控与 `audit.jsonl` 审计**：
   - 独立 `xops zmodem send`/`recv`（`zmodem_send`/`zmodem_recv` 与逐文件 `zmodem_send_file`/`zmodem_recv_file`）和交互内联传输（`zmodem_inline_upload`/`zmodem_inline_download`）均会向 `~/.xops/audit.jsonl` 同步记录脱敏文件名、字节数、续传偏移、状态与 SHA-256 摘要；关键审计写失败时立即熔断中止会话（`engine_halted`）。
5. **自动化与非交互环境物理禁用**：
   - 在 **MCP 服务端（`xops mcp serve`）**、`--policy strict_agent`、非 TTY 会话、SSH 子系统（`-s`）以及 `BatchMode=yes` 下，内联 ZMODEM 在引擎与装配层被物理禁用（MCP 下 `zmodem:` 强制解析为 `DisabledConfig()`）。
6. **32 位 `4 GiB - 1` 断点续传偏移上限**：
   - 从偏移 `0` 开始的新传输最高支持 `10 GiB`（`max_file_size` 上限）；但受 ZMODEM 协议头 32 位无符号位置字段限制，**断点续传偏移上限为 `4,294,967,295` 字节（`4 GiB - 1`）**。若本地已有部分文件超过该上限并请求 `--resume`，引擎会严格失败关闭并报 `zmodem_resume_offset_overflow`（绝不发生 32 位回绕覆盖）。
7. **原生 `/usr/bin/ssh` ControlMaster（`UsesDirectNativeTTY`）限制**：
   - 复用系统原生 `/usr/bin/ssh -M` 套接字打开的交互式 PTY 会话采用直接 TTY 透传（`UsesDirectNativeTTY`），XOps 无法拦截其中的字节流：
     - 仅由配置默认开启内联 ZMODEM 时，XOps 会输出一条诊断提示并跳过内联 ZMODEM，继续正常 SSH 会话；
     - 显式传入 `--zmodem`（在 `xops ssh` 或 `xops tui`）或经原生 Master 执行 `xops zmodem send`/`recv` 时，严格失败关闭并返回 **`zmodem_unsupported_direct_tty`**；
     - **解决方法**：单次加 `-S none` 或 `-o ControlMaster=no` 绕过原生 Master，或改用 XOps 自带的 `xops mux start` 多路复用（完整支持内联与独立 ZMODEM）。

## 7. 常见问题与排障

| 现象 / 报错 | 原因与解决方法 |
| --- | --- |
| **远程提示 `rz: command not found` 或 `sz: command not found`** | **远程还没装 ZMODEM 端程序**（本地 XOps 已经内置，不用装）。二选一解决：<br>1. 有包管理器直接装 `lrzsz`（如 `sudo apt install -y lrzsz`、`sudo dnf install -y lrzsz`、`apk add lrzsz`、`brew install lrzsz`、`pkg install lrzsz`）；<br>2. 没 `root` / 离线 / 装不了 `lrzsz` 时，直接把单文件 `xops` 放到远程并加执行权限，**不用跑 `xops init`**，直接敲 `xops rz` / `xops sz <文件>`（可在远程设 `alias rz='xops rz' sz='xops sz'`，切勿用 `ln -s`；单条命令行则加 `--remote-cmd "xops rz"` / `"xops sz"`）。详见 [第 1 节](#_1-开始前要装什么-本地零安装-远程二选一) |
| 敲了 `rz` 后没有弹出桌面文件选择窗口 | 如果你是通过 SSH 连到当前终端（存在 `SSH_CONNECTION`/`SSH_CLIENT`/`SSH_TTY`）或在无桌面环境，XOps 会自动改用第 2 级内置终端浏览器或第 3 级路径提示；也可以显式传 `--zmodem-picker tui` 或 `--zmodem-picker prompt` |
| 报错 `zmodem_unsupported_direct_tty` | 当前会话复用了系统原生 `/usr/bin/ssh` ControlMaster 直连 TTY。请改用 **`-S none`** / **`-o ControlMaster=no`**，或改用 XOps 自带的 **`xops mux start`** |
| 传输卡顿、频繁报校验错误（`zmodem_checksum`）或 7-bit / 串口 / 跳板机乱码 | 链路过滤或吞掉了 XON/XOFF/DLE 等控制字符。请加 **`-e` / `--escape-ctrl`**（或在 `config.yaml` 设 `zmodem.escape_ctrl_chars: true`）；独立 `zmodem send`/`recv` 经 PTY 跳板转发时请加 **`--pty`**（自动开启 `ESCCTL`） |
| 慢速高延迟链路超时（`zmodem_timeout`）或吞吐抖动 | 启用有界滑动窗口（如 **`-w 65536`** 或 **`-w 16384`**），必要时固定较小子包（`--block-size 1024`），并适当调高 `--timeout` 或 `zmodem.idle_timeout` |
| 远程 `rz`/`sz` 卡住或终端残留乱码 | 正在传输时直接按 **`Ctrl+C`**，XOps 会自动发送取消序列并清理回显恢复提示符；如果在 XOps 接管之外卡死，可连按 5 次 `Ctrl+X`（`5×CAN`）再执行 `reset` |
| 续传超过 4 GiB 的文件报错 `zmodem_resume_offset_overflow` | ZMODEM 协议头只支持 32 位偏移（最大 `4 GiB - 1`）。请改用 `-f` 重新全量传输，或在支持 SFTP 的主机上改用 `xops scp --resume` |

## 8. 进阶：底层协议与中继机制速览

> 日常使用无需关心本节；如果你在排查复杂跳板链路或评估协议实现，以下是 XOps 内置 ZMODEM 引擎与内联中继的关键机制。

### 协议引擎特性

- **纯 Go 零外部依赖**：本机无需安装任何外部二进制，完整兼容 GNU `lrzsz`（`rz` / `sz`）以及 `xops rz` / `xops sz` 自托管互通。
- **双级帧校验**：默认协商 32 位 CRC（`ZBIN32` / `CANFC32`），对端不支持时自动回退 16 位 CRC（`ZBIN` / `ZHEX`）。
- **ZDLE 编解码与控制字符转义**：支持标准 ZDLE 帧定界，并可通过 `-e` / `--escape-ctrl` 或 `zmodem.escape_ctrl_chars: true` 开启 `ESCCTL` 全控制字符转义，穿越过滤控制字节的 7-bit 串口、跳板机或 PTY 链路。
- **流式与滑动窗口双模式**：
  - `window_size: 0`（默认）：高速流式发送，同时每隔 `32 KiB` 自动插入 `ZCRCQ` 检查点，防止高速发送淹没弱链路。
  - `window_size: 1024..1048576`（`1 KiB..1 MiB`）：启用有界滑动窗口流控（CLI 可用 `-w` / `--window` 按次覆盖）。
  - `block_size: 0`（默认）：自适应子包块大小（起始 `1024 B`，在 `256..8192 B` 间随链路质量动态调整）；也可显式固定在 `64..8192 B`。
- **带校验的断点续传（`ZCRC` + `ZRPOS`）**：续传前先计算本地已有前缀的 IEEE CRC-32 与对端通过 `ZCRC` 核验，校验一致后才从 `ZRPOS` 指定偏移续写，防止同名不同内容的静默拼接损坏。
- **可恢复取消协议**：检测到对端 5×`CAN`（`0x18`）或用户中止时发送标准取消序列（`8×CAN + 10×BS + NUL`），并有界排空取消回显噪声，无损保留恢复后的远端 Shell 提示符。

### 交互会话三阶段单所有权无缝接管

1. **零延迟检测（Raw 正常终端态）**：普通终端输出（包含 `*` 与 `**`）直接零缓冲透传，仅在看到 `*\x18`（`ZPAD` + `ZDLE`）时启动上限 `24 B` / `500ms` 的有界嗅探，且仅在完整 `ZHEX` 帧头通过 CRC-16 校验（`ZRINIT` 对应上传、`ZRQINIT` 对应下载）后才切换阶段。
2. **文件选择与下载确认（Cooked 交互态 + 心跳保活）**：安全交还本机终端至 Cooked 模式运行文件选择器或确认提示，后台单一 `RemoteHeartbeatKeeper` 协程吸收远端周期性 `ZRINIT`/`ZFILE` 重试帧；若远端主动发送 5×`CAN`/`ZABORT` 或断连（EOF），选择器与提示会立即解除阻塞。
3. **受控活跃传输（Raw 传输态）**：流式渲染进度至本机终端并支持按 **`Ctrl+C`** 随时干净取消；传输完成或取消后自动恢复正常交互 Shell。

## 相关文档

- [SSH、隧道与多路复用](./ssh)
- [SFTP 与 SCP 文件传输](./sftp)
- [终端工作台 (TUI)](./tui)
- [配置参考](../reference/config)
- [CLI 命令参考](../reference/)
- [故障排查](../troubleshooting/)
