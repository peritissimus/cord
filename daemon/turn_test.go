package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Another build's helper owns the one connection until the "held" file goes.
func turnBridge(t *testing.T) (*uiBridge, *ADB, string) {
	t.Helper()
	t.Setenv("TMPDIR", t.TempDir())
	dir := t.TempDir()
	path, held := filepath.Join(dir, "adb"), filepath.Join(dir, "held")
	script := `#!/bin/sh
case "$*" in
  *"ps -A"*) test -f "$HELD" && echo "app_process /system/bin CordField serve"; echo "sh -c CordField" ;;
  *"CordField serve")
    read -r dex
    test -f "$HELD" && exit 1
    echo CORD_UI_1
    while read -r line; do
      id=$(echo "$line" | sed 's/.*"id":\([0-9]*\).*/\1/')
      echo "{\"id\":$id,\"display\":0,\"root\":{\"Pkg\":\"a\"}}"
    done ;;
esac`
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	b := &uiBridge{}
	t.Cleanup(b.shutdown)
	return b, &ADB{path: path, env: []string{"HELD=" + held, "PATH=/bin:/usr/bin"}}, held
}

func TestUIWaitsForItsTurn(t *testing.T) {
	b, adb, held := turnBridge(t)
	if _, err := b.call(t.Context(), adb, "s", uiRequest{Op: "tree"}); err != nil {
		t.Fatal(err)
	}
	b.shutdown()
	<-b.phones["s"].done

	b = &uiBridge{}
	t.Cleanup(b.shutdown)
	os.WriteFile(held, nil, 0600)
	time.AfterFunc(700*time.Millisecond, func() { os.Remove(held) })
	start := time.Now()
	if r, err := b.call(t.Context(), adb, "s", uiRequest{Op: "tree"}); err != nil || r.Root.Pkg != "a" {
		t.Fatal(r, err)
	}
	if time.Since(start) < 600*time.Millisecond {
		t.Fatal("did not wait")
	}
	if note, _ := os.ReadFile(wantPath()); string(note) != strconv.Itoa(os.Getpid()) {
		t.Fatalf("note %q", note)
	}

	b = &uiBridge{}
	t.Cleanup(b.shutdown)
	os.WriteFile(held, nil, 0600)
	ctx, cancel := context.WithTimeout(t.Context(), 800*time.Millisecond)
	defer cancel()
	if _, err := b.call(ctx, adb, "s", uiRequest{Op: "tree"}); !errors.Is(err, errUIBusy) {
		t.Fatal(err)
	}
}

func TestUIGivesWay(t *testing.T) {
	b, adb, _ := turnBridge(t)
	call := func() {
		t.Helper()
		if _, err := b.call(t.Context(), adb, "s", uiRequest{Op: "tree"}); err != nil {
			t.Fatal(err)
		}
	}
	call()
	w := b.phones["s"]
	askTurn(wantPath()) // our own note is not a reason to stop
	time.Sleep(700 * time.Millisecond)
	select {
	case <-w.done:
		t.Fatal("stopped for its own note")
	default:
	}
	os.WriteFile(wantPath(), []byte("1"), 0600)
	select {
	case <-w.done:
	case <-time.After(3 * time.Second):
		t.Fatal("idle helper kept the connection")
	}
	call() // and comes back when needed
}

func TestFlick(t *testing.T) {
	c, r, b, log := scanCell(t, "99")
	x, y := 5, 6
	if err := c.flick(r, b, jsCommand{Direction: "left", X: &x, Y: &y}); err != nil || c.actions != 1 || r.ready {
		t.Fatal(err, c.actions)
	}
	for _, bad := range []jsCommand{{Direction: "in"}, {}, {Direction: "up", X: &x}} {
		if err := c.flick(r, b, bad); err == nil {
			t.Fatal(bad)
		}
	}
	if data, _ := os.ReadFile(log); strings.Count(string(data), "swipe 540") != 1 {
		t.Fatal(string(data))
	}
	r.phone.display = 7
	r.phone.adb.env = append(r.phone.adb.env, "ASLEEP=Asleep")
	if err := c.flick(r, b, jsCommand{Direction: "up"}); err == nil || !strings.Contains(err.Error(), "asleep") {
		t.Fatal(err)
	}
}

func TestTapExpect(t *testing.T) {
	run := func(before, appears bool, code string) (string, error) {
		var ops []string
		vm, err := newVM(func(req string) string {
			var cmd jsCommand
			if err := json.Unmarshal([]byte(req), &cmd); err != nil {
				t.Fatal(err)
			}
			ops = append(ops, cmd.Op)
			switch {
			case cmd.Op == "exists":
				return `{"value":` + strconv.FormatBool(before) + `}`
			case cmd.Op == "wait" && !appears:
				return `{"error":"condition not met"}`
			}
			return `{"value":{"app":"a","handle":"h","session":"","ref":"e1"}}`
		})
		if err != nil {
			t.Fatal(err)
		}
		_, err = evalCell(vm, `const a=cord.current("a"); `+code)
		return strings.Join(ops, " "), err
	}
	if ops, err := run(false, true, `a.ref("e1").tap({expect:"Done"})`); err != nil || ops != "current exists click wait" {
		t.Fatal(ops, err)
	}
	if ops, err := run(false, false, `a.ref("e1").tap({expect:"Done"})`); err == nil || !strings.Contains(err.Error(), "uncertain") || ops != "current exists click wait" {
		t.Fatal(ops, err)
	}
	if ops, err := run(true, true, `a.ref("e1").tap({expect:"Done"})`); err == nil || !strings.Contains(err.Error(), "already") || ops != "current exists" {
		t.Fatal(ops, err)
	}
	if ops, err := run(true, true, `a.ref("e1").tap({expect:"Loading",gone:true})`); err != nil || ops != "current exists click wait" {
		t.Fatal(ops, err)
	}
	if ops, err := run(false, true, `a.ref("e1").tap()`); err != nil || ops != "current click" {
		t.Fatal(ops, err)
	}
}

func TestAppNotes(t *testing.T) {
	p := &phone{}
	read := func(app string) string {
		r, _, err := p.appNotes(t.Context(), nil, appNotesIn{App: app})
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(r.Content)
		return string(b)
	}
	if s := read(""); !strings.Contains(s, "com.android.settings") {
		t.Fatal(s)
	}
	if read("Settings") != read("com.android.settings") || !strings.Contains(read("../host"), "no notes") {
		t.Fatal("lookup")
	}
	// Notes are for a phone build that has these packages, so keep names valid.
	files, _ := appNoteFiles.ReadDir("apps")
	for _, f := range files {
		if !pkgRE.MatchString(strings.TrimSuffix(f.Name(), ".md")) {
			t.Error(f.Name())
		}
	}
}

// The fake phone shows com.other for its first two reads.
func TestLaunchWaitsForApp(t *testing.T) {
	dir := t.TempDir()
	path, log := filepath.Join(dir, "adb"), filepath.Join(dir, "log")
	script := `#!/bin/sh
read -r dex; echo CORD_UI_1; n=0
while read -r line; do
  n=$((n+1)); id=$(echo "$line" | sed 's/.*"id":\([0-9]*\).*/\1/')
  pkg=com.test; test $n -le ${SLOW} && pkg=com.other
  if test $n = 1 && test ${MODE} = launch; then echo "{\"id\":$id,\"display\":0,\"error\":\"IllegalStateException\"}"; continue; fi
  echo "{\"id\":$id,\"display\":0,\"root\":{\"Pkg\":\"$pkg\"}}"
done`
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	defer func(d time.Duration) { launchWait = d }(launchWait)
	launchWait = 700 * time.Millisecond
	read := func(slow, mode string) error {
		ui := &uiBridge{}
		defer ui.shutdown()
		p := &phone{adb: &ADB{path: path, env: []string{"LOG=" + log, "SLOW=" + slow, "MODE=" + mode, "PATH=/bin:/usr/bin"}},
			boundSerial: "s", sessions: &sessionPool{ui: ui}}
		return (&sequence{phone: p, app: "com.test", mode: mode}).read(t.Context())
	}
	if err := read("2", "launch"); err != nil {
		t.Fatal(err)
	}
	// Outside a launch, another app in front stops the script at once.
	if err := read("2", "peek"); err == nil || !strings.Contains(err.Error(), "com.other") {
		t.Fatal(err)
	}
	if err := read("999", "launch"); err == nil || !strings.Contains(err.Error(), "com.other") {
		t.Fatal(err)
	}
}

func TestMissingTargetIsNamed(t *testing.T) {
	els := []element{{Label: "Wide (Lens, Ultra wide)"}}
	s := runStep{Op: "tap_text", Query: "Wide", Exact: true}
	if got := s.missing(els, time.Second, context.DeadlineExceeded).Error(); !strings.Contains(got, `"Wide" did not appear within 1s, but a longer label`) {
		t.Fatal(got)
	}
	s.Query = "Portrait"
	if got := s.missing(els, time.Second, context.DeadlineExceeded).Error(); strings.Contains(got, "longer label") {
		t.Fatal(got)
	}
}

func TestLabelsDropHiddenMarks(t *testing.T) {
	els, _, err := elements([]uiNode{{Text: "\u200e\u200fMenu\u202c", Desc: "\u200eMenu", Bounds: "[0,0][10,10]"}, {Text: "क्\u200dष", Bounds: "[0,0][10,10]"}})
	if err != nil || els[0].Label != "Menu" || els[1].Label != "क्\u200dष" {
		t.Fatalf("%v %v", els, err)
	}
}

func TestActiveAppsAndroid12(t *testing.T) {
	path := filepath.Join(t.TempDir(), "adb")
	script := `#!/bin/sh
echo 'Display #0 (activities from top to bottom):
    mResumedActivity: ActivityRecord{a u0 com.front/.Main t1}
    mResumedActivity: ActivityRecord{b u0 com.behind/.Main t2}
Display #4 (activities from top to bottom):
    mResumedActivity: ActivityRecord{c u0 com.hidden/.Main t3}
  ResumedActivity: ActivityRecord{a u0 com.front/.Main t1}'
`
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	p := &phone{adb: &ADB{path: path, env: []string{"PATH=/bin:/usr/bin"}}, boundSerial: "s"}
	got, err := p.activeApps(t.Context())
	if err != nil || got[0] != "com.front" || got[4] != "com.hidden" {
		t.Fatal(got, err)
	}
	if strings.Join(captureArgs("main"), " ") != "screencap -p" {
		t.Fatal("main display capture")
	}
}
