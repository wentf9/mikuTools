# ZMODEM and `rz`/`sz` File Transfers

XOps includes a built-in, pure-Go, zero-external-dependency ZMODEM protocol engine for transferring files over hosts without `sftp-server` (jump boxes, containers, minimal embedded or network devices), running seamless inline `rz`/`sz` directly inside interactive SSH and TUI sessions, or running init-free `xops rz`/`xops sz` as a drop-in replacement for GNU `lrzsz`.

### Choosing a Mode

| Use Case | Recommended Interface | Highlights |
| --- | --- | --- |
| Quick ad-hoc upload/download inside an active SSH or TUI shell | Run remote `rz` / `sz` directly inside `xops ssh` or `xops tui` | Zero-latency trigger detection, three-tier local file picker, download confirmation, `Ctrl+C` recovery |
| Scriptable, privileged, or `--json`-summarized remote ZMODEM transfers | `xops zmodem send` / `xops zmodem recv` | 8-bit clean SSH exec channel by default (optional `--pty`), `--remote-dir`, `--remote-cmd`, `--resume`, opt-in privilege |
| Remote host lacks GNU `lrzsz`, or direct local stdin/stdout piping | `xops rz` / `xops sz` (aliases `xops zmodem rz` / `sz`) | **No `xops init` or `config.yaml` required**, automatic raw TTY setup/restore, strict `stderr` progress vs. clean `stdout` wire stream |
| Target has `sftp-server` and you need recursive directories, parallel chunks, or text patches | `xops scp` / `xops sftp` | See [SFTP and SCP File Transfers](./sftp) |

## 1. Protocol Engine Highlights

- **Pure Go, zero external binaries**: No local `lrzsz` installation is required; fully interoperable with GNU `lrzsz` (`rz`/`sz`) as well as self-hosted `xops rz`/`xops sz`.
- **Dual CRC integrity**: Negotiates 32-bit CRC (`ZBIN32` / `CANFC32`) by default and automatically falls back to 16-bit CRC (`ZBIN` / `ZHEX`) when the remote peer only supports CRC-16.
- **ZDLE framing & control-char escaping**: Supports full ZDLE escaping plus opt-in `ESCCTL` (`-e` / `--escape-ctrl` or `zmodem.escape_ctrl_chars: true`) for 7-bit serial lines, bastions, or PTYs that filter control bytes.
- **Streaming & sliding-window flow control**:
  - `window_size: 0` (default): high-throughput streaming mode with periodic `32 KiB` `ZCRCQ` checkpoints to keep in-flight data bounded on constrained links.
  - `window_size: 1024..1048576` (`1 KiB..1 MiB`): bounded sliding window (override per invocation with `-w` / `--window`).
  - `block_size: 0` (default): adaptive subpacket sizing (starts at `1024 B`, dynamically scales between `256` and `8192 B`), or pin a fixed size in `64..8192 B`.
- **Checksummed resume (`ZCRC` + `ZRPOS`)**: Computes the local prefix IEEE CRC-32 and verifies it with the sender via `ZCRC` before issuing `ZRPOS`, preventing silent corruption when filenames match different contents.
- **Clean abort & shell recovery**: Recognizes 5×`CAN` (`0x18`), emits the standard `8×CAN + 10×BS + NUL` cancel sequence, and drains bounded cancel echo noise while preserving the restored remote shell prompt.

## 2. Interactive SSH & TUI Inline `rz`/`sz`

Inline ZMODEM is enabled by default (controlled by `zmodem.enabled` in `config.yaml`) across interactive PTY sessions, including plain `xops ssh`, explicit privileged shells (`xops ssh --sudo` / `--priv`), XOps's own `xops mux` ControlMaster sessions, and `xops tui` `Enter` SSH takeover sessions:

```bash
# 1. Start an interactive SSH session (standard, privileged, or via XOps mux)
xops ssh web-01
xops ssh --sudo web-01
xops mux start -f -S /tmp/xops-mux-web01.sock web-01 && xops ssh -S /tmp/xops-mux-web01.sock web-01

# 2. Trigger transfers directly from the remote shell:
#    Run `rz` remotely -> local file picker opens to select files to upload
#    Run `sz /var/log/app.log` remotely -> local confirmation prompt downloads into download_dir
```

### Per-Session Override Flags (Shared by `xops ssh` & `xops tui`)

The same six flags work on both `xops ssh` and `xops tui` (in `xops tui`, they apply to every interactive SSH session launched via `Enter`):

```bash
# Override download directory and force the Bubble Tea TUI file browser
xops ssh --zmodem-dir ~/Downloads --zmodem-picker tui web-01

# Skip per-file download confirmation and auto-rename collisions
xops ssh --zmodem-no-confirm --zmodem-overwrite rename web-01

# Force-enable explicitly (fails closed on direct native OpenSSH ControlMaster TTY)
xops ssh --zmodem -S none web-01

# Disable inline ZMODEM for this session
xops ssh --no-zmodem web-01

# Launch TUI with ZMODEM defaults for all Enter SSH takeover sessions
xops tui --zmodem-dir ~/Downloads --zmodem-picker tui --zmodem-overwrite resume
```

| Flag | Values | Description |
| --- | --- | --- |
| `--zmodem` / `--no-zmodem` | bool (mutually exclusive) | Force-enable or disable inline ZMODEM interception; explicit `--zmodem` fails closed (`zmodem_unsupported_direct_tty`) on a direct native `/usr/bin/ssh` ControlMaster TTY |
| `--zmodem-dir <dir>` | path (supports `~/`) | Override local download directory (also used as the file picker's initial directory) |
| `--zmodem-picker <mode>` | `auto` \| `native` \| `tui` \| `prompt` | Override local file picker tier for remote `rz` uploads |
| `--zmodem-overwrite <mode>` | `ask` \| `no-clobber` \| `rename` \| `force` \| `overwrite` \| `resume` | Override local file conflict policy (`overwrite` aliases `force`; hyphens and underscores are interchangeable) |
| `--zmodem-no-confirm` | bool | Skip the interactive per-file confirmation prompt for inline `sz` downloads |

### Three-Stage Single-Ownership Handover

1. **Zero-latency detection (raw normal relay)**: Normal terminal output—including `*` and `**`—passes straight through with zero delay. A bounded `<= 24 B` / `500ms` sniff activates only on `*\x18` (`ZPAD` + `ZDLE`) and triggers only after a complete `ZHEX` header passes CRC-16 verification (`ZRINIT` for upload, `ZRQINIT` for download).
2. **Cooked picking & confirmation with heartbeat keeper**: The local terminal cleanly exits raw mode for file picking or confirmation prompts while a single `RemoteHeartbeatKeeper` goroutine absorbs periodic remote `ZRINIT`/`ZFILE` retries. If the remote sends 5×`CAN`/`ZABORT` or disconnects (EOF), the picker or prompt unblocks immediately.
   - Download confirmation prompt: `[y]es / [n]o / [a]ll / [c]ancel`
   - Conflict prompt: `[o]verwrite / [r]ename / [u]resume / [s]kip / [a]ll / [c]ancel` (`[u]resume` appears when the existing file is eligible for resume)
3. **Raw active transfer**: Renders live transfer progress and supports instant **`Ctrl+C`** cancellation before handing the terminal seamlessly back to the normal SSH shell.

## 3. Three-Tier Local File Picker

When a remote `rz` triggers an upload, XOps picks local files according to `zmodem.file_picker` (default `auto`) or `--zmodem-picker`. Only existing regular files may be selected:

| Tier | Mode | Availability & Native Backends |
| --- | --- | --- |
| **Tier 1: OS-Native Desktop Dialog** | `native` | Used only when a local interactive desktop session is detected: **Windows** Win32 `GetOpenFileNameW` (`comdlg32.dll`, zero subprocesses); **macOS** `/usr/bin/osascript` (static AppleScript); **Linux / FreeBSD** XDG Desktop Portal (`org.freedesktop.portal.FileChooser.OpenFile` over verified D-Bus session bus) → `zenity` → `kdialog` (no shell interpolation) |
| **Tier 2: Bubble Tea Terminal Browser** | `tui` | Pure-Go Bubble Tea v2 interactive file browser for headless hosts, nested SSH, `tmux`/`screen`, or terminal-first workflows (skipped automatically on `TERM=dumb` or non-TTY) |
| **Tier 3: Minimal Terminal Prompt** | `prompt` | Lightweight text path prompt for `TERM=dumb` or minimal terminals (accepts quoted paths and multi-file entries) |

- **`auto` fallback order**: Tries `native` → `tui` → `prompt`. **Explicit user cancellation (`Esc` or Cancel button) never falls through to a lower tier**—it cancels the remote `rz` cleanly and returns to the shell.
- **Automatic headless & remote suppression**: Tier 1 desktop dialogs are automatically suppressed whenever `SSH_CONNECTION`, `SSH_CLIENT`, or `SSH_TTY` is set, when neither `WAYLAND_DISPLAY` nor `DISPLAY` is set on Linux/FreeBSD, or when Windows runs under `SESSIONNAME=services` / a non-visible window station, falling directly into Tier 2 or Tier 3.
- **Explicit tier modes fail closed**: Setting `--zmodem-picker native`, `tui`, or `prompt` explicitly aborts the upload with an error if that tier is unavailable instead of silently falling back.

### Tier 2 Bubble Tea File Browser Keybindings

| Key | Action |
| --- | --- |
| `Up`/`Down` or `j`/`k` | Move cursor |
| `Enter` | Open highlighted directory or select highlighted regular file |
| `Backspace` or `h` | Navigate to parent directory |
| `Space` | Toggle multi-select checkbox (`[x]`) on regular files |
| `/` | Filter current directory live (`Enter` apply, `Esc` clear) |
| `.` | Toggle hidden dotfiles on/off |
| `g` | Jump directly to a directory path (`Enter` go, `Esc` cancel) |
| `s` or `Ctrl+D` | Confirm multi-selection and start upload |
| `Esc` | Cancel selection and abort remote `rz` |

> Non-regular entries are labeled `[DIR]`, `[LINK]`, and `[OTHER]`; symlinks and special files cannot be selected.

## 4. Standalone `xops zmodem send`/`recv` & Init-Free `xops rz`/`sz`

### 4.1 Standalone Remote Transfers (`xops zmodem send` / `recv`)

Use `xops zmodem send` (alias `upload`) and `xops zmodem recv` (alias `download`) for scriptable transfers, `--json` summaries, or explicit privilege escalation without opening an interactive shell:

```bash
# Upload one or more local files to a remote directory (default 8-bit clean SSH exec channel)
xops zmodem send web-01 ./release.tgz --remote-dir /opt/releases
xops zmodem send -y web-01 ./a.bin ./b.bin --remote-dir /tmp

# Download remote files into a local directory with ZCRC-verified resume
xops zmodem recv web-01 /var/log/app.log -d ./downloads --resume

# Allocate a remote PTY when required (automatically enables ESCCTL control-char escaping)
xops zmodem send --pty --term xterm-256color bastion ./patch.bin --remote-dir /tmp

# Explicit privilege escalation and deterministic --json summary (with operation_id / trace_id / files / remote_stderr)
xops zmodem recv --sudo web-01 /var/backups/db.dump -d ./backups --rename --json
xops zmodem send --priv --password-ref offline/web01-sudo web-01 ./app.conf --remote-dir /etc/app --json

# Custom remote command: zero-lrzsz transfer against a remote host that only has the single xops binary
xops zmodem send --remote-cmd "xops rz -y" web-01 ./artifact.tar.gz --remote-dir /tmp
xops zmodem recv --remote-cmd "xops sz" web-01 /var/log/app.log -d ./logs
```

- **Exec channel vs. `--pty`**: By default, `send` and `recv` run over an 8-bit clean SSH exec channel invoking `rz [-e] [-y]` or `sz [-e] -- <files...>`. Passing `--pty` allocates a remote PTY (with `--term`, defaulting to `$TERM` or `xterm-256color`) and automatically enables `ESCCTL` control-character escaping.
- **Custom `--remote-cmd`**: When `--remote-cmd` is set on `xops zmodem recv`, positional `<remote-file...>` arguments become optional (allowing a remote helper script to choose files); if positional paths are also supplied, they are safely POSIX-quoted and appended after `--`.
- **Confirmation & conflict defaults**:
  - Explicit `xops zmodem recv` defaults to skipping per-file confirmation (`--no-confirm=true`); pass `--confirm` (mutually exclusive with `--no-confirm`) to prompt per file.
  - In non-interactive contexts (`--json`, `BatchMode=yes`, or non-TTY `stdin`), an inherited `overwrite: ask` automatically degrades to `no_clobber` (skipping existing files).
- **Upload symlink policy**: `xops zmodem send` (and `xops sz`) defaults to `--symlink-policy reject` and also accepts `contained_relative` and `follow_operator_source`.
- **Full flag set**: Supports standard OpenSSH flags (`-p`/`-P`/`--port`, `-l`/`--user`, `-i`/`--identity`, `-J`/`--jump`, `-o`, `-c`, `-4`/`-6`), explicit opt-in privilege escalation (`--priv`, `--sudo`, `--su`, `--doas`, `--privilege*`, `--password-ref`, `--prompt-password`), `--remember`/`--no-remember`/`--alias`, `-w`/`--window`, `--block-size`, `--max-bytes`, `--max-files`, `--timeout`, `--no-progress`, `-v`/`-q`, and `--json`. See [CLI Command Reference](../reference/#zmodem-rz-sz).

### 4.2 Init-Free Local Stdio `xops rz` & `xops sz`

`xops rz` and `xops sz` (also accessible as `xops zmodem rz` / `xops zmodem sz`) run the built-in ZMODEM receiver or sender directly over local `stdin`/`stdout`:

```bash
# Run on any host or container without `xops init` or `~/.xops/config.yaml`
xops rz -d ./incoming --resume
xops rz -y -e -d /tmp/drop
xops sz ./report.pdf
xops sz -e -w 65536 ./a.bin ./b.bin

# Disable automatic raw TTY mode when wiring through pipes or custom transports
xops rz --no-raw-tty -d ./incoming < wire_in > wire_out
xops sz --no-raw-tty -q ./payload.bin < wire_in > wire_out
```

- **Zero config, zero init**: Runs **without `xops init` or `config.yaml`** and does not touch `~/.xops` or any vault. Dropping the single `xops` binary onto a remote Linux, macOS, Windows, or FreeBSD server gives you a self-hosted ZMODEM endpoint without installing GNU `lrzsz`, interoperable with XOps as well as iTerm2, Tabby, SecureCRT, Xshell, and other ZMODEM terminals.
- **Automatic raw TTY vs. pipe mode**: Automatically places interactive terminals into raw TTY mode and reliably restores termios on exit or abort; automatically uses raw streams over pipes or whenever `--no-raw-tty` is passed.
- **Clean stream separation**: `stdout` carries exclusively the binary ZMODEM wire stream, while progress and completion summaries go solely to `stderr` (silence with `-q`/`--quiet`). `--json` is explicitly rejected (exit code `2`) so `stdout` is never corrupted.
- **Safe defaults**: `xops rz` writes to the current working directory by default (`-d`/`--dir` overrides), defaults to `overwrite: no_clobber` with no interactive prompts on wire `stdin` (override with `-y`/`-f`/`--overwrite`/`--force`, `--rename`, or `--resume`), and accepts `-b`/`--binary` as a GNU `lrzsz` compatibility no-op (ZMODEM is always 8-bit binary).

## 5. Configuration & Security Guardrails

Configure defaults under the top-level `zmodem:` block in `~/.xops/config.yaml` (see [Config Reference](../reference/config#zmodem-top-level-zmodem-configuration) for all constraints):

```yaml
zmodem:
  enabled: true
  download_dir: ~/Downloads       # Defaults to '.' when omitted; supports ~/
  confirm_download: true          # Per-file confirmation for inline sz against stream injection
  overwrite: ask                  # ask | no_clobber | rename | force | resume
  file_picker: auto               # auto | native | tui | prompt
  escape_ctrl_chars: false
  max_file_size: 10737418240      # 10 GiB
  max_files: 1024
  window_size: 0                  # 0=streaming, or 1024..1048576
  block_size: 0                   # 0=adaptive, or 64..8192
  handshake_timeout: 30s          # [100ms, 10m]
  idle_timeout: 60s               # [100ms, 1h]
```

### Security Boundaries & Protocol Limits

1. **Malicious stream-injection defense**:
   - Inline takeover activates only after CRC-16 validation of a `ZHEX` `ZRINIT`/`ZRQINIT` header, and **`ZCOMMAND` frames are rejected and never executed**.
   - Inline downloads default to `confirm_download: true` and `overwrite: ask` so untrusted remote output cannot silently drop or overwrite local files. Untrusted remote filenames pass through `DisplaySafeName` to strip ANSI/VT escapes, control bytes, and Unicode Bidi spoofing characters before display.
2. **Path confinement & filename sanitization**:
   - Every offered `ZFILE` name is strictly sanitized to a single path component inside `download_dir`: empty/whitespace names, `/` and `\` separators, `.` and `..` traversal segments, invalid UTF-8, NUL/control/format/Bidi characters, names `> 255` bytes, Windows reserved device names (`CON`, `PRN`, `AUX`, `NUL`, `COM1..COM9`, `LPT1..LPT9`), forbidden characters, and trailing dots/spaces fail closed with `zmodem_invalid_filename`.
3. **Zero symlink following on receive (`ScopedRootFS`)**:
   - Downloads stage exclusively through `ScopedRootFS` into randomized `.xops-zmodem-<hex>.part` files and publish atomically. Existing symlinks or non-regular files at the destination are rejected (`symlink_rejected` / `not_regular_file`). Uploads default to `--symlink-policy reject`.
4. **Gate & `audit.jsonl` sub-audit**:
   - Both standalone transfers (`zmodem_send`/`zmodem_recv` + per-file `zmodem_send_file`/`zmodem_recv_file`) and inline SSH transfers (`zmodem_inline_upload`/`zmodem_inline_download`) emit synchronous per-file sub-audits under the session baseline with sanitized filenames, transferred byte counts, resume offsets, statuses, and SHA-256 digests. Critical audit write failures halt the session (`engine_halted`).
5. **Physical disablement contexts**:
   - Physically disabled under **MCP (`xops mcp serve`)**, `--policy strict_agent`, non-TTY sessions, SSH subsystems (`-s`), and `BatchMode=yes` (MCP always resolves `zmodem:` to `DisabledConfig()`).
6. **32-bit `4 GiB - 1` resume offset ceiling**:
   - Because ZMODEM `ZRPOS` / `ZCRC` headers carry 32-bit unsigned positions, fresh transfers from offset `0` support up to `10 GiB` (`max_file_size`), whereas **resuming an existing local file is capped at `4,294,967,295` bytes (`4 GiB - 1`)**. Attempting `--resume` on a larger partial file fails closed with `zmodem_resume_offset_overflow` instead of wrapping around.
7. **Native `/usr/bin/ssh` ControlMaster (`UsesDirectNativeTTY`)**:
   - Interactive PTY sessions reusing a native `/usr/bin/ssh -M` ControlMaster attach directly to the host TTY (`UsesDirectNativeTTY`), so XOps cannot intercept inline bytes:
     - When inline ZMODEM is enabled only via config defaults, XOps emits a diagnostic notice and continues the normal SSH session;
     - When `--zmodem` is explicitly passed (on `xops ssh` or `xops tui`) or when `xops zmodem send`/`recv` encounters a direct native TTY, XOps fails closed with **`zmodem_unsupported_direct_tty`**;
     - **Workaround**: Pass `-S none` or `-o ControlMaster=no` to bypass the native master, or switch to XOps's built-in `xops mux start` multiplexer (which supports both inline and standalone ZMODEM).

## 6. Troubleshooting

| Symptom / Error | Cause & Fix |
| --- | --- |
| Stalled transfers, `zmodem_checksum` errors, or garbled bytes over 7-bit/serial/bastion links | Control bytes (XON/XOFF/DLE, etc.) are being stripped or interpreted in transit. Pass **`-e` / `--escape-ctrl`** (or set `zmodem.escape_ctrl_chars: true`); for `zmodem send`/`recv` over PTY-only jump hosts, pass **`--pty`** (which enables `ESCCTL` automatically) |
| Slow, high-latency, or buffer-constrained links timing out (`zmodem_timeout`) | Enable sliding-window pacing such as **`-w 65536`** (or **`-w 16384`**), optionally pin a smaller subpacket (`--block-size 1024`), and raise `--timeout` or `zmodem.idle_timeout` |
| Stuck remote `rz` / `sz` or leftover terminal garbage | Press **`Ctrl+C`** during an active inline transfer to emit `8×CAN + 10×BS + NUL` and drain cancel echo cleanly; if a remote tool is wedged outside XOps takeover, press `Ctrl+X` five times (`5×CAN`) and run `reset` |
| `zmodem_unsupported_direct_tty` | The session is reusing a native `/usr/bin/ssh` ControlMaster direct TTY. Retry with **`-S none`** / **`-o ControlMaster=no`**, or use **`xops mux start`** |
| Remote host prints `rz: command not found` / `sz: command not found` | GNU `lrzsz` is not installed remotely. Install `lrzsz`, or copy the single `xops` binary to the host and run `xops rz` / `xops sz` (no `xops init` needed), or pass `--remote-cmd "xops rz"` / `--remote-cmd "xops sz"` to `xops zmodem send` / `recv` |
| No desktop GUI dialog popped up when running remote `rz` | Expected over nested SSH (`SSH_CONNECTION`/`SSH_CLIENT`/`SSH_TTY`) or headless terminals—XOps automatically selects Tier 2 Bubble Tea TUI or Tier 3 prompt; override explicitly with `--zmodem-picker tui` or `--zmodem-picker prompt` |
| Resuming a >4 GiB file fails with `zmodem_resume_offset_overflow` | ZMODEM header positions are 32-bit (`4 GiB - 1` max). Re-transfer from scratch with `-f`, or use `xops scp --resume` when `sftp-server` is available |

## Related Documentation

- [SSH, Tunnels, and Multiplexing](./ssh)
- [SFTP and SCP File Transfers](./sftp)
- [Terminal Workbench (TUI)](./tui)
- [Config Reference](../reference/config)
- [CLI Command Reference](../reference/)
- [Troubleshooting](../troubleshooting/)
