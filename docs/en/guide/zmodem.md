# ZMODEM and `rz`/`sz` File Transfers

Already logged into a server with `xops ssh` or `xops tui` and want to send a file up—or pull a log file down—without opening another terminal for `scp`? Or stuck on a **jump box, minimal container, restricted network device, or embedded host that has no `sftp-server`**? That is exactly what ZMODEM is for.

Right inside your existing SSH terminal, type **`rz`** to upload files from your computer, or **`sz app.log`** to download files to your computer. No second terminal window and no SFTP required.

### When to Use ZMODEM vs. SCP/SFTP?

| What You Need | Best Choice | Why |
| --- | --- | --- |
| Quickly upload or download files while already inside `xops ssh` or `xops tui` | Run `rz` / `sz` (or `xops rz` / `xops sz`) right in the remote shell | No extra terminal needed; pick files via desktop dialog or built-in terminal browser; cancel cleanly anytime with `Ctrl+C` |
| Transfer files to/from a host **without `sftp-server`** (jump boxes, minimal containers, embedded devices) | Inline `rz`/`sz` or one-liner `xops zmodem send` / `recv` | Works over plain SSH with resumable transfers, opt-in privilege escalation, and `--json` output |
| Target supports SFTP and you need **recursive directories**, parallel chunks, or text patches | `xops scp` / `xops sftp` | Built for directory trees, parallel throughput, and atomic edits; see [SFTP and SCP File Transfers](./sftp) |

## 1. What to Install First (Nothing Locally, Two Choices Remotely)

ZMODEM is a two-way conversation, so **both sides** need to speak the protocol:

- **Your local computer: Nothing to install.** `xops` already ships with a complete built-in ZMODEM client.
- **The remote server: Pick ONE of the two options below.**

### Option A (Recommended when you have a package manager): Install `lrzsz`

If the remote machine has a package manager, installing the standard `lrzsz` package (which provides the `rz` and `sz` commands) is the fastest route. Copy and run the command for your remote OS:

```bash
# Debian / Ubuntu
sudo apt update && sudo apt install -y lrzsz

# RHEL / Rocky / Alma / Fedora (use yum instead of dnf on older CentOS 7)
sudo dnf install -y lrzsz

# Alpine Linux (common in containers)
apk add lrzsz

# macOS
brew install lrzsz

# FreeBSD
pkg install lrzsz
```

Verify that both commands are available on the remote host:

```bash
which rz sz
```

### Option B (Can't install `lrzsz`? No `root`, air-gapped network, or minimal container?): Copy the single `xops` binary to the remote host and use `xops rz` / `xops sz`!

Often you cannot install packages remotely—no `sudo`, no internet access, or a bare container without `apt`/`apk`. You do **not** need `lrzsz` at all: just put the standalone `xops` binary on the remote server and use **`xops rz`** and **`xops sz`** in place of `rz` and `sz`.

Follow these quick steps:

1. **Put the matching platform's single `xops` binary (e.g., Linux `amd64` or `arm64`) onto the remote host and mark it executable**:

   ```bash
   # If SCP/SFTP is available on the host, copy it straight to your remote home directory (--perm 0755 makes it executable):
   xops scp --perm 0755 ./xops-linux-amd64 web-01:xops

   # If SFTP is unavailable (air-gapped host, container, jump box):
   # fetch from an internal mirror, bake into the image, mount it, or copy via offline media (e.g. ~/bin/xops), then:
   chmod +x ~/bin/xops
   ```

   > **Important**: You do **not** need to run `xops init` or create `~/.xops/config.yaml` on the remote host. `xops rz` and `xops sz` are completely zero-config and work immediately.

2. **Log in and run `xops rz` or `xops sz <file>`**:
   - If `xops` is in your remote `PATH` (such as `/usr/local/bin/xops` or `~/.local/bin/xops`), run `xops rz` or `xops sz app.log`.
   - If it is not in `PATH`, invoke it by path—for example `~/xops rz`, `~/bin/xops rz`, or `./xops sz app.log`.

3. **(Optional) Prefer typing plain `rz` and `sz`? Add a shell alias remotely**:

   Add one line to the remote host's `~/.bashrc` or `~/.zshrc`:

   ```bash
   alias rz='xops rz' sz='xops sz'
   # Or use the full path if xops is not in PATH:
   # alias rz='~/bin/xops rz' sz='~/bin/xops sz'
   ```

   > **Do not create a symlink like `ln -s xops rz`.** `xops` dispatches on subcommands rather than `argv[0]`, so a symlink will not invoke `rz`—use `alias` instead.

4. **(Bonus) Using one-liner CLI commands (`xops zmodem send` / `recv`)?**
   Just pass `--remote-cmd` so XOps calls `xops` on the remote side:

   ```bash
   # Upload (put -y inside --remote-cmd when you want remote overwrite)
   xops zmodem send --remote-cmd "xops rz" web-01 ./release.tgz --remote-dir /tmp
   xops zmodem send --remote-cmd "~/bin/xops rz -y" web-01 ./release.tgz --remote-dir /tmp

   # Download (recv automatically appends -- <file> after your --remote-cmd)
   xops zmodem recv --remote-cmd "xops sz" web-01 /var/log/app.log -d ./downloads
   ```

## 2. 30-Second Quickstart: Transfer Files Inside `xops ssh` / `xops tui`

Inline ZMODEM is **enabled by default** in interactive PTY sessions—including plain `xops ssh`, explicit privileged shells (`xops ssh --sudo` / `--priv`), XOps's own `xops mux` multiplexed sessions, and SSH sessions opened with `Enter` inside `xops tui`.

### Uploading Files (Your Computer → Remote Server)

```bash
# Step 1: Connect as usual
xops ssh web-01

# Step 2: cd to where you want the file, then trigger upload
cd /tmp
rz              # If the remote host has lrzsz installed
# OR:
xops rz         # If using the standalone xops binary remotely (or ~/bin/xops rz)
```

Press Enter and XOps opens a file picker on your local computer (your native desktop dialog on a desktop OS, or a built-in terminal file browser in headless/SSH terminals). Pick one or more files, confirm, and watch them upload straight into the remote directory—then you are right back at your remote prompt.

### Downloading Files (Remote Server → Your Computer)

```bash
# On the remote shell, name one or more files to send back to your computer:
sz /var/log/app.log               # If the remote host has lrzsz installed
# OR:
xops sz /var/log/app.log          # If using the standalone xops binary remotely
```

Your local terminal asks you to confirm before saving anything:

- **Download confirmation**: `[y]es / [n]o / [a]ll / [c]ancel`
  - Press `y` to download this file, `n` to skip it, `a` to approve the rest of this batch, or `c` to cancel the whole transfer.
- **If a file with the same name already exists locally**: `[o]verwrite / [r]ename / [u]resume / [s]kip / [a]ll / [c]ancel`
  - Choose overwrite (`o`), save under a new name (`r`), resume (`u`, shown whenever the existing file is eligible for resume), skip (`s`), overwrite this and all remaining conflicts (`a`), or cancel (`c`).
- **Need to stop mid-transfer?** Press **`Ctrl+C`** anytime—XOps cleanly aborts and returns you to a normal remote prompt without garbled characters.

> Downloaded files default to **the directory where you launched `xops`**. To always save into `~/Downloads`, pass `--zmodem-dir ~/Downloads` or set `zmodem.download_dir` in `config.yaml` (see [Section 6](#_6-config-defaults-built-in-safety-guardrails)).

### Per-Session Override Flags (Shared by `xops ssh` & `xops tui`)

These six flags work identically on both `xops ssh` and `xops tui` (on `xops tui`, they apply automatically to every interactive SSH session opened with `Enter`):

```bash
# Set a download directory and force the built-in TUI file browser
xops ssh --zmodem-dir ~/Downloads --zmodem-picker tui web-01

# Skip per-file download confirmation and auto-rename name collisions
xops ssh --zmodem-no-confirm --zmodem-overwrite rename web-01

# Turn off inline ZMODEM for this session
xops ssh --no-zmodem web-01

# Force-enable explicitly (fails closed on a direct native OpenSSH ControlMaster TTY)
xops ssh --zmodem -S none web-01

# Works seamlessly over XOps's own xops mux multiplexer too
xops mux start -f -S /tmp/xops-mux-web01.sock web-01 && xops ssh -S /tmp/xops-mux-web01.sock web-01

# Launch TUI with ZMODEM defaults preconfigured for all Enter SSH sessions
xops tui --zmodem-dir ~/Downloads --zmodem-picker tui --zmodem-overwrite resume
```

| Flag | Values | Description |
| --- | --- | --- |
| `--zmodem` / `--no-zmodem` | bool (mutually exclusive) | Force-enable or disable inline ZMODEM for this session; explicit `--zmodem` fails closed (`zmodem_unsupported_direct_tty`) on a direct native `/usr/bin/ssh` ControlMaster TTY |
| `--zmodem-dir <dir>` | path (supports `~/`) | Override local download directory (also sets the file picker's starting directory) |
| `--zmodem-picker <mode>` | `auto` \| `native` \| `tui` \| `prompt` | Override which local file picker tier opens on remote `rz` |
| `--zmodem-overwrite <mode>` | `ask` \| `no-clobber` \| `rename` \| `force` \| `overwrite` \| `resume` | Override local file conflict policy (`overwrite` aliases `force`; hyphens and underscores are interchangeable) |
| `--zmodem-no-confirm` | bool | Skip the interactive `[y/n/a/c]` per-file confirmation prompt for inline `sz` downloads |

## 3. Why a Desktop Dialog Sometimes and a Terminal Browser Other Times? (Three-Tier File Picker)

When you run `rz` remotely, XOps defaults to `file_picker: auto` and automatically picks the most convenient way to select local files for your environment:

- **On a local desktop (Windows, macOS, Linux desktop)**: Opens your familiar OS-native file picker dialog.
- **Over nested SSH, on a headless server, or inside `tmux`/`screen` without a desktop**: Automatically switches to XOps's built-in **terminal TUI file browser**, so your terminal never hangs waiting for an invisible GUI window.
- **In a minimal/dumb terminal (`TERM=dumb`)**: Falls back to a simple text prompt where you type file paths directly.

| Tier | Mode | Availability & Implementation |
| --- | --- | --- |
| **Tier 1: OS-Native Desktop Dialog** | `native` | Used only when a local interactive desktop session is detected: **Windows** Win32 `GetOpenFileNameW` (`comdlg32.dll`, zero subprocesses); **macOS** `/usr/bin/osascript` (static AppleScript); **Linux / FreeBSD** XDG Desktop Portal (`org.freedesktop.portal.FileChooser.OpenFile` over verified D-Bus session bus) → `zenity` → `kdialog` (no shell interpolation) |
| **Tier 2: Bubble Tea Terminal Browser** | `tui` | Pure-Go Bubble Tea v2 interactive file browser for headless hosts, nested SSH, `tmux`/`screen`, or keyboard-first terminal workflows (skipped automatically on `TERM=dumb` or non-TTY) |
| **Tier 3: Minimal Terminal Prompt** | `prompt` | Lightweight text prompt for `TERM=dumb` or minimal terminals (supports quoted paths and multiple files) |

A few thoughtful behaviors:

- **`auto` cascade without annoying fall-through**: XOps tries `native` → `tui` → `prompt`. **If you explicitly cancel (`Esc` or Cancel button), XOps immediately aborts the remote `rz` and returns to your shell—it never falls through to a lower tier.**
- **Automatic remote & headless suppression**: Tier 1 desktop dialogs are suppressed automatically whenever `SSH_CONNECTION`, `SSH_CLIENT`, or `SSH_TTY` is set, when neither `WAYLAND_DISPLAY` nor `DISPLAY` is set on Linux/FreeBSD, or when Windows runs under `SESSIONNAME=services` / a non-visible window station.
- **Explicit modes fail closed**: If you explicitly pass `--zmodem-picker native`, `tui`, or `prompt` and that tier is unavailable, XOps aborts with a clear reason instead of silently switching tiers.

### Tier 2 Bubble Tea File Browser Keybindings

| Key | Action |
| --- | --- |
| `Up`/`Down` or `j`/`k` | Move cursor |
| `Enter` | Open highlighted directory, or select highlighted regular file to upload |
| `Backspace` or `h` | Go up to parent directory |
| `Space` | Toggle multi-select checkbox (`[x]`) on regular files |
| `/` | Filter current directory live (`Enter` apply, `Esc` clear) |
| `.` | Toggle hidden dotfiles on/off |
| `g` | Jump directly to a directory path (`Enter` go, `Esc` cancel) |
| `s` or `Ctrl+D` | Confirm multi-selection and start upload |
| `Esc` | Cancel selection and abort remote `rz` |

> Non-regular entries are marked `[DIR]`, `[LINK]`, and `[OTHER]`; only existing regular files can be selected.

## 4. One-Liner Transfers Without Opening a Shell (`xops zmodem send` / `recv`)

When you want to transfer files in a single command—for scripts, automation, explicit privilege escalation, or `--json` output—use `xops zmodem send` (alias `upload`) and `xops zmodem recv` (alias `download`).

### When the Remote Host Has `lrzsz` (Default)

```bash
# Upload local files to a remote directory (8-bit clean SSH exec channel; runs remote rz)
xops zmodem send web-01 ./release.tgz --remote-dir /opt/releases
xops zmodem send -y web-01 ./a.bin ./b.bin --remote-dir /tmp    # -y overwrites existing remote files

# Download remote files with checksummed resume (runs remote sz)
xops zmodem recv web-01 /var/log/app.log -d ./downloads --resume
```

### When the Remote Host Lacks `lrzsz` and Uses `xops` (`--remote-cmd`)

```bash
# Upload: tell XOps to run xops rz remotely (include -y / -e inside --remote-cmd when needed)
xops zmodem send --remote-cmd "xops rz" web-01 ./artifact.tar.gz --remote-dir /tmp
xops zmodem send --remote-cmd "~/bin/xops rz -y" web-01 ./artifact.tar.gz --remote-dir /tmp

# Download: tell XOps to run xops sz remotely (positional remote paths are appended after --)
xops zmodem recv --remote-cmd "xops sz" web-01 /var/log/app.log -d ./logs
```

> **Tip**: When `--remote-cmd` is set on `xops zmodem recv`, positional `<remote-file...>` arguments become optional (useful when a remote helper script decides what to send). Whenever positional paths are provided, XOps POSIX-quotes and appends them after `--`.

### PTY, Explicit Privilege Escalation & `--json`

```bash
# Allocate a remote PTY when a jump host requires it (automatically enables ESCCTL control-char escaping)
xops zmodem send --pty --term xterm-256color bastion ./patch.bin --remote-dir /tmp

# Opt-in privilege escalation and structured --json summary (operation_id / trace_id / files / bytes_transferred / remote_stderr)
xops zmodem recv --sudo web-01 /var/backups/db.dump -d ./backups --rename --json
xops zmodem send --priv --password-ref offline/web01-sudo web-01 ./app.conf --remote-dir /etc/app --json
```

### Key Defaults & Flags

- **Exec channel vs. `--pty`**: By default, `send` and `recv` run over an 8-bit clean SSH exec channel invoking `rz [-e] [-y]` or `sz [-e] -- <files...>`. Passing `--pty` allocates a remote PTY (respecting `--term`) and automatically enables `ESCCTL` control-character escaping.
- **Confirmation & overwrite defaults**:
  - Because `xops zmodem recv` is an explicit download command, it skips per-file confirmation by default (`--no-confirm`); pass `--confirm` (mutually exclusive with `--no-confirm`) if you want per-file prompts.
  - In non-interactive contexts (`--json`, `BatchMode=yes`, or non-TTY `stdin`), an inherited `overwrite: ask` degrades safely to `no_clobber` (skips existing files instead of overwriting).
- **Upload symlink policy**: `xops zmodem send` (and `xops sz`) defaults to `--symlink-policy reject`, and also accepts `contained_relative` or `follow_operator_source`.
- **Full flag support**: Accepts standard OpenSSH flags (`-p`/`-P`/`--port`, `-l`/`--user`, `-i`/`--identity`, `-J`/`--jump`, `-o`, `-c`, `-4`/`-6`), explicit opt-in privilege flags (`--priv`, `--sudo`, `--su`, `--doas`, `--privilege*`, `--password-ref`, `--prompt-password`), `--remember`/`--no-remember`/`--alias`, and tuning/limit flags (`-w`/`--window`, `--block-size`, `--timeout`, `--no-progress`, `-v`/`-q`, `--json`; plus `--max-bytes` and `--max-files` on `recv`). See [CLI Command Reference](../reference/#zmodem-rz-sz).

## 5. Using `xops rz` / `xops sz` Standalone (Zero-Config Drop-In for `lrzsz`)

`xops rz` and `xops sz` (also accessible as `xops zmodem rz` / `xops zmodem sz`) run XOps's built-in ZMODEM receiver or sender directly over local `stdin`/`stdout`:

```bash
# Run on any server or container without xops init or ~/.xops/config.yaml
xops rz -d ./incoming --resume
xops rz -y -e -d /tmp/drop
xops sz ./report.pdf
xops sz -e -w 65536 ./a.bin ./b.bin

# Disable automatic raw TTY mode when piping through custom transports
xops rz --no-raw-tty -d ./incoming < wire_in > wire_out
xops sz --no-raw-tty -q ./payload.bin < wire_in > wire_out
```

- **Zero config, zero init**: Runs **without `xops init` or `~/.xops/config.yaml`** and never touches `~/.xops` or any credential vault. Dropping the single `xops` binary onto a remote Linux, macOS, Windows, or FreeBSD machine immediately gives you a drop-in replacement for GNU `lrzsz`.
- **Works with any ZMODEM client**: Interoperable not only with XOps (`xops ssh`, `xops tui`, `xops zmodem`), but also with **iTerm2, Tabby, SecureCRT, Xshell**, and other ZMODEM-capable terminals.
- **Automatic raw TTY vs. pipe mode**: Automatically puts interactive terminals into raw TTY mode and restores terminal settings on exit or abort; automatically uses raw binary streams when piped or when `--no-raw-tty` is set.
- **Clean stream separation**: `stdout` carries exclusively the binary ZMODEM wire stream, while progress and completion summaries go solely to `stderr` (silence with `-q`/`--quiet`). Because `stdout` carries binary protocol bytes, `xops rz` and `xops sz` explicitly reject `--json` (exit code `2`).
- **Safe defaults**: `xops rz` writes to the current working directory by default (`-d`/`--dir` overrides), defaults to `overwrite: no_clobber` without prompting on wire `stdin` (override with `-y`/`-f`/`--overwrite`/`--force`, `--rename`, or `--resume`), and accepts `-b`/`--binary` as a GNU `lrzsz` compatibility no-op (ZMODEM is always 8-bit binary). `xops sz` defaults to `--symlink-policy reject`.

## 6. Config Defaults & Built-In Safety Guardrails

### Why Does XOps Ask Me to Press `y` Before Downloading?

If you `cat` an untrusted remote log file—or connect to a compromised host—malicious terminal output could include a fake ZMODEM header trying to push files onto your computer without your knowledge.

That is why inline SSH downloads default to **`confirm_download: true`** and **`overwrite: ask`**: nothing is written or overwritten on your computer unless you explicitly approve it.

### Configuring Defaults in `~/.xops/config.yaml`

Set your preferred defaults (such as a fixed `~/Downloads` folder) under top-level `zmodem:` in `~/.xops/config.yaml` (see [Config Reference](../reference/config#zmodem-top-level-zmodem-configuration) for full validation rules):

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
   - Inline takeover activates only after CRC-16 validation of a complete `ZHEX` `ZRINIT`/`ZRQINIT` header, and **`ZCOMMAND` frames are rejected and never executed**.
   - Inline downloads default to `confirm_download: true` and `overwrite: ask`. Before displaying any untrusted remote filename, `DisplaySafeName` strips ANSI/VT escape sequences, control characters, and Unicode Bidi spoofing characters.
2. **Strict filename sanitization & path confinement**:
   - Every offered `ZFILE` name is strictly sanitized to a single relative filename inside `download_dir`: empty/whitespace names, `/` and `\` separators, `.` and `..` traversal segments, invalid UTF-8, NUL/control/format/Bidi characters, names `> 255` bytes, Windows reserved device names (`CON`, `PRN`, `AUX`, `NUL`, `COM1..COM9`, `LPT1..LPT9`), forbidden characters, and trailing dots/spaces fail closed with `zmodem_invalid_filename`.
3. **Zero symlink following on receive (`ScopedRootFS`)**:
   - Downloads stage exclusively through `ScopedRootFS` into randomized `.xops-zmodem-<hex>.part` temp files and publish atomically. Existing symlinks or non-regular files (directories, FIFOs, devices) at the destination are rejected (`symlink_rejected` / `not_regular_file`). Uploads default to `--symlink-policy reject`.
4. **Gate & synchronous `audit.jsonl` sub-audit**:
   - Both standalone transfers (`zmodem_send`/`zmodem_recv` + per-file `zmodem_send_file`/`zmodem_recv_file`) and inline SSH transfers (`zmodem_inline_upload`/`zmodem_inline_download`) emit synchronous sub-audits to `~/.xops/audit.jsonl` with sanitized filenames, transferred byte counts, resume offsets, statuses, and SHA-256 digests. Critical audit write failures halt the session (`engine_halted`).
5. **Physical disablement in automated contexts**:
   - Inline ZMODEM is physically disabled under **MCP (`xops mcp serve`)**, `--policy strict_agent`, non-TTY sessions, SSH subsystems (`-s`), and `BatchMode=yes` (MCP always resolves `zmodem:` to `DisabledConfig()`).
6. **32-bit `4 GiB - 1` resume offset ceiling**:
   - Fresh transfers from offset `0` support up to `10 GiB` (`max_file_size`), but because ZMODEM `ZRPOS` / `ZCRC` headers carry 32-bit unsigned positions, **resuming an existing local file is capped at `4,294,967,295` bytes (`4 GiB - 1`)**. Requesting `--resume` past that ceiling fails closed with `zmodem_resume_offset_overflow` instead of wrapping around.
7. **Native `/usr/bin/ssh` ControlMaster (`UsesDirectNativeTTY`)**:
   - Interactive PTY sessions reusing a native `/usr/bin/ssh -M` ControlMaster attach directly to the host TTY (`UsesDirectNativeTTY`), so XOps cannot intercept inline bytes:
     - When inline ZMODEM is enabled only via config defaults, XOps prints a diagnostic notice and continues the normal SSH session;
     - When `--zmodem` is passed explicitly (on `xops ssh` or `xops tui`) or when `xops zmodem send`/`recv` encounters a direct native TTY, XOps fails closed with **`zmodem_unsupported_direct_tty`**;
     - **Workaround**: Pass `-S none` or `-o ControlMaster=no` to bypass the native master, or switch to XOps's built-in `xops mux start` multiplexer (which supports both inline and standalone ZMODEM).

## 7. Common Issues & Troubleshooting

| Symptom / Error | Cause & Fix |
| --- | --- |
| **Remote host prints `rz: command not found` or `sz: command not found`** | **The remote side has no ZMODEM binary installed yet** (your local `xops` already has ZMODEM built in). Pick either fix:<br>1. Install `lrzsz` remotely (`sudo apt install -y lrzsz`, `sudo dnf install -y lrzsz`, `apk add lrzsz`, `brew install lrzsz`, or `pkg install lrzsz`);<br>2. If you have no `root` / no internet / no package manager, copy the single `xops` binary to the remote host, `chmod +x` it, and run `xops rz` / `xops sz <file>` directly (**no `xops init` needed**; optionally set `alias rz='xops rz' sz='xops sz'`—never symlink—or pass `--remote-cmd "xops rz"` / `"xops sz"` to `xops zmodem send`/`recv`). See [Section 1](#_1-what-to-install-first-nothing-locally-two-choices-remotely) |
| No desktop GUI dialog popped up when running remote `rz` | Expected over nested SSH (`SSH_CONNECTION`/`SSH_CLIENT`/`SSH_TTY`) or headless terminals—XOps automatically switches to Tier 2 Bubble Tea TUI or Tier 3 prompt; override explicitly with `--zmodem-picker tui` or `--zmodem-picker prompt` |
| `zmodem_unsupported_direct_tty` | The session is reusing a native `/usr/bin/ssh` ControlMaster direct TTY. Retry with **`-S none`** / **`-o ControlMaster=no`**, or use **`xops mux start`** |
| Stalled transfers, `zmodem_checksum` errors, or garbled bytes over 7-bit/serial/bastion links | Control bytes (XON/XOFF/DLE, etc.) are being stripped or interpreted in transit. Pass **`-e` / `--escape-ctrl`** (or set `zmodem.escape_ctrl_chars: true`); for `zmodem send`/`recv` over PTY-only jump hosts, pass **`--pty`** (which enables `ESCCTL` automatically) |
| Slow, high-latency, or buffer-constrained links timing out (`zmodem_timeout`) | Enable bounded sliding-window pacing such as **`-w 65536`** (or **`-w 16384`**), optionally pin a smaller subpacket (`--block-size 1024`), and raise `--timeout` or `zmodem.idle_timeout` |
| Stuck remote `rz` / `sz` or leftover terminal garbage | Press **`Ctrl+C`** during an active transfer so XOps emits the cancel sequence and drains echo cleanly; if a remote tool is wedged outside XOps takeover, press `Ctrl+X` five times (`5×CAN`) and run `reset` |
| Resuming a >4 GiB file fails with `zmodem_resume_offset_overflow` | ZMODEM header positions are 32-bit (`4 GiB - 1` max). Re-transfer from scratch with `-f`, or use `xops scp --resume` when `sftp-server` is available |

## 8. Under the Hood: Protocol Engine & Relay Architecture

> You do not need this section for everyday transfers—it documents the low-level protocol engine and inline relay mechanics for debugging complex links or reviewing the design.

### Protocol Engine Highlights

- **Pure Go, zero external binaries**: No local `lrzsz` installation is required; fully interoperable with GNU `lrzsz` (`rz`/`sz`) and self-hosted `xops rz`/`xops sz`.
- **Dual CRC integrity**: Negotiates 32-bit CRC (`ZBIN32` / `CANFC32`) by default and automatically falls back to 16-bit CRC (`ZBIN` / `ZHEX`) when the remote peer only supports CRC-16.
- **ZDLE framing & control-char escaping**: Supports standard ZDLE framing plus opt-in `ESCCTL` (`-e` / `--escape-ctrl` or `zmodem.escape_ctrl_chars: true`) for 7-bit serial lines, bastions, or PTYs that filter control bytes.
- **Streaming & sliding-window flow control**:
  - `window_size: 0` (default): high-throughput streaming mode with periodic `32 KiB` `ZCRCQ` checkpoints to keep in-flight data bounded on constrained links.
  - `window_size: 1024..1048576` (`1 KiB..1 MiB`): bounded sliding window (override per invocation with `-w` / `--window`).
  - `block_size: 0` (default): adaptive subpacket sizing (starts at `1024 B`, dynamically scales between `256` and `8192 B`), or pin a fixed size in `64..8192 B`.
- **Checksummed resume (`ZCRC` + `ZRPOS`)**: Computes the local prefix IEEE CRC-32 and verifies it with the sender via `ZCRC` before issuing `ZRPOS`, preventing silent corruption when filenames match different contents.
- **Clean abort & shell recovery**: Recognizes 5×`CAN` (`0x18`), emits the standard `8×CAN + 10×BS + NUL` cancel sequence, and drains bounded cancel echo noise while preserving the restored remote shell prompt.

### Three-Stage Single-Ownership Inline Relay Handover

1. **Zero-latency detection (raw normal relay)**: Normal terminal output—including `*` and `**`—passes straight through with zero delay. A bounded `<= 24 B` / `500ms` sniff activates only on `*\x18` (`ZPAD` + `ZDLE`) and triggers only after a complete `ZHEX` header passes CRC-16 verification (`ZRINIT` for upload, `ZRQINIT` for download).
2. **Cooked picking & confirmation with heartbeat keeper**: The local terminal cleanly exits raw mode for file picking or confirmation prompts while a single `RemoteHeartbeatKeeper` goroutine absorbs periodic remote `ZRINIT`/`ZFILE` retries. If the remote sends 5×`CAN`/`ZABORT` or disconnects (EOF), the picker or prompt unblocks immediately.
3. **Raw active transfer**: Renders live transfer progress and supports instant **`Ctrl+C`** cancellation before handing the terminal seamlessly back to the normal SSH shell.

## Related Documentation

- [SSH, Tunnels, and Multiplexing](./ssh)
- [SFTP and SCP File Transfers](./sftp)
- [Terminal Workbench (TUI)](./tui)
- [Config Reference](../reference/config)
- [CLI Command Reference](../reference/)
- [Troubleshooting](../troubleshooting/)
