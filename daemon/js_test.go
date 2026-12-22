package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestJSCells(t *testing.T) {
	calls := 0
	vm, err := newVM(func(req string) string {
		calls++
		var cmd jsCommand
		if err := json.Unmarshal([]byte(req), &cmd); err != nil {
			t.Fatal(err)
		}
		switch cmd.Op {
		case "app":
			if !cmd.Background || cmd.App != "twitter" {
				t.Fatal(cmd)
			}
			return `{"value":{"app":"com.twitter.android","handle":"test","session":"tab"}}`
		case "find":
			if cmd.Query != "Reply" || cmd.Handle != "test" {
				t.Fatal(cmd)
			}
			return `{"value":{"ref":"e1"}}`
		case "click":
			if cmd.Ref != "e1" {
				t.Fatal(cmd)
			}
			return `{"value":null}`
		case "fill":
			if cmd.Text == nil || *cmd.Text != "i'd say 🍀" {
				t.Fatal(cmd)
			}
			return `{"value":{"length":10}}`
		}
		t.Fatal(cmd)
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range [][2]string{
		{"const x=await cord.app('twitter',{background:true});x.session", "tab"},
		{"const b=x.find('Reply');b.ref", "e1"}, {"await b.tap()", "null"},
		{"(await x.editor.fill(\"i'd say 🍀\")).length", "10"},
		{"let n=5;function get(){return n} n++; get()", "6"},
		{"n++; await Promise.resolve(get())", "7"},
		{"let __v=2", "undefined"},
		{"__v++;__v", "3"},
		{"[typeof require,typeof process,typeof fetch,typeof transport]", `["undefined","undefined","undefined","undefined"]`},
	} {
		got, err := evalCell(vm, tc[0])
		if err != nil || got != tc[1] {
			t.Fatalf("%s: %q %v", tc[0], got, err)
		}
	}
	for _, bad := range []string{"cord.current('twitter',{session:''})", "cord.app('twitter',{backround:true})", "x.editor.fill('\\uD800')", "x.editor.replace('a')", "const", "await new Promise(()=>{})", "throw Error('stop')"} {
		if _, err := evalCell(vm, bad); err == nil {
			t.Fatal(bad)
		}
	}
	if calls != 4 {
		t.Fatal(calls)
	}
	other, _ := newVM(func(string) string { return "" })
	if got, _ := evalCell(other, "typeof x"); got != "undefined" {
		t.Fatal("cross client leak")
	}
}

func TestReferences(t *testing.T) {
	e := element{NodeKey: "window/view/label", Label: "tap", X: 40}
	ref := elementRef("a", e)
	e.X = 80
	if got, err := resolveRef("a", ref, []element{e}); err != nil || got.X != 80 {
		t.Fatal(got, err)
	}
	for _, items := range [][]element{nil, {e, e}, {{NodeKey: "new"}}, {{Password: true, NodeKey: e.NodeKey}}} {
		if _, err := resolveRef("a", ref, items); err == nil {
			t.Fatal("accepted stale or ambiguous ref")
		}
	}
	if _, err := resolveRef("b", ref, []element{e}); err == nil {
		t.Fatal("used wrong handle")
	}
}

func TestEditPlan(t *testing.T) {
	s := fieldState{"one", "a🍀 b b", 0, 0}
	h := editorHistory{}
	apply := func(input string, want string, start, end int) {
		t.Helper()
		var cmd jsCommand
		if err := json.Unmarshal([]byte(input), &cmd); err != nil {
			t.Fatal(err)
		}
		next, err := h.plan(s, cmd)
		if want == "error" {
			if err == nil {
				t.Fatal(input)
			}
			return
		}
		if err != nil || next.Text != want || next.Start != start || next.End != end {
			t.Fatalf("%s: %+v %v", input, next, err)
		}
		h.commit(s, next, cmd.Op)
		s = next
	}
	apply(`{"op":"select","start":2,"end":3}`, "error", 0, 0)
	apply(`{"op":"selectText","query":"🍀"}`, s.Text, 1, 3)
	apply(`{"op":"insert","text":"é"}`, "aé b b", 2, 2)
	apply(`{"op":"replace","query":"b","text":"c"}`, "error", 0, 0)
	apply(`{"op":"replace","query":"b","text":"c","index":1}`, "aé b c", 6, 6)
	apply(`{"op":"undo"}`, "aé b b", 2, 2)
	apply(`{"op":"undo"}`, "a🍀 b b", 1, 3)
	apply(`{"op":"moveToEnd"}`, s.Text, 7, 7)
	apply(`{"op":"fill","text":"new"}`, "new", 3, 3)
	s.Text = "user edit"
	apply(`{"op":"undo"}`, "error", 0, 0)
	s.Key = "two"
	apply(`{"op":"fill","text":"x"}`, "error", 0, 0)
}

func TestJSFocusLoss(t *testing.T) {
	b, adb, _ := testBridge(t, `read -r line
echo '{"id":1,"display":0,"result":"OK","field":{"key":"a","text":"hello","start":0,"end":0}}'
read -r line
echo '{"id":2,"display":0,"result":"field or selection changed before edit"}'
cat >/dev/null`)
	s := sequence{phone: &phone{sessions: &sessionPool{ui: b}, adb: adb, boundSerial: "phone"}, app: "com.test"}
	h := editorHistory{}
	str := "example"
	_, err := s.edit(t.Context(), &h, jsCommand{Op: "fill", Text: &str})
	if err == nil || !strings.Contains(err.Error(), "changed") || len(h.undo) != 0 {
		t.Fatal(err)
	}
}

func TestJSLease(t *testing.T) {
	d := &displaySession{serial: "device", id: 1, name: "a", client: "test", done: make(chan struct{})}
	p := &phone{client: "test", sessions: &sessionPool{live: map[string]*displaySession{"a": d}}}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	c := jsCell{phone: p, ctx: ctx, cancel: cancel, targets: map[string]*sequence{}}
	b := appBinding{session: "a", pkg: "com.test", serial: d.serial, lifetime: make(chan struct{})}
	if _, _, err := c.target(&b, false); err == nil {
		t.Fatal("accepted replacement")
	}
	b.lifetime = d.done
	d.needsReview = true
	if _, _, err := c.target(&b, false); err == nil {
		t.Fatal("handback review bypassed")
	}
	d.needsReview = false
	d.reviewEpoch++
	if _, _, err := c.target(&b, false); err == nil {
		t.Fatal("accepted pre-handback handle")
	}
	b.reviewEpoch = d.reviewEpoch
	if _, _, err := c.target(&b, false); err != nil {
		t.Fatal(err)
	}
	if err := p.takeOver(d); err == nil || !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatal("takeover failed")
	}
	c.release()
	if !d.busy.TryLock() {
		t.Fatal("lock leaked")
	}
	d.busy.Unlock()
}
