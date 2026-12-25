#!/bin/bash
# Checks everything Cord needs on this Mac, and says how to fix what's missing.
# Usage: scripts/doctor.sh [build]   ("build" also checks the source-build tools)
set -u
fail=0
ok()   { printf '  \033[32m✓\033[0m %-22s %s\n' "$1" "$2"; }
bad()  { printf '  \033[31m✗\033[0m %-22s %s\n' "$1" "$2"; fail=1; }
warn() { printf '  \033[33m!\033[0m %-22s %s\n' "$1" "$2"; }
have() { command -v "$1" >/dev/null 2>&1; }
brewbin() { have "$1" || [ -x "/opt/homebrew/bin/$1" ]; }

echo "Mac"
[ "$(uname -m)" = arm64 ] && ok "Apple Silicon" "arm64" || bad "Apple Silicon" "Cord is built for arm64 Macs only"
mac=$(sw_vers -productVersion)
[ "${mac%%.*}" -ge 14 ] && ok "macOS 14+" "$mac" || bad "macOS 14+" "this Mac runs $mac"

if [ "${1:-}" = build ]; then
  echo "Build tools (make install)"
  dev=$(xcode-select -p 2>/dev/null || true)
  case "$dev" in
    *.app/Contents/Developer)
      v=$(swift --version 2>/dev/null | sed -n 's/.*Swift version \([0-9.]*\).*/\1/p' | head -1)
      [ "${v%%.*}" -ge 6 ] 2>/dev/null && ok "Xcode (Swift 6)" "$v, $dev" || bad "Xcode (Swift 6)" "found Swift ${v:-none}: update Xcode"
      xcodebuild -license check >/dev/null 2>&1 || bad "Xcode licence" "run: sudo xcodebuild -license accept" ;;
    "") bad "Xcode" "install Xcode from the App Store, then: sudo xcode-select -s /Applications/Xcode.app" ;;
    *)  if [ -d /Applications/Xcode.app ]; then
          bad "Xcode" "Command Line Tools selected; run: sudo xcode-select -s /Applications/Xcode.app"
        else
          bad "Xcode" "the Command Line Tools alone can't build the app (SwiftUI macros need Xcode): install Xcode from the App Store"
        fi ;;
  esac
  have brew && ok "Homebrew" "$(brew --version | head -1)" \
    || bad "Homebrew" 'run: /bin/bash -c "$(curl -fsSL https://raw.githubusercontent.com/Homebrew/install/HEAD/install.sh)"'
  if have go; then
    gv=$(go env GOVERSION 2>/dev/null)
    ok "Go" "$gv (Go fetches the 1.26 toolchain go.mod asks for)"
  else
    bad "Go" "run: brew install go"
  fi
  brewbin rsvg-convert && ok "rsvg-convert" "app icon" || bad "rsvg-convert" "run: brew install librsvg"
  have curl && ok "curl" "downloads sing-box" || bad "curl" "missing from macOS?"
fi

echo "Runtime"
if brewbin adb; then ok "adb" "$(command -v adb || echo /opt/homebrew/bin/adb)"
elif [ -x /usr/local/lib/cord/scrcpy/adb ]; then ok "adb" "bundled: /usr/local/lib/cord/scrcpy/adb"
else bad "adb" "run: brew install --cask android-platform-tools (the prebuilt installer bundles it)"; fi
if brewbin scrcpy; then ok "scrcpy (Mirror)" "$(command -v scrcpy || echo /opt/homebrew/bin/scrcpy)"
elif [ -x /usr/local/lib/cord/scrcpy/scrcpy ]; then ok "scrcpy (Mirror)" "bundled"
else warn "scrcpy (Mirror)" "optional: brew install scrcpy"; fi

echo "Installed"
if [ -x /usr/local/lib/cord/cordd ]; then
  ok "cordd" "$(/usr/local/lib/cord/cordd version 2>/dev/null || echo 'older build, no version')"
  launchctl print system/local.cord.daemon >/dev/null 2>&1 && ok "daemon" "loaded in launchd" || bad "daemon" "not loaded: re-run the install"
  [ -d /Applications/Cord.app ] && ok "Cord.app" "/Applications" || bad "Cord.app" "missing: re-run the install"
  pgrep -qx Cord && ok "menu bar app" "running" || warn "menu bar app" "not running: open /Applications/Cord.app"
else
  warn "cordd" "not installed yet (make install, or sudo ./cord install)"
fi

echo "Phone"
adb=$(command -v adb || { [ -x /opt/homebrew/bin/adb ] && echo /opt/homebrew/bin/adb; } || echo /usr/local/lib/cord/scrcpy/adb)
if [ -x "$adb" ]; then
  state=$("$adb" devices 2>/dev/null | awk 'NR>1 && $2 {if ($2=="device") n++; else if (!s) s=$2} END {print n ? "device" : s}')
  case "$state" in
    device) ok "phone" "connected and authorised" ;;
    unauthorized) bad "phone" "unlock it and accept \"Allow USB debugging\"" ;;
    "") warn "phone" "none on adb: plug in, USB debugging on, USB mode File transfer" ;;
    *) warn "phone" "$state" ;;
  esac
fi
exit $fail
