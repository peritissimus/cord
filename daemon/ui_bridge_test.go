package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Replace adb, including the initial dex transfer, without requiring an SDK
// or a connected phone. All request IDs are assigned by the actual transport.
func testBridge(t *testing.T, script string) (*uiBridge, *ADB, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "adb")
	log := filepath.Join(dir, "calls")
	shell := `#!/bin/sh
case "$*" in
  *"CordField serve") ;;
  *) echo unexpected >> "$LOG"; exit 1 ;;
esac
read -r dex || exit 1
test -n "$dex" || exit 1
echo "start $2" >> "$LOG"
echo CORD_UI_1
` + script
	if err := os.WriteFile(path, []byte(shell), 0700); err != nil {
		t.Fatal(err)
	}
	b := &uiBridge{}
	t.Cleanup(b.shutdown)
	return b, &ADB{path: path, env: []string{"LOG=" + log, "PATH=/bin:/usr/bin"}}, log
}

func TestUIBridgeOutOfOrder(t *testing.T) {
	// The first call cannot complete until another display's call arrives.
	b, adb, log := testBridge(t, `
read -r first
echo first >> "$LOG"
read -r second
echo '{"id":2,"display":9,"root":{"Pkg":"nine"}}'
echo '{"id":1,"display":3,"root":{"Pkg":"three"}}'
cat >/dev/null`)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	first := make(chan error, 1)
	go func() {
		r, err := b.call(ctx, adb, "only", uiRequest{Display: 3, Op: "tree"})
		if err == nil && (r.Root == nil || r.Root.Pkg != "three") {
			err = errors.New("wrong first reply")
		}
		first <- err
	}()
	for {
		data, _ := os.ReadFile(log)
		if strings.Contains(string(data), "first") {
			break
		}
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
		time.Sleep(5 * time.Millisecond)
	}
	r, err := b.call(ctx, adb, "only", uiRequest{Display: 9, Op: "tree"})
	if err != nil || r.Root == nil || r.Root.Pkg != "nine" {
		t.Fatalf("second reply: %+v %v", r, err)
	}
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(log)
	if string(data) != "start only\nfirst\n" {
		t.Fatal(string(data))
	}
	b.stopIdle()
	select {
	case <-b.phones["only"].done:
	case <-ctx.Done():
		t.Fatal("idle worker not released")
	}
}

func TestUIBridgeCancelledRead(t *testing.T) {
	b, adb, log := testBridge(t, `
read -r first
echo first >> "$LOG"
read -r second
echo '{"id":1,"display":3,"root":{"Pkg":"late"}}'
echo '{"id":2,"display":9,"root":{"Pkg":"nine"}}'
cat >/dev/null`)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	readCtx, stopRead := context.WithCancel(ctx)
	defer stopRead()
	first := make(chan error, 1)
	go func() {
		_, err := b.call(readCtx, adb, "phone", uiRequest{Display: 3, Op: "tree"})
		first <- err
	}()
	for {
		data, _ := os.ReadFile(log)
		if strings.Contains(string(data), "first") {
			break
		}
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
		time.Sleep(5 * time.Millisecond)
	}
	stopRead()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
	r, err := b.call(ctx, adb, "phone", uiRequest{Display: 9, Op: "tree"})
	if err != nil || r.Root == nil || r.Root.Pkg != "nine" {
		t.Fatalf("second display lost its connection: %+v %v", r, err)
	}
}

func TestUIBridgeWrongDisplay(t *testing.T) {
	for _, payload := range []string{`{"id":1,"display":0,"root":{"Pkg":"main"}}`, `{"id":1,"root":{"Pkg":"main"}}`, `not-json`} {
		b, adb, _ := testBridge(t, "read -r line\necho '"+payload+"'\ncat >/dev/null\n")
		r, err := b.call(context.Background(), adb, "phone", uiRequest{Display: 7, Op: "tree"})
		if err == nil || r.Root != nil {
			t.Fatalf("accepted %s", payload)
		}
	}
}

func TestUIBridgeNeverRepeatsLostGesture(t *testing.T) {
	b, adb, log := testBridge(t, `
read -r line
echo "$line" >> "$LOG"
exit 0`)
	p := phone{adb: adb, display: 3, boundSerial: "phone", sessions: &sessionPool{ui: b}}
	_, _, err := p.swipe(context.Background(), nil, swipeIn{Direction: "up", NoObserve: true})
	if err == nil || !strings.Contains(err.Error(), "unconfirmed") {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(log)
	if strings.Count(string(data), "swipe") != 1 || strings.Contains(string(data), "unexpected") {
		t.Fatal(string(data))
	}
}

func TestUICachePolicy(t *testing.T) {
	d := &displaySession{name: "s", client: "cli", done: make(chan struct{})}
	p := &phone{client: "cli", sessions: &sessionPool{live: map[string]*displaySession{"s": d}}}
	// Simulate a manual handback, then a repeated read and an action.
	d.needsReview = true
	d.canReuse = true
	var modes []string
	inspect := onScreen(p, func(target *phone, _ context.Context, _ *mcp.CallToolRequest, _ uiTreeIn) (*mcp.CallToolResult, any, error) {
		modes = append(modes, target.readMode)
		return text("read"), nil, nil
	})
	action := onScreen(p, func(target *phone, _ context.Context, _ *mcp.CallToolRequest, _ tapTextIn) (*mcp.CallToolResult, any, error) {
		modes = append(modes, target.readMode)
		return text("acted"), nil, nil
	})
	in := screenInput{Session: "s"}
	for _, step := range []string{"inspect", "inspect", "act", "inspect"} {
		var err error
		if step == "act" {
			_, _, err = action(t.Context(), nil, tapTextIn{screenInput: in})
		} else {
			_, _, err = inspect(t.Context(), nil, uiTreeIn{screenInput: in})
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if strings.Join(modes, ",") != ",peek,," {
		t.Fatal(modes)
	}
}
