# SSH、隧道与多路复用

XOps 沿用 OpenSSH `ssh(1)` 的命令行用法，支持 56 项 OpenSSH 选项的 4 层配置解析、统一连接池以及跨平台 ControlMaster 连接复用，覆盖交互式登录、单条远端命令与端口/SOCKS5/TUN 隧道转发。

### 命令选择

| 需求 | 推荐命令 |
| --- | --- |
| 交互式登录、单条命令、查看生效配置（`-G`）或一次性 OpenSSH 转发 | `xops ssh` |
| 为 `rsync`、`git`、`sshfs` 或 `scp -S` / `sftp -S` 包装脚本提供非交互 OpenSSH 原始传输层 | `xops ssh-compat` |
| 长期运行的本地/远端/SOCKS5/TUN 隧道，需要清晰子命令与 `--json` 就绪摘要 | `xops tunnel`（别名 `forward`） |
| 启动、检查、动态增删转发或关闭后台 ControlMaster 连接复用主控 | `xops mux`（或 `xops ssh -O`） |

## 1. 交互式 SSH 与单次命令（`xops ssh`）

```bash
# 使用托管节点 ID 或别名登录
xops ssh web-01

# 临时直连并覆写端口、用户、私钥与跳板链
xops ssh -p 2222 -l deploy -i ~/.ssh/id_ed25519 192.0.2.10
xops ssh web-01 -vvv
xops ssh --proxy-jump bastion1,bastion2 --port 2222 deploy@192.0.2.10

# 覆盖 OpenSSH 选项（56 项）与自定义 DNS
xops ssh -o ConnectTimeout=10 --option ServerAliveInterval=30 web-01
xops ssh --dns-server tls://1.1.1.1:853#cloudflare-dns.com web-01

# X11 转发（-X 非信任严格不降级，-Y 信任模式，-x 显式禁用）
xops ssh -X web-01 xclock
xops ssh -Y web-01 xeyes

# 预览最终生效的 56 项配置（不建连）或作 ProxyCommand stdio 转发
xops ssh web-01 -G --json
xops ssh -W %h:%p bastion

# 控制 PTY 分配
xops ssh -t web-01 top
xops ssh -tt web-01 htop
xops ssh web-01 -T uname -a

# 非交互单命令输出 JSON（交互登录与 -t/-tt PTY 拒绝 --json）
xops ssh web-01 --json uname -a
```

已知本地标志（短参数及可读长别名）可写在目标主机之前或之后，持续识别至首个远端命令词或 `--`，其后参数原样透传。

### 常用选项速查

| 选项 | 说明 |
| --- | --- |
| `-p` / `--port <port>`、`-l` / `--user <user>` | 覆写远端端口 / 登录用户名 |
| `-i` / `--identity` / `--identity-file <file>` | 指定私钥文件（可重复；自动发现 `<key>-cert.pub`；未入库加密私钥交互提示口令） |
| `-J` / `--jump` / `--proxy-jump <hops>` | 单级或多级跳板链（逗号分隔，如 `jump1,jump2`） |
| `-o` / `--option <Key=Value>` | OpenSSH 选项覆盖（可重复，支持全部 56 项选项） |
| `-A` / `-a` | 启用 / 显式禁用 SSH Agent 转发（也可用 `-o ForwardAgent=<path>` 指定自定义 Agent 套接字） |
| `-X` / `-Y` / `-x` | 启用 X11 转发（默认非信任，经 `xauth generate ... untrusted` 且严格不降级）/ 启用信任 X11 转发（`ForwardX11Trusted=yes`）/ 显式禁用 X11 转发 |
| `-g` / `-n` / `-c` / `--cipher <ciphers>` | 允许非回环端口转发 / 将 stdin 重定向到空设备 / 指定加密算法列表 |
| `-4` / `--ipv4`、`-6` / `--ipv6` | 强制仅使用 IPv4 或 IPv6（长别名不可带 `=value`） |
| `-t` / `-tt` / `-T` | 请求 PTY / 即使本地无 TTY 也强制分配 PTY / 禁用 PTY |
| `-e <char\|none>` | 设置或关闭交互式本地转义前缀（默认 `~`，见下表） |
| `-s` | 将远端参数作为 SSH Subsystem 启动（如 `xops ssh -s web-01 sftp`） |
| `-L` / `-R` / `-D` / `-w` | 本地、远端（含 `-R [bind:]port` 反向动态 SOCKS5）、动态 SOCKS5（含 Unix 套接字）、L3 TUN 转发（可重复） |
| `-W <host:port>` | Stdio 转发（支持 `%h`/`%p` 展开与半关闭，可直接作 `ProxyCommand`） |
| `-M` / `-MM` | 启用 ControlMaster（`-M` = `yes`，`-MM` = `ask`） |
| `-S` / `--control-path` / `--socket <ctl_path>` | 指定 ControlMaster 套接字路径（传 `none` 禁用；控制命令按字面路径直连，不展开 `~`/`%C`） |
| `-O <ctl_cmd>` | 控制活跃主控：`check` \| `forward` \| `cancel` \| `exit` \| `stop` \| `proxy` \| `conninfo` \| `channels` |
| `-N` / `-f` | 不执行远端命令 / 认证后跨进程脱离后台运行（四平台通用） |
| `-G` | 打印目标生效的 56 项配置并退出（不建连，支持 `--json`） |
| `-v` / `--verbose`（`-vv`/`-vvv`）、`-q` / `--quiet` | 向 `stderr` 输出分级脱敏诊断日志 / 静默模式（不污染 `stdout` 或 `--json`） |
| `--tun-mode <mode>` | `-w` 隧道模式：L3 `point_to_point`（默认）；L2 `ethernet` 当前返回 `unsupported` |
| `--priv` / `--sudo` / `--su` / `--doas` / `--privilege <method>` | 显式启用提权（见下文；另支持 `--privilege-user`、`--privilege-non-interactive`、`--privilege-prompt-pattern`、`--privilege-timeout`、`--password-ref`、`--prompt-password`） |
| `--zmodem` / `--no-zmodem`、`--zmodem-dir <dir>`、`--zmodem-picker <mode>`、`--zmodem-overwrite <mode>`、`--zmodem-no-confirm` | 按会话覆写交互式内联 ZMODEM `rz`/`sz` 拦截（下载目录支持 `~/`；选择器 `auto\|native\|tui\|prompt`；冲突策略 `ask\|no-clobber\|rename\|force\|overwrite\|resume`；显式 `--zmodem` 在原生 OpenSSH ControlMaster 直连 TTY 上严格失败关闭） |
| `--remember [--alias <name>]` / `--no-remember` | 单次覆盖 `vault.remember_prompted` 自动记忆策略（不可与 `-G`/`-O`/`-f`/`-N`/`-W` 或 `ForkAfterAuthentication=yes` 同用） |
| `--policy <profile>`、`--dns-server <spec,...>`、`--lang <en\|zh>`、`--json` | 全局策略档、自定义 DNS、显示语言与结构化输出（纯交互会话拒绝 `--json`） |

### 交互式本地转义序列（默认前缀 `~`）

在交互式 PTY 会话行首（回车后）输入以下序列可控制本地会话（传 `-e none` 可禁用）：

| 序列 | 作用 |
| --- | --- |
| `~.` | 立即断开当前 SSH 会话（退出后自动恢复终端光标可见性） |
| `~^Z` | 挂起当前 SSH 客户端到后台（仅在支持进程组挂起的终端环境生效） |
| `~#` | 列出当前活跃的转发与会话通道 |
| `~?` | 显示转义序列帮助 |
| `~~` | 向远端发送字面 `~` 字符 |

### 交互式提权（显式启用）与自动记忆

XOps 不会隐式继承节点或模板中保存的提权策略，需要提权时必须显式传入标志：

```bash
# --priv 沿用节点/模板配置；未配置或为 none（含临时主机）时回落 auto 探测
xops ssh --priv web-01
xops ssh --sudo web-01
xops ssh --sudo --password-ref offline/web01-sudo web-01
xops ssh --doas --privilege-user postgres web-01
xops ssh --su --prompt-password web-01

# 交互式全屏提权命令（-t/-tt、-o RequestTTY=yes 或 request_tty: yes）
xops ssh -t --sudo web-01 top
xops ssh -o RequestTTY=yes --sudo web-01 less /var/log/syslog

# 临时主机默认按 vault.remember_prompted: ask 询问保存，可按次覆写
xops ssh --remember --alias web-edge deploy@192.0.2.50
xops ssh --no-remember deploy@192.0.2.50
```

- **提权口令优先级与诊断**：
  - 求解顺序为 `显式 --password-ref > 显式 --prompt-password > 节点/模板 privilege_password_ref > 目标节点 Vault 登录密码复用`（仅限 `sudo`/`doas`，`su` 禁止复用登录密码）。
  - 无可用凭据时先尝试免密提权，仅在交互终端下按需提示输入；非 TTY、`BatchMode=yes` 与 MCP 模式下不弹窗并直接失败关闭。
  - 远端缺少 `doas`/`sudo`/`su`、不在 `sudoers` 或缺少控制终端（`requiretty`）时会立即返回对应错误，不会误报密码错误或重复弹窗。
- **Raw-TTY 提权与光标恢复**：
  - 交互式提权及带 PTY 的提权命令（`-t`/`-tt`、`-o RequestTTY=yes` 或节点持久化 `request_tty: yes`）支持实时键盘输入、`csh`/`tcsh` 登录壳、窗口尺寸同步与 `~.` 断连，退出或断连后自动恢复终端光标可见性。
  - 若目标配置了原生 OpenSSH `ControlMaster`，`ControlMaster=auto`/`autoask` 会自动回退直连，显式 `-S` 或 `ControlMaster=yes` 返回 `unsupported`。
- **自动记忆（`vault.remember_prompted`）**：
  - 支持 `always`、`ask`（交互 CLI 默认）和 `never`。MCP、`--policy strict_agent` 与 `BatchMode=yes` 下强制为 `never`；普通非 TTY CLI 默认不隐式保存，但显式传入 `--remember` 时仍允许保存。
  - 仅在认证或提权成功后保存临时节点、登录密码、加密私钥口令（含指纹绑定）、单轮静态键盘交互密码与提权配置，不保存失败凭据或 OTP/TOTP。
  - 拒绝保存或 Vault 报错仅输出非致命警告，不会中断已建立的 SSH 会话。

### 内联 ZMODEM（`rz`/`sz`）传输

在交互式 PTY 会话中（含普通 `xops ssh`、显式提权 `xops ssh --sudo` / `--priv` 与 XOps 自带的 `xops mux` 会话），XOps 默认开启零延迟内联 ZMODEM 检测（由 `config.yaml` 的 `zmodem:` 段控制，MCP、`--policy strict_agent`、非 TTY、`-s` 子系统与 `BatchMode=yes` 下物理禁用）：

```bash
# 在交互式会话内覆盖下载目录、强制终端 TUI 选择器或跳过下载确认
xops ssh --zmodem-dir ~/Downloads --zmodem-picker tui web-01
xops ssh --zmodem-no-confirm --zmodem-overwrite rename web-01

# 显式强制开启（绕过原生 OpenSSH ControlMaster 直连 TTY）或本次会话完全关闭
xops ssh --zmodem -S none web-01
xops ssh --no-zmodem web-01
```

- **远端准备（二选一，本地无需安装）**：远端安装 `lrzsz` 后直接敲 `rz` / `sz <file>`；若远端无法安装 `lrzsz`（无 `root`/离线/极简容器），只需把单个 `xops` 二进制放到远端，**无需 `xops init` 或 `config.yaml`**，直接敲 `xops rz` / `xops sz <file>`（可加 `alias rz='xops rz' sz='xops sz'`，勿建软链）。
- 远端运行 `rz` / `xops rz` 时本机按三级选择器（`auto` → 系统原生弹窗 → Bubble Tea 终端浏览器 → 路径提示）选文件上传；远端运行 `sz <file>` / `xops sz <file>` 时默认逐文件确认并经 `ScopedRootFS` 禁锢写入本地下载目录，支持 `Ctrl+C` 干净中止与 `audit.jsonl` 子审计。
- 复用系统原生 `/usr/bin/ssh -M` ControlMaster 直连 TTY 时无法拦截内联字节流：仅默认配置开启时输出诊断并继续会话；显式传 `--zmodem` 时严格报 `zmodem_unsupported_direct_tty`（请用 `-S none` / `-o ControlMaster=no` 或改用 `xops mux start`）。详见 [ZMODEM 与 `rz`/`sz` 文件传输](./zmodem)。

### 关键运行时边界

完整 56 项 OpenSSH 选项与 4 层优先级（`CLI > Node > Profiles > Global > 默认`）见 [配置参考](../reference/config)。以下边界值得留意：

- **X11 转发（`-X` / `-Y` / `-x`，RFC 4254 §6.3）**：
  - **伪 Cookie 欺骗保护**：每个会话都会生成独立的随机 16 字节伪 Cookie 发给远端 `sshd`（绝不暴露本机真实 Cookie）；入站 `x11` 通道经常数时间校验并核对 `ForwardX11Timeout`（默认 `20m`，上限 `596h`）后，才在转发至本地 X Server 时替换为受内存保护并即用即擦的真实 Cookie。
  - **非信任模式（`-X`）严格不降级**：默认 `ForwardX11Trusted=no` 必须经本机 `xauth generate ... untrusted` 生成受限 Cookie。若本机缺少 `xauth` 或 X Server 不支持 `SECURITY` 扩展（如部分 Xwayland/Windows 环境），绝不静默降级为 trusted，而是明确报错并提示信任远端时改用 `-Y` / `ForwardX11Trusted=yes`。
  - **信任模式（`-Y`）风险提升**：启用 `ForwardX11Trusted=yes` 会将操作风险提升至 `dangerous`（自动归一 `ForwardX11Timeout` 为不限时），审计日志中对 `$DISPLAY` 以 `sha256:` 哈希脱敏记录。
  - **显式请求严格失败关闭**：CLI 显式指定 `-X`、`-Y` 或 `-o ForwardX11=yes` 时，若 `$DISPLAY` 缺失/非法、`xauth` 准备失败或远端 `sshd` 拒绝 `x11-req`，立即中止会话并返回非零退出码；仅配置文件继承 `forward_x11: true` 时按告警降级/继续会话处理。
  - **安全隔离边界**：中间跳（`ProxyJump`）与子系统（`-s`）强制剥离 X11；`--policy strict_agent`、MCP 服务端（独立于按需开启的 MCP `gui` 工具）与 Playbook v2（`RunPlaybook`）始终拒绝显式 X11 并自动裁剪继承配置；批量执行（`BatchExec`）不会请求 X11 转发，并在 `strict_agent`/MCP 策略下同样拒绝显式请求并裁剪继承配置；连接池摘要严格隔离 `disabled / untrusted / trusted` 三档。

- **默认超时与保活**：`ConnectTimeout` 默认 `15s`（交互提示期间暂停计时；CLI 可传 `-o ConnectTimeout=0` 或 `none` 关闭，YAML 中用 `0s`）。`ServerAliveInterval` 默认 `30s`、`ServerAliveCountMax` 默认 `3`（90 秒死链探测，`-o ServerAliveInterval=0` 可关闭）。
- **后台脱离（`-f` / `ForkAfterAuthentication` / `ControlPersist`）**：Linux、macOS、Windows 和 FreeBSD 均支持认证后独立进程后台运行。若离线凭据库处于锁定状态，会先保持交互完成解锁后再脱离后台。
- **`LocalCommand` 与 `ProxyCommand`**：均直接执行目标程序，不经 Shell 解析（如需管道或重定向，请显式包裹 `sh -c '...'`）。`LocalCommand` 在认证后执行并受 `blocked_patterns` 校验，在 MCP 与中间跳下禁用。
- **`SSH_ASKPASS`**：仅用于 SSH 登录认证与主机密钥确认。**Vault 解锁与安全护栏审批仅接受真实控制终端 TTY，拒绝 `SSH_ASKPASS`。**
- **TUN 隧道（`-w`）**：Linux（`/dev/net/tun`）与 macOS（`utun`）支持 L3 `point_to_point`（OpenSSH 4 字节 AF 帧头）；L2 `ethernet` 与 Windows/FreeBSD 返回 `unsupported`。
- **Windows `StreamLocalBindMask`**：默认 `"0177"`（仅属主权限）；显式开放组或其他用户权限位时直接返回 `unsupported`。

## 2. SSH 隧道与转发（`xops tunnel` / `xops forward`）

`xops tunnel`（别名 `forward`）用于管理长期运行的隧道转发，支持 `start`、`local`、`remote`、`dynamic` 和 `tun` 子命令，提供 `--json` 就绪摘要与信号退出清理。OpenSSH、诊断与自动记忆标志（`--port`、`--user`、`--identity`/`--identity-file`、`--jump`/`--proxy-jump`、`--option`、`--cipher`、`--ipv4`/`--ipv6`、`--verbose`/`--quiet`、`--remember`/`--no-remember`）可写在子命令之前或之后：

```bash
# 本地端口转发（-L）：标志可写在子命令前或后
xops tunnel local web-01 127.0.0.1:18080:127.0.0.1:80
xops tunnel --port 2222 local web-01 127.0.0.1:18080:127.0.0.1:80

# 远端端口转发（-R）：远端 127.0.0.1:9000 -> 本地 127.0.0.1:3000
xops tunnel remote worker-01 127.0.0.1:9000:127.0.0.1:3000

# 反向动态 SOCKS5（-R [bind:]port，省略目标地址；默认拒绝访问本机回环与链路本地地址防 SSRF）
xops ssh -N -R 127.0.0.1:1088 worker-01

# 动态 SOCKS5 代理（-D，支持 TCP 与本地 Unix 套接字）
xops tunnel dynamic web-01 127.0.0.1:1080
xops tunnel dynamic web-01 /tmp/xops-socks5.sock

# 同会话组合多条转发（StreamLocal Unix 路径以 /、./、../ 或 ~/ 开头）
xops tunnel start -L 127.0.0.1:5432:127.0.0.1:5432 -L /tmp/app.sock:/run/app.sock -D 127.0.0.1:1080 web-01

# L3 TUN 隧道（Linux / macOS）
xops tunnel tun --tun-mode point_to_point gateway-01 0:0
```

- **平台支持**：TCP `-L`/`-R`/`-D` 与 StreamLocal Unix 套接字支持 Linux、macOS、Windows 和 FreeBSD；L3 TUN 仅支持 Linux 与 macOS（`point_to_point`）。
- **信号退出清理**：收到 `SIGINT`（`Ctrl-C`）或 `SIGTERM` 时按逆序关闭全部监听端口与通道并退出（退出码 `0`）。默认建议绑定 `127.0.0.1`。

## 3. ControlMaster 连接复用（`xops mux`）

XOps 支持跨平台连接复用，并在 Unix 上与系统原生 `/usr/bin/ssh` ControlMaster 双向互通。所有 `mux` 子命令均支持 `-S`/`--control-path`/`--socket` 及常用 OpenSSH 与诊断长别名：

```bash
# 1. 启动 ControlMaster（-f / --daemon 后台脱离；省略则前台运行，适合 systemd/容器）
xops ssh -M -f -N -S /tmp/xops-mux-web01.sock -o ControlPersist=10m web-01
xops mux start -f -S /tmp/xops-mux-web01.sock -o ControlPersist=10m web-01
xops mux start -S /tmp/xops-mux-web01.sock web-01

# 在 config.yaml 配置 options.control.master: auto 与 persist 后，普通 xops ssh 自动拉起后台主控
xops ssh web-01 uptime

# 2. 检查主控存活、连接信息与活跃通道（配置 options.control.path 后可省略 -S）
xops mux check -S /tmp/xops-mux-web01.sock web-01 --json
xops mux info -S /tmp/xops-mux-web01.sock web-01 --json
xops mux channels -S /tmp/xops-mux-web01.sock web-01 --json
xops ssh -O check -S /tmp/xops-mux-web01.sock web-01

# 3. 动态增删转发（配合 ExitOnForwardFailure=yes 失败自动回滚）
xops mux forward -S /tmp/xops-mux-web01.sock -L 127.0.0.1:18080:127.0.0.1:80 -D 127.0.0.1:1080 web-01
xops mux cancel  -S /tmp/xops-mux-web01.sock -L 127.0.0.1:18080:127.0.0.1:80 -D 127.0.0.1:1080 web-01

# 4. Stdio 代理、停止接收新会话（stop）与立即退出（exit）
xops mux proxy -S /tmp/xops-mux-web01.sock web-01
xops mux stop -S /tmp/xops-mux-web01.sock web-01
xops mux exit -S /tmp/xops-mux-web01.sock web-01
```

### ControlMaster 使用要点

- **后台与前台运行**：`xops mux start -f` 与 `xops mux start --daemon` 等价，均在认证完成后脱离到后台运行。若由 systemd 或容器进程管理器前台托管，直接运行 `xops mux start <target>`（不带 `-f`/`--daemon`）。
- **套接字安全与路径长度上限**：控制套接字强制仅属主权限（Unix `0600` + 对端进程凭证校验；Windows 原生 `AF_UNIX` + 仅当前用户 ACL），并自动探测清理异常崩溃残留的死套接字。路径长度受系统上限约束：Linux 与 Windows 为 **107 字节**，macOS 与 FreeBSD 为 **103 字节**。
- **与原生 `/usr/bin/ssh` 双向互操作（Unix）**：
  - **出站（`xops` 复用原生 OpenSSH Master）**：可直接复用 `/usr/bin/ssh -M` 套接字执行命令、PTY（含窗口缩放）、X11 转发（默认 `XAuthLocation` 透传 `WantX11`；自定义 `XAuthLocation` 返回 `unsupported` 并在 `auto`/`autoask` 下自动回落直连）、`-W` 转发、SFTP 及 `-O check/forward/cancel/stop/exit`。XOps 扩展的 `conninfo`/`channels` 及自定义路径 `ForwardAgent` 对原生 Master 返回 `unsupported`。
  - **入站（原生 `/usr/bin/ssh` 复用 `xops` Master）**：在 CLI `direct_operator` 策略下可复用执行会话与 `-W` 转发，每条入站会话均经过 `blocked_patterns` 校验与审计记录。入站原生 `/usr/bin/ssh -X` 的 X11 转发保持拒绝；`strict_*` 与 MCP 模式下禁用入站复用。
- **`ForwardAgent` 与 `ForwardX11` 复用隔离**：
  - 未开启 Agent 转发的主控拒绝转发请求；开启默认 `-A` 的主控拒绝自定义 Agent 路径；绑定自定义路径的主控仅接受 `-a` 或完全相同的路径。
  - `xops` 主控通过能力协商声明 X11 信任上限（`disabled` / `untrusted` / `trusted`）：未开启 X11 的主控拒绝 X11 请求，非信任主控拒绝 `-Y` 信任乘客，仅开启信任的主控可同时承接 `-X` 与 `-Y` 乘客（由各乘客按自身 `$DISPLAY` 独立准备 Cookie）。
  - 在 `ControlMaster=auto`/`autoask` 下，不兼容的 `ForwardAgent` 或 `ForwardX11` 请求均会自动回退直连；显式 `-S` 或 `ControlMaster=yes` 直接失败关闭。
- **字面 `-S` 与配置模板路径**：控制命令显式传入 `-S` 时按字面路径连接，不展开 `~` 或 `%C`。如需自动展开 `~` 与 `%C`/`%h`/`%p`/`%r`，请在 `config.yaml` 的 `options.control.path` 中配置模板（如 `"~/.xops/mux-%C"`）并在控制命令中省略 `-S`。
- **OpenSSH 规范英文与双语输出**：`xops ssh -O` 始终输出 OpenSSH 兼容的规范英文回执，便于现有脚本解析；`xops mux` 子命令支持 `--lang zh|en` 双语输出与 `--json`。

## 4. 主机密钥校验（`known_hosts` & SSHFP）

- 默认使用 `StrictHostKeyChecking=ask`（交互终端核对指纹确认；非交互模式或设为 `yes` 时遇未知主机密钥返回 `host_key_unknown`）。
- 指纹不匹配或密钥已吊销分别返回 `host_key_mismatch` 与 `host_key_revoked`，直接失败关闭，不会静默忽略。
- 本地 `known_hosts` 读写通过旁路锁与原子替换保护，避免并发损坏。

## 5. OpenSSH 外部工具传输集成（`xops ssh-compat`）

`xops ssh-compat` 提供面向外部工具的 OpenSSH `ssh(1)` 非交互原始二进制传输接口，直接复用 XOps 的受管主机清单、多跳 `ProxyJump` / 节点 `ProxyCommand`、离线 Vault / Vault Agent / 系统钥匙串凭据、本地 `audit.jsonl` 审计、策略护栏以及被动 ControlMaster 连接复用（同时支持 XOps mux 与 Unix 原生 OpenSSH mux）。

为保障二进制协议流绝对纯净，该命令始终强制原始通道模式：不分配 PTY、绕过托管节点配置的 `execution` 外壳包装（强制 `DialectRaw` / `InterpreterServer`，避免 `bash -l` 或 PowerShell 启动输出污染协议流）、禁用内联 ZMODEM 与自动记忆，且解除默认 `4 MiB` 输出上限。选项解析在首个位置参数 `<host>`（或 `--`）处立即停止，其后全部远端命令参数（例如 `rsync --server -e... --json`）原样透传。

### `rsync` 增量差分同步

```bash
# 复用 XOps 主机清单、ProxyJump、Vault/Vault Agent、审计与被动 ControlMaster 复用
rsync -avz -e "xops ssh-compat" ./dist/ web-01:/srv/app/
rsync -avz -e "xops ssh-compat -p 2222 -J bastion" ./dist/ deploy@192.0.2.10:/srv/app/
```

### `git` 传输（`GIT_SSH_COMMAND`）

```bash
# 原生支持 -G 配置探测：自定义端口 ssh://user@host:port/repo.git 与 GIT_PROTOCOL=version=2 开箱即用，无需 -c ssh.variant=ssh
GIT_SSH_COMMAND="xops ssh-compat" git ls-remote ssh://web-01:2222/org/repo.git
GIT_SSH_COMMAND="xops ssh-compat" git clone ssh://deploy@web-01:2222/org/repo.git
GIT_SSH_COMMAND="xops ssh-compat" git pull
GIT_SSH_COMMAND="xops ssh-compat" git push
```

由于可执行文件名为 `xops`（而非 `ssh`），Git 默认的 `ssh.variant=auto` 会先发送探测调用 `xops ssh-compat -G -o SendEnv=GIT_PROTOCOL ...`。`xops ssh-compat` 原生处理 `-G`（零拨号、关闭 DNS 解析、禁用 TTY 弹窗并返回退出码 `0`），因此 Git 会自动锁定 `ssh` 变体，无需额外设置 `-c ssh.variant=ssh` 即可原生支持 `ssh://user@host:port/repo.git` 与 `GIT_PROTOCOL=version=2`。支持自定义多词 SSH 命令的工具（如 `sshfs`）同样可直接配置 `xops ssh-compat`。

### `scp -S` / `sftp -S` 可选 2 行包装脚本

系统原生 OpenSSH `scp -S` 与 `sftp -S` 要求传入不带空格参数的单个可执行文件路径。如需使用原生 `sftp -S`、`scp -S`，或针对缺少 `sftp-server` 的极简/嵌入式主机使用传统 SCP 协议（`scp -O -S`），只需创建一个 2 行包装脚本：

```bash
mkdir -p ~/.local/bin
cat <<'EOF' > ~/.local/bin/xops-ssh && chmod +x ~/.local/bin/xops-ssh
#!/bin/sh
exec xops ssh-compat "$@"
EOF

# 原生 OpenSSH SFTP 客户端（-s sftp）与默认 scp -S
sftp -S ~/.local/bin/xops-ssh web-01
scp -S ~/.local/bin/xops-ssh ./release.tar.gz web-01:/tmp/

# 传统 SCP 协议：OpenSSH 9.0+ 需加 -O（适用于无 sftp-server 的极简/嵌入式设备）；
# OpenSSH < 9.0 默认即传统 SCP 协议，直接去掉 -O 使用 scp -S 即可
scp -O -S ~/.local/bin/xops-ssh ./firmware.bin embedded-01:/tmp/
```

### 支持与失败关闭的 OpenSSH 标志及 `-o` 选项

OpenSSH 标志/选项解析、安全拒绝、缺失配置与运行期传输错误均**仅写入 `stderr` 并以退出码 `255` 失败关闭**，绝不污染 `stdout`（全局预扫描捕获的非法 `--lang`/`--color` 取值返回退出码 `2`）：

| 分类 | 标志 / `-o` 选项 | 行为说明 |
| --- | --- | --- |
| 支持的带值标志 | `-p`、`-l`、`-i`（可重复）、`-J`（仅单次）、`-o`（可重复，兼容 `Key=Val` / `Key Val` 与附着写法）、`-c`、`-m`、`-S <path\|none>` | 映射为 XOps OpenSSH 连接选项；`-S` 仅用于被动复用已有主控（或 `none` 禁用）；`-J` 不可重复或与先前的 `ProxyJump`/`ProxyCommand` 冲突 |
| `-F` 配置文件 | `-F none`、`-F /dev/null`、`-F NUL`（`none`/`NUL` 忽略 ASCII 大小写） | 接受为无害空操作；**其余任何 `-F <path>` 一律退出 `255` 失败关闭**，并提示使用 `xops config import --format openssh`（严守运行期零读取 `~/.ssh/config` 边界） |
| 支持的布尔/模式标志 | `-s`、`-G`、`-T`、`-4`/`-6`（后者覆盖前者及 `-o AddressFamily`）、`-v`（`-vv`/`-vvv`）、`-q`、`-x`、`-a`、`-k`、`-C`、`-n` | `-s` 启动单个子系统（必须且仅 1 个子系统名）；`-G` 零拨号打印生效配置并退出 `0`（不可与 `-s` 或远端命令同用）；`-T` 保持无 PTY；`-k`/`-C` 为兼容空操作 |
| XOps 辅助标志 | `--help`、`--lang <zh\|en>`、`--color <auto\|always\|never>`（仅 `<host>` 之前） | `--help` 输出帮助并退出 `0`（`-h` 失败关闭退出 `255`）；`--lang`/`--color` 仅影响 `stderr` 与 `--help`；如需 `--policy` 或 `--dns-server` 请作为根标志置于 `ssh-compat` 之前 |
| `-o` 生效组（32 项） | `HostName`、`Port`、`User`、`ProxyJump`、`AddressFamily`、`ConnectTimeout`、`ServerAliveInterval`、`ServerAliveCountMax`、`TCPKeepAlive`、`Ciphers`、`MACs`、`KexAlgorithms`、`HostKeyAlgorithms`、`IdentityFile`、`CertificateFile`、`IdentityAgent`、`PubkeyAuthentication`、`PasswordAuthentication`、`KbdInteractiveAuthentication`、`ChallengeResponseAuthentication`、`IdentitiesOnly`、`PreferredAuthentications`、`BatchMode`、`StrictHostKeyChecking`、`UserKnownHostsFile`、`GlobalKnownHostsFile`、`HashKnownHosts`、`VerifyHostKeyDNS`、`SendEnv`、`SetEnv`、`ControlPath`、`StdinNull` | 按左到右首次生效语义合入连接策略，保留原始引号（如 `IdentityFile="/tmp/my key"`） |
| `-o` 安全锁组（14 项） | `ForwardX11=no\|false`、`ForwardX11Trusted=no\|false`、`ForwardAgent=no\|false`、`PermitLocalCommand=no\|false`、`RequestTTY=no\|false`、`ControlMaster=no\|false`、`Tunnel=no\|false`、`ForkAfterAuthentication=no\|false`、`GatewayPorts=no\|false`、`ClearAllForwardings=yes\|true`、`RemoteCommand=none`、`ProxyCommand=none`、`EscapeChar=none`、`SessionType=default\|subsystem` | 仅接受上述安全取值，其他任何取值均立即退出 `255`；每条 `-o` 独立先检后合入，前置安全项不会遮蔽后置危险项 |
| `-o` 兼容空操作组（11 项） | `Protocol=2`、`Compression=yes\|no\|true\|false`、`CheckHostIP=yes\|no\|true\|false`、`UpdateHostKeys=yes\|no\|ask\|true\|false`、`ConnectionAttempts=1..100`、`NumberOfPasswordPrompts=0..100`、`GSSAPIAuthentication=no\|false`、`VisualHostKey=no\|false`、`ControlPersist=no\|false\|0`、`ProxyUseFdpass=no\|false`、`LogLevel=quiet\|fatal\|error\|info\|verbose\|debug\|debug1\|debug2\|debug3` | 严格校验语法与取值范围；首个 `LogLevel` 在未指定 `-v`/`-q` 时映射至 `stderr` 诊断级别 |
| 显式拒绝 / 失败关闭（退出 `255`） | `-A` / `-o ForwardAgent=yes`（及任意非 `no`/`false` 值）、`-X`/`-Y` / `-o ForwardX11=yes`、`-o ProxyCommand=<非 none>`、端口与通道转发（`-L`/`-R`/`-D`/`-W`/`-w`/`-g`）、`-t`（PTY）、`-f`/`-M`/`-O`（后台与主控）、`-N`/`-e`/`-b`/`-B`/`-E`/`-I`/`-P`/`-Q`/`-V`/`-K`/`-y`/`-1`/`-2`/`-h`、`--json`（含全局 `xops --json ssh-compat`）、缺失远端命令（无交互 Shell 回落）、以 `-` 开头的主机名，以及高危或未知 `-o` 选项（如 `LocalCommand`、`*Forward`、`KnownHostsCommand`、`Include`、`Match`、`Canonicalize*`、`PKCS11Provider`、`SecurityKeyProvider` 等） | 统一写 `stderr` 并以退出码 `255` 失败关闭 |

### 运行期注意事项与跨平台边界

- **托管节点 `ProxyJump` / `ProxyCommand` 保持生效**：CLI 侧 `-o ProxyCommand=<非 none>` 会被失败关闭拒绝，但传输安全锁刻意保留 `~/.xops/config.yaml` 中受管节点或模板配置的 `ProxyJump` 与 `ProxyCommand`，同时锁定 PTY、转发、`RemoteCommand` 与 `ControlMaster=no`，防止配置文件意外劫持二进制通道。
- **未初始化配置与退出码**：缺失 `~/.xops/config.yaml` 时仍需先执行 `xops init`，但错误统一写至 `stderr` 并退出 `255`（符合 OpenSSH 传输约定）。远端进程退出码（`0..254`）与 POSIX 信号终止（`128+N`）原样透传；Unix 收到未被忽略（非 `nohup`）的 `SIGHUP` 时会优雅取消传输上下文并退出 `255`。
- **传统 `scp -O` 的非 UTF-8 远端路径限制**：XOps 要求远端命令行文本为合法 UTF-8（拒绝非法 UTF-8 字节序列与 NUL 字节）。若远端存在非 UTF-8 编码文件名，传统 `scp -O -S` 会拒绝该远端命令；请改用基于 SFTP 的传输（`xops scp`、`xops sftp` 或默认 SFTP 模式的 `scp -S`），或在 UTF-8 路径下使用 `rsync`。
- **Windows 控制终端（`CONIN$`/`CONOUT$`）交互解锁与 `BatchMode=yes`**：当 `rsync`/`git` 通过管道重定向 `stdin`/`stdout` 调用 `xops ssh-compat` 时，若需要解锁离线 Vault、输入登录密码或确认未知主机密钥，Unix 会回退至 `/dev/tty`，Windows 会自动打开当前控制终端的 `CONIN$`/`CONOUT$` 进行交互，避免污染管道数据流。若传入 `-o BatchMode=yes` 或运行在无控制终端环境（CI/后台服务），将禁止任何交互弹窗并以退出码 `255` 失败关闭（无头自动化请提前执行 `xops creds unlock` 启用 Vault Agent 或改用 `key_file` 解锁）。

## 相关文档

- [ZMODEM 与 `rz`/`sz` 文件传输](./zmodem)
- [SFTP 与 SCP 文件传输](./sftp)
- [主机资产、复用模板与配置同步](./hosts)
- [命令执行与批量并发](./exec)
- [凭据路由与密钥管理](./credentials)
- [配置参考](../reference/config)
