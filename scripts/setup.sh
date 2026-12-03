#!/bin/bash
# Installs everything a fresh Mac needs to build and run Cord from source:
# Command Line Tools, Homebrew packages (go, librsvg, scrcpy, adb) and Xcode.
# (Homebrew and Xcode themselves are installed by you; this says how.)
# Safe to re-run: Homebrew skips what is already installed.
set -euo pipefail

if ! xcode-select -p >/dev/null 2>&1; then
  echo "Installing the Xcode Command Line Tools (a macOS dialog opens)."
  xcode-select --install || true
  echo "When it finishes, run: make setup"
  exit 1
fi

if ! command -v brew >/dev/null 2>&1; then
  if [ -x /opt/homebrew/bin/brew ]; then
    eval "$(/opt/homebrew/bin/brew shellenv)"
  else
    echo "Homebrew is not installed. Install it with:"
    echo '  /bin/bash -c "$(curl -fsSL https://raw.githubusercontent.com/Homebrew/install/HEAD/install.sh)"'
    echo "then open a new terminal and run: make setup"
    exit 1
  fi
fi

brew install go librsvg scrcpy
brew install --cask android-platform-tools

# The app needs full Xcode: the Command Line Tools lack SwiftUI's macro plugins.
case "$(xcode-select -p)" in
  *.app/Contents/Developer) ;;
  *)
    if [ -d /Applications/Xcode.app ]; then
      echo "Switching the developer directory to Xcode (asks for your password)."
      sudo xcode-select -s /Applications/Xcode.app
    else
      echo "Install Xcode from the App Store (open 'macappstore://apps.apple.com/app/id497799835'),"
      echo "open it once, then run: make setup"
      exit 1
    fi ;;
esac
xcodebuild -license check >/dev/null 2>&1 || sudo xcodebuild -license accept
echo
exec "$(dirname "$0")/doctor.sh" build
