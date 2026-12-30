# SSH, Tunnels, and Multiplexing

XOps follows OpenSSH `ssh(1)` CLI conventions with 4-layer resolution across all 56 OpenSSH options, connection pooling, and cross-platform ControlMaster multiplexing for interactive logins, single remote commands, and port/SOCKS5/TUN forwarding.

### Choosing a Command

| Goal | Recommended Command |
| --- | --- |
| Interactive login, single command, config preview (`-G`), or one-off OpenSSH forwards | `xops ssh` |
| Non-interactive OpenSSH raw transport for `rsync`, `git`, `sshfs`, or `scp -S` / `sftp -S` wrappers | `xops ssh-compat` |
| Dedicated local/remote/SOCKS5/TUN forwards with clear subcommands and `--json` readiness output | `xops tunnel` (alias `forward`) |
| Start, inspect, dynamically update forwards on, or stop a ControlMaster multiplexer | `xops mux` (or `xops ssh -O`) |

## 1. Interactive SSH and Single Commands (`xops ssh`)

```bash
# Connect via a managed node ID or alias
xops ssh web-01

# Ad-hoc connection overriding port, user, key, and jump chain
xops ssh -p 2222 -l deploy -i ~/.ssh/id_ed25519 192.0.2.10
xops ssh web-01 -vvv
xops ssh --proxy-jump bastion1,bastion2 --port 2222 deploy@192.0.2.10

# Override OpenSSH options (all 56) and DNS servers
xops ssh -o ConnectTimeout=10 --option ServerAliveInterval=30 web-01
xops ssh --dns-server tls://1.1.1.1:853#cloudflare-dns.com web-01

# X11 forwarding (-X untrusted with strict non-downgrade, -Y trusted, -x disable)
xops ssh -X web-01 xclock
xops ssh -Y web-01 xeyes

# Preview resolved 56-option config without connecting (-G) or forward stdio (-W)
xops ssh web-01 -G --json
xops ssh -W %h:%p bastion

# Control PTY allocation
xops ssh -t web-01 top
xops ssh -tt web-01 htop
xops ssh web-01 -T uname -a

# Non-interactive single command with JSON output (rejected for interactive login and -t/-tt)
xops ssh web-01 --json uname -a
```

Known local flags (short flags and long aliases) can appear before or after `<target>` until the first remote command token or `--`; remaining arguments pass through untouched.

### Common Flags & Long Aliases

| Flag | Description |
| --- | --- |
| `-p` / `--port <port>`, `-l` / `--user <user>` | Override remote port / login username |
| `-i` / `--identity` / `--identity-file <file>` | Private key file (repeatable; auto-discovers `<key>-cert.pub`; prompts lazily for unenrolled encrypted keys) |
| `-J` / `--jump` / `--proxy-jump <hops>` | Single or multi-hop jump chain (comma-separated, e.g. `jump1,jump2`) |
| `-o` / `--option <Key=Value>` | OpenSSH option override (repeatable across all 56 options) |
| `-A` / `-a` | Enable / disable SSH Agent forwarding (or `-o ForwardAgent=<path>` for a custom agent socket) |
| `-X` / `-Y` / `-x` | Enable X11 forwarding (untrusted by default via `xauth generate ... untrusted`, strict non-downgrade) / enable trusted X11 forwarding (`ForwardX11Trusted=yes`) / disable X11 forwarding |
| `-g` / `-n` / `-c` / `--cipher <ciphers>` | Allow non-loopback forwards / redirect stdin from null / override ciphers |
| `-4` / `--ipv4`, `-6` / `--ipv6` | Force IPv4 or IPv6 (long aliases reject `=value`) |
| `-t` / `-tt` / `-T` | Request PTY / force PTY even without local TTY / disable PTY |
| `-e <char\|none>` | Set or disable interactive escape prefix (default `~`, see table below) |
| `-s` | Invoke the remote argument as an SSH subsystem (e.g. `xops ssh -s web-01 sftp`) |
| `-L` / `-R` / `-D` / `-w` | Local, remote (including `-R [bind:]port` reverse dynamic SOCKS5), dynamic SOCKS5 (TCP or Unix socket), and L3 TUN forwarding (repeatable) |
| `-W <host:port>` | Stdio forwarding (supports `%h`/`%p` expansion and half-close; usable as `ProxyCommand`) |
| `-M` / `-MM` | Enable ControlMaster (`-M` = `yes`, `-MM` = `ask`) |
| `-S` / `--control-path` / `--socket <ctl_path>` | ControlMaster socket path (`none` disables; control commands use explicit `-S` literally without expanding `~`/`%C`) |
| `-O <ctl_cmd>` | Control an active master: `check` \| `forward` \| `cancel` \| `exit` \| `stop` \| `proxy` \| `conninfo` \| `channels` |
| `-N` / `-f` | Do not execute a remote command / detach into the background after authentication (all 4 OSes) |
| `-G` | Print resolved 56-option config and exit without connecting (supports `--json`) |
| `-v` / `--verbose` (`-vv`/`-vvv`), `-q` / `--quiet` | Verbose sanitized diagnostics to `stderr` / quiet mode (never pollutes `stdout` or `--json`) |
| `--tun-mode <mode>` | `-w` tunnel mode: L3 `point_to_point` (default); L2 `ethernet` returns `unsupported` |
| `--priv` / `--sudo` / `--su` / `--doas` / `--privilege <method>` | Explicit opt-in privilege escalation (also accepts `--privilege-user`, `--privilege-non-interactive`, `--privilege-prompt-pattern`, `--privilege-timeout`, `--password-ref`, `--prompt-password`) |
| `--zmodem` / `--no-zmodem`, `--zmodem-dir <dir>`, `--zmodem-picker <mode>`, `--zmodem-overwrite <mode>`, `--zmodem-no-confirm` | Per-session overrides for inline ZMODEM `rz`/`sz` interception (`--zmodem-dir` supports `~/`; picker `auto\|native\|tui\|prompt`; overwrite `ask\|no-clobber\|rename\|force\|overwrite\|resume`; explicit `--zmodem` fails closed on direct native OpenSSH ControlMaster TTY) |
| `--remember [--alias <name>]` / `--no-remember` | Override `vault.remember_prompted` per call (cannot combine with `-G`, `-O`, `-f`, `-N`, `-W`, or `ForkAfterAuthentication=yes`) |
| `--policy <profile>`, `--dns-server <spec,...>`, `--lang <en\|zh>`, `--json` | Security policy profile, custom DNS, display language, and JSON output (interactive sessions reject `--json`) |

### Interactive Escape Sequences (Default Prefix `~`)

Type these sequences immediately after a newline in an interactive PTY session (disable with `-e none`):

| Sequence | Action |
| --- | --- |
| `~.` | Terminate the SSH session immediately (automatically restores cursor visibility) |
| `~^Z` | Suspend the SSH client to the background (when supported by the controlling shell) |
| `~#` | List currently active forwarded connections and channels |
| `~?` | Print escape-sequence help |
| `~~` | Send a literal `~` character to the remote host |

### Interactive Privilege Escalation (Opt-In) & Auto-Remember

XOps never inherits a node's or profile's saved `privilege` setting implicitly. Pass a privilege flag explicitly when needed:

```bash
# --priv uses node/profile config, falling back to auto probing if unset, none, or ad-hoc
xops ssh --priv web-01
xops ssh --sudo web-01
xops ssh --sudo --password-ref offline/web01-sudo web-01
xops ssh --doas --privilege-user postgres web-01
xops ssh --su --prompt-password web-01

# Interactive Raw-TTY privileged command (-t/-tt, -o RequestTTY=yes, or request_tty: yes)
xops ssh -t --sudo web-01 top
xops ssh -o RequestTTY=yes --sudo web-01 less /var/log/syslog

# Ad-hoc host: defaults to vault.remember_prompted: ask; override per call
xops ssh --remember --alias web-edge deploy@192.0.2.50
xops ssh --no-remember deploy@192.0.2.50
```

- **Privilege password precedence and diagnostics**:
  - Resolution order: `explicit --password-ref > explicit --prompt-password > node/profile privilege_password_ref > target node's Vault login password reuse` (`sudo`/`doas` only; never `su`).
  - When no password source applies, passwordless escalation is tried first, and interactive terminals prompt only when needed. Non-TTY, `BatchMode=yes`, and MCP sessions fail closed without prompting.
  - Missing `doas`/`sudo`/`su` binaries, `sudoers` denials, and missing controlling TTY (`requiretty`) fail immediately with specific diagnostics instead of misleading password prompts.
- **Raw-TTY escalation and cursor recovery**:
  - Interactive escalated shells and privileged TTY commands (`-t`/`-tt`, `-o RequestTTY=yes`, or persisted `request_tty: yes`) support full keyboard input, `csh`/`tcsh` login shells, window resize, and `~.` disconnect, restoring cursor visibility on exit.
  - Against a native OpenSSH `ControlMaster`, `ControlMaster=auto`/`autoask` falls back to a direct connection, while explicit `-S` or `ControlMaster=yes` returns `unsupported`.
- **Auto-remember (`vault.remember_prompted`)**:
  - Accepts `always`, `ask` (interactive CLI default), or `never`. Forced to `never` in MCP, `--policy strict_agent`, and `BatchMode=yes`. Plain non-TTY CLI sessions disable implicit saving while still honoring explicit `--remember`.
  - Saves ad-hoc nodes, login passwords, encrypted key passphrases (bound by key fingerprint), single-round static keyboard-interactive passwords, and privilege settings only after verified authentication or escalation. Failed credentials and OTP/TOTP values are never saved.
  - Declining to save or encountering a Vault error emits a non-fatal warning and leaves the live SSH session intact.

### Inline ZMODEM (`rz`/`sz`) Transfers

Interactive PTY sessions—including plain `xops ssh`, explicit privileged shells (`xops ssh --sudo` / `--priv`), and XOps `xops mux` sessions—enable zero-latency inline ZMODEM detection by default (configured via top-level `zmodem:` in `config.yaml`; physically disabled under MCP, `--policy strict_agent`, non-TTY, `-s` subsystems, and `BatchMode=yes`):

```bash
# Override local download dir, force the Bubble Tea TUI picker, or skip download confirmation
xops ssh --zmodem-dir ~/Downloads --zmodem-picker tui web-01
xops ssh --zmodem-no-confirm --zmodem-overwrite rename web-01

# Force-enable explicitly (bypassing native OpenSSH ControlMaster) or disable for one session
xops ssh --zmodem -S none web-01
xops ssh --no-zmodem web-01
```

- **Remote prerequisite (nothing to install locally; two remote choices)**: Install `lrzsz` on the remote host to run `rz` / `sz <file>`, OR—if you cannot install `lrzsz` (no `root`, air-gapped, or minimal container)—drop the single `xops` binary onto the remote host and run `xops rz` / `xops sz <file>` directly (**no `xops init` or `config.yaml` required**; optionally set `alias rz='xops rz' sz='xops sz'`, never symlink).
- Running `rz` / `xops rz` remotely opens the three-tier local file picker (`auto` → native OS dialog → Bubble Tea terminal browser → path prompt); running `sz <file>` / `xops sz <file>` prompts per file by default, confines writes via `ScopedRootFS`, supports `Ctrl+C` cancellation, and records `audit.jsonl` sub-audits.
- Native `/usr/bin/ssh -M` ControlMaster direct TTY sessions cannot host inline ZMODEM: default-enabled sessions log a diagnostic and continue normally, whereas explicit `--zmodem` fails closed with `zmodem_unsupported_direct_tty` (use `-S none` / `-o ControlMaster=no` or `xops mux start`). See [ZMODEM and `rz`/`sz` File Transfers](./zmodem).

### Key Runtime Boundaries

See [Config Reference](../reference/config) for all 56 OpenSSH options and 4-layer precedence (`CLI > Node > Profiles > Global > Defaults`). Notable defaults and boundaries:

- **X11 forwarding (`-X` / `-Y` / `-x`, RFC 4254 §6.3)**:
  - **Cookie spoofing protection**: Each session sends a fresh CSPRNG 16-byte fake cookie in `x11-req` (never exposing the real local cookie). Inbound `x11` channels validate the fake cookie in constant time and check `ForwardX11Timeout` (default `20m`, max `596h`) before substituting the protected real cookie (wiped immediately after use) to the local X Server.
  - **Strict non-downgrade for untrusted mode (`-X`)**: By default (`ForwardX11Trusted=no`), XOps runs `xauth generate ... untrusted` to request a restricted cookie. If `xauth` is missing or the local X Server lacks the `SECURITY` extension (e.g. some Xwayland or Windows setups), XOps never silently downgrades to trusted—it fails closed and advises using `-Y` / `ForwardX11Trusted=yes` if you trust the remote host.
  - **Trusted mode (`-Y`) risk elevation**: `ForwardX11Trusted=yes` elevates session risk to `dangerous`, normalizes `ForwardX11Timeout` to disabled (`0`), and records a hashed `$DISPLAY` (`sha256:...`) in audit logs.
  - **Fail-closed on explicit CLI requests**: Explicit `-X`, `-Y`, or `-o ForwardX11=yes` aborts the session with a non-zero exit code if `$DISPLAY` is missing/invalid, `xauth` preparation fails, or the remote `sshd` rejects `x11-req`; config-inherited `forward_x11: true` logs a diagnostic and continues (or clips when disallowed).
  - **Isolation boundaries**: Intermediate `ProxyJump` hops and subsystems (`-s`) strip X11 unconditionally; `--policy strict_agent`, MCP mode (distinct from the opt-in MCP `gui` tool), and Playbook v2 (`RunPlaybook`) always reject explicit X11 and clip inherited config; `BatchExec` never requests X11 forwarding and likewise rejects explicit X11 and clips inherited config under `strict_agent`/MCP; connection pool `HopDigest` isolates `disabled / untrusted / trusted`.

- **Default timeouts and keepalive**: `ConnectTimeout` defaults to `15s` (paused during interactive prompts; disable with `-o ConnectTimeout=0` or `none` on CLI, or `0s` in YAML). `ServerAliveInterval` defaults to `30s` with `ServerAliveCountMax=3` (90s dead-peer detection; disable with `-o ServerAliveInterval=0`).
- **Background detach (`-f`, `ForkAfterAuthentication`, `ControlPersist`)**: Supported across Linux, macOS, Windows, and FreeBSD. If the offline vault is locked, XOps stays interactive to unlock it before detaching.
- **`LocalCommand` and `ProxyCommand`**: Executed directly without invoking a shell (wrap pipelines or redirects in `sh -c '...'`). `LocalCommand` runs post-auth under `blocked_patterns` enforcement and is disabled in MCP and intermediate jump hops.
- **`SSH_ASKPASS`**: Used only for SSH login auth and host-key confirmation. **Vault unlock and guardrail approvals require a real controlling TTY and reject `SSH_ASKPASS`.**
- **TUN tunnels (`-w`)**: Linux (`/dev/net/tun`) and macOS (`utun`) support L3 `point_to_point` (OpenSSH 4-byte AF framing); L2 `ethernet`, Windows, and FreeBSD return `unsupported`.
- **Windows `StreamLocalBindMask`**: Defaults to `"0177"` (owner-only ACL); configuring group or other permission bits fails closed with `unsupported`.

## 2. SSH Tunnels and Port Forwarding (`xops tunnel` / `xops forward`)

`xops tunnel` (alias `forward`) manages long-lived forwards via `start`, `local`, `remote`, `dynamic`, and `tun` subcommands, with `--json` readiness summaries and clean signal shutdown. OpenSSH, diagnostic, and auto-remember flags (`--port`, `--user`, `--identity`/`--identity-file`, `--jump`/`--proxy-jump`, `--option`, `--cipher`, `--ipv4`/`--ipv6`, `--verbose`/`--quiet`, `--remember`/`--no-remember`) can appear before or after the subcommand:

```bash
# Local port forward (-L): flags may appear before or after the subcommand
xops tunnel local web-01 127.0.0.1:18080:127.0.0.1:80
xops tunnel --port 2222 local web-01 127.0.0.1:18080:127.0.0.1:80

# Remote port forward (-R): remote 127.0.0.1:9000 -> local 127.0.0.1:3000
xops tunnel remote worker-01 127.0.0.1:9000:127.0.0.1:3000

# Reverse dynamic SOCKS5 (-R [bind:]port, targetless; denies loopback/link-local by default against SSRF)
xops ssh -N -R 127.0.0.1:1088 worker-01

# Dynamic SOCKS5 proxy (-D, TCP or local Unix socket)
xops tunnel dynamic web-01 127.0.0.1:1080
xops tunnel dynamic web-01 /tmp/xops-socks5.sock

# Multiple forwards in one session (StreamLocal Unix paths begin with /, ./, ../, or ~/)
xops tunnel start -L 127.0.0.1:5432:127.0.0.1:5432 -L /tmp/app.sock:/run/app.sock -D 127.0.0.1:1080 web-01

# L3 TUN tunnel (Linux / macOS)
xops tunnel tun --tun-mode point_to_point gateway-01 0:0
```

- **Platform support**: TCP `-L`/`-R`/`-D` and StreamLocal Unix sockets work on Linux, macOS, Windows, and FreeBSD; L3 TUN works on Linux and macOS (`point_to_point`).
- **Clean shutdown**: On `SIGINT` (`Ctrl-C`) or `SIGTERM`, listeners and channels close in reverse order and exit with code `0`. Bind to `127.0.0.1` by default unless broader exposure is needed.

## 3. ControlMaster Multiplexing (`xops mux`)

XOps supports cross-platform multiplexing and bidirectional Unix interop with native `/usr/bin/ssh` ControlMaster sockets. All `mux` subcommands accept `-S`/`--control-path`/`--socket` and standard OpenSSH/diagnostic long aliases:

```bash
# 1. Start a ControlMaster (-f / --daemon detaches to background; omit for foreground under systemd/containers)
xops ssh -M -f -N -S /tmp/xops-mux-web01.sock -o ControlPersist=10m web-01
xops mux start -f -S /tmp/xops-mux-web01.sock -o ControlPersist=10m web-01
xops mux start -S /tmp/xops-mux-web01.sock web-01

# With options.control.master: auto + persist in config.yaml, plain xops ssh starts a background master automatically
xops ssh web-01 uptime

# 2. Inspect master liveness, metadata, and active channels (omit -S when options.control.path is set)
xops mux check -S /tmp/xops-mux-web01.sock web-01 --json
xops mux info -S /tmp/xops-mux-web01.sock web-01 --json
xops mux channels -S /tmp/xops-mux-web01.sock web-01 --json
xops ssh -O check -S /tmp/xops-mux-web01.sock web-01

# 3. Dynamically add or cancel forwards (auto-rolls back on failure with ExitOnForwardFailure=yes)
xops mux forward -S /tmp/xops-mux-web01.sock -L 127.0.0.1:18080:127.0.0.1:80 -D 127.0.0.1:1080 web-01
xops mux cancel  -S /tmp/xops-mux-web01.sock -L 127.0.0.1:18080:127.0.0.1:80 -D 127.0.0.1:1080 web-01

# 4. Stdio proxy, stop accepting new sessions (stop), and immediate exit (exit)
xops mux proxy -S /tmp/xops-mux-web01.sock web-01
xops mux stop -S /tmp/xops-mux-web01.sock web-01
xops mux exit -S /tmp/xops-mux-web01.sock web-01
```

### ControlMaster Notes

- **Background vs. foreground**: `xops mux start -f` and `xops mux start --daemon` are aliases that detach into the background after auth. For foreground supervision under systemd or containers, run `xops mux start <target>` without `-f`/`--daemon`.
- **Socket security and path length limits**: Control sockets enforce owner-only permissions (Unix `0600` + peer credentials; Windows native `AF_UNIX` + current-user ACL) and automatically detect and clean up stale sockets left by crashed masters. OS socket path limits apply: **107 bytes** on Linux and Windows, **103 bytes** on macOS and FreeBSD.
- **Bidirectional `/usr/bin/ssh` interop (Unix)**:
  - **Outbound (`xops` → OpenSSH master)**: `xops` reuses `/usr/bin/ssh -M` sockets for exec, PTY (with resize), X11 forwarding (passes `WantX11` for default `XAuthLocation`; custom `XAuthLocation` returns `unsupported` and falls back to direct under `auto`/`autoask`), `-W` forwarding, SFTP, and `-O check/forward/cancel/stop/exit`. XOps-specific `conninfo`/`channels` and custom-path `ForwardAgent` return `unsupported` against native OpenSSH masters.
  - **Inbound (`/usr/bin/ssh` → `xops` master)**: Under CLI `direct_operator`, `/usr/bin/ssh` can reuse an `xops` master for sessions and `-W` forwarding; every inbound session still passes through `blocked_patterns` and audit logging. Inbound native `/usr/bin/ssh -X` X11 forwarding remains rejected, and inbound reuse is disabled in `strict_*` and MCP modes.
- **`ForwardAgent` and `ForwardX11` isolation**:
  - Masters without `-A` reject agent forwarding; default `-A` masters reject custom agent paths; custom-path masters accept only `-a` or the exact same path.
  - `xops` masters negotiate an X11 trust ceiling (`disabled` / `untrusted` / `trusted`): disabled masters reject X11 passengers, untrusted masters reject `-Y` trusted passengers, and trusted masters accept both `-X` and `-Y` passengers (each preparing cookies against its own `$DISPLAY`).
  - Under `ControlMaster=auto`/`autoask`, incompatible `ForwardAgent` or `ForwardX11` requests fall back to a direct connection; explicit `-S` or `ControlMaster=yes` fails closed.
- **Literal `-S` vs. config path templates**: Control commands treat an explicit `-S` path verbatim without expanding `~` or `%C`. To use `~` and `%C`/`%h`/`%p`/`%r` expansion, set `options.control.path` (e.g. `"~/.xops/mux-%C"`) in `config.yaml` and omit `-S`.
- **Canonical English `-O` vs. bilingual `xops mux`**: `xops ssh -O` always prints OpenSSH-compatible English receipts for script compatibility; `xops mux` supports bilingual `--lang zh|en` output and `--json`.

## 4. Host Key Trust (`known_hosts` & SSHFP)

- Defaults to `StrictHostKeyChecking=ask` (interactive confirmation; fails closed with `host_key_unknown` in non-interactive mode or when set to `yes`).
- Key mismatches and revoked keys fail closed with `host_key_mismatch` and `host_key_revoked` without silently ignoring errors.
- Local `known_hosts` updates use sidecar locking and atomic replacement to prevent concurrent corruption.

## 5. OpenSSH External Tool Transport (`xops ssh-compat`)

`xops ssh-compat` exposes an OpenSSH `ssh(1)`-compatible non-interactive raw binary transport adapter for external tools, reusing XOps managed inventory, multi-hop `ProxyJump` / managed node `ProxyCommand`, offline Vault / Vault Agent / OS Keychain credentials, local `audit.jsonl`, guardrails/policy, and passive ControlMaster reuse (both XOps mux and Unix native OpenSSH mux).

To keep binary wire protocols clean, it always runs in raw transport mode: no PTY allocation, no remote shell wrapping (forces `DialectRaw` / `InterpreterServer` so node `execution` profiles such as `bash -l` or PowerShell never inject profile/MOTD noise), no inline ZMODEM interception, no auto-remember, and no `4 MiB` default output cap. Option parsing stops immediately at the first positional destination `<host>` (or `--`), passing all subsequent remote command tokens (for example, `rsync --server -e... --json`) through untouched.

### Incremental Delta Sync with `rsync`

```bash
# Reuse XOps inventory, ProxyJump, Vault/Vault Agent, audit, and passive ControlMaster reuse
rsync -avz -e "xops ssh-compat" ./dist/ web-01:/srv/app/
rsync -avz -e "xops ssh-compat -p 2222 -J bastion" ./dist/ deploy@192.0.2.10:/srv/app/
```

### `git` Transport (`GIT_SSH_COMMAND`)

```bash
# Native -G config-dump support: ssh://user@host:port/repo.git and GIT_PROTOCOL=version=2 work out of the box (no -c ssh.variant=ssh needed)
GIT_SSH_COMMAND="xops ssh-compat" git ls-remote ssh://web-01:2222/org/repo.git
GIT_SSH_COMMAND="xops ssh-compat" git clone ssh://deploy@web-01:2222/org/repo.git
GIT_SSH_COMMAND="xops ssh-compat" git pull
GIT_SSH_COMMAND="xops ssh-compat" git push
```

Because the executable basename is `xops` (not `ssh`), Git's default `ssh.variant=auto` probes `xops ssh-compat -G -o SendEnv=GIT_PROTOCOL ...` first. `xops ssh-compat` implements `-G` natively (no dialing, DNS resolution disabled, TTY prompts blocked, exits `0`), so Git locks onto the `ssh` variant automatically and `ssh://user@host:port/repo.git` plus `GIT_PROTOCOL=version=2` work out of the box without `-c ssh.variant=ssh`. Other external tools that accept a multi-word SSH command (such as `sshfs`) also work directly with `xops ssh-compat`.

### Optional 2-Line Wrapper for `scp -S` / `sftp -S`

OpenSSH `scp -S` and `sftp -S` require a single executable path without space-separated arguments. When you need native `sftp -S`, `scp -S`, or legacy SCP protocol (`scp -O -S`) against minimal/embedded hosts without `sftp-server`, create a 2-line wrapper script:

```bash
mkdir -p ~/.local/bin
cat <<'EOF' > ~/.local/bin/xops-ssh && chmod +x ~/.local/bin/xops-ssh
#!/bin/sh
exec xops ssh-compat "$@"
EOF

# Native OpenSSH SFTP client (-s sftp) and default scp -S
sftp -S ~/.local/bin/xops-ssh web-01
scp -S ~/.local/bin/xops-ssh ./release.tar.gz web-01:/tmp/

# Legacy SCP protocol: pass -O on OpenSSH >= 9.0 (for minimal/embedded hosts without sftp-server);
# OpenSSH < 9.0 uses legacy SCP by default — omit -O and run scp -S directly
scp -O -S ~/.local/bin/xops-ssh ./firmware.bin embedded-01:/tmp/
```

### Supported vs. Fail-Closed OpenSSH Flags & `-o` Options

OpenSSH flag/option parse errors, security rejections, missing-config failures, and transport errors write **only to `stderr` and fail closed with exit code `255`**, never polluting `stdout` (invalid `--lang`/`--color` values caught during global pre-scan exit `2`):

| Category | Flags / `-o` Options | Behavior |
| --- | --- | --- |
| Supported value flags | `-p`, `-l`, `-i` (repeatable), `-J` (single only), `-o` (repeatable; `Key=Val`, `Key Val`, and attached forms), `-c`, `-m`, `-S <path\|none>` | Mapped to XOps OpenSSH options; `-S` is passive master reuse only (or `none` to disable); duplicate `-J` or conflicting `ProxyJump`/`ProxyCommand` fails closed |
| `-F` config file | `-F none`, `-F /dev/null`, `-F NUL` (ASCII case-insensitive `none`/`NUL`) | Accepted as a benign no-op; **any other `-F <path>` fails closed with exit `255`** and cites `xops config import --format openssh` (preserving XOps's zero-runtime-`~/.ssh/config` contract) |
| Supported bool/mode flags | `-s`, `-G`, `-T`, `-4`/`-6` (last flag wins and overrides `-o AddressFamily`), `-v` (`-vv`/`-vvv`), `-q`, `-x`, `-a`, `-k`, `-C`, `-n` | `-s` starts a single SSH subsystem (exactly 1 name required); `-G` prints effective config without dialing and exits `0` (conflicts with `-s` or remote commands); `-T` keeps PTY disabled; `-k`/`-C` are benign no-ops |
| XOps helper flags | `--help`, `--lang <zh\|en>`, `--color <auto\|always\|never>` (before `<host>` only) | `--help` prints help and exits `0` (`-h` fails closed with exit `255`); `--lang`/`--color` apply only to `stderr` and `--help`; pass `--policy` or `--dns-server` as root flags before `ssh-compat` when needed |
| `-o` Honor group (32) | `HostName`, `Port`, `User`, `ProxyJump`, `AddressFamily`, `ConnectTimeout`, `ServerAliveInterval`, `ServerAliveCountMax`, `TCPKeepAlive`, `Ciphers`, `MACs`, `KexAlgorithms`, `HostKeyAlgorithms`, `IdentityFile`, `CertificateFile`, `IdentityAgent`, `PubkeyAuthentication`, `PasswordAuthentication`, `KbdInteractiveAuthentication`, `ChallengeResponseAuthentication`, `IdentitiesOnly`, `PreferredAuthentications`, `BatchMode`, `StrictHostKeyChecking`, `UserKnownHostsFile`, `GlobalKnownHostsFile`, `HashKnownHosts`, `VerifyHostKeyDNS`, `SendEnv`, `SetEnv`, `ControlPath`, `StdinNull` | Applied left-to-right (first-match-wins), preserving quoted values such as `IdentityFile="/tmp/my key"` |
| `-o` SafeLock group (14) | `ForwardX11=no\|false`, `ForwardX11Trusted=no\|false`, `ForwardAgent=no\|false`, `PermitLocalCommand=no\|false`, `RequestTTY=no\|false`, `ControlMaster=no\|false`, `Tunnel=no\|false`, `ForkAfterAuthentication=no\|false`, `GatewayPorts=no\|false`, `ClearAllForwardings=yes\|true`, `RemoteCommand=none`, `ProxyCommand=none`, `EscapeChar=none`, `SessionType=default\|subsystem` | Accepts only the listed safe values; any other value exits `255`; every `-o` occurrence is checked independently before composition so an earlier safe value never masks a later unsafe one |
| `-o` BenignNoOp group (11) | `Protocol=2`, `Compression=yes\|no\|true\|false`, `CheckHostIP=yes\|no\|true\|false`, `UpdateHostKeys=yes\|no\|ask\|true\|false`, `ConnectionAttempts=1..100`, `NumberOfPasswordPrompts=0..100`, `GSSAPIAuthentication=no\|false`, `VisualHostKey=no\|false`, `ControlPersist=no\|false\|0`, `ProxyUseFdpass=no\|false`, `LogLevel=quiet\|fatal\|error\|info\|verbose\|debug\|debug1\|debug2\|debug3` | Strictly validated for syntax and range; first `LogLevel` maps to `stderr` diagnostic verbosity unless `-v`/`-q` was explicitly set |
| Fail-closed rejections (exit `255`) | `-A` / `-o ForwardAgent=yes` (or any non-`no`/`false` value), `-X`/`-Y` / `-o ForwardX11=yes`, `-o ProxyCommand=<non-none>`, port/stdio/TUN forwards (`-L`/`-R`/`-D`/`-W`/`-w`/`-g`), `-t` (PTY), `-f`/`-M`/`-O` (background/master control), `-N`/`-e`/`-b`/`-B`/`-E`/`-I`/`-P`/`-Q`/`-V`/`-K`/`-y`/`-1`/`-2`/`-h`, `--json` (including root `xops --json ssh-compat`), missing remote command (no interactive shell fallback), target hostnames starting with `-`, and high-risk or unknown `-o` options (such as `LocalCommand`, `*Forward`, `KnownHostsCommand`, `Include`, `Match`, `Canonicalize*`, `PKCS11Provider`, `SecurityKeyProvider`, etc.) | Writes error to `stderr` only and exits `255` |

### Runtime Notes & Platform Boundaries

- **Managed node `ProxyJump` / `ProxyCommand` remain active**: CLI `-o ProxyCommand=<non-none>` fails closed, while the transport lock intentionally leaves managed node/profile `ProxyJump` and `ProxyCommand` in `~/.xops/config.yaml` intact and locks PTY, forwarding, `RemoteCommand`, and `ControlMaster=no` so config entries cannot hijack the binary pipe.
- **Missing config & exit codes**: Missing `~/.xops/config.yaml` still requires `xops init`, reporting to `stderr` and exiting `255` (matching OpenSSH transport conventions). Remote process exit codes (`0..254`) and POSIX signal terminations (`128+N`) propagate directly; on Unix, non-ignored `SIGHUP` (i.e. outside `nohup`) cancels the session cleanly and exits `255`.
- **Legacy `scp -O` non-UTF-8 remote path caveat**: XOps validates remote command text as UTF-8 (rejecting invalid UTF-8 byte sequences and NUL bytes). Against hosts with non-UTF-8 filenames, legacy `scp -O -S` rejects the non-UTF-8 remote command; prefer SFTP-based transfer (`xops scp`, `xops sftp`, or default SFTP-mode `scp -S`) or `rsync` over UTF-8 paths.
- **Windows controlling console (`CONIN$`/`CONOUT$`) unlock vs. `BatchMode=yes`**: When `rsync` or `git` invokes `xops ssh-compat` with piped `stdin`/`stdout`, interactive offline Vault unlock, password entry, and host-key prompts fall back to the controlling TTY (`/dev/tty` on Unix; `CONIN$`/`CONOUT$` on Windows) without polluting the binary pipe. Passing `-o BatchMode=yes`—or running without a controlling console (CI/services)—disables interactive prompts and fails closed with exit `255` (use `xops creds unlock` / Vault Agent or `key_file` unlock for headless automation).

## Related Documentation

- [ZMODEM and `rz`/`sz` File Transfers](./zmodem)
- [SFTP and SCP File Transfers](./sftp)
- [Hosts, Profiles, and Offline Sync](./hosts)
- [Command Execution and Batch Runs](./exec)
- [Credential Routing and Vault](./credentials)
- [Config Reference](../reference/config)
