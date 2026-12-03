SING_BOX_VERSION ?= 1.14.7
RELEASES := https://github.com/SagerNet/sing-box/releases/download/v$(SING_BOX_VERSION)
SCRCPY_VERSION ?= 5.0.1
SCRCPY := https://github.com/Genymobile/scrcpy/releases/download/v$(SCRCPY_VERSION)
APP := build/Cord.app
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)
DIST := dist/cord-$(VERSION)-macos-arm64

.PHONY: all deps daemon app icon install uninstall status logs clean mcp-register mcp-unregister setup doctor dist

## setup: install everything a fresh Mac needs to build Cord (Xcode CLT, Homebrew packages)
setup:
	@scripts/setup.sh

## doctor: check this Mac, the install and the phone, and say how to fix what's missing
doctor:
	@scripts/doctor.sh build

all: deps daemon app

## deps: sing-box for the Mac (darwin-arm64) and for the phone (android-arm64)
deps: vendor/sing-box-darwin vendor/sing-box-android

vendor/sing-box-darwin:
	@mkdir -p vendor build/dl
	curl -fsSL -o build/dl/mac.tar.gz $(RELEASES)/sing-box-$(SING_BOX_VERSION)-darwin-arm64.tar.gz
	tar -xzf build/dl/mac.tar.gz -C build/dl
	mv build/dl/sing-box-$(SING_BOX_VERSION)-darwin-arm64/sing-box $@
	xattr -d com.apple.quarantine $@ 2>/dev/null || true

vendor/sing-box-android:
	@mkdir -p vendor build/dl
	curl -fsSL -o build/dl/android.tar.gz $(RELEASES)/sing-box-$(SING_BOX_VERSION)-android-arm64.tar.gz
	tar -xzf build/dl/android.tar.gz -C build/dl
	mv build/dl/sing-box-$(SING_BOX_VERSION)-android-arm64/sing-box $@

## daemon: the root launchd service (Go)
daemon:
	@mkdir -p build
	cd daemon && go build -ldflags '$(LDFLAGS)' -o ../build/cordd .

## icon: icon/cord.svg -> build/AppIcon.icns (needs rsvg-convert: brew install librsvg)
icon: build/AppIcon.icns

build/AppIcon.icns: icon/cord.svg
	@mkdir -p build/AppIcon.iconset
	@for s in 16 32 128 256 512; do \
	  rsvg-convert -w $$s -h $$s icon/cord.svg -o build/AppIcon.iconset/icon_$${s}x$${s}.png; \
	  rsvg-convert -w $$((s*2)) -h $$((s*2)) icon/cord.svg -o build/AppIcon.iconset/icon_$${s}x$${s}@2x.png; \
	done
	iconutil -c icns build/AppIcon.iconset -o $@

## app: the SwiftUI menu bar app bundle
app: icon
	cd app && swift build -c release
	@mkdir -p $(APP)/Contents/MacOS $(APP)/Contents/Resources
	cp app/.build/release/Cord $(APP)/Contents/MacOS/Cord
	cp app/Info.plist $(APP)/Contents/Info.plist
	cp build/AppIcon.icns $(APP)/Contents/Resources/AppIcon.icns
	codesign --force --sign - $(APP)

## install: daemon + Cord.app + launchd jobs (asks for sudo)
install: all
	sudo build/cordd install

## mcp-register: add Cord's phone-control MCP server to Claude Code and Codex (no sudo)
mcp-register:
	build/cordd mcp-register

mcp-unregister:
	build/cordd mcp-register -remove

uninstall: daemon
	sudo build/cordd uninstall

status:
	@build/cordd status

logs:
	tail -f /usr/local/var/cord/daemon.log

## dist: one self-contained installer binary for other Macs (no Go, Xcode or Homebrew
## needed there): cordd with Cord.app, sing-box (Mac + phone) and scrcpy + adb inside.
## Release assets: dist/cord-macos-arm64.tar.gz and its .sha256.
## On the other Mac: sudo ./cord install
dist: deps app vendor/scrcpy.tar.gz
	rm -rf daemon/payload && mkdir -p daemon/payload dist
	ditto -c -k --keepParent $(APP) daemon/payload/Cord.app.zip
	gzip -9 -c vendor/sing-box-darwin > daemon/payload/sing-box.gz
	gzip -9 -c vendor/sing-box-android > daemon/payload/sing-box-android.gz
	cp vendor/scrcpy.tar.gz daemon/payload/scrcpy.tar.gz
	cd daemon && go build -tags dist -ldflags '$(LDFLAGS)' -o ../dist/cord .
	rm -rf daemon/payload
	codesign --force --sign - dist/cord
	tar -czf $(DIST).tar.gz -C dist cord
	cd dist && shasum -a 256 $(notdir $(DIST)).tar.gz > $(notdir $(DIST)).tar.gz.sha256
	cp $(DIST).tar.gz dist/cord-macos-arm64.tar.gz
	cd dist && shasum -a 256 cord-macos-arm64.tar.gz > cord-macos-arm64.tar.gz.sha256
	@ls -lh dist/cord $(DIST).tar.gz

## scrcpy for the installer: official macOS release (scrcpy, scrcpy-server, adb), checksum-verified
vendor/scrcpy.tar.gz:
	@mkdir -p vendor build/dl
	curl -fsSL -o build/dl/scrcpy.tar.gz $(SCRCPY)/scrcpy-macos-aarch64-v$(SCRCPY_VERSION).tar.gz
	curl -fsSL -o build/dl/scrcpy.sums $(SCRCPY)/SHA256SUMS.txt
	cd build/dl && grep ' scrcpy-macos-aarch64-v$(SCRCPY_VERSION).tar.gz$$' scrcpy.sums | sed 's/ [^ ]*$$/ scrcpy.tar.gz/' | shasum -a 256 -c -
	mv build/dl/scrcpy.tar.gz $@

## clean: remove build output (keeps downloaded sing-box/scrcpy in vendor/)
clean:
	rm -rf build app/.build dist daemon/payload
