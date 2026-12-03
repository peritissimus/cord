package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestMacConfigChecks runs `sing-box check` on both generated configs.
func TestMacConfigChecks(t *testing.T) {
	sb, err := filepath.Abs("../vendor/sing-box-darwin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(sb); err != nil {
		t.Skip("sing-box not fetched (make deps)")
	}
	for _, v6 := range []bool{false, true} {
		conf, err := macConfigFor(v6)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(conf), tunAddr6); got != v6 {
			t.Errorf("ipv6=%v: TUN IPv6 address present = %v", v6, got)
		}
		if got := strings.Contains(string(conf), "ipv4_only"); got == v6 {
			t.Errorf("ipv6=%v: ipv4_only present = %v", v6, got)
		}
		p := filepath.Join(t.TempDir(), "mac.json")
		if err := os.WriteFile(p, conf, 0o644); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(sb, "check", "-c", p).CombinedOutput(); err != nil {
			t.Errorf("ipv6=%v: sing-box check: %v\n%s", v6, err, out)
		}
	}
}
