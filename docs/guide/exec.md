# 命令执行与批量并发

`xops exec` 支持单机命令执行、按参数安全转义（`--argv`）、显式提权（`sudo`/`su`/`doas`）、本地或管道脚本执行（`--shell <file|->`）、交互式多行脚本录入与编辑器编写（`--prompt` / `--edit`）、复用热连接的交互式 Exec REPL（`--repl`），以及多节点并发批量执行与显式广播标准输入（`--stdin`），并在所有模式下记录明确的三态执行结果。

## 1. 单目标命令执行与 `--argv` 安全传参

```bash
# 基本用法（用 -- 分隔远端命令自带的 -flag）
xops exec web-01 -- uname -a
xops exec web-01 -vvv uname -a
xops exec --port 2222 --user deploy --proxy-jump bastion 192.0.2.10 -- df -h

# 工作目录、环境变量、超时与输出上限
xops exec --workdir /srv/app --env APP_ENV=prod --timeout 30s --max-output-bytes 1048576 web-01 -- ./healthcheck.sh

# 分配或禁用 PTY（策略级 RequestTTY 仅适用于 xops ssh）
xops exec -t web-01 -- top
xops exec -tt web-01 -- htop

# 结构化 JSON 输出（-t/-tt 交互 PTY 与 --repl 不支持 --json）
xops exec web-01 --json -- hostname
```

### 避坑指南：多级 Shell 转义与 `--argv`

默认位置命令模式与 OpenSSH 一致，会将所有命令词按空格拼接后交给远端 Shell 解析。面对管道或内层引号时极易出现本机与远端双重解析问题：

```bash
# 错误示例 1：未包裹整条管道，'|' 会被本机 Shell 截走，grep 实际跑在本机！
xops exec web-01 -- lsmod | grep -E 'overlay|br_netfilter'

# 错误示例 2：外层引号剥离后内层未加引号，远端 Shell 把 'br_netfilter' 当成第二段管道命令
xops exec web-01 -- "lsmod | grep -E overlay|br_netfilter"

# 正确写法 A（包含管道/重定向的整段 Shell 命令）：外层双引号 + 内层单引号
xops exec web-01 -- "lsmod | grep -E 'overlay|br_netfilter'"

# 正确写法 B（单条命令 + 复杂正则/空格/特殊字符参数）：使用 --argv 按目标方言逐参数安全转义
xops exec --argv web-01 -- grep -E 'overlay|br_netfilter' /proc/modules
xops exec --argv web-01 -- printf '%s\n' "hello world" '$HOME' "a'b"
xops exec --argv --dialect powershell win-01 -- cmd.exe /c echo "hello world"
```

- **`--argv` 语义与边界**：将 `--` 后的命令及每个参数按目标方言（POSIX / Fish / Csh / PowerShell / cmd）逐项安全转义，避免远端 Shell 二次拆词、通配符展开或 `$VAR` 变量替换。`--argv` 适用于**单条可执行命令及其字面参数**，**不用于**远端 Shell 管道（`|`）、重定向（`>`/`>>`）或逻辑连接符（`&&`/`;`）；需要执行含管道或复杂多行逻辑的远端 Shell 片段时，请改用整段引用、`--prompt`、`--edit`、`--repl` 或 `--shell -`。
- **`--argv` 兼容性**：可与 `--stdin`、`--priv`/`--sudo`/`--su`/`--doas`、`--workdir`、`--env`、`--dialect`、`--interpreter`、`-t`/`-tt` 及批量选择器组合（`--stdin` 与 `-t`/`-tt` 仍互斥）；与 `--shell`、`--edit`、`--prompt`、`--repl` 互斥，且必须提供非空命令词。`--argv` 要求具备具体 Shell 方言（拒绝 `--dialect raw` 与未指定方言的 `--interpreter server`，且 `--dialect cmd` 会拒绝无法安全转义的元字符如 `"%!^&|<>()`，以及需加引号参数中的尾随 `\`）。

### 常用单目标执行标志

| 标志 | 说明 |
| --- | --- |
| `--argv` | 将位置命令与参数按目标方言逐项安全转义为 `argv` 列表执行（防止远端 Shell 二次解析；与 `--shell`/`--edit`/`--prompt`/`--repl` 互斥） |
| `--workdir <remote_path>` | 在指定远端工作目录下运行命令 |
| `--env <K=V>` | 注入环境变量（可重复） |
| `--timeout <duration>` | 单次命令执行超时 |
| `--max-output-bytes <n>` | 捕获输出上限（默认 **4 MiB**，最大 **64 MiB**；超限时结果标记 `truncated: true`） |
| `--encoding <auto\|utf8\|raw>` | 输出编码模式：`auto`（默认，自动解码 Windows `cmd` 非 UTF-8/GBK 文本）\| `utf8` \| `raw`（原样输出二进制字节） |
| `-t` / `-tt` / `-T` | 分配 PTY / 强制分配 PTY / 禁用 PTY（`-t`/`-tt` 与 `--json`、`--shell`、`--edit`、`--prompt`、`--repl` 及 `--stdin` 互斥；`-T` 用于禁用 PTY 并取消先前的 `-t`/`-tt`） |
| `-S` / `--control-path` / `--socket <path>` | 复用指定 ControlMaster 套接字 |
| `-p`/`--port`、`-l`/`--user`、`-i`/`--identity`、`-J`/`--proxy-jump`、`-o`/`--option`、`-c`/`--cipher`、`-4`/`--ipv4`、`-6`/`--ipv6`、`-v`/`--verbose`、`-q`/`--quiet` | 标准 OpenSSH 连接与诊断选项 |

- **参数拼接**：未启用 `--argv` 时，位置命令词按空格拼接后交给远端 Shell 执行（与 OpenSSH 一致）。复合逻辑或嵌套引号建议整体加引号、使用 `--prompt`/`--edit`/`--repl` 或改用 `--shell -`。单条命令文本上限为 **1 MiB**。
- **标志解析**：已知本地标志（含 `--lang`、`--color`、`--argv`、`--shell`、`--edit`、`--prompt`、`--repl`）可写在目标主机之前或之后，持续识别至首个远端命令词或 `--`，其后参数原样透传（如 `xops exec --lang zh --color=never web-01 -- ls --color=always`）。
- **输出透传与 JSON**：单目标的远端 `stdout`/`stderr` 原始字节流原样输出，不添加 ANSI 转义码。`--json` 输出包含 `exit_code`、`outcome_kind`、`stdout`、`stderr` 与 `do_not_retry`。

## 2. 受控提权执行（显式启用，单机与批量）

`xops exec` 采用显式提权策略：未传入提权标志时，不会隐式继承节点或 Profile 中保存的 `privilege` 配置，避免常规查询意外提权。需要提权时显式传入 `--priv`、`--sudo`、`--su`、`--doas` 或 `--privilege <none|sudo|su|doas|auto>`（互相互斥）：

```bash
# 使用节点/模板配置的提权策略（未配置、为 none 或临时主机时回落 auto 探测）
xops exec --priv web-01 -- id
xops exec --nodes web-01,web-02 --priv -- systemctl status nginx

# 使用 Vault 提权密码引用（支持完整批量并发）
xops exec --sudo --password-ref offline/web01-sudo web-01 -- systemctl status nginx
xops exec --tags web --concurrency 5 --sudo --password-ref offline/fleet-sudo -- systemctl reload nginx

# 自动探测、指定目标用户、自定义 su/doas 提示正则或握手超时（超时仅单目标）
xops exec --privilege auto --password-ref offline/web01-sudo web-01 -- id
xops exec --sudo --privilege-user postgres --privilege-timeout 20s web-01 -- id
xops exec --privilege su --privilege-prompt-pattern '(?i)password[:：]?' --password-ref offline/root-pass web-01 -- id
xops exec --privilege none web-01 -- id

# 交互输入提权口令（无明文 CLI 参数；免密 sudoers 不弹窗）
xops exec --sudo web-01 -- cat /etc/shadow
xops exec --sudo --prompt-password web-01 -- cat /etc/shadow
xops exec --nodes web-01,web-02 --sudo --prompt-password -- systemctl status nginx

# 交互式 Raw-TTY 提权单命令（-t/-tt 支持按键、缩放与 ~. 断连）
xops exec -t --sudo web-01 -- top

# 单目标位置参数模式的自动记忆覆写（批量模式与 --target 不支持 --remember）
xops exec --remember --alias edge-01 deploy@192.0.2.50 -- uname -a
xops exec --no-remember deploy@192.0.2.50 -- uname -a
```

### 提权口令、超时与并发要点

- **口令解析优先级**：
  - 未启用 `--privilege-non-interactive` 时，按 `显式 --password-ref > 显式 --prompt-password > 节点/模板 privilege_password_ref > 目标节点 Vault 登录密码复用` 顺序求解（仅限 `sudo`/`doas`，`su` 禁止复用登录密码）。
  - 无可用凭据时先尝试免密，仅在交互终端下按需提示输入并复用热连接；非 TTY、`BatchMode=yes` 与 MCP 模式下直接失败关闭。
  - 标志区分：修改节点持久化提权引用使用 `xops hosts node update --priv-password-ref`（或 `xops creds set-node-privilege`），`xops exec` 运行期使用 `--password-ref`。
- **失败隔离**：远端缺失 `sudo`/`doas`/`su`、不在 `sudoers` 或缺少控制终端（`requiretty`）会立即报错并归类为 `not_started`，不会误报密码错误或重复弹窗。
- **`--privilege-non-interactive`**：仅允许免密提权（如 `sudo -n` / `doas -n`），不读取凭据库密码也不弹窗。
- **`--privilege-timeout <duration>`**：仅限单目标模式，批量模式拒绝。
- **`--privilege-prompt-pattern <regex>`**：仅允许配合 `su` / `doas`（正则长度 `<= 256` 字节，仅在认证首部 4 KiB 窗口内匹配）。
- **批量提权并发**：
  - 使用 `--password-ref`、节点持久化 `privilege_password_ref`、自动复用登录密码或 `--privilege-non-interactive` 时，按完整的 `--concurrency N` 并发执行。
  - 显式传入 `--prompt-password` 时，提示输入一次后按单协程顺序执行。
  - 未传 `--prompt-password` 的并发批量中，若个别节点需要交互口令，待其余并发节点完成后，按凭据域分组（`sudo`/`doas` 组与 `su` 组隔离）分别交互提示，并复用热连接顺序重试。

## 3. 脚本执行（`--shell`、`--edit` 与 `--prompt`）

`xops exec` 提供三种脚本输入方式（上限均为 **1 MiB**，自动识别 `#!` shebang），均通过 `-- <args...>` 安全传递位置参数 `$1..$N`，并与批量模式、提权、`--json`、`--stream` 兼容（五种输入模式 `--shell`、`--edit`、`--prompt`、`--repl`、`--argv` 严格互斥）：

### 3.1 本地文件与管道脚本（`--shell <file|->` 与 stdin）

```bash
# 本地脚本（--shell 可写在目标前后，与位置命令及 -t/-tt 互斥；参数写在 -- 后）
xops exec --shell ./scripts/check.sh web-01
xops exec web-01 --shell ./scripts/deploy.sh -- "release v2" --dry-run
xops exec --tags web --concurrency 5 --shell ./scripts/deploy.sh -- prod canary

# 跟随操作员本地脚本软链（默认 --symlink-policy reject；仅对 --shell <file> 生效）
xops exec --shell ./scripts/current.sh --symlink-policy follow_operator_source web-01 -- --check

# 从标准输入读取脚本并传参
cat ./scripts/deploy.sh | xops exec --shell - web-01 -- arg1 "arg 2"

# 省略位置命令与 -- 且 stdin 为管道时，自动进入零参 stdin 脚本模式（适合包含 heredoc 的多行脚本）
xops exec --tags k8s --priv <<'XOPS'
cat <<'EOF' >> /etc/hosts
10.10.1.101 k8s-node1
10.10.1.102 k8s-node2
EOF
XOPS

# 单目标提供位置命令时保持标准 stdin 透传（不作为脚本解析）
cat ./data.txt | xops exec web-01 -- grep ERROR
```

### 3.2 外部编辑器编写脚本（`--edit`）

`--edit` 会在受控私密目录（`0700` 目录、`0600` 临时文件）中生成脚本草稿并拉起 `$VISUAL` 或 `$EDITOR`（均未设置时按平台自动回退至 Unix 的 `vi`/`nano`/`ed` 或 Windows 的 `notepad.exe`；直接按词法切分编辑器命令，不经本机 Shell 拼接，杜绝命令注入），保存退出后作为脚本发送到单目标或批量节点执行：

```bash
# 打开 $VISUAL / $EDITOR 编写一次性脚本并在目标执行
xops exec --edit web-01
xops exec --edit --tags web --priv --stream -- prod canary

# 即使重定向 stdout（如 --json > out.json），编辑器仍自动挂接控制终端（/dev/tty 或 CONIN$/CONOUT$）
xops exec --edit --json web-01 > result.json
```

- **Shebang 与剪刀线模板**：空草稿默认保留空白第 1 行以便直接填写 `#!`（如 `#!/usr/bin/env bash`），随后附带剪刀线 `# ------------------------ >8 ------------------------` 与引导注释。保存后自动剥离剪刀线及其下方内容，**保留剪刀线上方用户自行编写的 `#` 注释**。
- **空稿与非零退出取消安全**：未写入任何非空白内容、删空剪刀线上方内容后保存退出，或编辑器以非零状态退出（如 Vim `:cq`），均会直接中止并安全退出，**不会初始化远程连接或执行任何命令**。
- **互斥约束**：与 `--shell`/`--prompt`/`--repl`/`--argv`、位置命令、`--stdin`、`--symlink-policy`、`--no-history` 及 PTY `-t`/`-tt` 互斥；无可用控制终端时失败关闭。

### 3.3 终端单次多行录入（`--prompt`）

`--prompt` 面向交互式终端场景，允许直接输入或粘贴包含引号、管道、heredoc 的多行片段而无需反复转义：

```bash
# 交互录入多行脚本，空行按 Ctrl-D 执行一次，Ctrl-C 取消
xops exec --prompt web-01
xops exec --prompt --tags k8s --priv -- arg1 "arg 2"
# 提示符 > 下可直接粘贴以下整段内容后按 Ctrl-D：
# lsmod | grep -E 'overlay|br_netfilter'
# cat <<'EOF' >> /etc/hosts
# 10.10.1.101 k8s-node1
# 10.10.1.102 k8s-node2
# EOF
```

- **粘贴保真与取消**：启用括号粘贴（bracketed paste）保留换行与制表符；按 `Ctrl-D`（空行）提交执行，按 `Ctrl-C` 清空粘贴队列并立即取消（不连接远端）；空输入不执行并返回用法错误。
- **TTY 要求与互斥**：要求 `stdin` 为交互式终端（非 TTY 管道请直接省略 `--prompt` 或使用 `--shell -`）；与 `--shell`/`--edit`/`--repl`/`--argv`、位置命令、`--stdin`、`--symlink-policy`、`--no-history` 及 PTY `-t`/`-tt` 互斥。

### 脚本与 `stdin` 路由速查表

| 输入模式标志 | `--` / 位置命令 | `stdin` 类型 | 行为 |
| --- | --- | --- | --- |
| `--shell <path>` | 无位置命令；可选 `-- <args...>` | 任意（**不转发本机 `stdin`**） | 读取本地脚本（`<= 1 MiB`，默认拒绝软链）并独占远端 `stdin` 传输脚本文本；`--` 后参数作为 `$1..$N` |
| `--shell -` | 无位置命令；可选 `-- <args...>` | 任意 | 读取本机 `stdin` 至 EOF（`<= 1 MiB`）作为脚本执行；`--` 后参数作为 `$1..$N` |
| `--edit` | 无位置命令；可选 `-- <args...>` | 需控制终端 | 拉起 `$VISUAL`/`$EDITOR` 编辑私密临时文件，剥离剪刀线后作为脚本执行；空内容取消 |
| `--prompt` | 无位置命令；可选 `-- <args...>` | 需 TTY | 交互读取多行输入直至空行 `Ctrl-D` 作为脚本执行（`Ctrl-C` 取消） |
| 未指定（单目标） | **非空位置命令**（含 `-- <cmd>`） | 非 TTY（管道） | 普通命令模式，将本机 `stdin` 透传给远端命令 |
| 未指定（批量） | **非空位置命令**（未传 `--stdin`） | 任意 | 普通批量命令模式，**不读取也不消耗本机 `stdin`**（安全用于 `while read` / CI / cron） |
| `--stdin`（批量 / 单目标） | **非空位置命令**或 `--argv` | 管道 / 文件 / 重定向 | 批量模式预先读取本机 `stdin`（`<= 1 MiB`）并向每个目标节点广播（见第 5 节）；单目标直接透传本机 `stdin` |
| 未指定 | **无位置命令且无 `--`** | 非 TTY（管道） | 自动进入零参 `stdin` 脚本模式（空输入返回退出码 `2`） |
| 未指定 | **无位置命令** | TTY | 用法错误（退出码 `2`） |

> **注意**：`--shell <file>`、`--edit` 与 `--prompt` 均独占远端标准输入用于传输脚本，**不会转发本机 `stdin`**（避免在 `while read h; do xops exec --shell ...; done < hosts.txt` 循环中吞掉宿主输入）。需要向脚本传参请用 `-- <args...>`；需要向批量命令广播本机输入数据请显式传入 `--stdin`。

## 4. 交互式 Exec REPL（`--repl` 与 `--no-history`）

`--repl` 为单目标或批量目标启动交互式命令执行循环，在整场会话中**复用同一引擎实例与热 SSH 连接池**，适合连续排查与多节点运维：

```bash
# 单目标与提权 REPL（提示符：xops(web-01)> / xops(web-01:priv)> ）
xops exec --repl web-01
xops exec --repl --priv web-01

# 批量多节点 REPL（实时流式输出，并禁用历史落盘）
xops exec --repl --tags web --stream --no-history
```

### 多行续行、粘贴与历史能力

- **自动 heredoc 与反斜杠续行**：自动识别 `<<EOF`、`<<'EOF'`、`<<"EOF"`、`<<\EOF`、`<<-EOF`（剥离行首 `\t`）、单行多 heredoc（按 FIFO 顺序闭合）以及行尾未转义 `\` 续行，自动切换次级提示符 `heredoc(<delim>)> ` / `... `；**不会**在 `<<<` here-string、单双引号内 `<<`、`#` 注释或 `((...))` / `$((...))` 算术移位上误触发。
- **整段粘贴合并**：支持终端括号粘贴（bracketed paste），直接粘贴如 `cat <<'EOF' >> /etc/hosts ... EOF` 或含变量赋值的多行片段时，自动合并为单次脚本文本执行，不会拆成多条割裂的远程调用，也不会污染单行历史。
- **专用持久历史与检索**：单行命令持久化至独立历史文件，支持上下键回溯与 `Ctrl-R` 增量反向搜索；传入 `--no-history` 可彻底禁用历史加载与落盘（`--no-history` 仅允许与 `--repl` 组合）。最近一次执行的脚本（多行输入、`:edit` 或 `:script`）保存在内存中，运行 `:edit` 时自动预填草稿。
- **中断与退出**：按 `Ctrl-C` 可取消正在执行中的远端命令，或清空当前未完成的 heredoc/续行/粘贴缓冲区并返回主提示符（会话保持打开）；在空主提示符按 `Ctrl-D` 优雅退出。
- **失败状态与退出码**：在交互式终端 REPL 中，单目标非零退出会在 `stderr` 输出简洁的 `失败 exit=N`（或信号诊断），批量模式按节点展示状态与汇总，会话保持打开并在正常退出（`:quit`/`Ctrl-D`）时返回退出码 `0`（仅致命引擎错误或中断返回非零）。在非 TTY 管道模式下，远端提交会顺序执行至 EOF 并在退出时透传最后一次非零执行退出码（批量模式为 `1`）；而本地 REPL 语法/元命令错误（如未知 `:meta`、`:edit`、EOF 未闭合 heredoc 或超长输入）会立即失败关闭，不再执行后续行。
- **互斥约束**：`--repl` 与 `--shell`、`--edit`、`--prompt`、`--argv`、位置命令、`--`、`--stdin`、`--symlink-policy`、`--json`、`--out-dir` 及 PTY `-t`/`-tt` 互斥。

### REPL 元命令（支持 `Tab` 补全）

| 元命令 | 说明 |
| --- | --- |
| `:help` / `:?` | 显示 REPL 帮助与元命令列表 |
| `:edit [-- <args...>]` | 调用 `$VISUAL`/`$EDITOR` 编辑脚本（自动预填上一次脚本草稿）并执行，可经 `--` 传递位置参数 |
| `:argv <cmd> [args...]` | 按安全壳词法切分参数，以 `--argv` 方言安全转义模式执行单条命令 |
| `:script [-- <args...>]` | 进入多行脚本录入（同 `--prompt`，空行 `Ctrl-D` 执行，`Ctrl-C` 取消），可经 `--` 传参 |
| `:mode [auto\|command\|script]` | 查看或切换提交模式：`auto`（默认：单行按命令、多行按脚本）\| `command` \| `script` |
| `:targets` | 显示当前会话的目标节点摘要 |
| `:stream [on\|off]` | 查看或实时切换批量流式输出（仅批量模式可用） |
| `:clear` | 清空终端屏幕 |
| `:exec <raw>` | 原样发送 `<raw>` 到远端执行，绕过 `:` 元命令及 `exit`/`quit` 拦截 |
| `:quit` / `:exit` / `:q` | 退出 REPL（在主提示符单独输入 `exit` 或 `quit` 同样退出） |

## 5. 多节点并发批量执行与广播标准输入（`--stdin`）

传入 `--all`、`--nodes`、`--tags` 或多个 `--target` 时，`xops exec` 自动进入并发批量模式（位置目标 `<target>` 与批量选择器严格互斥）：

```bash
# 按标签并发执行并排除维护节点
xops exec --tags web --exclude-nodes web-maint-01 --concurrency 5 -- uptime

# 按节点 ID 列表执行，开启实时带前缀流式输出（--stream）与快速失败（--fail-fast）
xops exec --nodes web-01,web-02,web-03 --concurrency 3 --stream --fail-fast -- df -h

# 对全部托管节点执行（排除 canary），并将每节点日志落盘到独立目录
xops exec --all --exclude-tags canary --out-dir ./batch-logs --timeout 1m -- uname -r

# 显式传入多个目标规格
xops exec --target web-01 --target deploy@192.0.2.20 --json -- hostname

# 显式广播本地 stdin（<= 1 MiB）到所有节点（支持普通命令、--argv 与 --priv 提权）
xops exec --tags k8s --priv --stdin -- tee -a /etc/hosts <<'EOF'
10.10.1.101 k8s-node1
10.10.1.102 k8s-node2
EOF
```

### 批量 `stdin` 安全默认与 `--stdin` 广播规则

- **默认不消耗宿主 `stdin`**：在批量位置命令模式下，**未传 `--stdin` 时绝不会读取本机标准输入**。这保证了 `while read` 循环、CI 流水线与 cron 任务不会被批量子进程误吞输入流。
- **显式 `--stdin` 广播**：传入 `--stdin` 后，CLI 会先有界读取本机标准输入（上限 **1 MiB**，超限返回 `limit_exceeded`），将其安全广播给每个并发节点（同时兼容普通批量与 `--priv`/`--sudo`/`--su`/`--doas` 批量提权），并在门控审计绑定中记录 `stdin_sha256` 摘要。
- **互斥约束**：`--stdin` 需要非空位置命令（或 `--argv` 命令），与 `--shell`、`--edit`、`--prompt`、`--repl` 及 PTY `-t`/`-tt` 互斥。

> **常见误区警告**：在批量模式下，切勿在**未加 `--stdin`** 时用管道或 heredoc 直接喂给 `tee`/`cat`（例如 `cat <<'EOF' | xops exec --tags web -- tee -a /etc/hosts`），否则 `tee` 收到的是空输入、不会写入任何内容！请按场景二选一：
> 1. 显式传入 `--stdin` 广播数据：`xops exec --tags web --priv --stdin -- tee -a /etc/hosts <<'EOF'`；
> 2. 改用外层脚本模式（省略位置命令与 `--`）：`xops exec --tags web --priv <<'XOPS'`，在脚本正文内直接写 `cat <<'EOF' >> /etc/hosts ... EOF`。

### 批量选择器与运行时标志

| 标志 | 说明 |
| --- | --- |
| `--all` | 选中全部托管节点 |
| `--nodes <id,...>` | 按节点 ID 选择（逗号分隔，可重复） |
| `--tags <tag,...>` | 按标签选择（逗号分隔，可重复） |
| `--target` / `--targets <spec,...>` | 显式目标规格（可重复；指定多个时进入批量模式） |
| `--exclude-nodes <id,...>` | 排除指定节点 ID（支持 `user@host`） |
| `--exclude-tags <tag,...>` | 排除带指定标签的节点 |
| `--concurrency <n>` | 最大并发节点数 |
| `--fail-fast` | 首个节点失败后立即取消其余待执行节点 |
| `--stream` | 按节点别名逐行（`[alias]`）实时流式打印输出（启用色彩时按节点标签确定性分配 6 种 ANSI 前景色，远端载荷字节原样输出） |
| `--out-dir <dir>` | 将每节点输出写入指定沙箱目录（`node-<alias>.std*.log`） |
| `--stdin` | 显式读取本机标准输入（`<= 1 MiB`）并广播至每个目标节点（支持普通命令、`--argv` 与 `--priv`；审计绑定 `stdin_sha256`） |
| `--encoding <mode>` | 输出编码：`auto`（默认）\| `utf8` \| `raw` |

- **别名保留与多目标校验**：输出标题、`--stream` 前缀、`--out-dir` 文件名及 `--json` 的 `display_target` 均保留用户输入别名。若误把逗号分隔的多目标写成位置参数（如 `xops exec a,b uname`），CLI 会直接提示改用 `--nodes a,b`。
- **状态徽章与着色**：人类输出区分 `[成功]`、`[失败 exit=N]`、`[信号终止 SIG...]`、`[未启动]` 与 `[终态未知 - 严禁重试]`。`--color <auto|always|never>`（以及 `XOPS_COLOR`、`NO_COLOR`）统一控制状态徽章、节点标题与 `--stream` 的确定性 6 色 `[alias]` 前缀着色，每条前缀后立即重置样式，不改写远端输出字节。
- **结构化输出字段**：批量 `--json` 包含每节点 `display_target`、`exit_code`、`signal`、`stdout`、`stderr`、`stdout_bytes`、`stderr_bytes` 与截断标记。

## 6. 执行环境配置（方言、解释器与跨平台兼容）

默认情况下，`xops exec` 使用 **`interpreter: server` + `login: inherit`** 直通模式，直接将命令交给远端默认 SSH Shell，不假设远端预装 Bash（Linux/Alpine、macOS zsh、fish、BSD csh/tcsh、Windows OpenSSH 均可直接工作）。

配置按 7 级优先级生效：`CLI 标志 > Playbook 步骤 > Playbook settings > 节点 execution > Profile execution > 全局 execution > 内置默认（server）`。需要显式指定时使用：

- `--dialect`：`posix` | `fish` | `csh` | `powershell` | `cmd` | `raw`
- `--interpreter`：`server` | `sh` | `bash` | `zsh` | `fish` | `csh` | `tcsh` | `powershell` | `pwsh` | `cmd`
- `--login`：`disabled` | `login` | `inherit`

```bash
# 显式使用 POSIX bash、fish 或 FreeBSD tcsh
xops exec --dialect posix --interpreter bash --login disabled web-01 -- 'echo "$PATH"'
xops exec --dialect fish --interpreter fish web-01 -- 'status is-login; echo $PATH'
xops exec --dialect csh --interpreter tcsh bsd-01 -- 'echo $path'

# Windows OpenSSH 节点（PowerShell / pwsh / cmd）
xops exec --dialect powershell --interpreter pwsh win-01 -- 'Get-Service | Select-Object -First 5'
printf 'Write-Output "HELLO $args"; exit 42\n' | xops exec --dialect powershell --shell - win-01 -- world
xops exec --dialect cmd --interpreter cmd win-01 -- 'ver'
xops exec --encoding raw win-01 -- 'type data.bin' > data.bin
```

- **Windows 编码与输出**：PowerShell 自动启用 UTF-8 并抑制进度噪音；`cmd` 默认按 `--encoding auto` 解码中文 GBK 等非 UTF-8 文本，导出二进制数据时请加 `--encoding raw`。
- **部分覆写与组合校验**：只传部分参数时会自动补齐兼容默认值（如 `--interpreter bash` 自动补全 `dialect=posix, login=disabled`）；非法组合（如 `sh` + `login=login`）立即返回退出码 `2`。
- **脚本解释器解析（`--shell` / `--edit` / `--prompt` / REPL 脚本）**：
  - 按 `CLI --interpreter > #! shebang > CLI --dialect 默认解释器 > sh` 顺序解析（当未指定 `--interpreter` 与 `#!`、且传入 `--login login` 并省略 `--dialect` 或指定 `--dialect posix` 时，默认回落至 `bash`）；省略 `--dialect` 时自动继承节点/模板/全局的外层登录壳方言，使带参 `#!/bin/bash` 脚本可在 `csh`/`fish` 登录壳主机上运行。
  - Windows `cmd` 节点未指定方言、解释器或 `#!` 时会直接报错并提示传入 `--dialect powershell`；`csh`/`tcsh` 脚本解释器不支持传递非空位置参数。

## 7. 三态执行结果与退出码

XOps 将每台主机的执行终态严格区分为三种状态，避免将不确定断连误判为失败或成功：

| `outcome_kind`（JSON） | 含义 | 自动重试 | 单目标退出码 | 批量模式退出码 |
| --- | --- | :---: | --- | --- |
| `completed` | 远端进程已结束并回报明确状态 | 视命令幂等性 | 远端退出码（`0..255`）或 `128 + signal`（审计写失败强制非零） | 全部节点成功为 `0`；任一节点非零/失败/未启动/未知时返回 **`1`** |
| `not_started` | 建连、认证、护栏拒绝或启动前失败，远端**确定未执行** | **可以** | `255` | **`1`** |
| `unknown` | 命令已启动但中途断连、超时或丢失退出状态，**无法确认是否生效** | **禁止自动重试** | `255`（交互文本模式 `Ctrl-C` 返回 `130`；`--json` 模式返回 `255`）；JSON 置 `"do_not_retry": true` | **`1`**（节点级标记 `"do_not_retry": true`） |

> **重试安全规则**：JSON 返回 `"outcome_kind": "unknown"`（错误信封 `error_code: "outcome_unknown"`）或 `"do_not_retry": true` 时，切勿盲目重放写操作；请先用只读检查或 `xops audit tail` 核实远端状态。

## 相关文档

- [SSH、隧道与多路复用](./ssh)
- [主机资产、复用模板与配置同步](./hosts)
- [凭据路由与密钥管理](./credentials)
- [Playbook、护栏与审计](./automation)
