package main

import (
	"fmt"
	"io"
	"net"
	"os/exec"
	"strings"
	"time"
)

// publishService registers the TUN with SystemConfiguration as a network
// service with IPv4 + DNS, like VPN clients do. Without it, macOS has no DNS
// resolver (and treats itself as offline) whenever Wi-Fi is off.
func publishService() error {
	script := fmt.Sprintf(`d.init
d.add Addresses * %[1]s
d.add DestAddresses * %[1]s
d.add Router %[1]s
d.add InterfaceName %[2]s
set State:/Network/Service/%[3]s/IPv4
d.init
d.add ServerAddresses * %[4]s
d.add SupplementalMatchDomains * ""
set State:/Network/Service/%[3]s/DNS
`, tunAddr, tunName, serviceID, dnsAddr)
	if err := scutil(script); err != nil {
		return err
	}
	flushDNS()
	return nil
}

func unpublishService() {
	_ = scutil(fmt.Sprintf("remove State:/Network/Service/%[1]s/IPv4\nremove State:/Network/Service/%[1]s/DNS\n", serviceID))
	flushDNS()
}

func scutil(script string) error {
	c := exec.Command("/usr/sbin/scutil")
	c.Stdin = strings.NewReader(script)
	out, err := c.CombinedOutput()
	if err != nil {
		return fmt.Errorf("scutil: %v: %s", err, out)
	}
	return nil
}

func flushDNS() {
	_ = exec.Command("/usr/bin/dscacheutil", "-flushcache").Run()
	_ = exec.Command("/usr/bin/killall", "-HUP", "mDNSResponder").Run()
}

func waitInterface(name string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := net.InterfaceByName(name); err == nil {
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("interface %s did not appear", name)
}

// socksAlive does a SOCKS5 greeting through the adb forward. A bare TCP
// connect is not enough: adb accepts locally even when the phone side is dead.
func socksAlive() bool {
	c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", socksPort), 3*time.Second)
	if err != nil {
		return false
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := c.Write([]byte{5, 1, 0}); err != nil {
		return false
	}
	buf := make([]byte, 2)
	if _, err := io.ReadFull(c, buf); err != nil {
		return false
	}
	return buf[0] == 5 && buf[1] == 0
}
