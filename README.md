# android-use

Zero-dependency Go 1.26 MCP server, CLI, Antigravity plugin, and OpenCode V2 plugin for driving Android devices (phones, Wear OS watches, tablets) over USB, Android 11+ TLS Wireless Debugging, and opt-in TCP/IP wireless ADB.

## Features

- **Browser-use-equivalent UI loop:** Pruned `uiautomator` XML accessibility trees with short element UIDs (`e1`, `e2`, ...), monotonic `snapshot_id` staleness guards, and inline JPEG/PNG screenshots with dual `FLAG_SECURE` detection (window flags + interior viewport pixel sampling) and pure-Go area-average downscaling.
- **Reliable text entry:** Printable ASCII (including punctuation, quotes, and multiline newlines split via `KEYCODE_ENTER`) works zero-APK via POSIX-quoted `input text` (including on devices with Android Advanced Protection enabled). Non-ASCII UTF-8 and `%` route automatically through `ADBKeyboard` (`ADB_INPUT_B64`) where APK sideloading is allowed, with crash-safe dynamic IME restore.
- **Safe remote shell execution:** Structured commands always POSIX single-quote every argument before passing to `adb shell` (`mksh`) and validate package names, namespaces, setting keys, and paths.
- **System cleanup & diagnostics:** Structured `packages`, `notifications` (metadata-only by default; `include_text: true` opt-in for `--noredact`), `system_info`, `settings`, `files`, and timeout-bounded `shell` (disableable via `mcp-server --no-shell`).
- **Canonical multi-transport deduplication:** Maps USB, LAN mDNS TLS (`_adb-tls-connect._tcp`), and TCP/IP transports for the same physical device to one canonical hardware ID before locking or caching UI state.
- **Per-device lease coordination:** Hook-gated `flock` leases (`PreToolUse`/`Stop` in Antigravity, `execute.before`/`execute.after`/session events in OpenCode) with FIFO waiter queues, `45s` reservation grace windows, and independent locks per device.

## Build & Install

Requires Go 1.26+ and `adb` (`android-tools` / Android Platform Tools).

```bash
make check
make install-local
```

Ensure `~/.local/bin` is on the `PATH` seen by your agent harness daemon.

### Antigravity (`agy`)

```bash
agy plugin validate . --strict --json
agy plugin install .
```

### OpenCode V2

Register the MCP server in `~/.config/opencode/opencode.jsonc`:

```jsonc
"mcp": {
  "servers": {
    "android": {
      "type": "local",
      "command": ["android-use", "mcp-server"],
      "cwd": "~",
      "pool": true
    }
  }
}
```

Install the thin lease/skill plugin:

```bash
opencode plugin add github:samuel-adekunle/android-use#main
```

## Optional Local Config (`~/.config/android-use/devices.json`)

```json
{
  "default": "pixel",
  "devices": {
    "pixel": {
      "usb_serial": "<serial>",
      "host": "<vpn-or-lan-ip>",
      "tcp_port": 5555,
      "auto_arm_tcpip": false
    }
  },
  "lease": {
    "ttl_seconds": 180,
    "wait_ms": 8000,
    "grace_seconds": 45,
    "waiter_ttl_seconds": 900
  }
}
```

Keep this file private (`chmod 600`). Do not commit personal serials or IPs.

## Wireless Transport Precedence

1. **USB cable** (preferred whenever attached).
2. **Android 11+ TLS Wireless Debugging:** Pair once (`android-use pair <host:port> <code>`). Auto-discovers on LAN via mDNS, or connect remotely over VPN/Tailnet with `android-use connect <alias>:<port>`.
3. **Opt-in TCP/IP 5555 (`wireless arm` / `disarm`):** Enables port `5555` until reboot or `wireless disarm` (`adb usb`). Treat as temporary opt-in session state, especially on untrusted Wi-Fi.

## License

MIT
