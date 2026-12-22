package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const multiDisplayUI = `<?xml version="1.0"?><displays>
<display id="3"><window type="TYPE_APPLICATION" active="true" focused="true"><hierarchy>
<node package="com.calc" text="seven" clickable="true" bounds="[2,4][20,24]"/>
<node package="com.calc" text="secret" password="true" bounds="[2,4][20,24]"/>
</hierarchy></window></display>
<display id="0">
<window type="TYPE_SYSTEM"><hierarchy><node package="com.android.systemui" text="status"/></hierarchy></window>
<window type="TYPE_APPLICATION" active="false" focused="false"><hierarchy>
<node package="com.twitter.android" text="feed" bounds="[0,0][60,80]"/>
</hierarchy></window>
</display></displays>`

func TestDisplayTree(t *testing.T) {
	for _, tc := range []struct {
		id         int
		app, label string
	}{
		{0, "com.twitter.android", "feed"}, {3, "com.calc", "seven"},
	} {
		nodes, err := windowNodes(multiDisplayUI, tc.id)
		if err != nil {
			t.Fatal(err)
		}
		els, pkg, err := elements(nodes)
		if err != nil || pkg != tc.app || len(els) == 0 || els[0].Label != tc.label || strings.Contains(formatTree(els, pkg, "", 0), "secret") {
			t.Fatalf("display %d: %q %+v %v", tc.id, pkg, els, err)
		}
	}
	for _, bad := range []string{multiDisplayUI, "<hierarchy/>", "<displays/>", `<displays><display id="1"/></displays>`} {
		if _, err := windowNodes(bad, 1); err == nil {
			t.Errorf("accepted missing display in %s", bad)
		}
	}
}

func TestDirectTree(t *testing.T) {
	adb := filepath.Join(t.TempDir(), "adb")
	script := `#!/bin/sh
read -r dex
case "$*" in
*'CordField 3 - tree') echo '{"display":3,"root":{"Pkg":"com.calc","Children":[{"Text":"seven","Clickable":"true","Bounds":"[2,4][20,24]"}]}}';;
*'CordField 4 - tree') echo '{"display":0,"root":{"Pkg":"com.main"}}';;
*) exit 1;;
esac`
	if err := os.WriteFile(adb, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	p := &phone{adb: &ADB{path: adb}, boundSerial: "phone", display: 3}
	els, pkg, err := p.dumpUI(context.Background())
	if err != nil || pkg != "com.calc" || len(els) != 1 || els[0].Label != "seven" || els[0].X != 11 || els[0].Y != 14 {
		t.Fatalf("wrong direct tree: %v %s %v", els, pkg, err)
	}
	p.display = 4
	if _, err := p.directTree(context.Background()); err == nil {
		t.Fatal("used the main display for a background tree")
	}
}

func TestCaptureID(t *testing.T) {
	const sf = `Display 0 (physical, "Primary display")
   layerFilter={layerStack=0 toInternalDisplay=true }
Display 11529215047618997415 (virtual, "scrcpy")
   layerFilter={layerStack=0 toInternalDisplay=false }
Display 11529215048043624844 (virtual, "scrcpy")
   layerFilter={layerStack=13 toInternalDisplay=false }
Display 123 (virtual, "scrcpy")
   layerFilter={layerStack=3 toInternalDisplay=false }`
	for id, want := range map[int]string{0: "0", 13: "-6917529025665926772", 3: "123"} {
		got, err := captureID(sf, id, false)
		if got != want || err != nil {
			t.Errorf("display %d: got %q %v, want %q", id, got, err, want)
		}
	}
	const withMirror = sf + `
Display 456 (virtual, "Cord")
   layerFilter={layerStack=3 toInternalDisplay=false }`
	if got, err := captureID(withMirror, 3, true); err != nil || got != "456" {
		t.Fatalf("native target %q: %v", got, err)
	}
	for _, bad := range []string{"", strings.ReplaceAll(sf, "scrcpy", "other"), sf + "\n" + strings.ReplaceAll(sf, "123 (", "456 (")} {
		if _, err := captureID(bad, 3, false); err == nil {
			t.Fatal("accepted missing or ambiguous mapping")
		}
	}
}

func TestSessionNames(t *testing.T) {
	for _, s := range []string{"", " ", "-bad", "a/b", strings.Repeat("x", 33)} {
		var in tapIn
		if err := json.Unmarshal([]byte(fmt.Sprintf(`{"session":%q}`, s)), &in); err == nil {
			t.Errorf("accepted session %q", s)
		}
	}
}

func TestDisplayLog(t *testing.T) {
	ch := make(chan int, 1)
	l := displayLog{ready: ch}
	for _, s := range []string{"New display: 123x456 (id=0)\n", "[server] INFO: New display: 720x1600/320 (id=1", "4)\n"} {
		_, _ = l.Write([]byte(s))
	}
	select {
	case id := <-ch:
		if id != 14 {
			t.Fatal(id)
		}
	default:
		t.Fatal("missed display id")
	}
}

// Exercise the actual MCP schemas and request routing through fake adb and
// scrcpy executables. No phone, network or installed tools required.
func TestBackgroundTools(t *testing.T) {
	dir := t.TempDir()
	write := func(name, script string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	write("scrcpy", `echo 'New display: 720x1600/320 (id=3)' >&2
exec /bin/sleep 45`)
	write("adb", `echo "$@" >> "$CALLS"
case "$*" in
devices*) echo "device-1 device";;
*'resolve-activity --brief'*) echo "${4##* }/.Launcher";;
"-s device-1 shell dumpsys activity"*)
echo "Display #0 (activities from top to bottom):
  topResumedActivity=ActivityRecord{aaa u0 com.twitter.android/.Main}
Display #3 (activities from top to bottom):
  topResumedActivity=ActivityRecord{bbb u0 com.calc/.Main}";;
*'uiautomator dump --windows'*) cat <<'XML'
`+multiDisplayUI+`
XML
;;
*'app_process /system/bin CordField 3 com.calc '*)
    read -r dex
    read -r value
    test -n "$dex" || exit 2
    case "$*" in
    *' insert') test "$value" = "Y29yZCDRgtC10YHRgg==" || exit 3;;
    *' clear') test -z "$value" || exit 4;;
    *) exit 5;;
    esac
    echo OK;;
*'wm size -d 3'*) echo '720x1600';;
*'dumpsys power'*) echo Awake;;
*'am start -W --display 3'*|*'input -d '*) ;;
*) echo "unexpected adb command $*" >&2; exit 1;;
esac`)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("CALLS", filepath.Join(dir, "calls"))
	p := &phone{adb: &ADB{path: filepath.Join(dir, "adb")}, sessions: &sessionPool{}}
	defer p.sessions.shutdown()
	ctx := context.Background()
	a, b := mcp.NewInMemoryTransports()
	server, err := p.server().Connect(ctx, a, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	client, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, b, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	call := func(name, args string, fail bool) string {
		t.Helper()
		res, err := client.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: json.RawMessage(args)})
		if err != nil {
			if fail {
				return ""
			}
			t.Fatal(err)
		}
		msg := res.Content[0].(*mcp.TextContent).Text
		if res.IsError != fail {
			t.Fatalf("%s %s: %s", name, args, msg)
		}
		return msg
	}
	call("tap", `{"session":"missing","x":1,"y":2}`, true)
	call("tap", `{"session":"","x":1,"y":2}`, true)
	call("open_app", `{"app":"com.calc","session":"math","no_observe":true}`, false)
	call("open_app", `{"app":"x","session":"math","no_observe":true}`, true)
	call("key", `{"session":"math","key":"home"}`, true)
	call("run", `{"session":"math","steps":[{"op":"tap_text","query":"seven"},{"op":"key","key":"back"}]}`, true)
	call("run", `{"session":"math","steps":[{"op":"ui_tree","session":"other"}]}`, true)
	call("run", `{"session":"missing","steps":[{"op":"ui_tree"}]}`, true)
	call("run", `{"session":"","steps":[{"op":"ui_tree"}]}`, true)
	if got := call("run", `{"app":"com.calc","session":"math","steps":[{"op":"wait_for","query":"seven"},{"op":"ui_tree"},{"op":"tap_text","index":0,"query":"seven"}],"changes_only":true}`, false); !strings.Contains(got, "unchanged") || !strings.Contains(got, "seven") || strings.Contains(got, "secret") || strings.Contains(got, "feed") {
		t.Fatal(got)
	}
	call("type_text", `{"session":"math","text":""}`, true)
	call("type_text", `{"session":"math","text":"cord тест","no_observe":true}`, false)
	call("clear_field", `{"session":"math","no_observe":true}`, false)
	call("type_text", `{"session":"unknown","text":"abc"}`, true)
	call("open_link", `{"session":"math","url":"https://example.com/"}`, true)
	if got := call("tap_text", `{"session":"math","query":"seven"}`, false); !strings.Contains(got, "app: com.calc") || strings.Contains(got, "feed") {
		t.Fatal(got)
	}
	if got := call("ui_tree", `{}`, false); !strings.Contains(got, "app: com.twitter.android") || strings.Contains(got, "seven") {
		t.Fatal(got)
	}
	call("swipe", `{"session":"math","direction":"up","no_observe":true}`, false)
	call("close_session", `{"session":"math"}`, false)
	call("tap", `{"session":"math","x":1,"y":2}`, true)
	call("open_app", `{"app":"x","session":"new","no_observe":true}`, true)
	if got := call("list_sessions", `{}`, false); !strings.HasPrefix(got, "0 ") {
		t.Fatal(got)
	}
	data, err := os.ReadFile(filepath.Join(dir, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	log := string(data)
	if strings.Contains(log, "cord тест") || strings.Contains(log, "Y29yZCDRgtC10YHRgg==") || strings.Count(log, "CordField 3 com.calc") != 2 {
		t.Fatal("unexpected text arguments or display")
	}
	if strings.Count(log, "shell input ") != 3 || !strings.Contains(log, "input -d 3 tap 11 14") || !strings.Contains(log, "input -d 3 swipe 360 1120 360 480 300") || strings.Count(log, "am start") != 1 {
		t.Fatal(log)
	}
}

func TestSessionPool(t *testing.T) {
	p := &phone{sessions: &sessionPool{live: make(map[string]*displaySession)}}
	for i := 1; i <= maxSessions; i++ {
		p.sessions.live[fmt.Sprint(i)] = &displaySession{name: fmt.Sprint(i), id: i, done: make(chan struct{})}
	}
	ctx := context.Background()
	if _, _, err := p.acquire(ctx, "extra", true); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("expected a limit error, got %v", err)
	}
	first, _, err := p.acquire(ctx, "1", false)
	if err != nil {
		t.Fatal(err)
	}
	defer first.busy.Unlock()
	if _, _, err := p.acquire(ctx, "1", false); err == nil {
		t.Fatal("overlapping calls on the same display")
	}
	if _, _, err := p.closeSession(ctx, nil, closeSessionIn{Session: "1"}); err == nil {
		t.Fatal("closed display during a call")
	}
	second, _, err := p.acquire(ctx, "2", false)
	if err != nil || second.id != 2 {
		t.Fatalf("another session was blocked: %v", err)
	}
	second.busy.Unlock()
	close(second.done)
	if _, _, err := p.acquire(ctx, "2", false); err == nil {
		t.Fatal("reused a dead display")
	}
	if _, err := (&phone{owner: second, boundSerial: "old"}).serial(ctx); err == nil {
		t.Fatal("used an expired target")
	}
}

func TestPhoneLock(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	lock, err := phoneLock(context.Background(), "ui")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if other, err := phoneLock(ctx, "ui"); err != context.Canceled {
		if other != nil {
			other.Close()
		}
		t.Fatalf("concurrent UI access: %v", err)
	}
}
