package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLeaseIsolation(t *testing.T) {
	pool := &sessionPool{live: map[string]*displaySession{}}
	first := &phone{sessions: pool, client: "1"}
	second := &phone{sessions: pool, client: "2"}
	keep := &displaySession{client: "1", agent: "MCP", key: "1/demo", name: "demo", persistent: true, id: 7, done: make(chan struct{})}
	other := &displaySession{client: "2", agent: "other", key: "2/demo", name: "demo", id: 9, done: make(chan struct{})}
	pool.live[keep.key] = keep
	pool.live[other.key] = other
	if pool.find(first.client, "demo") != keep || pool.find(second.client, "demo") != other {
		t.Fatal("name collision")
	}
	ctx := context.Background()
	next := &phone{sessions: pool, client: "3"}
	arg := closeSessionIn{Session: "demo"}
	if _, _, err := next.resumeSession(ctx, nil, arg); err == nil {
		t.Fatal("claimed active session")
	}
	pool.release(first.client)
	if keep.status() != "detached" {
		t.Fatal(keep.status())
	}
	if _, _, err := second.resumeSession(ctx, nil, arg); err == nil {
		t.Fatal("replaced another session")
	}
	if _, _, err := next.resumeSession(ctx, nil, arg); err != nil {
		t.Fatal(err)
	}
	if pool.find(first.client, "demo") != nil || pool.find(next.client, "demo") != keep || !keep.needsReview {
		t.Fatal("stale owner or missing inspection")
	}
	tap := onScreen(next, (*phone).tap)
	if _, _, err := tap(ctx, nil, tapIn{screenInput: screenInput{Session: "demo"}}); err == nil || !strings.Contains(err.Error(), "inspect") {
		t.Fatalf("stale tap: %v", err)
	}
	open := onScreen(next, (*phone).openApp)
	if _, _, err := open(ctx, nil, openAppIn{screenInput: screenInput{Session: "demo"}, App: "settings"}); err == nil || !strings.Contains(err.Error(), "inspect") {
		t.Fatalf("stale launch: %v", err)
	}
	close(keep.done)
	close(other.done)
	pool.shutdown()
}

func TestManualControl(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	args := filepath.Join(dir, "args")
	t.Setenv("TEST_ARGS", args)
	if err := os.WriteFile(filepath.Join(dir, "scrcpy"), []byte("#!/bin/sh\necho \"$@\" > \"$TEST_ARGS\"\nexec /bin/sleep 30\n"), 0700); err != nil {
		t.Fatal(err)
	}
	d := &displaySession{id: 8, serial: "only-phone", name: "demo", client: "1", key: "1/demo", done: make(chan struct{})}
	pool := &sessionPool{live: map[string]*displaySession{d.key: d}}
	p := &phone{sessions: pool, client: "1", adb: &ADB{path: "adb"}}
	defer func() { close(d.done); pool.shutdown() }()
	pool.mu.Lock()
	err := p.takeOver(d)
	pool.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := p.acquire(context.Background(), "demo", false); err == nil {
		t.Fatal("agent entered during takeover")
	}
	if _, _, err := p.closeSession(context.Background(), nil, closeSessionIn{"demo"}); err == nil {
		t.Fatal("agent closed user's window")
	}
	until := time.Now().Add(4 * time.Second)
	for {
		data, _ := os.ReadFile(args)
		if strings.Contains(string(data), "--serial=only-phone --display-id=8") {
			break
		}
		if time.Now().After(until) {
			t.Fatalf("wrong target: %q", data)
		}
		time.Sleep(20 * time.Millisecond)
	}
	pool.mu.Lock()
	_ = d.manual.Process.Kill()
	pool.mu.Unlock()
	for {
		pool.mu.Lock()
		released := d.manual == nil && d.needsReview
		pool.mu.Unlock()
		if released {
			break
		}
		if time.Now().After(until) {
			t.Fatal("did not hand back")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Exercise the offline path with no device or adb server. Only the original
// phone may be probed, even if a different device is reported as ready.
func TestRecoverOriginalSerial(t *testing.T) {
	// Keep the test socket out of the live menu and inside the Unix path limit.
	home, err := os.MkdirTemp("/tmp", "cord-test-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", home)
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	script := `#!/bin/sh
echo "$*" >> "$LOG"
case "$*" in
"-s original get-state") if [ -e "$READY" ]; then echo device; else echo offline; echo offline >> "$LOG"; fi;;
"-s original shell -T "*) read -r dex; echo 'New display: 720x1600/320 (id=13)'; cat >/dev/null;;
*) exit 2;;
esac`
	adb := filepath.Join(dir, "adb")
	if err := os.WriteFile(adb, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LOG", log)
	t.Setenv("READY", filepath.Join(dir, "online"))
	t.Setenv("CORD_DISPLAY_BACKEND", "native")
	d := &displaySession{key: "1/demo", name: "demo", client: "1", serial: "original", id: 6, done: make(chan struct{})}
	pool := &sessionPool{live: map[string]*displaySession{d.key: d}}
	defer pool.shutdown()
	p := &phone{sessions: pool, adb: &ADB{path: adb}}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	close(d.done)
	go p.recoverDisplay(ctx, d)
	for {
		if ctx.Err() != nil {
			t.Fatal("no recovery")
		}
		data, _ := os.ReadFile(log)
		if strings.Contains(string(data), "offline") {
			if _, err := os.Stat(os.Getenv("READY")); errors.Is(err, os.ErrNotExist) {
				if err := os.WriteFile(os.Getenv("READY"), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
		}
		pool.mu.Lock()
		next := pool.live[d.key]
		pool.mu.Unlock()
		if next != d {
			if next == nil || next.id != 13 || !next.needsReview || next.serial != "original" || strings.Count(string(data), "-s original get-state") < 2 {
				t.Fatalf("wrong recovery: %s", data)
			}
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
}
