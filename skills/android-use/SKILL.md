---
name: android-use
description: Drive Android devices (phones, Wear OS watches, tablets) via the android-use MCP server and CLI: UI snapshots with short UIDs, screenshots with FLAG_SECURE detection, UTF-8 text entry via ADBKeyboard, system cleanup (packages, notifications, settings, files), 3-tier USB/TLS/TCP wireless transport, and per-device lease coordination across Antigravity and OpenCode.
---

# Android Use (`android-use`)

Use `android-use` for mobile-only Android apps without a web/API surface, Android system cleanup and diagnostics, and real-hardware app testing.

## 1. Observe-Act UI Loop

1. **List devices:** Call `devices` (`action: "list"`) to inspect deduplicated physical devices, their canonical IDs, active transports, and any active lease holder.
2. **Capture UI tree first:** Call `snapshot` to dump a pruned accessibility tree with short UIDs (`e1`, `e2`, ...), center coordinates, focus window, and `snapshot_id`.
3. **Visual fallback / verification:** Call `screenshot` (defaults to JPEG q80, `max_width: 720`). Inspect `flag_secure_suspected`; if `uiautomator` reports `could not get idle state` (animations, blinking cursor, Canvas/WebView/Flutter), fall back to `screenshot` + coordinate `tap(x, y)`.
4. **Act:** Call `tap`, `type`, `swipe`, `key`, or `launch`. Mutating tools automatically invalidate the cached snapshot so stale UIDs fail closed; call `snapshot` again before tapping another UID.
5. **Text entry:** Printable ASCII (including punctuation, quotes, and multiline newlines split via `KEYCODE_ENTER`) uses POSIX-quoted `input text` with zero extra APKs (works even when Android Advanced Protection is enabled). Non-ASCII UTF-8 and `%` route through `ADBKeyboard` (`com.android.adbkeyboard/.AdbIME`, `ADB_INPUT_B64`) when installed, with crash-safe dynamic IME restore. Note: Android Advanced Protection blocks ADB APK sideloading (`INSTALL_FAILED_VERIFICATION_FAILURE`).

## 2. Three-Tier Wireless Transport

`android-use` resolves each device alias to a single **canonical hardware ID** across transports so USB, LAN mDNS TLS, and TCP never split locks or UI caches.

1. **Tier 1 (USB):** Preferred automatically whenever connected.
2. **Tier 2 (Android 11+ TLS Wireless Debugging):** Pair once at home (`android-use pair <host:port> <code>`). At home, LAN mDNS auto-discovers the active TLS port. Away on remote Wi-Fi (over a VPN/Tailnet), toggle Wireless Debugging ON and call `devices(action="connect", target="<alias>:<port>")` with the 5-digit port shown on screen.
3. **Tier 3 (Opt-in `tcpip 5555` for cellular/roaming):** Run `devices(action="wireless_arm")` while attached via USB (or Tier 2 Wi-Fi). `adbd` listens on `0.0.0.0:5555` until reboot or `devices(action="wireless_disarm")` (`adb usb` + disconnect). Treat `tcpip 5555` as temporary opt-in session state and disarm when finished.

## 3. System Cleanup & Management

- `system_info`: Model, Android/SDK release, battery level/temp, `/data` storage, IPs, wake/lock state.
- `packages`: `list` (`all|user|system|disabled|enabled`), `info`, `trim_caches`, `force_stop`, `clear_data`, `disable`, `enable`, `uninstall` (user 0).
- `notifications`: Defaults to metadata-only (`include_text: false`) to avoid sweeping OTPs or chat previews into context. Pass `include_text: true` only when body text is explicitly needed.
- `settings`: `get`, `put`, `list` across `system`, `secure`, or `global`.
- `files`: `list`, `pull`, `push` (100 MiB push cap).
- `shell`: Timeout-bounded `adb shell` escape hatch (disabled when the MCP server runs with `--no-shell`).

## 4. Per-Device Lease Coordination

Locks are keyed by canonical hardware ID so separate devices (e.g., phone vs Wear OS watch) never block each other.

- **Automatic gating:** Antigravity `hooks.json` (`PreToolUse`/`Stop`) and the OpenCode plugin (`execute.before`/`execute.after`/session events) acquire, renew, and release leases automatically with real caller session IDs.
- **When denied (contended):** You are added to the FIFO waiter queue and told the holder's `peerKey`, remaining TTL, and queue position `#N`. Message the holder via your harness peer-messaging tool instead of polling in a loop.
- **CLI / OpenCode tools:**
  - `android-use lease status [--device <alias>]`
  - `android-use lease handoff <agent:id> [--device <alias>] [--grace 45]`
  - `android-use lease release [--device <alias>]`
  - `android-use lease yield [--device <alias>]`
  - `android-use lease enqueue [--device <alias>] [--note "..."]`
  - In OpenCode: `tools.android_lease.{status,handoff,yield,release,enqueue}`

## 5. Configuration

Optional local device aliases live in `~/.config/android-use/devices.json` (`0600`, override with `ANDROID_USE_CONFIG`):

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
  }
}
```
