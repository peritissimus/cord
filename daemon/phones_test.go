package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Two phones: a realme on a cable, and a Samsung on both a cable and Wi-Fi.
// $DEVICES holds the adb device list, so a test can change the connections.
func twoPhones(t *testing.T) (a *ADB, devices, calls string) {
	t.Helper()
	dir := t.TempDir()
	devices, calls = filepath.Join(dir, "devices"), filepath.Join(dir, "calls")
	script := `#!/bin/sh
echo "$*" >> "$CALLS"
case "$*" in
devices*) echo "List of devices attached"; cat "$DEVICES";;
"-s REALME shell getprop"*) printf 'REALME\nrealme\nRMX3241\n';;
"-s SAMSUNG shell getprop"*|"-s 10.0.0.2:"*" shell getprop"*) printf 'SAMSUNG\nsamsung\nSM-M315F\n';;
*'dumpsys power'*) echo Awake;;
*'resolve-activity --brief'*) echo com.calc/.Main;;
*'dumpsys activity'*) echo "Display #0 (activities):"; echo "Display #3 (activities):"; echo " topResumedActivity=ActivityRecord{b u0 com.calc/.Main}";;
*'pm list packages'*) echo "package:on.$2";;
*'CordDisplay') read -r dex; echo 'New display: 720x1600/320 (id=3)'; cat >/dev/null;;
*'input -d 0 '*|*'am start'*) ;;
*) echo "unexpected $*" >&2; exit 1;;
esac`
	path := filepath.Join(dir, "adb")
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	connect(t, devices, both)
	return &ADB{path: path, env: []string{"DEVICES=" + devices, "CALLS=" + calls, "PATH=/bin:/usr/bin"}}, devices, calls
}

const (
	realme = "REALME device usb:1 model:RMX3241 transport_id:1\n"
	cable  = "SAMSUNG device usb:2 model:SM_M315F transport_id:2\n"
	wifi   = "10.0.0.2:4001 device model:SM_M315F transport_id:3\n"
	both   = wifi + realme + cable
)

func connect(t *testing.T, path, list string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(list), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestResolvePhone(t *testing.T) {
	a, devices, calls := twoPhones(t)
	for _, c := range []struct{ list, want, serial, fail string }{
		{realme, "", "REALME", ""},
		{both, "", "", "several phones"},
		{both, "SAMSUNG", "SAMSUNG", ""},                                          // the cable wins
		{both, "samsung", "SAMSUNG", ""},                                          // maker
		{both, "SM_M315F", "SAMSUNG", ""},                                         // model as adb spells it
		{both, "rmx3241", "REALME", ""},                                           //
		{both, "m", "", "several"},                                                // in both names
		{both, "pixel", "", "not ready"},                                          //
		{both, "--", "", "not ready"},                                             // nothing left to compare
		{wifi + cable, "", "SAMSUNG", ""},                                         // one phone, connected twice
		{wifi, "SAMSUNG", "10.0.0.2:4001", ""},                                    // by hardware serial over Wi-Fi
		{"10.0.0.2:4002 device transport_id:9\n", "SAMSUNG", "10.0.0.2:4002", ""}, // new port
		{realme, "samsung", "", "not ready"},                                      // never another phone
		{"SAMSUNG unauthorized usb:2\n", "", "", "not authorised"},
		{realme + "SAMSUNG unauthorized usb:2\n", "", "REALME", ""},
		{realme + "10.0.0.2:4001 offline\n", "SAMSUNG", "", "not ready"},
		{"", "", "", "no phone connected"},
	} {
		connect(t, devices, c.list)
		h, err := a.resolve(t.Context(), c.want)
		if c.fail != "" {
			if err == nil || !strings.Contains(err.Error(), c.fail) {
				t.Errorf("%q in %q: got %v, %v", c.want, c.list, h, err)
			}
		} else if err != nil || h.Serial != c.serial {
			t.Errorf("%q in %q: got %v, %v", c.want, c.list, h, err)
		}
	}
	log, _ := os.ReadFile(calls)
	if n := strings.Count(string(log), "-s REALME shell getprop"); n != 1 {
		t.Errorf("asked the phone for its name %d times", n)
	}
}

func TestToolsPickPhone(t *testing.T) {
	home, err := os.MkdirTemp("/tmp", "cord-test-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	t.Setenv("HOME", home)
	t.Setenv("TMPDIR", home)
	t.Setenv("CORD_DISPLAY_BACKEND", "native")
	a, devices, calls := twoPhones(t)
	p := &phone{adb: a, client: "1", sessions: &sessionPool{}}
	defer p.sessions.shutdown()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	near, far := mcp.NewInMemoryTransports()
	server, err := p.server().Connect(ctx, near, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	client, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, far, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	call := func(name, args, want string) {
		t.Helper()
		res, err := client.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: json.RawMessage(args)})
		if err != nil {
			t.Fatal(err)
		}
		got := res.Content[0].(*mcp.TextContent).Text
		if fail := strings.HasPrefix(want, "!"); res.IsError != fail || !strings.Contains(got, strings.TrimPrefix(want, "!")) {
			t.Fatalf("%s %s: %s", name, args, got)
		}
	}
	call("list_phones", `{}`, "2 ready")
	call("tap", `{"x":1,"y":2,"no_observe":true}`, "!several phones")
	call("list_apps", `{}`, "!several phones")
	call("list_apps", `{"phone":"samsung"}`, "on.SAMSUNG")
	call("list_apps", `{"phone":"realme"}`, "on.REALME")
	call("tap", `{"phone":"samsung","x":7,"y":7,"no_observe":true}`, "tapped")

	// Work on one main screen does not block the other phone.
	p.sessions.mainScreen("SAMSUNG").Lock()
	call("tap", `{"phone":"samsung","x":8,"y":8,"no_observe":true}`, "!in progress")
	call("tap", `{"phone":"realme","x":9,"y":9,"no_observe":true}`, "tapped")
	p.sessions.mainScreen("SAMSUNG").Unlock()

	// A session stays on its phone, with or without the phone named again.
	call("open_app", `{"app":"com.calc","session":"calc","no_observe":true}`, "!several phones")
	call("open_app", `{"app":"com.calc","session":"calc","phone":"realme","no_observe":true}`, "opened")
	call("open_app", `{"app":"com.calc","session":"calc","no_observe":true}`, "opened")
	call("open_app", `{"app":"com.calc","session":"calc","phone":"samsung","no_observe":true}`, "!is on phone REALME")
	call("list_sessions", `{}`, "phone REALME")

	// Losing a phone must not send its actions to the one that is left.
	connect(t, devices, realme)
	call("tap", `{"phone":"samsung","x":6,"y":6,"no_observe":true}`, "!not ready")

	b, _ := os.ReadFile(calls)
	log := string(b)
	for _, want := range []string{"-s SAMSUNG shell input -d 0 tap 7 7", "-s REALME shell input -d 0 tap 9 9"} {
		if strings.Count(log, want) != 1 {
			t.Errorf("missing %q", want)
		}
	}
	for _, not := range []string{"tap 1 2", "tap 8 8", "tap 6 6", "-s SAMSUNG shell am start"} {
		if strings.Contains(log, not) {
			t.Errorf("unexpected %q", not)
		}
	}
}

// One script can use both phones, and the same app on each.
func TestJSTwoPhones(t *testing.T) {
	a, _, _ := twoPhones(t)
	pool := &sessionPool{}
	c := &jsCell{ctx: t.Context(), cancel: func() {}, phone: &phone{adb: a, sessions: pool}, targets: map[string]*sequence{}}
	first, second := &appBinding{pkg: "com.a", phone: "realme"}, &appBinding{pkg: "com.b", phone: "samsung"}
	for _, b := range []*appBinding{first, second} {
		if _, _, err := c.target(b, false); err != nil {
			t.Fatal(err)
		}
	}
	if got := c.targets[first.key()].phone.boundSerial + " " + c.targets[second.key()].phone.boundSerial; got != "REALME SAMSUNG" {
		t.Fatal(got)
	}
	if _, _, err := c.target(&appBinding{pkg: "com.a"}, false); err == nil || !strings.Contains(err.Error(), "several") {
		t.Fatal(err)
	}
	c.release()
	for _, id := range []string{"REALME", "SAMSUNG"} {
		if !pool.mainScreen(id).TryLock() {
			t.Fatal("lock leaked on " + id)
		}
	}
}

func TestTetherPhone(t *testing.T) {
	r, s, w := device{Serial: "R", State: "device"}, device{Serial: "S", State: "device"}, device{Serial: "10.0.0.2:4001", State: "device"}
	locked := device{Serial: "S", State: "unauthorized"}
	for _, c := range []struct {
		devs                 []device
		chosen, last, serial string
		unauthorized         bool
	}{
		{[]device{w, r}, "", "", "R", false},
		{[]device{w}, "", "", "", false},
		{[]device{r, s}, "", "S", "S", false},
		{[]device{r, s}, "S", "R", "S", false},
		{[]device{r}, "S", "R", "", false}, // never another data plan
		{[]device{r, locked}, "", "", "R", true},
		{[]device{r, locked}, "S", "", "", true},
	} {
		got, unauthorized := tetherPhone(c.devs, c.chosen, c.last)
		serial := ""
		if got != nil {
			serial = got.Serial
		}
		if serial != c.serial || unauthorized != c.unauthorized {
			t.Errorf("%+v: got %q, %v", c, serial, unauthorized)
		}
	}
}
