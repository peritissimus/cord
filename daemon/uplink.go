package main

// Network preference. With "prefer Wi-Fi" on (the default), Cord stands by
// while the Mac has another network with working internet (Wi-Fi, Ethernet)
// and routes through the phone only when that network is missing or broken.
//
// The other network is the one macOS ranks as primary. While Cord's tunnel
// is up it stays primary (Cord's service has no rank), so it can be watched
// in both states. It counts as working when Apple's captive-portal check
// succeeds over that interface, so a Wi-Fi portal not yet signed in to also
// sends traffic to the phone.

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type Prefs struct {
	PreferWifi bool `json:"prefer_wifi"`
}

var prefsFile = filepath.Join(varDir, "prefs.json")

func loadPrefs() Prefs {
	p := Prefs{PreferWifi: true}
	if b, err := os.ReadFile(prefsFile); err == nil {
		_ = json.Unmarshal(b, &p)
	}
	return p
}

func (p Prefs) save() error {
	b, _ := json.MarshalIndent(p, "", "  ")
	tmp := prefsFile + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, prefsFile)
}

// Uplink is the Mac's own network as last seen.
type Uplink struct {
	Interface string `json:"interface,omitempty"` // e.g. en0
	Name      string `json:"name,omitempty"`      // e.g. Wi-Fi
	Online    bool   `json:"online"`              // internet works through it (debounced)
}

const (
	probeURL       = "http://captive.apple.com/hotspot-detect.html"
	probeOnline    = 30 * time.Second // re-check a network that works
	probeOffline   = 10 * time.Second // re-check one that doesn't
	probeConfirm   = 4 * time.Second  // after a result that disagrees
	uplinkFlipsAt  = 2                // consecutive results needed to change Online
	primaryCheckAt = 2 * time.Second
)

type uplinkMonitor struct {
	mu      sync.Mutex
	up      Uplink
	streak  int  // consecutive probe results that disagree with up.Online
	checked bool // a probe has finished on the current interface
	active  func() bool
	change  func()
}

// run watches the primary interface every couple of seconds and probes it
// for internet while active() (a phone is attached). change is called when
// Online flips, so the supervisor reacts at once.
func (m *uplinkMonitor) run(ctx context.Context) {
	var lastProbe time.Time
	t := time.NewTicker(primaryCheckAt)
	defer t.Stop()
	for {
		ifname := primaryInterface()
		m.mu.Lock()
		if ifname != m.up.Interface {
			wasOnline := m.up.Online
			m.up = Uplink{Interface: ifname, Name: serviceName(ifname)}
			m.streak, m.checked = 0, false
			lastProbe = time.Time{}
			m.mu.Unlock()
			if wasOnline {
				m.change() // the network went away or changed: don't wait
			}
		} else {
			m.mu.Unlock()
		}

		m.mu.Lock()
		every := probeOffline
		switch {
		case m.streak > 0:
			every = probeConfirm // a result disagreed: confirm it quickly
		case m.up.Online:
			every = probeOnline
		}
		// The first check of a network runs at once, so the supervisor knows
		// which way to route before it starts the tunnel.
		due := ifname != "" && (!m.checked || (m.active() && time.Since(lastProbe) >= every))
		m.mu.Unlock()
		if due {
			lastProbe = time.Now()
			ok := probe(ctx, ifname)
			m.mu.Lock()
			flipped := false
			if m.up.Interface == ifname && !m.checked {
				m.checked, m.up.Online, flipped = true, ok, ok
			} else if m.up.Interface == ifname {
				if ok == m.up.Online {
					m.streak = 0
				} else if m.streak++; m.streak >= uplinkFlipsAt {
					m.up.Online, m.streak, flipped = ok, 0, true
				}
			}
			m.mu.Unlock()
			if flipped {
				m.change()
			}
		}

		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (m *uplinkMonitor) get() Uplink {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.up
}

// pending: there is a network whose first check has not finished yet.
func (m *uplinkMonitor) pending() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.up.Interface != "" && !m.checked
}

// primaryInterface is the interface macOS routes through by default, other
// than Cord's own tunnel; empty if there is none.
func primaryInterface() string {
	c := exec.Command("/usr/sbin/scutil")
	c.Stdin = strings.NewReader("show State:/Network/Global/IPv4\n")
	out, err := c.Output()
	if err != nil {
		return ""
	}
	return parsePrimary(string(out))
}

func parsePrimary(scutilOut string) string {
	for _, l := range strings.Split(scutilOut, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(l), " : ")
		if ok && k == "PrimaryInterface" && v != tunName {
			return v
		}
	}
	return ""
}

// serviceName maps a device (en0) to its hardware port name (Wi-Fi).
func serviceName(ifname string) string {
	if ifname == "" {
		return ""
	}
	out, err := exec.Command("/usr/sbin/networksetup", "-listallhardwareports").Output()
	if err == nil {
		if n := parsePortName(string(out), ifname); n != "" {
			return n
		}
	}
	return ifname
}

func parsePortName(out, ifname string) string {
	var port string
	for _, l := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(l, "Hardware Port: "); ok {
			port = v
		} else if v, ok := strings.CutPrefix(l, "Device: "); ok && v == ifname {
			return port
		}
	}
	return ""
}

// probe fetches Apple's captive-portal page with every socket (DNS included)
// bound to ifname, so the answer is about that network even while Cord's
// tunnel holds the default route.
func probe(ctx context.Context, ifname string) bool {
	ifi, err := net.InterfaceByName(ifname)
	if err != nil {
		return false
	}
	dialer := &net.Dialer{Timeout: 4 * time.Second, Control: bindIf(ifi.Index)}
	resolver := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return dialer.DialContext(ctx, "udp4", "1.1.1.1:53")
	}}
	dialer.Resolver = resolver
	c := http.Client{
		Timeout: 6 * time.Second,
		Transport: &http.Transport{
			Proxy: nil,
			DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
				return dialer.DialContext(ctx, "tcp4", addr)
			},
			DisableKeepAlives: true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, _ := http.NewRequestWithContext(ctx, "GET", probeURL, nil)
	resp, err := c.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return resp.StatusCode == 200 && strings.Contains(string(body), "Success")
}
