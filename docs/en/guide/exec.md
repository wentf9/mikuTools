# Command Execution and Batch Runs

`xops exec` covers single-host command execution, dialect-safe per-argument quoting (`--argv`), explicit opt-in privilege escalation (`sudo`/`su`/`doas`), local or piped script execution (`--shell <file|->`), interactive multiline entry and editor composition (`--prompt` / `--edit`), an interactive Exec REPL reusing warm connections (`--repl`), and concurrent multi-node batch runs with explicit stdin broadcast (`--stdin`) and three-state outcome tracking.

## 1. Single-Target Execution & Safe `--argv` Quoting

```bash
# Basic usage (use -- to separate remote flags)
xops exec web-01 -- uname -a
xops exec web-01 -vvv uname -a
xops exec --port 2222 --user deploy --proxy-jump bastion 192.0.2.10 -- df -h

# Working directory, environment overrides, timeout, and output cap
xops exec --workdir /srv/app --env APP_ENV=prod --timeout 30s --max-output-bytes 1048576 web-01 -- ./healthcheck.sh

# Allocate or disable PTY (policy-level RequestTTY applies only to xops ssh)
xops exec -t web-01 -- top
xops exec -tt web-01 -- htop

# Structured JSON output (-t/-tt PTY and --repl reject --json)
xops exec web-01 --json -- hostname
```

### Avoiding Shell Quoting Pitfalls with `--argv`

Like OpenSSH, default positional command mode joins command tokens with spaces and hands the resulting string to the remote shell. Pipes and nested quotes easily trigger local/remote double-parsing surprises:

```bash
# Pitfall 1: unquoted '|' is intercepted by your LOCAL shell, so grep runs locally!
xops exec web-01 -- lsmod | grep -E 'overlay|br_netfilter'

# Pitfall 2: missing inner quotes makes the REMOTE shell treat 'br_netfilter' as a second pipeline stage
xops exec web-01 -- "lsmod | grep -E overlay|br_netfilter"

# Right way A (shell pipeline or redirection): outer double quotes + inner single quotes
xops exec web-01 -- "lsmod | grep -E 'overlay|br_netfilter'"

# Right way B (single executable + complex regex/spaces/quotes): use --argv for dialect-safe per-arg quoting
xops exec --argv web-01 -- grep -E 'overlay|br_netfilter' /proc/modules
xops exec --argv web-01 -- printf '%s\n' "hello world" '$HOME' "a'b"
xops exec --argv --dialect powershell win-01 -- cmd.exe /c echo "hello world"
```

- **`--argv` semantics & boundaries**: Quotes the command and every argument individually for the target shell dialect (POSIX / Fish / Csh / PowerShell / cmd), preventing remote shell word-splitting, globbing, and `$VAR` expansion. Use `--argv` for a **single command with literal arguments** — it is **not** for shell pipes (`|`), redirects (`>`/`>>`), or command chains (`&&`/`;`). For remote shell pipelines or multi-line scripts, quote the whole shell command or use `--prompt`, `--edit`, `--repl`, or `--shell -`.
- **`--argv` compatibility**: Works with `--stdin`, `--priv`/`--sudo`/`--su`/`--doas`, `--workdir`, `--env`, `--dialect`, `--interpreter`, `-t`/`-tt`, and batch selectors (`--stdin` and `-t`/`-tt` remain mutually exclusive); mutually exclusive with `--shell`, `--edit`, `--prompt`, and `--repl`, and requires a non-empty command. `--argv` requires a concrete shell dialect (rejects `--dialect raw` and bare `--interpreter server` without a concrete dialect, and `--dialect cmd` rejects unquotable metacharacters such as `"%!^&|<>()` as well as a trailing `\` in arguments requiring quoting).

### Common Single-Target Flags

| Flag | Description |
| --- | --- |
| `--argv` | Pass positional command and arguments as dialect-quoted `argv` (prevents remote shell double-parsing; mutually exclusive with `--shell`/`--edit`/`--prompt`/`--repl`) |
| `--workdir <remote_path>` | Run the remote command inside a specific working directory |
| `--env <K=V>` | Set remote environment variables (repeatable) |
| `--timeout <duration>` | Command execution timeout |
| `--max-output-bytes <n>` | Maximum captured output (default **4 MiB**, max **64 MiB**; overflow sets `truncated: true`) |
| `--encoding <auto\|utf8\|raw>` | Remote output decoding: `auto` (default, decodes Windows `cmd` non-UTF-8/GBK text) \| `utf8` \| `raw` (pass raw binary bytes untouched) |
| `-t` / `-tt` / `-T` | Allocate PTY / force PTY / disable PTY (`-t`/`-tt` are mutually exclusive with `--json`, `--shell`, `--edit`, `--prompt`, `--repl`, and `--stdin`; `-T` disables PTY and cancels earlier `-t`/`-tt`) |
| `-S` / `--control-path` / `--socket <path>` | Reuse an active ControlMaster socket |
| `-p`/`--port`, `-l`/`--user`, `-i`/`--identity`, `-J`/`--proxy-jump`, `-o`/`--option`, `-c`/`--cipher`, `-4`/`--ipv4`, `-6`/`--ipv6`, `-v`/`--verbose`, `-q`/`--quiet` | Standard OpenSSH connection and diagnostic flags |

- **Argument joining**: Without `--argv`, positional command tokens are space-joined for the remote shell (matching OpenSSH). Pass compound logic or nested quotes as a single quoted string, or use `--prompt`/`--edit`/`--repl`/`--shell -`. Single command text is capped at **1 MiB**.
- **Flag parsing**: Known local flags (including `--lang`, `--color`, `--argv`, `--shell`, `--edit`, `--prompt`, `--repl`) can appear before or after `<target>` until the first remote command token or `--`; remaining arguments pass through untouched (e.g. `xops exec --lang zh --color=never web-01 -- ls --color=always`).
- **Stream passthrough and JSON**: Single-target remote `stdout` and `stderr` bytes are forwarded untouched without ANSI wrapping. `--json` output includes `exit_code`, `outcome_kind`, `stdout`, `stderr`, and `do_not_retry`.

## 2. Privilege Escalation (Explicit Opt-In, Single Target & Batch)

`xops exec` uses explicit opt-in privilege escalation: unless a privilege flag is passed, persisted node or profile `privilege` settings are never inherited implicitly, keeping routine queries unprivileged. Opt in explicitly with `--priv`, `--sudo`, `--su`, `--doas`, or `--privilege <none|sudo|su|doas|auto>` (mutually exclusive):

```bash
# Use node/profile privilege config (falls back to auto probing if unset, none, or ad-hoc)
xops exec --priv web-01 -- id
xops exec --nodes web-01,web-02 --priv -- systemctl status nginx

# Escalate via Vault password reference (supports full batch concurrency)
xops exec --sudo --password-ref offline/web01-sudo web-01 -- systemctl status nginx
xops exec --tags web --concurrency 5 --sudo --password-ref offline/fleet-sudo -- systemctl reload nginx

# Auto-detect, target user, custom su/doas prompt regex, or handshake timeout (single-target only)
xops exec --privilege auto --password-ref offline/web01-sudo web-01 -- id
xops exec --sudo --privilege-user postgres --privilege-timeout 20s web-01 -- id
xops exec --privilege su --privilege-prompt-pattern '(?i)password[:：]?' --password-ref offline/root-pass web-01 -- id
xops exec --privilege none web-01 -- id

# Interactive privilege password (no plaintext CLI flags; NOPASSWD hosts succeed without prompting)
xops exec --sudo web-01 -- cat /etc/shadow
xops exec --sudo --prompt-password web-01 -- cat /etc/shadow
xops exec --nodes web-01,web-02 --sudo --prompt-password -- systemctl status nginx

# Interactive Raw-TTY privileged command (-t/-tt support keyboard input, resize, and ~. escapes)
xops exec -t --sudo web-01 -- top

# Per-call auto-remember override (single positional target only; rejected in batch mode and with --target)
xops exec --remember --alias edge-01 deploy@192.0.2.50 -- uname -a
xops exec --no-remember deploy@192.0.2.50 -- uname -a
```

### Escalation Precedence, Timeouts & Concurrency

- **Password precedence**:
  - Unless `--privilege-non-interactive` is set, credentials resolve in order: `explicit --password-ref > explicit --prompt-password > node/profile privilege_password_ref > target node's Vault login password reuse` (`sudo`/`doas` only; never `su`).
  - When no password source applies, passwordless escalation is tried first, and interactive terminals prompt on demand while reusing the pooled SSH connection. Non-TTY, `BatchMode=yes`, and MCP sessions fail closed.
  - Flag distinction: node-level inventory commands use `--priv-password-ref` (or `xops creds set-node-privilege`), while runtime `xops exec` uses `--password-ref`.
- **Failure separation**: Missing remote `sudo`/`doas`/`su` binaries, `sudoers` denials, and missing controlling TTY (`requiretty`) fail immediately as `not_started` without misleading password prompts.
- **`--privilege-non-interactive`**: Strictly enforces passwordless escalation (`sudo -n` / `doas -n`) with no Vault lookup and no prompts.
- **`--privilege-timeout <duration>`**: Supported on single-target executions only; rejected in batch mode.
- **`--privilege-prompt-pattern <regex>`**: Allowed only for `su` and `doas` (max 256 bytes, matched within the initial 4 KiB auth header window).
- **Batch concurrency**:
  - Runs at full `--concurrency N` with `--password-ref`, persisted node `privilege_password_ref`, login-password reuse, or `--privilege-non-interactive`.
  - Explicit `--prompt-password` prompts once and runs sequentially.
  - In concurrent batches without `--prompt-password`, nodes that unexpectedly need a password are retried sequentially on their pooled connections after concurrent workers finish, grouped separately by credential domain (`sudo`/`doas` vs. `su`).

## 3. Script Execution (`--shell`, `--edit`, and `--prompt`)

`xops exec` offers three script-input modes (each capped at **1 MiB** with automatic `#!` shebang detection), all passing positional arguments `$1..$N` safely via `-- <args...>` and compatible with batch mode, privilege escalation, `--json`, and `--stream` (the five input modes `--shell`, `--edit`, `--prompt`, `--repl`, and `--argv` are mutually exclusive):

### 3.1 Local Files & Piped Stdin Scripts (`--shell <file|->`)

```bash
# Local script (--shell works before or after <target>; mutually exclusive with positional command and -t/-tt; script args follow --)
xops exec --shell ./scripts/check.sh web-01
xops exec web-01 --shell ./scripts/deploy.sh -- "release v2" --dry-run
xops exec --tags web --concurrency 5 --shell ./scripts/deploy.sh -- prod canary

# Follow an operator-specified local symlinked script (default --symlink-policy is reject; valid only with --shell <file>)
xops exec --shell ./scripts/current.sh --symlink-policy follow_operator_source web-01 -- --check

# Read script from stdin and pass arguments
cat ./scripts/deploy.sh | xops exec --shell - web-01 -- arg1 "arg 2"

# Omit positional command and -- with piped stdin to auto-enter zero-arg stdin script mode (ideal for heredoc blocks)
xops exec --tags k8s --priv <<'XOPS'
cat <<'EOF' >> /etc/hosts
10.10.1.101 k8s-node1
10.10.1.102 k8s-node2
EOF
XOPS

# Single-target positional commands preserve standard host stdin passthrough
cat ./data.txt | xops exec web-01 -- grep ERROR
```

### 3.2 Compose in `$VISUAL` / `$EDITOR` (`--edit`)

`--edit` creates a private temp file inside a `0700` directory (`0600` file mode) and launches `$VISUAL` or `$EDITOR` directly (falling back to `vi`/`nano`/`ed` on Unix or `notepad.exe` on Windows when both are unset; tokenized safely without a local shell, preventing shell injection), then executes the saved script on single or batch targets:

```bash
# Compose a script in $VISUAL / $EDITOR and execute it
xops exec --edit web-01
xops exec --edit --tags web --priv --stream -- prod canary

# Even when stdout is redirected (e.g. --json > out.json), the editor attaches to the controlling TTY (/dev/tty or CONIN$/CONOUT$)
xops exec --edit --json web-01 > result.json
```

- **Shebang & scissors template**: An empty draft keeps line 1 blank so `#!` shebangs (e.g. `#!/usr/bin/env bash`) work on line 1, followed by the scissors line `# ------------------------ >8 ------------------------` and commented guidance below it. Everything from the scissors line downward is stripped on save, while **user `#` comments above the scissors line stay intact**.
- **Cancel-safe on empty content or non-zero exit**: Saving with empty or whitespace-only text above the scissors line, or exiting the editor with a non-zero status (e.g. `:cq` in Vim), aborts cleanly without opening SSH connections or executing anything remotely.
- **Conflicts**: Mutually exclusive with `--shell`/`--prompt`/`--repl`/`--argv`, positional command, `--stdin`, `--symlink-policy`, `--no-history`, and PTY `-t`/`-tt`; fails closed when no controlling TTY is available.

### 3.3 Single-Shot Interactive Multiline Entry (`--prompt`)

`--prompt` reads a multiline script directly from an interactive terminal so you can type or paste commands with quotes, pipes, and heredocs verbatim:

```bash
# Enter or paste multiline commands; press Ctrl-D on an empty line to execute once, Ctrl-C to cancel
xops exec --prompt web-01
xops exec --prompt --tags k8s --priv -- arg1 "arg 2"
# At the > prompt, paste the full snippet directly and press Ctrl-D:
# lsmod | grep -E 'overlay|br_netfilter'
# cat <<'EOF' >> /etc/hosts
# 10.10.1.101 k8s-node1
# 10.10.1.102 k8s-node2
# EOF
```

- **Fidelity & cancellation**: Bracketed paste preserves newlines and tabs; `Ctrl-D` on an empty line executes the block once as a script, `Ctrl-C` clears any queued paste and cancels without connecting remotely, and empty input exits with a usage error without running.
- **TTY requirement & conflicts**: Requires interactive TTY `stdin` (for non-TTY piped scripts, omit `--prompt` or pass `--shell -`); mutually exclusive with `--shell`/`--edit`/`--repl`/`--argv`, positional command, `--stdin`, `--symlink-policy`, `--no-history`, and PTY `-t`/`-tt`.

### Script & `stdin` Routing Matrix

| Input Mode Flag | `--` / Positional Command | `stdin` Type | Behavior |
| --- | --- | --- | --- |
| `--shell <path>` | No positional command; optional `-- <args...>` | Any (**host `stdin` is NOT forwarded**) | Reads local script (`<= 1 MiB`, symlinks rejected by default) and streams it exclusively over remote `stdin`; `--` args become `$1..$N` |
| `--shell -` | No positional command; optional `-- <args...>` | Any | Reads local `stdin` to EOF (`<= 1 MiB`) as the script body; `--` args become `$1..$N` |
| `--edit` | No positional command; optional `-- <args...>` | Controlling TTY required | Opens `$VISUAL`/`$EDITOR` on a private temp file, strips the scissors section, and runs the script; empty cancels |
| `--prompt` | No positional command; optional `-- <args...>` | TTY required | Reads multiline input interactively until `Ctrl-D` on an empty line and executes as script (`Ctrl-C` cancels) |
| Omitted (single target) | **Non-empty positional command** (including `-- <cmd>`) | Non-TTY (piped) | Normal command mode; forwards host `stdin` to the remote command |
| Omitted (batch) | **Non-empty positional command** (no `--stdin`) | Any | Normal batch command mode; **never reads or consumes host `stdin`** (safe for `while read`, CI, and cron) |
| `--stdin` (batch / single target) | **Non-empty positional command** or `--argv` | Pipe / file / redirect | In batch mode, reads host `stdin` (`<= 1 MiB`) upfront and broadcasts it to every target (see Section 5); on a single target, passes host `stdin` through directly |
| Omitted | **Empty and no `--`** | Non-TTY (piped) | Auto-enters zero-arg `stdin` script mode (empty input returns exit code `2`) |
| Omitted | **Empty** | TTY | Usage error (exit code `2`) |

> **Note**: `--shell <file>`, `--edit`, and `--prompt` reserve remote `stdin` solely for the script body and **never forward host `stdin`** (keeping `while read h; do xops exec --shell ...; done < hosts.txt` loops safe). Pass script arguments via `-- <args...>`, or pass `--stdin` explicitly to broadcast host input to batch positional commands.

## 4. Interactive Exec REPL (`--repl` and `--no-history`)

`--repl` starts an interactive single-target or batch execution loop that **reuses the same warm SSH connection pool** across commands, ideal for iterative troubleshooting and fleet operations:

```bash
# Single-target and privileged REPL (prompts: xops(web-01)> / xops(web-01:priv)> )
xops exec --repl web-01
xops exec --repl --priv web-01

# Batch fleet REPL with live streaming and persistent history disabled
xops exec --repl --tags web --stream --no-history
```

### Multiline Continuation, Paste & History

- **Automatic heredoc & trailing `\` continuation**: Detects `<<EOF`, `<<'EOF'`, `<<"EOF"`, `<<\EOF`, `<<-EOF` (tab-stripping), multiple heredocs on one line (closed in FIFO order), and unescaped trailing `\` line continuations, switching to `heredoc(<delim>)> ` / `... ` prompts. Does **not** false-trigger on `<<<` here-strings, `<<` inside quotes, `#` comments, or `((...))` / `$((...))` arithmetic bitshifts.
- **Bracketed multiline paste**: Pasting multi-line snippets (such as `cat <<'EOF' >> /etc/hosts ... EOF` or variable assignments across lines) coalesces the block into a single script submission instead of splitting lines across separate SSH execs or polluting single-line history.
- **Dedicated persistent history & search**: Single-line commands persist to a dedicated REPL history file with Up/Down recall and `Ctrl-R` incremental reverse search; pass `--no-history` to disable loading and saving (valid only with `--repl`). The most recent script (from multiline input, `:edit`, or `:script`) is kept in memory to pre-fill `:edit`.
- **Interrupt & exit**: `Ctrl-C` cancels an in-flight remote command or discards an active heredoc/continuation/paste buffer while keeping the REPL alive; `Ctrl-D` on an empty primary prompt exits cleanly.
- **Failure reporting & exit codes**: In an interactive TTY REPL, non-zero single-target commands emit a concise `FAIL exit=N` status line (or signal diagnostic) on `stderr` while batch runs print per-node status and summary; the session stays open and exits `0` on clean `:quit`/`Ctrl-D` (only fatal engine errors or interrupts exit non-zero). In non-TTY piped mode, remote submissions execute sequentially to EOF and the process exits with the last non-zero execution exit code (`1` in batch mode) if any failed, whereas local REPL syntax/meta errors (such as unknown `:meta`, `:edit`, unclosed heredoc at EOF, or oversize input) fail closed immediately without running subsequent lines.
- **Conflicts**: `--repl` is mutually exclusive with `--shell`, `--edit`, `--prompt`, `--argv`, positional commands, `--`, `--stdin`, `--symlink-policy`, `--json`, `--out-dir`, and PTY `-t`/`-tt`.

### REPL Meta-Commands (with `Tab` Completion)

| Meta-Command | Description |
| --- | --- |
| `:help` / `:?` | Show REPL help and meta-command summary |
| `:edit [-- <args...>]` | Open `$VISUAL`/`$EDITOR` (pre-filled with the last script) and execute the saved script with optional `--` args |
| `:argv <cmd> [args...]` | Lex shell-quoted arguments safely and submit in `--argv` dialect-quoted mode |
| `:script [-- <args...>]` | Read a multiline script until `Ctrl-D` on an empty line (same as `--prompt`; `Ctrl-C` cancels) with optional `--` args |
| `:mode [auto\|command\|script]` | Show or switch submission mode: `auto` (default: single-line command, multiline script) \| `command` \| `script` |
| `:targets` | Display the active target summary |
| `:stream [on\|off]` | Show or toggle live batch streaming (batch mode only) |
| `:clear` | Clear the terminal screen |
| `:exec <raw>` | Run `<raw>` verbatim on remote target(s), bypassing `:` meta-commands and bare `exit`/`quit` |
| `:quit` / `:exit` / `:q` | Exit the REPL (bare `exit` or `quit` on a primary line also exits) |

## 5. Concurrent Batch Execution & Broadcast Stdin (`--stdin`)

Passing `--all`, `--nodes`, `--tags`, or multiple `--target` values switches `xops exec` into concurrent batch mode (mutually exclusive with a positional `<target>`):

```bash
# Fan out by tag while excluding a maintenance node
xops exec --tags web --exclude-nodes web-maint-01 --concurrency 5 -- uptime

# Target explicit node IDs with live prefixed streaming (--stream) and --fail-fast
xops exec --nodes web-01,web-02,web-03 --concurrency 3 --stream --fail-fast -- df -h

# Target all managed nodes (excluding canary) and save per-node logs
xops exec --all --exclude-tags canary --out-dir ./batch-logs --timeout 1m -- uname -r

# Multiple explicit targets
xops exec --target web-01 --target deploy@192.0.2.20 --json -- hostname

# Explicitly broadcast local stdin (<= 1 MiB) to every node (works with plain commands, --argv, and --priv)
xops exec --tags k8s --priv --stdin -- tee -a /etc/hosts <<'EOF'
10.10.1.101 k8s-node1
10.10.1.102 k8s-node2
EOF
```

### Safe Batch `stdin` Default & `--stdin` Broadcast

- **Host `stdin` is never consumed by default**: In batch positional mode **without `--stdin`**, `xops exec` never reads host `stdin`. This keeps `while read` loops, CI jobs, and cron pipelines safe from unexpected stdin consumption.
- **Explicit `--stdin` broadcast**: When `--stdin` is set, the CLI reads bounded local stdin upfront (**<= 1 MiB**, failing with `limit_exceeded` if larger), broadcasts a fresh copy to every node (supported for both plain and `--priv`/`--sudo`/`--su`/`--doas` batch execution), and binds `stdin_sha256` into the Gate audit record.
- **Conflicts**: `--stdin` requires a non-empty command (positional or `--argv`) and is mutually exclusive with `--shell`, `--edit`, `--prompt`, `--repl`, and PTY `-t`/`-tt`.

> **Pitfall Warning**: In batch mode, do **not** pipe a heredoc to `tee`/`cat` **without `--stdin`** (e.g. `cat <<'EOF' | xops exec --tags web -- tee -a /etc/hosts`) — `tee` will receive empty stdin and write 0 bytes! Choose one of:
> 1. Broadcast explicitly with `--stdin`: `xops exec --tags web --priv --stdin -- tee -a /etc/hosts <<'EOF'`;
> 2. Use outer script mode (omit positional command and `--`): `xops exec --tags web --priv <<'XOPS'` with `cat <<'EOF' >> /etc/hosts ... EOF` inside the script body.

### Batch Selectors and Runtime Flags

| Flag | Description |
| --- | --- |
| `--all` | Select all managed nodes |
| `--nodes <id,...>` | Select managed nodes by ID (comma-separated, repeatable) |
| `--tags <tag,...>` | Select managed nodes by tag (comma-separated, repeatable) |
| `--target` / `--targets <spec,...>` | Explicit target specs (repeatable; >1 switches to batch mode) |
| `--exclude-nodes <id,...>` | Exclude specific node IDs (supports `user@host`) |
| `--exclude-tags <tag,...>` | Exclude nodes matching specific tags |
| `--concurrency <n>` | Maximum concurrent nodes |
| `--fail-fast` | Cancel remaining pending nodes after the first failure |
| `--stream` | Stream live `[alias]`-prefixed stdout/stderr lines (deterministic 6-color ANSI prefixes per target label when color is enabled; remote payload bytes stay untouched) |
| `--out-dir <dir>` | Write per-node logs (`node-<alias>.std*.log`) into a sandboxed directory |
| `--stdin` | Read bounded local stdin (`<= 1 MiB`) and broadcast it to every batch target (works with plain commands, `--argv`, and `--priv`; audit-bound via `stdin_sha256`) |
| `--encoding <mode>` | Output decoding: `auto` (default) \| `utf8` \| `raw` |

- **Alias preservation and target validation**: Headers, `--stream` prefixes, `--out-dir` filenames, and `--json` `display_target` fields preserve user-typed aliases. Passing comma-separated targets positionally (e.g. `xops exec a,b uname`) fails fast and suggests `--nodes a,b`.
- **Status badges and color**: Human output distinguishes `[ok]`, `[FAIL exit=N]`, `[KILLED SIG...]`, `[not_started]`, and `[UNKNOWN - DO NOT RETRY]`. `--color <auto|always|never>` (with `XOPS_COLOR` and `NO_COLOR`) controls badge/header styling and deterministic 6-color `[alias]` prefixes in `--stream` mode; each prefix resets cleanly before the untouched remote payload bytes.
- **Structured JSON fields**: Batch `--json` reports per-node `display_target`, `exit_code`, `signal`, `stdout`, `stderr`, `stdout_bytes`, `stderr_bytes`, and truncation flags.

## 6. Execution Profiles (Dialect, Interpreter & Cross-OS)

By default, `xops exec` runs in **`interpreter: server` + `login: inherit`** passthrough mode, sending commands directly to the remote default SSH shell with no Bash prerequisite (works across Linux/Alpine, macOS zsh, fish, BSD csh/tcsh, and Windows OpenSSH).

Settings resolve across a 7-level hierarchy: `CLI flags > Playbook step > Playbook settings > Node execution > Profile execution > Global execution > default (server)`. Override explicitly with:

- `--dialect`: `posix` | `fish` | `csh` | `powershell` | `cmd` | `raw`
- `--interpreter`: `server` | `sh` | `bash` | `zsh` | `fish` | `csh` | `tcsh` | `powershell` | `pwsh` | `cmd`
- `--login`: `disabled` | `login` | `inherit`

```bash
# Explicit POSIX bash, fish, or FreeBSD tcsh
xops exec --dialect posix --interpreter bash --login disabled web-01 -- 'echo "$PATH"'
xops exec --dialect fish --interpreter fish web-01 -- 'status is-login; echo $PATH'
xops exec --dialect csh --interpreter tcsh bsd-01 -- 'echo $path'

# Windows OpenSSH (PowerShell / pwsh / cmd)
xops exec --dialect powershell --interpreter pwsh win-01 -- 'Get-Service | Select-Object -First 5'
printf 'Write-Output "HELLO $args"; exit 42\n' | xops exec --dialect powershell --shell - win-01 -- world
xops exec --dialect cmd --interpreter cmd win-01 -- 'ver'
xops exec --encoding raw win-01 -- 'type data.bin' > data.bin
```

- **Windows encoding and output**: PowerShell automatically enables UTF-8 and silences progress noise; `cmd` defaults to `--encoding auto` to decode non-UTF-8/GBK text (pass `--encoding raw` when redirecting binary output).
- **Partial overrides and validation**: Partial flags fill compatible defaults automatically (e.g. `--interpreter bash` implies `dialect=posix, login=disabled`); invalid combinations (such as `sh` + `login=login`) return exit code `2`.
- **Script interpreter resolution (`--shell` / `--edit` / `--prompt` / REPL scripts)**:
  - Resolves as `CLI --interpreter > #! shebang > CLI --dialect default > sh` (falling back to `bash` when `--interpreter` and `#!` are absent, `--login login` is set, and `--dialect` is omitted or `posix`); omitting `--dialect` inherits the node/profile/global outer login-shell dialect so `#!/bin/bash` scripts with arguments work on `csh`/`fish` hosts.
  - Windows `cmd` nodes without `--dialect`, `--interpreter`, or `#!` fail fast and suggest `--dialect powershell`; `csh`/`tcsh` script interpreters do not accept non-empty positional arguments.

## 7. Three-State Execution Outcomes & Exit Codes

XOps classifies every remote execution into three explicit outcomes so uncertain disconnects are never mistaken for clean failures or successes:

| `outcome_kind` (JSON) | Meaning | Auto-Retry | Single-Target Exit Code | Batch Exit Code |
| --- | --- | :---: | --- | --- |
| `completed` | Remote process finished with an explicit exit code or signal | Depends on idempotency | Remote exit code (`0..255`) or `128 + signal` (forced non-zero on audit write failure) | `0` if all nodes succeeded; **`1`** if any node failed, was `not_started`, or was `unknown` |
| `not_started` | Failed before remote execution started (dial, auth, guardrail deny) | **Yes** | `255` | **`1`** |
| `unknown` | Command started, then disconnected, timed out, or lost exit status | **No** | `255` (`130` on `Ctrl-C` in human text mode; `255` in `--json`); JSON sets `"do_not_retry": true` | **`1`** (per-node `"do_not_retry": true`) |

> **Retry Safety Rule**: Whenever JSON reports `"outcome_kind": "unknown"` (or error envelope `error_code: "outcome_unknown"`) or `"do_not_retry": true`, do not blindly replay mutating commands. Verify remote state with read-only checks and `xops audit tail` first.

## Related Documentation

- [SSH, Tunnels, and Multiplexing](./ssh)
- [Hosts, Profiles, and Offline Sync](./hosts)
- [Credential Routing and Vault](./credentials)
- [Playbooks, Guardrails, and Audit](./automation)
