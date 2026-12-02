<p align="center"><img src="icon/cord.svg" width="160" alt="Cord icon"></p>

<h1 align="center">Cord</h1>

<p align="center">Plug an Android phone into your Mac and get its mobile internet.<br>No phone app, no root, no kernel extension.</p>

## Why

Most Android phones do USB tethering with RNDIS, a Microsoft protocol macOS doesn't support. Some phones can switch to NCM, which macOS does support, but many vendor builds (Realme, OPPO, OnePlus…) ignore that setting. Cord does what EasyTether does, using open-source parts:

```
Mac apps ─► utun99 (sing-box TUN) ─► SOCKS5 over `adb forward` ─► sing-box on phone ─► mobile data
```

- The phone side is [sing-box](https://github.com/SagerNet/sing-box) started from `adb shell` in `/data/local/tmp`. The adb shell user can use the network, so no app or root is needed.
- The Mac side is sing-box in TUN mode, sending all traffic to that proxy. DNS is answered through the phone, and UDP is carried over TCP.
- The TUN is registered with SystemConfiguration as a network service with its own DNS server, the way VPN clients do it, so the Mac stays online with Wi-Fi turned off.

## Pieces

| Component | Runs as | What it does |
|---|---|---|
| `cordd` ([daemon/](daemon)) | root, LaunchDaemon | Go. Watches adb for the phone, pushes the proxy, sets up the forward, the TUN and the network service, health-checks them, and tears everything down on unplug or failure. |
| `Cord.app` ([app/](app)) | user, LaunchAgent | SwiftUI menu bar app: status, live speed with a traffic chart, data used, Pause/Resume, Reconnect, setup hints. |
| `cordd mcp` ([daemon/mcp.go](daemon/mcp.go)) | user, stdio | MCP server so an AI agent can see and operate the phone over the same adb connection. |
| Status API | — | `GET http://127.0.0.1:9091/status`, `POST /pause`, `/resume`, `/restart`. |
| Dashboard | — | sing-box Clash API UI at <http://127.0.0.1:9090/ui/> (every live connection). |

`cordd` runs `adb` as your user, so your existing `~/.android` keys are used. The binaries are installed root-owned in `/usr/local/lib/cord`, so nothing in your home directory runs as root.

## Phone setup (once)

1. Enable Developer options and turn on **USB debugging**.
2. Plug in and accept **Allow USB debugging** (tick "always allow").
3. Set the USB mode to **File transfer**, not USB tethering. If the phone has **Default USB configuration** in Developer options, set it to File transfer too.
4. Mobile data on.

## Install

Requires an Apple Silicon Mac on macOS 14+, an arm64 Android phone, Go 1.26+, Xcode (Swift 6), `adb` (`brew install --cask android-platform-tools`) and `rsvg-convert` (`brew install librsvg`).

```bash
make install     # fetch sing-box, build cordd + Cord.app, install launchd jobs (asks for sudo)
```

From then on, plug in the phone and it connects. Unplug it and the Mac falls back to Wi-Fi.

```bash
make status      # JSON status
make logs        # follow daemon log (also mac.log / phone.log in /usr/local/var/cord)
make uninstall
```

## Phone control for AI agents (MCP)

`cordd mcp` is a [Model Context Protocol](https://modelcontextprotocol.io) server over stdio. It runs as your user, never as root, and is separate from the tethering daemon. Register it with every installed client (Claude Code and Codex):

```bash
make mcp-register          # or: build/cordd mcp-register [-claude] [-codex]
make mcp-unregister        # remove it again
```

Run it without sudo: client configs live in your home directory. Claude Code gets a user-scope server; Codex gets an `[mcp_servers.cord]` entry in `~/.codex/config.toml`. Both clients ask before each tool call by default. In `codex exec`, where nothing can ask, approve tools yourself with `approval_mode = "approve"` under `[mcp_servers.cord.tools.<tool>]` if you want them to run unattended.

| Tool | What it does |
|---|---|
| `device_info` | Model, Android version, battery, network type and signal, storage, screen state, app in front |
| `screenshot` | Screen as a downscaled JPEG, plus the factor to convert to device pixels |
| `ui_tree` | On-screen elements (text, descriptions, ids) with exact tap centres; cheaper and more precise than a screenshot |
| `wait_for` | Wait until an element appears (or disappears) instead of sleeping while an app loads |
| `tap`, `tap_text`, `long_press` | Tap or long-press coordinates, or find an element by its text and press it |
| `swipe`, `scroll_to` | Swipe or scroll; scroll until an element is on screen (optionally tapping it), stopping at the end of the list |
| `type_text`, `clear_field`, `key` | Type ASCII into the focused field, empty a field, press home, back, enter, volume, power… |
| `list_apps`, `open_app` | List packages; open an app by package or common name |

Every action returns the screen as it looks afterwards (pass `no_observe` to skip), so an agent sees the result of a tap without a second call. Tools wake the screen first if the phone is asleep. Password fields are masked in `ui_tree`, so their contents never leave the phone.

The server's instructions tell agents never to type passwords, PINs or payment details, and to confirm before sending messages, buying, deleting or changing account settings. There is deliberately no raw shell tool.

## Limits

- ICMP (`ping`) isn't carried. UDP goes over TCP, so it works but is less efficient (calls, games, QUIC).
- Speed depends on the phone's mobile signal, not on USB.
- Tested with a Realme RMX3241 (Android 13) and macOS on Apple Silicon.
