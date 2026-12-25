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

func TestRunValidation(t *testing.T) {
	zero, negative := 0, -1
	for _, s := range []runStep{
		{Op: "shell"}, {Op: "open_app"}, {Op: "open_link", URL: "https://example.com"},
		{Op: "wait_for", Query: " "}, {Op: "wait_for", Query: "x", TimeoutS: 31},
		{Op: "tap", X: &zero}, {Op: "tap", X: &negative, Y: &zero},
		{Op: "tap_text", Query: "ok", Gone: true}, {Op: "tap_text", Query: "a", Index: &negative},
		{Op: "swipe", Direction: "up", DurationMs: -1}, {Op: "swipe", Direction: "down; ls"},
		{Op: "type_text", Text: "x\x00"}, {Op: "set_text", Text: strings.Repeat("x", 65537)},
		{Op: "clear_field", Text: "oops"}, {Op: "key", Key: "home"}, {Op: "ui_tree", Query: "x"},
	} {
		in := runIn{App: "x", Steps: []runStep{{Op: "tap", X: &zero, Y: &zero}, s}}
		if _, err := in.validate(); err == nil || !strings.Contains(err.Error(), "step 2") {
			t.Fatalf("accepted misplaced %s", s.Op)
		}
	}
	for _, in := range []runIn{
		{}, {Steps: make([]runStep, 17)}, {Steps: []runStep{{Op: "open_app"}}},
		{App: "bad;pkg", Steps: []runStep{{Op: "ui_tree"}}},
		{App: "settings", Steps: []runStep{{Op: "open_link", URL: "invalid"}}},
		{screenInput: screenInput{Session: "s"}, Steps: []runStep{{Op: "key", Key: "back"}}},
	} {
		if _, err := in.validate(); err == nil {
			t.Fatal("invalid plan accepted")
		}
	}
	app, err := (runIn{App: "x", Steps: []runStep{{Op: "open_link", URL: "https://x.com/"}, {Op: "tap", X: &zero, Y: &zero}, {Op: "type_text", Text: "x\n🍀"}}}).validate()
	if err != nil || app != "com.twitter.android" {
		t.Fatal(app, err)
	}
}

func TestRunTarget(t *testing.T) {
	els := []element{{Label: "Go", X: 20}, {Label: "Go", X: 20}, {Label: "Go home", X: 42}}
	s := runStep{Op: "tap_text", Query: "go"}
	if e, ok, err := s.match(els); err != nil || !ok || e.X != 20 {
		t.Fatal(e, err)
	}
	els[1].X = 32
	if _, _, err := s.match(els); err == nil {
		t.Fatal("ambiguous tap")
	}
	n := 1
	s.Index = &n
	if e, ok, err := s.match(els); err != nil || !ok || e.X != 32 {
		t.Fatal(e, err)
	}
	s = runStep{Op: "wait_for", Query: "hom", Exact: true, Gone: true}
	if _, ok, _ := s.match(els); !ok {
		t.Fatal("exact matched substring")
	}
}

func TestRunDelta(t *testing.T) {
	p := phone{previous: &runSnapshot{}, boundSerial: "one"}
	in := runIn{ChangesOnly: true}
	els := []element{{Label: "one"}, {Label: "two"}, {Label: "two"}}
	render := func() string { return p.renderRun(els, "example.app", in) }
	if !strings.Contains(render(), "one") || !strings.Contains(render(), "unchanged") {
		t.Fatal("no baseline")
	}
	els[2].Label = "three"
	if out := render(); strings.Contains(out, "two") || !strings.Contains(out, "three") || !strings.Contains(out, "1 previous") {
		t.Fatal(out)
	}
	p.boundSerial = "other"
	if !strings.Contains(render(), "two") {
		t.Fatal("reused across phones")
	}
	p.previous.at = time.Now().Add(-2 * time.Minute)
	if !strings.Contains(render(), "two") {
		t.Fatal("expired baseline")
	}
	in.Filter = "one"
	if !strings.Contains(render(), "one") {
		t.Fatal("reused across filters")
	}
}

func TestRunWorkflow(t *testing.T) {
	dir := t.TempDir()
	adb := filepath.Join(dir, "adb")
	log := filepath.Join(dir, "log")
	// A different package after a tap must stop the batch before step 2.
	script := `#!/bin/sh
echo "$*" >> "$LOG"
case "$*" in
  *"dumpsys power"*) echo Awake ;;
  *"uiautomator dump"*)
    if test -f "$LOG.changed"; then echo '` + strings.ReplaceAll(multiDisplayUI, "com.twitter.android", "com.other") + `'
    else echo '` + multiDisplayUI + `'; fi ;;
  *"input -d 0 tap 30 40"*) touch "$LOG.changed" ;;
  *"dumpsys activity"*) printf 'Display #0\n topResumedActivity=a u0 com.twitter.android/.Main\n' ;;
  *"CordField 0 com.twitter.android replace")
    read -r dex; read -r value; test "$value" = "Y2Fmw6k=" || exit 1
    echo 'keyboard focus moved to another window, no edit sent' ;;
  *) exit 2 ;;
esac`
	if err := os.WriteFile(adb, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	p := phone{adb: &ADB{path: adb, env: []string{"LOG=" + log, "PATH=/bin:/usr/bin"}}, boundSerial: "device", sessions: &sessionPool{}}
	run := onScreen(&p, (*phone).run)
	tap := runStep{Op: "tap_text", Query: "feed"}
	// No action (including wake) before the final step has been validated.
	if _, _, err := run(t.Context(), nil, runIn{Steps: []runStep{tap, {Op: "key", Key: "bad"}}}); err == nil {
		t.Fatal("invalid plan")
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Fatal("input before validation")
	}
	for _, tc := range []struct {
		first runStep
		want  string
	}{
		{runStep{Op: "set_text", Text: "café"}, "focus moved"},
		{runStep{Op: "wait_for", Query: "absent", TimeoutS: 0.05}, "deadline exceeded"},
	} {
		if _, _, err := run(t.Context(), nil, runIn{Steps: []runStep{tc.first, tap}}); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatal(err)
		}
	}
	if _, _, err := run(t.Context(), nil, runIn{App: "x", Steps: []runStep{{Op: "wait_for", Query: "feed"}, tap, tap}}); err == nil || !strings.Contains(err.Error(), "step 3") || !strings.Contains(err.Error(), "com.other") {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(log)
	calls := string(b)
	if strings.Contains(calls, "café") || strings.Contains(calls, "Y2Fmw6k=") || strings.Count(calls, "input -d") != 1 || strings.Count(calls, "dumpsys power") != 1 || strings.Count(calls, "uiautomator dump") != 4 {
		t.Fatal(calls)
	}
	p.sessions.mainScreen("device").Lock()
	defer p.sessions.mainScreen("device").Unlock()
	if _, _, err := run(t.Context(), nil, runIn{Steps: []runStep{tap}}); err == nil || !strings.Contains(err.Error(), "busy") {
		t.Fatal(err)
	}
}

func TestTakeoverCancelsRun(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	d := displaySession{id: 5, done: make(chan struct{}), cancelRun: cancel}
	if err := (&phone{}).takeOver(&d); err == nil || !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatal("run continued during takeover")
	}
}

func TestRunLostEdit(t *testing.T) {
	b, adb, log := testBridge(t, `read -r request
echo "sent" >> "$LOG"
exit 0`)
	_, err := b.call(t.Context(), adb, "phone", uiRequest{Display: 0, Op: "replace", Pkg: "com.example", Value: "example"})
	if err == nil || errors.Is(err, errUIUnavailable) {
		t.Fatalf("unsafe retry after lost edit: %v", err)
	}
	calls, _ := os.ReadFile(log)
	if strings.Count(string(calls), "sent") != 1 {
		t.Fatal(string(calls))
	}
}
