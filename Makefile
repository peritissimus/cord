SING_BOX_VERSION ?= 1.14.7
RELEASES := https://github.com/SagerNet/sing-box/releases/download/v$(SING_BOX_VERSION)
APP := build/Cord.app

.PHONY: all deps daemon app icon install uninstall status logs clean mcp-register mcp-unregister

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
	cd daemon && go build -o ../build/cordd .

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

## clean: remove build output (keeps downloaded sing-box in vendor/)
clean:
	rm -r build app/.build
