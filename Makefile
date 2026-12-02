SING_BOX_VERSION ?= 1.14.7
RELEASES := https://github.com/SagerNet/sing-box/releases/download/v$(SING_BOX_VERSION)

.PHONY: all deps build install uninstall status logs clean

all: deps build

## deps: download sing-box for the Mac (darwin-arm64) and the phone (android-arm64)
deps: bin/sing-box assets/sing-box-android

bin/sing-box:
	@mkdir -p bin dist
	curl -fsSL -o dist/mac.tar.gz $(RELEASES)/sing-box-$(SING_BOX_VERSION)-darwin-arm64.tar.gz
	tar -xzf dist/mac.tar.gz -C dist
	mv dist/sing-box-$(SING_BOX_VERSION)-darwin-arm64/sing-box $@
	xattr -d com.apple.quarantine $@ 2>/dev/null || true

assets/sing-box-android:
	@mkdir -p assets dist
	curl -fsSL -o dist/android.tar.gz $(RELEASES)/sing-box-$(SING_BOX_VERSION)-android-arm64.tar.gz
	tar -xzf dist/android.tar.gz -C dist
	mv dist/sing-box-$(SING_BOX_VERSION)-android-arm64/sing-box $@

## build: compile the usbtether binary
build:
	go build -o bin/usbtether .

## install: install binaries + launchd daemon and menu bar agent (asks for sudo)
install: all
	sudo bin/usbtether install

uninstall:
	sudo bin/usbtether uninstall

status:
	@bin/usbtether status

logs:
	tail -f /usr/local/var/usbtether/daemon.log

clean:
	rm -rf bin assets dist
