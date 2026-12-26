# ZMODEM 与 `rz`/`sz` 文件传输

XOps 内置纯 Go、零外部依赖的 ZMODEM 协议引擎，用于在无 `sftp-server` 的跳板机、容器、受限网络设备或嵌入式主机上可靠传输文件，也支持在交互式 SSH / TUI 会话中直接敲 `rz` / `sz` 零切换传文件，或通过免配置的 `xops rz` / `xops sz` 在任意主机上替代 GNU `lrzsz`。

### 传输方式选择

| 场景 | 推荐入口 | 特点 |
| --- | --- | --- |
| 在活跃的交互式 SSH 或 TUI 终端中随手上传/下载 | `xops ssh` / `xops tui` 内直接运行远端 `rz` / `sz` | 零延迟流式检测、三级本地文件选择器、写前确认与 `Ctrl+C` 可中断恢复 |
| 脚本化、可提权、可输出 `--json` 的远端 ZMODEM 传输 | `xops zmodem send` / `xops zmodem recv` | 默认 8-bit 纯净 SSH exec 通道（按需 `--pty`）、支持 `--remote-dir` / `--remote-cmd` / `--resume` / 显式提权 |
| 远端未安装 GNU `lrzsz`，或经本机 stdin/stdout 管道直传 | `xops rz` / `xops sz`（别名 `xops zmodem rz` / `sz`） | **无需 `xops init` 或 `config.yaml`**，自动切换 raw TTY 并于退出恢复，`stderr` 进度与 `stdout` 协议流彻底隔离 |
| 目标已启用 `sftp-server` 且需递归目录、并行分片或文本补丁 | `xops scp` / `xops sftp` | 见 [SFTP 与 SCP 文件传输](./sftp) |

## 1. 协议引擎特性

- **纯 Go 零外部依赖**：无需本机安装 `lrzsz` 或其他二进制即可发起和接收 ZMODEM 传输，并完整兼容 GNU `lrzsz`（`rz` / `sz`）以及 `xops rz` / `xops sz` 自托管互通。
- **双级帧校验**：默认协商 32 位 CRC（`ZBIN32` / `CANFC32`），对端不支持时自动回退 16 位 CRC（`ZBIN` / `ZHEX`）。
- **ZDLE 编解码与控制字符转义**：支持标准 ZDLE 帧定界，并可通过 `-e` / `--escape-ctrl` 或 `zmodem.escape_ctrl_chars: true` 开启 `ESCCTL` 全控制字符转义，穿越吞吐控制字符的 7-bit 串口、跳板机或 PTY 链路。
- **流式与滑动窗口双模式**：
  - `window_size: 0`（默认）：高速流式发送，同时每隔 `32 KiB` 自动插入 `ZCRCQ` 检查点，防止高速发送淹没弱链路。
  - `window_size: 1024..1048576`（`1 KiB..1 MiB`）：启用有界滑动窗口流控（CLI 可用 `-w` / `--window` 按次覆盖）。
  - `block_size: 0`（默认）：自适应子包块大小（起始 `1024 B`，在 `256..8192 B` 间随链路质量动态调整）；也可显式固定在 `64..8192 B`。
- **带校验的断点续传（`ZCRC` + `ZRPOS`）**：续传前先计算本地已有前缀的 IEEE CRC-32 与对端通过 `ZCRC` 核验，校验一致后才从 `ZRPOS` 指定偏移续写，防止同名不同内容的静默拼接损坏。
- **可恢复取消协议**：检测到对端 5×`CAN`（`0x18`）或用户中止时发送标准取消序列（`8×CAN + 10×BS + NUL`），并有界排空取消回显噪声，无损保留恢复后的远端 Shell 提示符。

## 2. 交互式 SSH 与 TUI 内联 `rz`/`sz`

在交互式 PTY 会话中（包括普通 `xops ssh`、显式提权 `xops ssh --sudo` / `--priv`、XOps 自带 `xops mux` 多路复用会话以及 `xops tui` 按 `Enter` 接管的 SSH 会话），内联 ZMODEM 默认开启（受 `config.yaml` 的 `zmodem.enabled` 控制）：

```bash
# 1. 进入交互式 SSH（含显式提权或 XOps ControlMaster 复用会话）
xops ssh web-01
xops ssh --sudo web-01
xops mux start -f -S /tmp/xops-mux-web01.sock web-01 && xops ssh -S /tmp/xops-mux-web01.sock web-01

# 2. 在远端 Shell 中直接触发上传或下载：
#    远端执行 rz -> 本机自动弹出文件选择器上传所选文件
#    远端执行 sz /var/log/app.log -> 本机提示确认后下载到本地下载目录
```

### 按会话覆写标志（`xops ssh` 与 `xops tui` 共用）

以下标志在 `xops ssh` 与 `xops tui` 中完全一致（在 `xops tui` 中传入时，自动透传到按 `Enter` 接管的每次交互式 SSH 会话）：

```bash
# 指定本地下载目录与强制终端 TUI 文件选择器
xops ssh --zmodem-dir ~/Downloads --zmodem-picker tui web-01

# 跳过逐文件下载确认并默认遇同名自动重命名
xops ssh --zmodem-no-confirm --zmodem-overwrite rename web-01

# 显式强制启用（若底层为原生 OpenSSH ControlMaster 直接 TTY 会显式报错，绝不静默跳过）
xops ssh --zmodem -S none web-01

# 本次会话完全禁用内联 ZMODEM
xops ssh --no-zmodem web-01

# 启动 TUI 并为所有 Enter 接管的 SSH 会话预设 ZMODEM 参数
xops tui --zmodem-dir ~/Downloads --zmodem-picker tui --zmodem-overwrite resume
```

| 标志 | 取值 | 说明 |
| --- | --- | --- |
| `--zmodem` / `--no-zmodem` | 布尔（互斥） | 强制启用或禁用内联 ZMODEM 拦截；显式 `--zmodem` 在原生 `/usr/bin/ssh` ControlMaster 直连 TTY 上严格失败关闭（`zmodem_unsupported_direct_tty`） |
| `--zmodem-dir <dir>` | 路径（支持 `~/`） | 覆写本地下载目录（同时作为文件选择器的默认起始目录） |
| `--zmodem-picker <mode>` | `auto` \| `native` \| `tui` \| `prompt` | 覆写远端 `rz` 触发时的本地文件选择器档位 |
| `--zmodem-overwrite <mode>` | `ask` \| `no-clobber` \| `rename` \| `force` \| `overwrite` \| `resume` | 覆写下载同名冲突策略（`overwrite` 为 `force` 别名，连字符与下划线等价） |
| `--zmodem-no-confirm` | 布尔 | 跳过内联 `sz` 下载前的逐文件确认提示 |

### 三阶段单所有权无缝接管

1. **零延迟检测（Raw 正常终端态）**：普通终端输出（包含 `*` 与 `**`）直接零缓冲透传，仅在看到 `*\x18`（`ZPAD` + `ZDLE`）时启动上限 `24 B` / `500ms` 的有界嗅探，且仅在完整 `ZHEX` 帧头通过 CRC-16 校验（`ZRINIT` 对应上传、`ZRQINIT` 对应下载）后才切换阶段。
2. **文件选择与下载确认（Cooked 交互态 + 心跳保活）**：安全交还本机终端至 Cooked 模式运行文件选择器或下载/覆盖确认提示，后台单一 `RemoteHeartbeatKeeper` 协程吸收远端周期性 `ZRINIT`/`ZFILE` 重试帧；若远端主动发送 5×`CAN`/`ZABORT` 或断连（EOF），选择器与提示会立即解除阻塞。
   - 下载确认提示：`[y]es / [n]o / [a]ll / [c]ancel`
   - 同名文件冲突提示：`[o]verwrite / [r]ename / [u]resume / [s]kip / [a]ll / [c]ancel`（仅当现有文件可续传时提供 `[u]resume`）
3. **受控活跃传输（Raw 传输态）**：流式渲染进度至本机终端并支持按 **`Ctrl+C`** 随时干净取消；传输完成或取消后自动恢复正常交互 Shell。

## 3. 三级本地文件选择器

远端执行 `rz` 时，本机根据 `zmodem.file_picker`（默认 `auto`）或 `--zmodem-picker` 选择本地文件，仅允许选择已存在的常规文件：

| 级别 | 模式值 | 触发条件与实现后端 |
| --- | --- | --- |
| **Tier 1：系统原生桌面弹窗** | `native` | 仅在检测到本地交互桌面会话时启用：**Windows** 调用 `comdlg32.dll` 的 Win32 `GetOpenFileNameW`（无外部子进程）；**macOS** 调用 `/usr/bin/osascript` 静态 AppleScript；**Linux / FreeBSD** 依次尝试 XDG Desktop Portal（`org.freedesktop.portal.FileChooser.OpenFile`，经受验 D-Bus 会话总线）→ `zenity` → `kdialog`（全程零 Shell 拼接） |
| **Tier 2：终端 TUI 文件浏览器** | `tui` | 纯 Go Bubble Tea v2 交互式文件浏览器，适用于无头环境、嵌套 SSH、`tmux`/`screen` 或纯终端工作流（`TERM=dumb` 或非 TTY 时自动跳过） |
| **Tier 3：极简终端路径提示** | `prompt` | 在 `TERM=dumb` 或极简终端中通过文本提示输入单个或多个本地路径（支持引号包裹含空格路径） |

- **`auto` 级联回退**：依次尝试 `native` → `tui` → `prompt`。**用户主动取消选择（点“取消”或按 `Esc`）绝不继续向下回退**，而是立即向远端发送取消序列返回 Shell。
- **自动无头与远程会话抑制**：只要环境中存在 `SSH_CONNECTION`、`SSH_CLIENT` 或 `SSH_TTY`（通过 SSH 连入本机），或 Linux/FreeBSD 缺少 `WAYLAND_DISPLAY` 与 `DISPLAY`，或 Windows 处于 `SESSIONNAME=services` / 非可见窗口站，Tier 1 桌面弹窗会自动关闭并直接落入 Tier 2 / Tier 3，防止弹窗误弹到无人值守的远端桌面。
- **显式模式严格失败关闭**：手动指定 `--zmodem-picker native` / `tui` / `prompt` 时，若该级不可用不会静默回退，而是直接中止上传并提示原因。

### Tier 2 终端文件浏览器快捷键

| 按键 | 作用 |
| --- | --- |
| `↑`/`↓` 或 `j`/`k` | 上下移动光标 |
| `Enter` | 进入高亮目录，或直接确认选中当前常规文件 |
| `Backspace` 或 `h` | 返回上级目录 |
| `Space` | 多选勾选 / 取消勾选常规文件（显示 `[x]` 与已选计数） |
| `/` | 进入实时过滤模式（`Enter` 应用，`Esc` 清除过滤） |
| `.` | 切换显示 / 隐藏点文件（`.` 开头隐藏文件） |
| `g` | 输入目标目录路径快速跳转（`Enter` 前往，`Esc` 取消） |
| `s` 或 `Ctrl+D` | 提交多选列表并开始上传 |
| `Esc` | 取消选择并中止本次 `rz` |

> 列表项会以 `[目录]`/`[DIR]`、`[链接]`/`[LINK]`、`[特殊]`/`[OTHER]` 标注条目类型，禁止选择符号链接或非常规文件。

## 4. 独立远端传输与免初始化本机 `rz`/`sz`

### 4.1 独立远端传输（`xops zmodem send` / `recv`）

适用于脚本化传输、无需进入交互式 Shell、需要 `--json` 机器摘要或需要显式提权的场景（别名：`upload` = `send`，`download` = `recv`）：

```bash
# 上传一个或多个本地文件到远端指定目录（默认 SSH exec 通道，8-bit 纯净传输）
xops zmodem send web-01 ./release.tgz --remote-dir /opt/releases
xops zmodem send -y web-01 ./a.bin ./b.bin --remote-dir /tmp

# 下载远端文件到本地目录，并启用 ZCRC 校验断点续传
xops zmodem recv web-01 /var/log/app.log -d ./downloads --resume

# 远端要求 PTY 或链路会吞控制字符时：--pty 自动启用 ESCCTL 转义，可配 --term
xops zmodem send --pty --term xterm-256color bastion ./patch.bin --remote-dir /tmp

# 显式提权与结构化 --json 摘要（含 operation_id / trace_id / files / bytes_transferred / remote_stderr）
xops zmodem recv --sudo web-01 /var/backups/db.dump -d ./backups --rename --json
xops zmodem send --priv --password-ref offline/web01-sudo web-01 ./app.conf --remote-dir /etc/app --json

# 自定义远端命令：在未安装 lrzsz、仅部署了 xops 二进制的远端主机上实现零外部依赖传输
xops zmodem send --remote-cmd "xops rz -y" web-01 ./artifact.tar.gz --remote-dir /tmp
xops zmodem recv --remote-cmd "xops sz" web-01 /var/log/app.log -d ./logs
```

- **默认通道 vs `--pty`**：默认经 SSH `exec` 通道直接调用远端 `rz [-e] [-y]`（`send`）或 `sz [-e] -- <files...>`（`recv`），无需 PTY 即可保持 8-bit 纯净；若远端环境强制要求 PTY，传入 `--pty` 会分配远程 PTY 并自动启用控制字符转义（`ESCCTL`）。
- **`--remote-cmd` 灵活定制**：当 `xops zmodem recv` 指定了 `--remote-cmd` 时，可省略位置 `<remote-file...>`（例如远端脚本自行决定待发文件）；同时传入位置文件时会自动以 `-- <quoted-files...>` 追加到自定义命令后。
- **确认与冲突默认行为**：
  - 显式 `xops zmodem recv` 默认跳过逐文件确认（等价 `--no-confirm`）；如需交互逐文件确认，可传 `--confirm`（与 `--no-confirm` 互斥）。
  - 在非交互环境（`--json`、`BatchMode=yes` 或非 TTY `stdin`）下，若未显式指定覆盖标志且配置为 `overwrite: ask`，会自动降级为安全的 `no_clobber`（跳过已有文件）。
- **上传软链策略**：`xops zmodem send`（及 `xops sz`）默认 `--symlink-policy reject`，可选 `contained_relative` 或 `follow_operator_source`。
- **完整标志**：涵盖全部 OpenSSH 选项（`-p`/`-P`/`--port`、`-l`/`--user`、`-i`/`--identity`、`-J`/`--jump`、`-o`、`-c`、`-4`/`-6`）、显式提权（`--priv`/`--sudo`/`--su`/`--doas`/`--privilege*`/`--password-ref`/`--prompt-password`）、`--remember`/`--no-remember`/`--alias`、`-w`/`--window`、`--block-size`、`--max-bytes`、`--max-files`、`--timeout`、`--no-progress`、`-v`/`-q` 与 `--json`，完整语法见 [CLI 命令参考](../reference/#zmodem、rz、sz)。

### 4.2 免初始化本机 stdio `xops rz` / `xops sz`

`xops rz` 与 `xops sz`（也可写为 `xops zmodem rz` / `xops zmodem sz`）直接通过本机 `stdin`/`stdout` 运行内置 ZMODEM 协议引擎：

```bash
# 在未执行过 xops init、没有任何 config.yaml 的服务器或容器上直接使用
xops rz -d ./incoming --resume
xops rz -y -e -d /tmp/drop
xops sz ./report.pdf
xops sz -e -w 65536 ./a.bin ./b.bin

# 配合自定义管道或外部传输时关闭自动 raw TTY 切换
xops rz --no-raw-tty -d ./incoming < wire_in > wire_out
xops sz --no-raw-tty -q ./payload.bin < wire_in > wire_out
```

- **零配置、免初始化**：**不读取也不要求 `~/.xops/config.yaml`**，不初始化引擎或凭据库。将单个 `xops` 二进制拷贝到任意 Linux / macOS / Windows / FreeBSD 远端主机即可直接作为自托管 ZMODEM 服务端使用（替代 GNU `lrzsz`），兼容 XOps 自身以及 iTerm2、Tabby、SecureCRT、Xshell 等任何支持 ZMODEM 的终端客户端。
- **自动 raw TTY 与管道模式**：当 `stdin`/`stdout` 连接交互式终端时自动切换为 raw TTY 并在退出或异常中断时可靠恢复终端设置；重定向为管道或传入 `--no-raw-tty` 时以纯流模式运行。
- **纯净流隔离**：`stdout` 严格仅输出二进制 ZMODEM 协议字节，进度条与结果摘要仅写往 `stderr`（`-q`/`--quiet` 可完全静音 `stderr`）；由于 `stdout` 承载二进制协议流，`xops rz` / `xops sz` 明确拒绝 `--json`（退出码 `2`）。
- **安全默认值**：`xops rz` 默认写入当前工作目录（`-d`/`--dir` 覆写），默认 `overwrite: no_clobber` 且不从协议 `stdin` 读取交互确认（可用 `-y`/`-f`/`--overwrite`/`--force`、`--rename`、`--resume` 覆写）；`-b`/`--binary` 作为 GNU `lrzsz` 兼容选项被接受（ZMODEM 始终以 8-bit 二进制模式传输）。

## 5. 配置与安全护栏边界

在 `~/.xops/config.yaml` 中可通过顶层 `zmodem:` 段统一配置默认行为（完整字段表与数值范围见 [配置参考](../reference/config#zmodem-顶层-zmodem-配置)）：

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

1. **恶意终端输出注入防御**：
   - 仅 CRC-16 校验通过的合法 `ZHEX` `ZRINIT`/`ZRQINIT` 帧头才会触发接管，且拒收并**绝不执行 `ZCOMMAND`** 远端命令帧。
   - 内联下载默认启用 `confirm_download: true` 与 `overwrite: ask`（不会在未获确认时静默覆写本地文件）；展示未信任远端文件名之前会经 `DisplaySafeName` 剥离全部 ANSI/VT 转义序列、控制字符与 Unicode Bidi 欺骗字符。
2. **严格单段文件名净化与防路径穿越**：
   - 所有远端 `ZFILE` 提供的文件名均强制净化为单段相对文件名并禁锢在 `download_dir` 内：拒绝空/空白名、`/` 与 `\` 路径分隔符、`.` 与 `..` 穿越段、非法 UTF-8、NUL/控制/格式/Bidi 字符、`> 255` 字节超长名，以及 Windows 保留设备名（`CON`、`PRN`、`AUX`、`NUL`、`COM1..COM9`、`LPT1..LPT9`）、非法字符与末尾点/空格；违规直接中止并返回 `zmodem_invalid_filename`。
3. **接收零符号链接跟随（`ScopedRootFS`）**：
   - 本地落盘全程通过不可越界的 `ScopedRootFS` 写入随机命名的暂存文件（`.xops-zmodem-<hex>.part`）并在校验完成后原子提交；目标位置若存在符号链接或非常规文件（如目录、FIFO、设备文件），直接拒绝并报 `symlink_rejected` / `not_regular_file`。
4. **门控与 `audit.jsonl` 子审计**：
   - 独立 `xops zmodem send`/`recv`（`zmodem_send`/`zmodem_recv` 及逐文件 `zmodem_send_file`/`zmodem_recv_file`）与交互式 SSH 内联传输（`zmodem_inline_upload`/`zmodem_inline_download`）均在会话授权基线下向 `~/.xops/audit.jsonl` 同步记录脱敏文件名、传输字节数、续传偏移、状态与 SHA-256 摘要；关键审计写失败时立即熔断中止会话。
5. **非交互与自动化环境物理禁用**：
   - 在 **MCP 服务端（`xops mcp serve`）**、`--policy strict_agent`、非 TTY 会话、SSH 子系统（`-s`）以及 `BatchMode=yes` 下，内联 ZMODEM 在引擎与装配层被物理禁用（MCP 下 `zmodem:` 强制解析为 `DisabledConfig()`）。
6. **32 位 `4 GiB - 1` 断点续传偏移上限**：
   - 受 ZMODEM 协议头 32 位无符号位置字段限制，从偏移 `0` 开始的新传输最高支持 `10 GiB`（`max_file_size` 上限），但**断点续传偏移上限为 `4,294,967,295` 字节（`4 GiB - 1`）**。若本地已有部分文件超过 `4 GiB - 1` 并请求 `--resume`，引擎会严格失败关闭并返回 `zmodem_resume_offset_overflow`（绝不发生 32 位回绕覆盖）。
7. **原生 `/usr/bin/ssh` ControlMaster（`UsesDirectNativeTTY`）行为**：
   - 复用系统原生 `/usr/bin/ssh -M` 套接字打开的交互式 PTY 会话采用直接 TTY 透传（`UsesDirectNativeTTY`），XOps 无法拦截其字节流：
     - 仅由配置默认开启内联 ZMODEM 时，XOps 会输出一条诊断提示并跳过内联 ZMODEM，继续正常 SSH 会话；
     - 显式传入 `--zmodem`（在 `xops ssh` 或 `xops tui`）或经原生 Master 执行 `xops zmodem send`/`recv` 时，严格失败关闭并返回 **`zmodem_unsupported_direct_tty`**；
     - **解决方法**：单次加 `-S none` 或 `-o ControlMaster=no` 绕过原生 Master，或改用 XOps 自带的 `xops mux start` 多路复用（完全支持内联与独立 ZMODEM）。

## 6. 故障排查

| 现象 / 报错 | 原因与建议处置 |
| --- | --- |
| 传输卡顿、校验频繁失败（`zmodem_checksum`）或 7-bit / 串口 / 跳板机链路乱码 | 链路过滤或吞掉了 XON/XOFF/DLE 等控制字符。请加 **`-e` / `--escape-ctrl`**（或在 `config.yaml` 设 `zmodem.escape_ctrl_chars: true`）；独立命令若经 PTY 转发请加 **`--pty`**（自动开启 `ESCCTL`） |
| 慢速高延迟链路吞吐抖动、缓冲溢出或超时（`zmodem_timeout`） | 启用有界滑动窗口（如 **`-w 65536`** 或 **`-w 16384`**），必要时固定较小子包（如 `--block-size 1024`），并调高 `--timeout` 或 `zmodem.idle_timeout` |
| 远端 `rz`/`sz` 卡死或终端残留乱码 | 活跃传输中直接按 **`Ctrl+C`**，XOps 会自动发送 `8×CAN + 10×BS + NUL` 并排空噪声返回提示符；若远端在接管外卡死，可连按 5 次 `Ctrl+X`（`5×CAN`）后执行 `reset` |
| 报错 `zmodem_unsupported_direct_tty` | 当前会话复用了系统原生 `/usr/bin/ssh` ControlMaster 直连 TTY。请改用 **`-S none`** / **`-o ControlMaster=no`**，或使用 XOps 自带的 **`xops mux start`** |
| 远端主机提示 `rz: command not found` / `sz: command not found` | 远端未安装 GNU `lrzsz`。可安装 `lrzsz`，或直接将单文件 `xops` 放到远端并执行 `xops rz` / `xops sz`（免 `xops init`），配合 `xops zmodem send --remote-cmd "xops rz"` / `recv --remote-cmd "xops sz"` 使用 |
| 触发 `rz` 后没有弹出图形文件选择框 | 在远程 SSH 会话（存在 `SSH_CONNECTION`/`SSH_CLIENT`/`SSH_TTY`）或无头环境会自动抑制桌面弹窗并回退至 Bubble Tea 终端浏览器或路径提示；也可显式传 `--zmodem-picker tui` 或 `--zmodem-picker prompt` |
| 续传超大文件报错 `zmodem_resume_offset_overflow` | ZMODEM 协议头仅支持 32 位偏移（最大 `4 GiB - 1`）。请改用 `-f` 重新全量传输，或在支持 SFTP 的主机上改用 `xops scp --resume` |

## 相关文档

- [SSH、隧道与多路复用](./ssh)
- [SFTP 与 SCP 文件传输](./sftp)
- [终端工作台 (TUI)](./tui)
- [配置参考](../reference/config)
- [CLI 命令参考](../reference/)
- [故障排查](../troubleshooting/)
