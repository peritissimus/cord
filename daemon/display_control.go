package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"time"
)

// Called under the session pool lock. Exclusivity starts before spawning
// scrcpy and lasts until it exits, including an unexpected window close.
func (p *phone) takeOver(d *displaySession) error {
	if d.manual != nil {
		return errors.New("already under manual control")
	}
	if !d.alive() || d.id <= 0 {
		return errors.New("display offline")
	}
	if d.cancelRun != nil {
		d.cancelRun()
		return errors.New("stopping the running sequence, retry takeover in a moment")
	}
	if !d.busy.TryLock() {
		return errors.New("agent is busy, try again after its current action")
	}
	defer d.busy.Unlock()
	bin, err := findScrcpy()
	if err != nil {
		return err
	}
	cmd := exec.Command(bin, "--serial="+d.serial, fmt.Sprintf("--display-id=%d", d.id),
		"--no-power-on", "--no-audio", "--no-clipboard-autosync",
		"--window-title=Cord · "+d.name+" · "+d.agent)
	cmd.Env = append(os.Environ(), "ADB="+p.adb.path)
	if err := cmd.Start(); err != nil {
		return err
	}
	d.manual = cmd
	d.notice = ""
	d.handingBack = false
	d.needsReview = true
	go func() {
		err := cmd.Wait()
		p.sessions.mu.Lock()
		defer p.sessions.mu.Unlock()
		if d.manual == cmd {
			d.manual = nil
			if err != nil && !d.handingBack {
				d.notice = "Control window failed to open or closed unexpectedly"
			}
			if !d.persistent && d.client == "" && p.sessions.live[d.key] == d {
				delete(p.sessions.live, d.key)
				d.stop()
				p.sessions.stopIdleUI()
			}
		}
	}()
	return nil
}

// A released session never reconnects. A lost display gets a new identity;
// only the last confirmed launcher package may be restored. Never replay
// taps, typed text or links, even if an action was interrupted.
func (p *phone) recoverDisplay(ctx context.Context, d *displaySession) {
	select {
	case <-ctx.Done():
		return
	case <-d.done:
	}
	s := p.sessions
	delay := time.Second
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		delay = min(30*time.Second, 2*delay)
		s.mu.Lock()
		if s.closed || s.live[d.key] != d {
			s.mu.Unlock()
			return
		}
		if d.manual != nil {
			_ = d.manual.Process.Kill()
		}
		s.mu.Unlock()
		sn := d.serial
		if state, err := p.adb.run(ctx, 5*time.Second, "-s", sn, "get-state"); err != nil || state != "device" {
			// The same phone can come back on another port or on the cable.
			h, err := p.adb.resolve(ctx, d.phone())
			if err != nil || h.ID != d.phone() {
				continue
			}
			sn = h.Serial
		}
		next, err := p.startDisplay(ctx, sn)
		if err != nil {
			continue
		}
		s.mu.Lock()
		if s.closed || s.live[d.key] != d || !d.busy.TryLock() {
			s.mu.Unlock()
			next.stop()
			continue
		}
		next.key, next.name, next.agent, next.client, next.persistent = d.key, d.name, d.agent, d.client, d.persistent
		next.phoneID, next.lastApp = d.phoneID, d.lastApp
		next.needsReview = true
		next.busy.Lock()
		err = p.monitor(next.name, next)
		if err != nil {
			next.busy.Unlock()
			d.busy.Unlock()
			s.mu.Unlock()
			next.stop()
			continue
		}
		s.live[d.key] = next
		d.stop()
		d.busy.Unlock()
		s.mu.Unlock()
		if pkgRE.MatchString(next.lastApp) {
			target := &phone{adb: p.adb, sessions: s, display: next.id, phoneID: next.phone(), boundSerial: next.serial, owner: next}
			retry, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			_, _, err = target.openApp(retry, nil, openAppIn{App: next.lastApp, NoObserve: true})
			cancel()
			if err != nil {
				s.mu.Lock()
				next.restoreFailed = true
				s.mu.Unlock()
			}
		}
		next.busy.Unlock()
		return
	}
}
