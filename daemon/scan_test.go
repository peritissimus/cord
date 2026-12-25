package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func rows(top int, labels ...string) []element {
	var els []element
	for i, l := range labels {
		els = append(els, element{Label: l, X: 100, Y: top + 100*i})
	}
	return els
}

func labels(els []element) string {
	var out []string
	for _, e := range els {
		out = append(out, e.Label)
	}
	return strings.Join(out, ",")
}

func TestFreshRows(t *testing.T) {
	first := rows(100, "Milk", "20", "Bread", "20", "Eggs", "60")
	for _, tc := range []struct {
		name string
		cur  []element
		want string
	}{
		// Bread and its price moved up 200. Rice has the same price as Milk.
		{"scrolled", rows(100, "Bread", "20", "Eggs", "60", "Rice", "20"), "Rice,20"},
		{"new page with equal values in place", rows(100, "Rice", "20", "Oil", "20", "Tea", "60"), "Rice,20,Oil,20,Tea,60"},
		{"one coincidence", rows(300, "Eggs", "20", "Oil"), "Eggs,20,Oil"},
		{"not moved", first, labels(first)},
		{"tie", append(rows(200, "Milk"), element{Label: "Bread", X: 100, Y: 350}), "Milk,Bread"},
	} {
		if got := labels(freshRows(first, tc.cur)); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
	if got := labels(freshRows(nil, first)); got != labels(first) {
		t.Fatal(got)
	}
}

// A main display showing five items per page of a ten item list. It moves
// two items per swipe, and changes app after $FAIL swipes.
func scanCell(t *testing.T, fail string) (*jsCell, *sequence, *appBinding, string) {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	adb := filepath.Join(dir, "adb")
	script := `#!/bin/sh
case "$*" in
  *"CordField serve")
    read -r dex; echo CORD_UI_1
    while read -r line; do
      id=$(echo "$line" | sed 's/.*"id":\([0-9]*\).*/\1/')
      d=$(echo "$line" | sed 's/.*"display":\([0-9]*\).*/\1/')
      case "$line" in *'"op":"swipe"'*)
        test -n "$ASLEEP" || echo "swipe 540" >> "$LOG"
        echo "{\"id\":$id,\"display\":$d,\"result\":\"OK\"}"; continue ;;
      esac
      n=$(grep -c "swipe 540" "$LOG" 2>/dev/null); n=${n:-0}
      pkg=com.test; test "$n" -ge "$FAIL" && pkg=com.other
      top=$((n*2)); test $top -gt 5 && top=5
      kids=
      for i in 0 1 2 3 4; do
        kids="$kids${kids:+,}{\"Text\":\"item $((top+i))\",\"NodeKey\":\"k$((top+i))\",\"Bounds\":\"[0,$((i*100))][100,$((i*100+100))]\"}"
      done
      echo "{\"id\":$id,\"display\":$d,\"root\":{\"Pkg\":\"$pkg\",\"Children\":[$kids]}}"
    done ;;
  *"wm size"*) echo 1080x2400 ;;
  *"input -d 0"*) echo "$*" >> "$LOG" ;;
  *"dumpsys power"*) echo power >> "$LOG"; echo "mWakefulness=${ASLEEP:-Awake}" ;;
  *) echo "unexpected $*" >> "$LOG"; exit 1 ;;
esac`
	if err := os.WriteFile(adb, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	ui := &uiBridge{}
	t.Cleanup(ui.shutdown)
	p := &phone{adb: &ADB{path: adb, env: []string{"LOG=" + log, "FAIL=" + fail, "PATH=/bin:/usr/bin"}},
		boundSerial: "phone", awakeChecked: true, sessions: &sessionPool{ui: ui}}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	t.Cleanup(cancel)
	b := &appBinding{pkg: "com.test", phone: "phone"}
	r := &sequence{phone: p, app: b.pkg}
	c := &jsCell{ctx: ctx, cancel: cancel, phone: p, apps: map[string]*appBinding{"h": b}, targets: map[string]*sequence{b.key(): r}}
	return c, r, b, log
}

func TestCollect(t *testing.T) {
	scan := func(c *jsCell, r *sequence, b *appBinding, pages int) string {
		t.Helper()
		out, err := c.collect(r, b, jsCommand{Direction: "up", Max: pages})
		if err != nil {
			t.Fatal(err)
		}
		j, _ := json.Marshal(out)
		return string(j)
	}
	c, r, b, _ := scanCell(t, "99")
	want := `{"pages":[{"page":1,"text":["item 0","item 1","item 2","item 3","item 4"]},{"page":2,"text":["item 5","item 6"]},{"page":3,"text":["item 7","item 8"]},{"page":4,"text":["item 9"]}],"stopped":"end"}`
	if got := scan(c, r, b, 20); got != want || c.actions != 4 {
		t.Fatal(got, c.actions)
	}

	c, r, b, _ = scanCell(t, "99")
	if got := scan(c, r, b, 2); !strings.Contains(got, `"stopped":"count"`) || c.actions != 1 {
		t.Fatal(got, c.actions)
	}
	c.actions = maxActions - 1
	if got := scan(c, r, b, 5); !strings.Contains(got, `"stopped":"actions"`) || c.actions != maxActions {
		t.Fatal(got, c.actions)
	}
	if err := c.scroll(r, b, "up"); err == nil || !strings.Contains(err.Error(), "actions per cell") {
		t.Fatal(err)
	}

	// Another app came to the front. Keep the pages, refuse to go on.
	c, r, b, _ = scanCell(t, "2")
	got := scan(c, r, b, 20)
	if !strings.Contains(got, "item 6") || !strings.Contains(got, `"stopped":"error"`) || !strings.Contains(got, "com.other") || c.halted == nil {
		t.Fatal(got)
	}

	c, r, b, _ = scanCell(t, "99")
	short, cancel := context.WithTimeout(c.ctx, 1900*time.Millisecond)
	defer cancel()
	c.ctx = short
	if got := scan(c, r, b, 20); !strings.Contains(got, `"stopped":"time"`) {
		t.Fatal(got)
	}

	c, r, b, log := scanCell(t, "99")
	for _, bad := range []jsCommand{{Direction: "up"}, {Direction: "up", Max: 33}, {Direction: "in", Max: 2},
		{Direction: "up", Max: 25, Images: true, Size: 600}, {Direction: "up", Max: 2, Images: true, Size: 1000}} {
		if _, err := c.collect(r, b, bad); err == nil {
			t.Fatal(bad)
		}
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Fatal("input before validation")
	}
}

func TestScrollTo(t *testing.T) {
	c, r, b, _ := scanCell(t, "99")
	got, err := c.scrollTo(r, b, jsCommand{Handle: "h", Query: "item 8", Direction: "up", Max: 8})
	if err != nil || got.(map[string]any)["label"] != "item 8" || c.actions != 2 {
		t.Fatal(got, err, c.actions)
	}
	if _, err := c.scrollTo(r, b, jsCommand{Handle: "h", Query: "absent", Direction: "up", Max: 8}); err == nil || !strings.Contains(err.Error(), "reached the end") {
		t.Fatal(err)
	}
}

func TestScanAsleep(t *testing.T) {
	c, r, b, log := scanCell(t, "99")
	r.phone.display = 7
	got, err := c.collect(r, b, jsCommand{Direction: "up", Max: 20})
	if err != nil || got.(scanResult).Stopped != "end" || len(got.(scanResult).Pages) != 4 {
		t.Fatal(got, err)
	}
	// Android accepts the gesture, but nothing moves.
	c, r, b, log = scanCell(t, "99")
	r.phone.display = 7
	r.phone.adb.env = append(r.phone.adb.env, "ASLEEP=Asleep")
	got, err = c.collect(r, b, jsCommand{Direction: "up", Max: 20})
	if err != nil || got.(scanResult).Stopped != "error" || !strings.Contains(got.(scanResult).Error, "asleep") || c.halted == nil {
		t.Fatal(got, err)
	}
	if _, err := c.scrollTo(r, b, jsCommand{Handle: "h", Query: "item 8", Direction: "up", Max: 8}); err == nil || !strings.Contains(err.Error(), "asleep") {
		t.Fatal(err)
	}
	x := 5
	for _, op := range []string{"tapAt", "longPress"} {
		if _, err := c.command(jsCommand{Op: op, Handle: "h", X: &x, Y: &x}); err == nil || !strings.Contains(err.Error(), "asleep") {
			t.Fatal(op, err)
		}
	}
	if data, _ := os.ReadFile(log); strings.Contains(string(data), "input") {
		t.Fatal(string(data))
	}
}

func TestJSPhoneActions(t *testing.T) {
	c, _, _, log := scanCell(t, "99")
	x, y, low := 30, 40, -1
	for _, cmd := range []jsCommand{{Op: "tapAt", X: &x, Y: &y}, {Op: "key", Key: "back"}, {Op: "longPress", X: &x, Y: &y},
		{Op: "longPress", Ref: elementRef("h", element{NodeKey: "k2"})}} {
		cmd.Handle = "h"
		if _, err := c.command(cmd); err != nil {
			t.Fatal(cmd.Op, err)
		}
	}
	for _, cmd := range []jsCommand{{Op: "tapAt", X: &x}, {Op: "tapAt", X: &low, Y: &y}, {Op: "key", Key: "power"},
		{Op: "open", URL: "no scheme"}, {Op: "longPress"}, {Op: "longPress", Ref: "gone"}} {
		cmd.Handle = "h"
		if _, err := c.command(cmd); err == nil {
			t.Fatal("accepted", cmd)
		}
	}
	if c.actions != 4 {
		t.Fatal(c.actions)
	}
	b, _ := os.ReadFile(log)
	for _, want := range []string{"tap 30 40", "KEYCODE_BACK", "swipe 30 40 30 40 800", "swipe 50 250 50 250 800"} {
		if strings.Count(string(b), want) != 1 {
			t.Fatalf("%s missing in\n%s", want, b)
		}
	}
	c.apps["h"].session = "bg"
	c.targets["bg"] = c.targets[":phone"]
	if _, err := c.command(jsCommand{Op: "key", Handle: "h", Key: "back"}); err == nil {
		t.Fatal("key on a background display")
	}
}

func TestOneWakeCheck(t *testing.T) {
	c, _, _, log := scanCell(t, "99")
	p := *c.phone
	p.awakeChecked = false
	if _, _, err := onScreen(&p, (*phone).tapText)(t.Context(), nil, tapTextIn{Query: "item 1"}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(log)
	if strings.Count(string(b), "power") != 1 || strings.Count(string(b), "tap") != 1 {
		t.Fatal(string(b))
	}
	if p.awakeChecked {
		t.Fatal("a later call would skip the check")
	}
}

func TestJSScanAPI(t *testing.T) {
	var got []string
	vm, err := newVM(func(req string) string {
		got = append(got, req)
		return `{"value":{"app":"a","handle":"h","session":"","ref":"e1"}}`
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := evalCell(vm, `const a=cord.current("a"); a.collect({pages:20,images:true}); a.scrollTo("x").longPress();
		a.tap(1,2); a.longPress(3,4); a.key("back"); a.open("https://x.com"); a.screenshot({size:500}); a.screenshot()`); err != nil {
		t.Fatal(err)
	}
	var ops []string
	for _, req := range got {
		var cmd jsCommand
		if err := json.Unmarshal([]byte(req), &cmd); err != nil {
			t.Fatal(req, err)
		}
		ops = append(ops, cmd.Op)
		if cmd.Op == "collect" && (cmd.Max != 20 || !cmd.Images || cmd.Size != 600 || cmd.Direction != "up") {
			t.Fatal(req)
		}
	}
	if s := strings.Join(ops, " "); s != "current collect scrollTo longPress tapAt longPress key open screenshot screenshot" {
		t.Fatal(s)
	}
}
