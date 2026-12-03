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

func TestParsePrimary(t *testing.T) {
	out := "<dictionary> {\n  PrimaryInterface : en0\n  PrimaryService : 9F19\n  Router : 192.168.1.1\n}\n"
	if got := parsePrimary(out); got != "en0" {
		t.Fatalf("got %q", got)
	}
	if got := parsePrimary("<dictionary> {\n  PrimaryInterface : utun99\n}\n"); got != "" {
		t.Fatalf("tunnel counted as own network: %q", got)
	}
	if got := parsePrimary("  No such key\n"); got != "" {
		t.Fatalf("got %q", got)
	}
}

func TestParsePortName(t *testing.T) {
	out := "\nHardware Port: Thunderbolt Bridge\nDevice: bridge0\nEthernet Address: x\n\nHardware Port: Wi-Fi\nDevice: en0\nEthernet Address: y\n"
	if got := parsePortName(out, "en0"); got != "Wi-Fi" {
		t.Fatalf("got %q", got)
	}
	if got := parsePortName(out, "en7"); got != "" {
		t.Fatalf("got %q", got)
	}
}
