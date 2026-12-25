// cordd: the Cord daemon. Plug-in-and-it-works USB tethering from an Android
// phone whose firmware only offers RNDIS (which macOS cannot use).
//
// Path: Mac apps -> utun (sing-box TUN, on the Mac) -> SOCKS over `adb forward`
// -> sing-box proxy on the phone (run via adb shell, no app/root) -> mobile data.
//
// Subcommands:
//
//	daemon     run the supervisor (root, started by launchd)
//	status     print the daemon's status as JSON
//	phones     list phones and their keys; phones default KEY picks the default
//	bench      measure the USB link, throughput, latency, UDP, IPv6 and ping
//	mcp        MCP server (stdio) for operating the phone; runs as the user
//	mcp-register  add cord to Claude Code and/or Codex (-claude, -codex, -remove)
//	install    install daemon, Cord.app and launchd jobs (run with sudo)
//	uninstall  remove them (run with sudo)
//	version    print the version
package main

import (
	"fmt"
	"os"
)

const (
	label    = "local.cord.daemon"
	appLabel = "local.cord.app"
	appName  = "Cord.app"

	libDir = "/usr/local/lib/cord" // root-owned binaries
	varDir = "/usr/local/var/cord" // runtime config + logs

	statusAddr = "127.0.0.1:9091" // daemon status/control API
	clashAddr  = "127.0.0.1:9090" // sing-box stats API + dashboard
	socksPort  = 1080
	tunName    = "utun99"
	tunAddr    = "172.19.0.1"
	tunAddr6   = "fdfe:dcba:9876::1" // ULA; added only when the phone has IPv6
	tunPrefix6 = 126
	dnsAddr    = "172.19.0.2" // any address routed into the TUN; sing-box hijacks DNS
	serviceID  = "cord"       // SystemConfiguration dynamic-store service id
	phoneDir   = "/data/local/tmp"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "daemon":
		err = runDaemon(os.Args[2:])
	case "status":
		err = printStatus()
	case "phones":
		err = runPhones(os.Args[2:])
	case "bench":
		err = runBench(os.Args[2:])
	case "js-worker":
		err = runJSWorker(os.Stdin, os.Stdout)
	case "session-host":
		if len(os.Args) != 3 {
			usage()
		}
		err = runHost(os.Args[2])
	case "mcp":
		err = runMCP()
	case "mcp-register":
		err = mcpRegister(os.Args[2:])
	case "install":
		err = install()
	case "uninstall":
		err = uninstall()
	case "version", "-v", "--version":
		fmt.Println("cordd", version)
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "cordd:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: cordd daemon|status|phones|bench|mcp|mcp-register|install|uninstall|version")
	os.Exit(2)
}
