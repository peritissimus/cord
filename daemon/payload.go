package main

import "io/fs"

// payload is what the prebuilt installer carries inside this binary (see
// payload_dist.go and `make dist`): Cord.app, sing-box for the Mac and the
// phone, and scrcpy with its adb. It is nil in a source build, where install
// reads the repo's build/ and vendor/ instead.
var payload fs.FS

// version is set by the Makefile (-ldflags -X main.version=…).
var version = "dev"
