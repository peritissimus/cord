// usbtether: plug-in-and-it-works USB tethering from an Android phone whose
// firmware only offers RNDIS (which macOS cannot use).
//
// Path: Mac apps -> utun (sing-box TUN, on the Mac) -> SOCKS over `adb forward`
// -> sing-box proxy on the phone (run via adb shell, no app/root) -> mobile data.
//
// Subcommands:
//
//	daemon     run the supervisor (root, started by launchd)
//	menubar    run the menu bar indicator (user, started by launchd)
//	status     print the daemon's status as JSON
//	install    install binaries + launchd jobs (run with sudo)
//	uninstall  remove launchd jobs + binaries (run with sudo)
package main

import (
	"fmt"
	"os"
)

const (
	label        = "local.usbtether"
	menubarLabel = "local.usbtether.menubar"

	libDir = "/usr/local/lib/usbtether" // root-owned binaries
	varDir = "/usr/local/var/usbtether" // runtime config + logs

	statusAddr = "127.0.0.1:9091" // daemon status/control API
	clashAddr  = "127.0.0.1:9090" // sing-box stats API + dashboard
	socksPort  = 1080
	tunName    = "utun99"
	tunAddr    = "172.19.0.1"
	dnsAddr    = "172.19.0.2" // any address routed into the TUN; sing-box hijacks DNS
	serviceID  = "usbtether"  // SystemConfiguration dynamic-store service id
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
	case "menubar":
		runMenubar()
	case "status":
		err = printStatus()
	case "install":
		err = install()
	case "uninstall":
		err = uninstall()
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "usbtether:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: usbtether daemon|menubar|status|install|uninstall")
	os.Exit(2)
}
