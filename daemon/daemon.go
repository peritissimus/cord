package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"
)

//go:embed configs/phone.json
var phoneConfig []byte

//go:embed configs/mac.json
var macConfig []byte

// Status is what the daemon reports on /status (and what the menu bar shows).
type Status struct {
	State       string      `json:"state"` // waiting, unauthorized, tethering_mode, starting, connected, standby, paused, capped, error
	Message     string      `json:"message"`
	Device      string      `json:"device,omitempty"`
	Serial      string      `json:"serial,omitempty"` // of the phone used for internet
	Since       time.Time   `json:"since"`
	UpTotal     int64       `json:"up_total"`
	DownTotal   int64       `json:"down_total"`
	UpRate      int64       `json:"up_rate"`   // bytes/s
	DownRate    int64       `json:"down_rate"` // bytes/s
	Connections int         `json:"connections"`
	IPv6        bool        `json:"ipv6"` // phone has IPv6 and it is routed through Cord
	Phone       *PhoneInfo  `json:"phone,omitempty"`
	Usage       *Usage      `json:"usage,omitempty"`
	Warnings    []Warning   `json:"warnings,omitempty"`
	Uplink      *Uplink     `json:"uplink,omitempty"` // the Mac's own network
	PreferWifi  bool        `json:"prefer_wifi"`
	Link        *LinkHealth `json:"link,omitempty"` // data path through the phone, while connected
}

type session struct {
	serial   string
	phoneCmd *exec.Cmd
	macCmd   *exec.Cmd
	dead     chan struct{}
	deadOnce sync.Once
	why      string
	macDone  chan struct{}
}

func (s *session) markDead(why string) {
	s.deadOnce.Do(func() { s.why = why; close(s.dead) })
}

type daemon struct {
	adb     *ADB
	singBox string
	phoneSB string

	mu     sync.Mutex
	st     Status
	paused bool

	sess       *session
	restartReq bool
	retryAfter time.Time
	lastHealth time.Time
	healthFail int
	lastStats  time.Time
	kick       chan struct{}

	usage      Usage // guarded by mu
	usageDirty bool
	usageSaved time.Time
	lastPoll   time.Time
	polling    bool
	fullSince  *time.Time

	prefs  Prefs  // guarded by mu
	last   string // serial of the phone used last, guarded by mu
	uplink *uplinkMonitor
	link   linkHealth
}

func runDaemon(args []string) error {
	fs := flag.NewFlagSet("daemon", flag.ExitOnError)
	username := fs.String("user", os.Getenv("SUDO_USER"), "desktop user whose adb keys to use")
	lib := fs.String("lib", libDir, "directory with sing-box binaries")
	_ = fs.Parse(args)

	if os.Geteuid() != 0 {
		return errors.New("daemon must run as root (it creates the TUN interface)")
	}
	if err := os.MkdirAll(varDir, 0o755); err != nil {
		return err
	}
	a, err := newADB(*username)
	if err != nil {
		return err
	}
	d := &daemon{
		adb:     a,
		singBox: filepath.Join(*lib, "sing-box"),
		phoneSB: filepath.Join(*lib, "sing-box-android"),
		kick:    make(chan struct{}, 1),
		usage:   loadUsage(time.Now()),
		prefs:   loadPrefs(),
	}
	d.uplink = &uplinkMonitor{active: d.phoneAttached, change: d.poke}
	d.set("waiting", "Waiting for phone", "")

	// Clean up anything a previous crashed run left behind.
	unpublishService()
	_ = exec.Command("/usr/bin/pkill", "-f", filepath.Join(*lib, "sing-box")+" run").Run()

	go d.serveAPI()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	go d.uplink.run(ctx)

	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		d.step(ctx)
		select {
		case <-ctx.Done():
			d.teardown(context.Background())
			d.saveUsage(true)
			log.Print("stopped")
			return nil
		case <-tick.C:
		case <-d.kick:
		}
	}
}

func (d *daemon) set(state, msg, dev string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.st.State != state || d.st.Message != msg {
		log.Printf("%s: %s", state, msg)
		d.st.Since = time.Now()
	}
	d.st.State, d.st.Message, d.st.Device = state, msg, dev
	if state != "connected" {
		d.st.UpRate, d.st.DownRate, d.st.Connections = 0, 0, 0
		d.st.IPv6 = false
	}
	if state != "connected" && state != "standby" {
		d.st.Phone = nil
		d.fullSince = nil
	}
}

// phoneAttached reports whether a usable phone is plugged in, i.e. whether
// it is worth checking the Mac's own network.
func (d *daemon) phoneAttached() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch d.st.State {
	case "connected", "standby", "starting", "error":
		return true
	}
	return false
}

// useOwnNetwork: the Mac's own network works and the user prefers it.
func (d *daemon) useOwnNetwork() (bool, Uplink) {
	u := d.uplink.get()
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.prefs.PreferWifi && u.Online, u
}

func (d *daemon) prefersWifi() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.prefs.PreferWifi
}

func (d *daemon) standby(serial, name string, u Uplink) {
	d.set("standby", "Using "+u.Name+", phone on standby", name)
	if time.Since(d.lastPoll) >= phonePollEvery {
		d.lastPoll = time.Now()
		d.pollPhoneAsync(serial)
	}
}

func (d *daemon) poke() {
	select {
	case d.kick <- struct{}{}:
	default:
	}
}

func (d *daemon) step(ctx context.Context) {
	d.mu.Lock()
	paused, restart := d.paused, d.restartReq
	d.restartReq = false
	d.mu.Unlock()
	if restart {
		if s := d.sess; s != nil {
			s.markDead("restart requested")
		}
		d.retryAfter = time.Time{}
	}
	if paused {
		if d.sess != nil {
			d.teardown(ctx)
		}
		d.set("paused", "Paused, using normal networking", "")
		return
	}
	if end, capped := d.checkCap(time.Now()); capped {
		if d.sess != nil {
			d.teardown(ctx)
		}
		d.set("capped", "Data plan used up; phone data is off until "+end.Format("2 Jan 15:04"), "")
		return
	}

	devs, err := d.adb.devices(ctx)
	if err != nil {
		d.set("error", "adb not responding: "+err.Error(), "")
		return
	}
	own, uplink := d.useOwnNetwork()
	chosen, err := d.adb.defaultSerial()
	if err != nil {
		if d.sess != nil {
			d.teardown(ctx)
		}
		d.set("error", err.Error(), "")
		return
	}
	if s := d.sess; s != nil && chosen != "" && s.serial != chosen {
		d.teardown(ctx) // the default changed
	}

	if s := d.sess; s != nil {
		present := false
		for _, dv := range devs {
			if dv.Serial == s.serial && dv.State == "device" {
				present = true
			}
		}
		if !present {
			d.teardown(ctx)
			d.set("waiting", "Phone unplugged", "")
			return
		}
		select {
		case <-s.dead:
			// On unplug the proxy usually dies a moment before adb notices the
			// device is gone; give it a beat so we report the real cause.
			time.Sleep(1500 * time.Millisecond)
			unplugged := true
			if again, err := d.adb.devices(ctx); err == nil {
				for _, dv := range again {
					if dv.Serial == s.serial && dv.State == "device" {
						unplugged = false
					}
				}
			}
			d.teardown(ctx)
			if unplugged {
				d.set("waiting", "Phone unplugged", "")
				return
			}
			d.set("error", "Connection dropped ("+s.why+"), retrying", "")
			d.retryAfter = time.Now().Add(3 * time.Second)
			return
		default:
		}
		if own {
			d.mu.Lock()
			name := d.st.Device
			d.mu.Unlock()
			d.teardown(ctx)
			d.standby(s.serial, name, uplink)
			return
		}
		if time.Since(d.lastHealth) > 10*time.Second {
			d.lastHealth = time.Now()
			if socksAlive() {
				d.healthFail = 0
			} else if d.healthFail++; d.healthFail >= 3 {
				s.markDead("phone proxy not answering")
				return
			}
		}
		d.updateStats()
		d.saveUsage(false)
		d.mu.Lock()
		down := d.st.DownTotal
		d.mu.Unlock()
		serial := s.serial
		d.link.tick(time.Now(), down, probeViaPhone, func(stage int) string { return recoverData(d.adb, serial, stage) })
		if time.Since(d.lastPoll) >= phonePollEvery {
			d.lastPoll = time.Now()
			d.pollPhoneAsync(s.serial)
		}
		return
	}

	if time.Now().Before(d.retryAfter) {
		return
	}
	d.mu.Lock()
	ready, unauthorized := tetherPhone(devs, chosen, d.last)
	if ready != nil {
		d.last = ready.Serial
	}
	d.mu.Unlock()
	switch {
	case ready != nil:
		name := ready.Model
		if name == "" {
			name = ready.Serial
		}
		if own {
			d.standby(ready.Serial, name, uplink)
			return
		}
		if d.prefersWifi() && d.uplink.pending() {
			d.set("starting", "Checking "+uplink.Name, name)
			return
		}
		d.set("starting", "Connecting to "+name, name)
		if err := d.start(ctx, *ready); err != nil {
			d.teardown(ctx)
			d.set("error", err.Error(), name)
			d.retryAfter = time.Now().Add(5 * time.Second)
			return
		}
		d.set("connected", "Internet via "+name, name)
	case unauthorized:
		d.set("unauthorized", "Tap “Allow USB debugging” on the phone", "")
	case rndisPhonePresent(ctx):
		d.set("tethering_mode", "Phone is in USB tethering mode; set USB to File transfer", "")
	case chosen != "" && len(devs) > 0:
		d.set("waiting", "Waiting for the default phone, "+d.adb.label(chosen)+", on a USB cable", "")
	case len(devs) > 0:
		d.set("waiting", "Connect the phone with a USB cable", "")
	default:
		d.set("waiting", "Waiting for phone", "")
	}
}

func (d *daemon) start(ctx context.Context, dev device) error {
	s := &session{serial: dev.Serial, dead: make(chan struct{}), macDone: make(chan struct{})}
	d.sess = s

	if err := d.ensurePhoneBinary(ctx, dev.Serial); err != nil {
		return err
	}
	if err := d.adb.writeFile(ctx, dev.Serial, phoneDir+"/phone.json", bytes.NewReader(phoneConfig)); err != nil {
		return err
	}
	_, _ = d.adb.shell(ctx, dev.Serial, "pkill -f 'sing-box ru[n]'; true")

	// Phone-side proxy; lives as long as this adb shell does.
	phoneLog, _ := os.Create(filepath.Join(varDir, "phone.log"))
	s.phoneCmd = d.adb.cmd(context.Background(), "-s", dev.Serial, "shell",
		"cd "+phoneDir+" && exec ./sing-box run -c phone.json")
	s.phoneCmd.Stdout, s.phoneCmd.Stderr = phoneLog, phoneLog
	if err := s.phoneCmd.Start(); err != nil {
		return fmt.Errorf("start phone proxy: %w", err)
	}
	go func() { _ = s.phoneCmd.Wait(); phoneLog.Close(); s.markDead("phone proxy exited") }()

	if _, err := d.adb.run(ctx, 10*time.Second, "-s", dev.Serial, "forward",
		fmt.Sprintf("tcp:%d", socksPort), fmt.Sprintf("tcp:%d", socksPort)); err != nil {
		return err
	}
	if !waitFor(15*time.Second, socksAlive) {
		return errors.New("phone proxy did not come up (is mobile data on?)")
	}

	// Mac-side TUN, with IPv6 only if the phone can actually reach it.
	ipv6 := d.phoneHasIPv6(ctx, dev.Serial)
	conf, err := macConfigFor(ipv6)
	if err != nil {
		return err
	}
	cfg := filepath.Join(varDir, "mac.json")
	if err := os.WriteFile(cfg, conf, 0o644); err != nil {
		return err
	}
	macLog, _ := os.Create(filepath.Join(varDir, "mac.log"))
	s.macCmd = exec.Command(d.singBox, "run", "-c", cfg, "-D", varDir)
	s.macCmd.Stdout, s.macCmd.Stderr = macLog, macLog
	if err := s.macCmd.Start(); err != nil {
		return fmt.Errorf("start tunnel: %w", err)
	}
	go func() { _ = s.macCmd.Wait(); macLog.Close(); close(s.macDone); s.markDead("tunnel exited") }()

	if err := waitInterface(tunName, 10*time.Second); err != nil {
		return err
	}
	if err := publishService(ipv6); err != nil {
		return err
	}
	d.healthFail, d.lastHealth = 0, time.Now()
	d.link.reset()
	d.mu.Lock()
	d.st.UpTotal, d.st.DownTotal = 0, 0
	d.st.IPv6 = ipv6
	d.mu.Unlock()
	d.lastStats = time.Time{}
	return nil
}

const phonePollEvery = 10 * time.Second

// pollPhoneAsync refreshes radio and battery state without holding up the
// supervisor loop (dumpsys takes about half a second).
func (d *daemon) pollPhoneAsync(serial string) {
	d.mu.Lock()
	if d.polling {
		d.mu.Unlock()
		return
	}
	d.polling = true
	d.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		p, err := pollPhone(ctx, d.adb, serial)
		d.mu.Lock()
		defer d.mu.Unlock()
		d.polling = false
		if err != nil || (d.st.State != "connected" && d.st.State != "standby") {
			return
		}
		if p.Battery >= 100 && p.Charging != "discharging" {
			if d.fullSince == nil {
				t := p.Updated
				d.fullSince = &t
			}
		} else {
			d.fullSince = nil
		}
		p.FullSince = d.fullSince
		d.st.Phone = p
	}()
}

// checkCap starts a new billing cycle when due and reports whether the
// cut-off holds the phone's data off, and until when.
func (d *daemon) checkCap(now time.Time) (time.Time, bool) {
	d.mu.Lock()
	start := d.usage.CycleStart
	d.usage.roll(now)
	if !d.usage.CycleStart.Equal(start) {
		d.usageDirty = true
	}
	end, capped := d.usage.CycleEnd, d.usage.capped(now)
	d.mu.Unlock()
	return end, capped
}

// saveUsage writes the usage counter at most every 30 s, or now if forced.
func (d *daemon) saveUsage(force bool) {
	d.mu.Lock()
	if !d.usageDirty || (!force && time.Since(d.usageSaved) < 30*time.Second) {
		d.mu.Unlock()
		return
	}
	u := d.usage
	d.usageDirty, d.usageSaved = false, time.Now()
	d.mu.Unlock()
	if err := u.save(); err != nil {
		log.Printf("save usage: %v", err)
	}
}

// phoneHasIPv6 pings a public IPv6 address from the phone. An address alone
// isn't enough: some carriers hand one out without routing it.
func (d *daemon) phoneHasIPv6(ctx context.Context, serial string) bool {
	out, _ := d.adb.shell(ctx, serial, "ping6 -c 2 -W 2 2606:4700:4700::1111 >/dev/null 2>&1 && echo yes")
	return out == "yes"
}

// teardown undoes start in reverse order; safe to call on a partial session.
func (d *daemon) teardown(ctx context.Context) {
	s := d.sess
	if s == nil {
		return
	}
	d.sess = nil
	d.saveUsage(true)
	unpublishService()
	if s.macCmd != nil && s.macCmd.Process != nil {
		_ = s.macCmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-s.macDone:
		case <-time.After(5 * time.Second):
			_ = s.macCmd.Process.Kill()
		}
	}
	if s.phoneCmd != nil && s.phoneCmd.Process != nil {
		_ = s.phoneCmd.Process.Kill()
	}
	_, _ = d.adb.run(ctx, 5*time.Second, "-s", s.serial, "shell", "pkill -f 'sing-box ru[n]'; true")
	_, _ = d.adb.run(ctx, 5*time.Second, "forward", "--remove", fmt.Sprintf("tcp:%d", socksPort))
	s.markDead("stopped")
}

func (d *daemon) ensurePhoneBinary(ctx context.Context, serial string) error {
	fi, err := os.Stat(d.phoneSB)
	if err != nil {
		return fmt.Errorf("phone binary missing: %w", err)
	}
	remote := phoneDir + "/sing-box"
	out, _ := d.adb.shell(ctx, serial, "stat -c %s "+remote+" 2>/dev/null")
	if n, err := strconv.ParseInt(out, 10, 64); err == nil && n == fi.Size() {
		return nil
	}
	d.set("starting", "Installing proxy on phone", "")
	if _, err := d.adb.run(ctx, 2*time.Minute, "-s", serial, "push", d.phoneSB, remote); err != nil {
		return err
	}
	_, err = d.adb.shell(ctx, serial, "chmod 755 "+remote)
	return err
}

// updateStats reads totals from sing-box's Clash API and derives rates.
func (d *daemon) updateStats() {
	c := http.Client{Timeout: 2 * time.Second}
	resp, err := c.Get("http://" + clashAddr + "/connections")
	if err != nil {
		return
	}
	defer resp.Body.Close()
	var v struct {
		Up    int64             `json:"uploadTotal"`
		Down  int64             `json:"downloadTotal"`
		Conns []json.RawMessage `json:"connections"`
	}
	if json.NewDecoder(resp.Body).Decode(&v) != nil {
		return
	}
	now := time.Now()
	d.mu.Lock()
	defer d.mu.Unlock()
	// Count new bytes into the billing cycle. sing-box's totals start at zero
	// with each session (start resets ours too), so a drop means a restart.
	used := (v.Up - d.st.UpTotal) + (v.Down - d.st.DownTotal)
	if v.Up < d.st.UpTotal || v.Down < d.st.DownTotal {
		used = v.Up + v.Down
	}
	if used > 0 {
		d.usage.add(used, now)
		d.usageDirty = true
	}
	if !d.lastStats.IsZero() {
		dt := now.Sub(d.lastStats).Seconds()
		if dt > 0 && v.Up >= d.st.UpTotal && v.Down >= d.st.DownTotal {
			d.st.UpRate = int64(float64(v.Up-d.st.UpTotal) / dt)
			d.st.DownRate = int64(float64(v.Down-d.st.DownTotal) / dt)
		}
	}
	d.lastStats = now
	d.st.UpTotal, d.st.DownTotal, d.st.Connections = v.Up, v.Down, len(v.Conns)
}

func (d *daemon) serveAPI() {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) {
		now := time.Now()
		d.mu.Lock()
		d.usage.roll(now)
		u := d.usage
		st := d.st
		prefs, last := d.prefs, d.last
		d.mu.Unlock()
		st.Usage = &u
		st.Warnings = warnings(st.Phone, &u, now)
		up := d.uplink.get()
		st.Uplink = &up
		st.PreferWifi = prefs.PreferWifi
		if st.Device != "" {
			st.Serial = last
		}
		if st.State == "connected" {
			lh := d.link.snapshot()
			st.Link = &lh
			st.Warnings = append(d.link.warnings(), st.Warnings...)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(st)
	})
	mux.HandleFunc("GET /usage", func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		d.usage.roll(time.Now())
		u := d.usage
		d.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(u)
	})
	mux.HandleFunc("POST /usage", func(w http.ResponseWriter, r *http.Request) {
		var p UsagePlan
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		d.mu.Lock()
		err := d.usage.apply(p, time.Now())
		u := d.usage
		d.usageDirty = true
		d.mu.Unlock()
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		d.saveUsage(true)
		d.poke()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(u)
	})
	mux.HandleFunc("POST /usage/override", func(w http.ResponseWriter, r *http.Request) {
		var o UsageOverride
		if err := json.NewDecoder(r.Body).Decode(&o); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		d.mu.Lock()
		err := d.usage.override(o, time.Now())
		u := d.usage
		d.usageDirty = true
		d.mu.Unlock()
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		d.saveUsage(true)
		d.poke()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(u)
	})
	mux.HandleFunc("GET /prefs", func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		p := d.prefs
		d.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(p)
	})
	mux.HandleFunc("POST /prefs", func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		p := d.prefs
		d.mu.Unlock()
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := p.save(); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		d.mu.Lock()
		d.prefs = p
		d.mu.Unlock()
		d.poke()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(p)
	})
	mux.HandleFunc("POST /pause", func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		d.paused = true
		d.mu.Unlock()
		d.poke()
	})
	mux.HandleFunc("POST /resume", func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		d.paused, d.restartReq = false, true
		d.mu.Unlock()
		d.poke()
	})
	mux.HandleFunc("POST /restart", func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		d.restartReq = true
		d.mu.Unlock()
		d.poke()
	})
	log.Fatal(http.ListenAndServe(statusAddr, mux))
}

func waitFor(timeout time.Duration, ok func() bool) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if ok() {
			return true
		}
		time.Sleep(300 * time.Millisecond)
	}
	return false
}

func printStatus() error {
	resp, err := http.Get("http://" + statusAddr + "/status")
	if err != nil {
		return fmt.Errorf("daemon not running? %w", err)
	}
	defer resp.Body.Close()
	var st Status
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		return err
	}
	out, _ := json.MarshalIndent(st, "", "  ")
	fmt.Println(string(out))
	return nil
}
