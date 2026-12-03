<p align="center"><img src="icon/cord.svg" width="160" alt="Cord icon"></p>

<h1 align="center">Cord</h1>

<p align="center">Plug an Android phone into your Mac and get its mobile internet.<br>No phone app, no root, no kernel extension.<br>And let AI coding agents see and operate the phone over the same cable.</p>

## Why

Most Android phones do USB tethering with RNDIS, a Microsoft protocol macOS doesn't support. Some phones can switch to NCM, which macOS does support, but many vendor builds (Realme, OPPO, OnePlus…) ignore that setting. Cord does what EasyTether does, using open-source parts:

```
Mac apps ─► utun99 (sing-box TUN) ─► SOCKS5 over `adb forward` ─► sing-box on phone ─► mobile data
```

- The phone side is [sing-box](https://github.com/SagerNet/sing-box) started from `adb shell` in `/data/local/tmp`. The adb shell user can use the network, so no app or root is needed.
- The Mac side is sing-box in TUN mode, sending all traffic to that proxy. DNS is answered through the phone, and UDP is carried over TCP across the cable (the cable doesn't drop packets, so this costs little; from the phone on it is real UDP).
- IPv6 is carried when the phone's network has it: on connect `cordd` pings a public IPv6 address from the phone, and if it answers, the TUN gets an IPv6 address and macOS gets an IPv6 route through Cord. If not, DNS returns IPv4 addresses only, so apps don't stall trying IPv6.
- The TUN is registered with SystemConfiguration as a network service with its own DNS server, the way VPN clients do it, so the Mac stays online with Wi-Fi turned off.

## Pieces

| Component | Runs as | What it does |
|---|---|---|
| `cordd` ([daemon/](daemon)) | root, LaunchDaemon | Go. Watches adb for the phone, pushes the proxy, sets up the forward, the TUN and the network service, health-checks them, and tears everything down on unplug or failure. |
| `Cord.app` ([app/](app)) | user, LaunchAgent | SwiftUI menu bar app: status, live speed with a traffic chart, signal and network type, data used against your plan, warnings, Pause/Resume, Reconnect, Mirror, setup hints. |
| `cordd mcp` ([daemon/mcp.go](daemon/mcp.go)) | user, stdio | MCP server so an AI agent can see and operate the phone over the same adb connection. |
| Status API | — | `GET http://127.0.0.1:9091/status` (with `phone`, `usage` and `warnings`), `GET`/`POST /usage`, `POST /pause`, `/resume`, `/restart`. |
| Dashboard | — | sing-box Clash API UI at <http://127.0.0.1:9090/ui/> (every live connection). |

`cordd` runs `adb` as your user, so your existing `~/.android` keys are used. The binaries are installed root-owned in `/usr/local/lib/cord`, so nothing in your home directory runs as root.

## Phone setup (once)

1. Enable Developer options and turn on **USB debugging**.
2. Plug in and accept **Allow USB debugging** (tick "always allow").
3. Set the USB mode to **File transfer**, not USB tethering. If the phone has **Default USB configuration** in Developer options, set it to File transfer too.
4. Mobile data on.

Nothing is installed on the phone. On the first connect `cordd` pushes the sing-box proxy to `/data/local/tmp/sing-box` (the menu bar shows "Installing proxy on phone"), and on later connects it pushes again only if the file is missing or a different size. A new or factory-reset phone needs only the steps above; it must be arm64, since only the `android-arm64` sing-box is fetched.

## Install

Requires an Apple Silicon Mac on macOS 14+ and an arm64 Android phone. There are two ways to install: build from source on the Mac, or build one installer binary on a Mac that has the tools and copy it to the others (see [Setting up another Mac](#setting-up-another-mac)).

Building from source needs:

- full Xcode with Swift 6. The Command Line Tools alone can't build the app, because SwiftUI's macro plugins ship only with Xcode.
- Homebrew
- Go 1.26+ (any recent Go fetches the 1.26 toolchain itself)
- `rsvg-convert` (`librsvg`)
- `adb` (`android-platform-tools`)
- `scrcpy`, only for Mirror

`make setup` installs what it can and says how to get the rest:

```bash
make setup       # Command Line Tools, brew install go librsvg scrcpy + android-platform-tools, checks Xcode
make doctor      # checks the Mac, build tools, install and phone; prints the fix for anything missing
make install     # fetch sing-box, build cordd + Cord.app, install launchd jobs (asks for sudo)
```

From then on, plug in the phone and it connects. Unplug it and the Mac falls back to Wi-Fi.

```bash
make status      # JSON status, including "ipv6"
make logs        # follow daemon log (also mac.log / phone.log in /usr/local/var/cord)
make uninstall
```

### Measuring it

`build/cordd bench` (no sudo) measures each part of the path while Cord is connected, so you can see where speed is lost:

```
USB phone→Mac          280 Mbit/s
USB Mac→phone          262 Mbit/s
latency (HTTP)         70.8 ms median, 68.4 ms min
download 1 stream      137 Mbit/s
download 4 streams     198 Mbit/s
upload 1 stream        51 Mbit/s
UDP (STUN)             ok, 49.4 ms, public 223.237.171.250:57551
IPv6                   ok
ping via tunnel        no replies (Cord doesn't carry ping; use the phone figure below)
ping on phone          51.2 ms
```

- **USB** goes through an `adb forward` to netcat on the phone, the same path the tunnel uses: the ceiling the cable allows (about 280 Mbit/s on USB 2).
- **Download, upload, UDP and IPv6** bind their sockets to `utun99`, so they measure Cord even with Wi-Fi on. Downloads come from Cloudflare's speed test and use mobile data (`-mb` sets the size, default 25; `-streams` the parallel streams, default 4; `-no-usb` skips the USB test).
- **Latency** is an HTTP round trip on a warm connection. A bare TCP connect is answered by the Mac-side stack and says nothing about the network.

On the RMX3241, a download run on the phone itself got the same speed as through Cord (116–137 Mbit/s), so Cord's overhead is within the noise and the mobile signal sets the speed until it reaches the USB ceiling.

### What `make install` puts where

`make install` downloads sing-box for the Mac and the phone into `vendor/`, builds `build/cordd` and `build/Cord.app`, then runs `sudo build/cordd install`, which:

- copies `cordd`, `sing-box` and `sing-box-android` into `/usr/local/lib/cord` (root-owned)
- copies `Cord.app` into `/Applications`
- registers the daemon at `/Library/LaunchDaemons/` and the menu bar app at `~/Library/LaunchAgents/` with launchd, stopping any older copy first

Logs and runtime state go in `/usr/local/var/cord`. Running `make install` again upgrades in place.

### Setting up another Mac

On a Mac that can already build Cord, make a self-contained installer:

```bash
make dist        # dist/cord, plus dist/cord-<version>-macos-arm64.tar.gz and its .sha256
```

`dist/cord` is a single binary of about 75 MB. It is `cordd` with everything else built in: Cord.app, sing-box for the Mac and the phone, and the official scrcpy macOS release, which includes its own `adb`. The other Mac needs nothing else: no Xcode, Go or Homebrew. Copy the binary over (AirDrop, USB stick or `scp`), then run:

```bash
xattr -d com.apple.quarantine cord 2>/dev/null; chmod +x cord
sudo ./cord install
```

What each command does:

- `xattr`: removes the quarantine flag that AirDrop and browsers add. The binary is not notarised, so without this macOS refuses to run it.
- `sudo ./cord install`: does the same as `make install`. It also puts scrcpy and `adb` in `/usr/local/lib/cord/scrcpy`. If the Mac already has an `adb` (Homebrew or `PATH`), Cord and Mirror use that one, so there is only ever one adb server version.

To update, run a newer `cord install`. To remove, run `sudo /usr/local/lib/cord/cordd uninstall`. `cord version` prints the build.

Then, on that Mac:

1. Optionally run `/usr/local/lib/cord/cordd mcp-register` (no sudo) for Claude Code and Codex.
2. Plug in the phone. On a laptop, macOS asks **Allow accessory to connect?**: click Allow.
3. On the phone, accept **Allow USB debugging**. Each Mac has its own adb key in `~/.android`, so the phone asks once per Mac.
4. If Cord doesn't start at login, check **System Settings → General → Login Items & Extensions**. `local.cord.daemon` and Cord must be allowed to run in the background.

## Modem status, data plan and warnings

While connected, `cordd` reads the phone's radio and battery every 10 seconds, the way a 5G hotspot shows them on its screen, and the menu bar panel shows:

- **Network:** signal bars, network type as the phone's status bar shows it (`5G NSA`, `5G SA`, `5G+`, `LTE+`, `LTE`…), carrier, and the bands in use (`B3+n78`: an LTE anchor on band 3 with a 5G carrier on n78). On dual-SIM phones it reads the SIM that carries mobile data.
- **Signal:** RSRP in dBm for LTE and 5G.
- **Phone:** battery, charging state and temperature.
- **Data plan:** data used in the current billing cycle. Click it (or **⋯ → Data Plan…**) to set the period, **monthly** with a reset day or **daily** for plans with a daily allowance, and an allowance in GB. The counter is kept in `/usr/local/var/cord/usage.json` across reconnects and restarts, and counts only traffic through Cord.

It warns in the panel, and with a notification for the urgent ones, when:

| Warning | Why it matters |
|---|---|
| Mobile data off or no signal | The cable is fine and Cord shows connected, but nothing will load. |
| Roaming | Data may cost extra. |
| Battery above 42 °C (warm) or 46 °C (too hot) | A phone in a case, in the sun or under a laptop throttles its modem and may stop charging. |
| At 100% on the cable for 3 days | Keeping a battery full wears it out. Turn on the phone's charge limit or optimised charging if it has one (Android offers no way to set it over adb without root). |
| 80% and 100% of the plan used | Before the carrier cuts speed or charges for more. |

The phone doesn't go into Doze while it's charging, and the cable keeps it charging, so Android's battery saving doesn't stop the proxy.

Set the plan from a script with the API:

```bash
curl -X POST 127.0.0.1:9091/usage -d '{"period":"daily","reset_day":1,"cap_bytes":2000000000}'
curl -X POST 127.0.0.1:9091/usage -d '{"period":"monthly","reset_day":15,"cap_bytes":50000000000,"reset":true}'
```

`reset_day` is 1–28; `cap_bytes` 0 means no allowance; `reset` zeroes the counter.

## Mirror and control the phone from the Mac

**Mirror** in the menu bar panel opens the phone's screen in a window on the Mac. Click and type in it to use the phone with your mouse and keyboard; click **Stop** or close the window to end it. It runs [scrcpy](https://github.com/Genymobile/scrcpy) against the phone on the USB cable, using the same adb as Cord, and keeps the phone's screen awake while mirrored. The prebuilt installer (`make dist`) bundles scrcpy; for a source install, `make setup` installs it, or:

```bash
brew install scrcpy
```

## Phone control for AI agents (MCP)

Once the phone is on the cable with USB debugging allowed, an agent on the Mac can reach it through `adb`. Driving it with raw `adb` commands and screenshots works, but badly: the agent guesses tap positions from images, a swipe meant for the lock screen types into a text box, Back closes the app instead of a menu, and a sleeping phone returns a black screenshot. `cordd mcp` gives the agent what those mistakes showed it was missing.

- **Named buttons, not pixels.** `ui_tree` reads Android's own description of the screen (`uiautomator dump`) and lists each element with its label and tap centre, so the agent taps "About device" rather than `(571, 2233)`.
- **See the result of every action.** Each tap, swipe, keypress or app launch returns the screen as it looks afterwards. No second call to check.
- **Handle a real phone.** Tools wake the screen if it's asleep, `wait_for` waits while an app loads, and `scroll_to` scrolls until something comes into view and stops at the end of a list.

It is a [Model Context Protocol](https://modelcontextprotocol.io) server over stdio, built with the official Go SDK. It runs as your user, never as root, and is separate from the tethering daemon: it only needs `adb`, so it works whether or not tethering is active.

### Register it

```bash
make mcp-register          # every installed client (Claude Code, Codex)
build/cordd mcp-register -claude    # or just one: -claude / -codex
make mcp-unregister        # remove it again
```

Run it without sudo, since client configs live in your home directory. It uses each client's own CLI: Claude Code gets a user-scope server (`claude mcp add --scope user`), Codex gets `[mcp_servers.cord]` in `~/.codex/config.toml` (`codex mcp add`). Start a new session in the client afterwards.

For any other MCP client, point it at the binary:

```json
{
  "mcpServers": {
    "cord": { "command": "/usr/local/lib/cord/cordd", "args": ["mcp"] }
  }
}
```

### Tools

| Tool | What it does |
|---|---|
| `device_info` | Model, Android version, operator, network type and signal, battery and charging, storage, screen state, app in front |
| `ui_tree` | On-screen elements with labels, ids and tap centres; cheaper and more precise than a screenshot. Optional `filter` |
| `screenshot` | Screen as a downscaled JPEG, plus the factor to convert image pixels to device pixels |
| `wait_for` | Wait until an element appears (or with `gone`, disappears), up to `timeout_s` |
| `tap_text`, `tap` | Tap an element found by label, description or id (best match first, `index` for others), or tap coordinates |
| `long_press` | Long-press by query or coordinates (menus, selection, drag handles) |
| `scroll_to` | Scroll until a match is on screen; `tap: true` taps it once found |
| `swipe` | Scroll by `direction`, or swipe between two points |
| `type_text`, `clear_field` | Type ASCII into the focused field; empty a field (falls back to the one field holding text) |
| `key` | home, back, recents, enter, delete, tab, escape, power, wake, sleep, volume, or any `KEYCODE_*` |
| `open_app`, `list_apps` | Open an app by package or common name (chrome, gemini, settings…); list packages |
| `open_link`, `app_links` | Open a URL or deep link as a VIEW intent, optionally in a given app (e.g. `https://blinkit.com/s/?q=milk` lands on Blinkit's search results); list the schemes, hosts and paths an app handles |

Action tools accept `no_observe: true` to skip returning the screen. All coordinates are device pixels.

### What the agent sees

`ui_tree` on the Settings app (trimmed):

```
app: com.android.settings
(247,886) "Wi-Fi" TextView #title [tap]
(633,886) "Off" TextView #coui_statusText1 [tap]
(571,1030) "Mobile network" TextView #title [tap]
(285,1174) "Bluetooth" TextView #title [tap]
(444,209) "Search" AutoCompleteTextView #search_src_text [tap,focused]
```

Asked to *open Settings, go to About device and read the Android version*, a fresh Claude Code session needed three calls: `open_app("settings")` → `scroll_to("About device", tap=true)` → `key("home")`, reading "Android 13" from the screen returned by the second.

### Safety

The phone holds your accounts, so the server stays narrow:

- No general shell tool: only the fixed set above.
- Password fields are masked in `ui_tree` (`•••• (password field)`), so their contents never leave the phone.
- The server's instructions tell agents never to type passwords, PINs, OTPs or payment details, and to confirm with you before sending messages, buying, deleting, or changing account settings.
- Clients ask before each tool call by default. `codex exec` cannot ask, so tool calls there fail unless you approve specific tools yourself (`approval_mode = "approve"` under `[mcp_servers.cord.tools.<tool>]`); approving the read-only ones (`device_info`, `ui_tree`, `screenshot`, `wait_for`, `list_apps`, `app_links`) is the cautious choice.

### Troubleshooting

| Symptom | Fix |
|---|---|
| "no phone connected over adb" | Check the cable, USB debugging, and that `adb devices` lists the phone. |
| "not authorised" | Unlock the phone and accept **Allow USB debugging**. |
| Phone disappears from `adb` | Its USB mode is set to **USB tethering**, which hides adb on many phones. Switch it to File transfer or Charging only; Cord does the tethering itself. |
| Black screenshot or empty `ui_tree` | Banking apps and password screens block capture; use the phone directly there. Animations can also briefly block the UI dump, so retry. |
| Client shows the server as failed | `/usr/local/lib/cord/cordd` is older than this feature: run `sudo build/cordd install`, then re-run `make mcp-register`. |
| New tools don't appear | Start a new client session; servers load at session start. |

## Limits

- ICMP (`ping`, `traceroute`) isn't carried: sing-box can't send it through the phone's SOCKS proxy, so the Mac rejects it rather than answering it itself. Use `cordd bench` for the phone's real ping.
- IPv6 uses a private (ULA) address on the Mac, translated on the phone. IPv6-only sites work, but macOS prefers IPv4 for sites that have both.
- Speed depends on the phone's mobile signal, up to about 280 Mbit/s on a USB 2 phone.
- The data counter only sees traffic through Cord. The carrier's figure also includes the phone's own use, so set the allowance a little below your plan.
- Agents can only type ASCII through `adb` (no emoji, ₹ or Indic scripts yet).
- Screens that block capture (banking apps, PIN entry) are invisible to `screenshot` and `ui_tree`.
- Tested with a Realme RMX3241 (Android 13) and macOS on Apple Silicon.

## Roadmap

The goal is parity with a dedicated 5G modem or portable hotspot, using a spare phone on a cable.

| Phase | What | Status |
|---|---|---|
| 1. Real network link | `cordd bench`; IPv6 when the phone has it; ping rejected instead of answered locally; throughput checked against the phone's own speed | Done. Cord's overhead is within the noise: the mobile signal sets the speed, up to the USB 2 ceiling (~280 Mbit/s) |
| 2. Modem status | Network type, carrier, bands, signal, battery and temperature in the menu bar; data used per billing cycle (monthly or daily) with an allowance | Done |
| 3. Always-on safety | Warnings for mobile data off or no signal, roaming, heat, battery held at 100%, and the allowance; notifications for the urgent ones | Done. Doze needs no handling (the phone doesn't doze while charging); a charge limit can't be set over adb without root, so Cord warns instead |
| 4. Installer | `make setup`, `make doctor`, and a self-contained `make dist` binary for Macs without Go, Xcode or Homebrew | Done, except signing: the binary isn't Developer ID signed or notarised (needs a paid Apple Developer account), and there are no automatic updates |
| 5. Extras | Sharing the connection with other devices, SMS inbox, USSD balance codes, Linux | Dropped (below) |

Dropped, and why:

- **Sharing the connection (Wi-Fi hotspot from the Mac).** macOS Internet Sharing won't share from Cord's tunnel: it only shares from a network service in System Settings, and with an inactive placeholder source it never starts. Pointing its config at `utun99` got the sharing service running but was never proven end to end. Not worth a fragile hack.
- **USSD balance codes** (`*121#` and similar). Codes and reply formats differ by carrier and change, and replies arrive as a system pop-up that would have to be scraped off the screen. Cord's own data counter covers a phone used only as a modem; dial the code on the phone (or through Mirror) when you want the carrier's figure.
- **SMS inbox.** The main use, carrier usage alerts, is covered by Cord's allowance warnings, and reading SMS over adb would expose OTPs and personal messages.
- **Linux.** Cord is macOS-specific (utun, SystemConfiguration, launchd, the menu bar app); a port is a separate project.
