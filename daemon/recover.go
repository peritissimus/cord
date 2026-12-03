package main

// Data-stall recovery: what a 5G modem does when its data session goes dead
// while the radio still looks connected. Cord's proxy keeps answering on the
// cable, so the supervisor's socksAlive check cannot see this; instead we
// fetch a tiny URL through the phone's proxy, and when that keeps failing we
// reconnect mobile data on the phone (no root needed from the adb shell):
// first a mobile data off/on, then an airplane mode cycle, with backoff.

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	probeEvery     = 20 * time.Second // when nothing else shows the link works
	probeEveryFail = 10 * time.Second // while probes fail
	stallAfter     = 3                // consecutive failed probes = stalled
)

// recoveryWait is how long to wait after each recovery attempt of one outage
// before trying the next; the last value repeats.
var recoveryWait = []time.Duration{45 * time.Second, 60 * time.Second, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 15 * time.Minute}

// LinkHealth is the data-path state reported on /status.
type LinkHealth struct {
	OK           bool       `json:"ok"`
	Stalled      bool       `json:"stalled"`
	LastOK       *time.Time `json:"last_ok,omitempty"`
	Recoveries   int        `json:"recoveries"` // attempts since the daemon started
	LastAction   string     `json:"last_action,omitempty"`
	LastActionAt *time.Time `json:"last_action_at,omitempty"`
}

// linkHealth decides when to probe and when to act. Probes and actions run
// on a goroutine; tick never blocks the supervisor loop.
type linkHealth struct {
	mu        sync.Mutex
	busy      bool
	fails     int
	lastProbe time.Time
	lastOK    time.Time
	lastDown  int64
	attempt   int       // recovery attempts in the current outage
	nextTry   time.Time // earliest next attempt in this outage
	pub       LinkHealth
}

// reset forgets the current session (a new session starts healthy).
func (h *linkHealth) reset() {
	h.mu.Lock()
	defer h.mu.Unlock()
	// busy stays as is: a probe from the old session may still be running.
	h.fails, h.attempt, h.lastDown = 0, 0, 0
	h.lastProbe, h.lastOK, h.nextTry = time.Time{}, time.Time{}, time.Time{}
	h.pub.OK, h.pub.Stalled, h.pub.LastOK = true, false, nil
}

func (h *linkHealth) snapshot() LinkHealth {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.pub
}

func (h *linkHealth) warnings() []Warning {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.pub.Stalled {
		return nil
	}
	msg := "Nothing gets through the phone's mobile data"
	if h.pub.LastAction != "" {
		msg += ": " + h.pub.LastAction
	}
	return []Warning{{"data_stalled", msg}}
}

// plan is the pure decision for one tick: whether to probe now, and whether
// the previous results call for a recovery attempt (and which stage).
type plan struct {
	probe bool
	act   bool
	stage int
}

func (h *linkHealth) plan(now time.Time, downTotal int64) plan {
	// Bytes arriving from the phone prove its data works; no probe needed.
	if downTotal > h.lastDown {
		h.lastDown = downTotal
		h.markOK(now)
		return plan{}
	}
	h.lastDown = downTotal
	if h.fails >= stallAfter && !now.Before(h.nextTry) {
		return plan{act: true, stage: h.attempt}
	}
	every := probeEvery
	if h.fails > 0 {
		every = probeEveryFail
	}
	last := h.lastProbe
	if h.lastOK.After(last) {
		last = h.lastOK
	}
	return plan{probe: now.Sub(last) >= every}
}

func (h *linkHealth) markOK(now time.Time) {
	if h.fails >= stallAfter {
		log.Printf("mobile data works again")
	}
	h.fails, h.attempt, h.nextTry = 0, 0, time.Time{}
	h.lastOK = now
	t := now
	h.pub.OK, h.pub.Stalled, h.pub.LastOK = true, false, &t
}

func (h *linkHealth) markFail(now time.Time) {
	h.fails++
	h.pub.OK = false
	if h.fails == stallAfter {
		log.Printf("mobile data stalled: %d probes failed", h.fails)
		h.pub.Stalled = true
		h.nextTry = now // act on the next tick
	}
}

// acted records a recovery attempt and schedules the next one.
func (h *linkHealth) acted(now time.Time, what string) {
	wait := recoveryWait[min(h.attempt, len(recoveryWait)-1)]
	h.attempt++
	h.nextTry = now.Add(wait)
	h.fails = stallAfter // keep counting as stalled until a probe passes
	t := now
	h.pub.Recoveries++
	h.pub.LastAction, h.pub.LastActionAt = what, &t
	log.Printf("recovery: %s; next attempt in %s if still stalled", what, wait)
}

// tick runs at most one probe or one recovery attempt in the background.
func (h *linkHealth) tick(now time.Time, downTotal int64, probe func() bool, act func(stage int) string) {
	h.mu.Lock()
	if h.busy {
		h.mu.Unlock()
		return
	}
	p := h.plan(now, downTotal)
	if !p.probe && !p.act {
		h.mu.Unlock()
		return
	}
	h.busy = true
	if p.probe {
		h.lastProbe = now
	}
	h.mu.Unlock()
	go func() {
		if p.act {
			what := act(p.stage)
			h.mu.Lock()
			h.acted(time.Now(), what)
			h.busy = false
			h.mu.Unlock()
			return
		}
		ok := probe()
		h.mu.Lock()
		if ok {
			h.markOK(time.Now())
		} else {
			h.markFail(time.Now())
		}
		h.busy = false
		h.mu.Unlock()
	}()
}

// probeURLs answer 204 with no body; any one success means data works.
var probeURLs = []string{
	"http://connectivitycheck.gstatic.com/generate_204",
	"http://cp.cloudflare.com/generate_204",
}

// probeViaPhone fetches a probe URL through the phone's proxy (the adb
// forward), so it tests the phone's mobile data and not the Mac's network.
func probeViaPhone() bool {
	proxy, _ := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", socksPort))
	c := http.Client{
		Timeout:   8 * time.Second,
		Transport: &http.Transport{Proxy: http.ProxyURL(proxy), DisableKeepAlives: true},
	}
	for _, u := range probeURLs {
		resp, err := c.Get(u)
		if err != nil {
			continue
		}
		resp.Body.Close()
		if resp.StatusCode == http.StatusNoContent {
			return true
		}
	}
	return false
}

// recoveryScript returns the phone shell script for a recovery stage. It
// leaves the phone alone if the user turned mobile data off or airplane mode
// on themselves; Cord only reconnects data that is meant to be on.
func recoveryScript(stage int) (script, what string) {
	guard := `[ "$(settings get global mobile_data)" = 0 ] && { echo data_off; exit 0; }; ` +
		`[ "$(settings get global airplane_mode_on)" = 1 ] && { echo airplane; exit 0; }; `
	if stage == 0 {
		return guard + "svc data disable; sleep 2; svc data enable; echo done", "reconnected mobile data"
	}
	return guard + "cmd connectivity airplane-mode enable; sleep 4; cmd connectivity airplane-mode disable; echo done", "cycled airplane mode to re-register on the network"
}

// recoverData runs one recovery stage on the phone and says what happened.
func recoverData(a *ADB, serial string, stage int) string {
	script, what := recoveryScript(stage)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := a.shell(ctx, serial, script)
	switch {
	case err != nil:
		return "could not reconnect mobile data: " + err.Error()
	case strings.Contains(out, "data_off"):
		return "mobile data is turned off on the phone; Cord leaves it off"
	case strings.Contains(out, "airplane"):
		return "airplane mode is on on the phone; Cord leaves it on"
	}
	return what
}
