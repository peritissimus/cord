package main

// `cordd mcp`: a Model Context Protocol server (stdio) that lets an AI agent
// see and operate the phone Cord is connected to. It runs as the desktop user,
// never as root, and talks to the phone through the same adb as the daemon.

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/image/draw"
)

const mcpInstructions = `Tools for operating the Android phone connected to this Mac over USB (via Cord).
Workflow: call ui_tree (or screenshot) to see the screen, act with tap_text / tap / swipe / type_text / key,
then look again to confirm. Prefer tap_text and ui_tree coordinates over guessing from screenshots.
All coordinates are device pixels. Never type passwords, PINs or payment details; ask the user to do that.
Confirm with the user before sending messages, purchasing, deleting, or changing account settings.`

type phone struct {
	adb *ADB
}

func runMCP() error {
	a, err := newADB("")
	if err != nil {
		return err
	}
	p := &phone{adb: a}

	s := mcp.NewServer(&mcp.Implementation{
		Name:    "cord",
		Title:   "Cord phone control",
		Version: "1.0.0",
	}, &mcp.ServerOptions{Instructions: mcpInstructions})

	mcp.AddTool(s, &mcp.Tool{Name: "device_info",
		Description: "Phone model, Android version, battery, network type, signal, storage, screen state and the app in front."},
		p.deviceInfo)
	mcp.AddTool(s, &mcp.Tool{Name: "screenshot",
		Description: "Capture the phone screen as an image (downscaled; the text part gives the factor to convert image pixels to device pixels)."},
		p.screenshot)
	mcp.AddTool(s, &mcp.Tool{Name: "ui_tree",
		Description: "List on-screen elements (text, descriptions, ids) with device-pixel tap centres. Cheaper and more precise than a screenshot."},
		p.uiTree)
	mcp.AddTool(s, &mcp.Tool{Name: "tap",
		Description: "Tap at device-pixel coordinates."},
		p.tap)
	mcp.AddTool(s, &mcp.Tool{Name: "tap_text",
		Description: "Find an on-screen element whose text, description or id contains the query (case-insensitive) and tap its centre."},
		p.tapText)
	mcp.AddTool(s, &mcp.Tool{Name: "swipe",
		Description: "Swipe between two device-pixel points, or scroll the screen by direction (up/down/left/right)."},
		p.swipe)
	mcp.AddTool(s, &mcp.Tool{Name: "type_text",
		Description: "Type ASCII text into the focused field. Does not press Enter."},
		p.typeText)
	mcp.AddTool(s, &mcp.Tool{Name: "key",
		Description: "Press a key: home, back, recents, enter, delete, tab, escape, power, wake, sleep, volume_up, volume_down, mute, or any KEYCODE_* name."},
		p.key)
	mcp.AddTool(s, &mcp.Tool{Name: "list_apps",
		Description: "List installed app package names, optionally filtered."},
		p.listApps)
	mcp.AddTool(s, &mcp.Tool{Name: "open_app",
		Description: "Open an app by package name or a common name (e.g. chrome, gemini, settings, camera)."},
		p.openApp)

	return s.Run(context.Background(), &mcp.StdioTransport{})
}

// ---- helpers ---------------------------------------------------------------

func text(s string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
}

// serial picks the phone: the first adb device that is ready.
func (p *phone) serial(ctx context.Context) (string, error) {
	devs, err := p.adb.devices(ctx)
	if err != nil {
		return "", err
	}
	for _, d := range devs {
		if d.State == "device" {
			return d.Serial, nil
		}
	}
	for _, d := range devs {
		if d.State == "unauthorized" {
			return "", errors.New("phone is connected but not authorised: unlock it and accept the USB debugging prompt")
		}
	}
	return "", errors.New("no phone connected over adb (check the cable, USB debugging, and USB mode: File transfer)")
}

func (p *phone) sh(ctx context.Context, script string) (string, error) {
	sn, err := p.serial(ctx)
	if err != nil {
		return "", err
	}
	return p.adb.shell(ctx, sn, script)
}

func (p *phone) execOut(ctx context.Context, args ...string) ([]byte, error) {
	sn, err := p.serial(ctx)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	c := p.adb.cmd(ctx, append([]string{"-s", sn, "exec-out"}, args...)...)
	var out, errb bytes.Buffer
	c.Stdout, c.Stderr = &out, &errb
	if err := c.Run(); err != nil {
		return nil, fmt.Errorf("adb exec-out %s: %v: %s", strings.Join(args, " "), err, errb.String())
	}
	return out.Bytes(), nil
}

// ---- device_info -----------------------------------------------------------

func (p *phone) deviceInfo(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
	// Read each dumpsys fully into a variable before filtering, so an early
	// grep exit doesn't make dumpsys complain about a broken pipe.
	script := `echo "model=$(getprop ro.product.manufacturer) $(getprop ro.product.model)";` +
		`echo "android=$(getprop ro.build.version.release) (sdk $(getprop ro.build.version.sdk))";` +
		`echo "operator=$(getprop gsm.operator.alpha | tr -d ' ' | sed 's/^,//;s/,$//')";` +
		`echo "network_type=$(getprop gsm.network.type | tr ',' '\n' | grep -v Unknown | head -1)";` +
		`wm size | sed 's/Physical size: /screen=/';` +
		`B=$(dumpsys battery 2>/dev/null);` +
		`echo "battery=$(echo "$B" | grep -m1 ' level:' | sed 's/.*: //')%";` +
		`case "$(echo "$B" | grep -m1 ' status:' | sed 's/.*: //')" in 2) echo "charging=yes";; 5) echo "charging=full";; *) echo "charging=no";; esac;` +
		`T=$(dumpsys telephony.registry 2>/dev/null);` +
		`O=$(echo "$T" | grep -oE 'mOverrideNetworkType=[A-Z_0-9]+' | grep -v '=0$\|NONE$' | head -1);` +
		`[ -n "$O" ] && echo "5g_override=${O#*=}";` +
		`R=$(echo "$T" | grep -oE 'ssRsrp = -[0-9]+' | head -1 | sed 's/.*= //');` +
		`[ -n "$R" ] && echo "5g_rsrp_dbm=$R";` +
		`L=$(echo "$T" | grep -oE ' rsrp=-[0-9]+' | head -1 | sed 's/.*=//');` +
		`[ -n "$L" ] && echo "lte_rsrp_dbm=$L";` +
		`df -h /data | tail -1 | awk '{print "storage_free="$4" of "$2}';` +
		`P=$(dumpsys power 2>/dev/null); echo "$P" | grep -m1 mWakefulness= | sed 's/^ *mWakefulness=/screen_state=/';` +
		`W=$(dumpsys window 2>/dev/null); echo "$W" | grep -m1 mCurrentFocus | sed 's/^ *mCurrentFocus=/focus=/'`
	out, err := p.sh(ctx, script)
	if err != nil {
		return nil, nil, err
	}
	return text(out), nil, nil
}

// ---- screenshot ------------------------------------------------------------

type screenshotIn struct {
	MaxSide int `json:"max_side,omitempty" jsonschema:"longest side of the returned image in pixels (default 1000, max 2400)"`
}

func (p *phone) screenshot(ctx context.Context, _ *mcp.CallToolRequest, in screenshotIn) (*mcp.CallToolResult, any, error) {
	raw, err := p.execOut(ctx, "screencap", "-p")
	if err != nil {
		return nil, nil, err
	}
	src, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, nil, fmt.Errorf("decode screenshot: %w (is the screen showing protected content?)", err)
	}
	maxSide := in.MaxSide
	if maxSide <= 0 {
		maxSide = 1000
	}
	maxSide = min(maxSide, 2400)
	b := src.Bounds()
	scale := float64(maxSide) / float64(max(b.Dx(), b.Dy()))
	if scale > 1 {
		scale = 1
	}
	w, h := int(float64(b.Dx())*scale), int(float64(b.Dy())*scale)
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.CatmullRom.Scale(dst, dst.Bounds(), src, b, draw.Src, nil)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: 80}); err != nil {
		return nil, nil, err
	}
	note := fmt.Sprintf("Device screen %dx%d; image %dx%d. Device pixel = image pixel × %.4f.",
		b.Dx(), b.Dy(), w, h, 1/scale)
	return &mcp.CallToolResult{Content: []mcp.Content{
		&mcp.ImageContent{Data: buf.Bytes(), MIMEType: "image/jpeg"},
		&mcp.TextContent{Text: note},
	}}, nil, nil
}

// ---- ui_tree ---------------------------------------------------------------

type uiNode struct {
	Text      string   `xml:"text,attr"`
	Desc      string   `xml:"content-desc,attr"`
	ID        string   `xml:"resource-id,attr"`
	Class     string   `xml:"class,attr"`
	Pkg       string   `xml:"package,attr"`
	Clickable string   `xml:"clickable,attr"`
	Checked   string   `xml:"checked,attr"`
	Focused   string   `xml:"focused,attr"`
	Bounds    string   `xml:"bounds,attr"`
	Children  []uiNode `xml:"node"`
}

type element struct {
	Label     string
	ID        string
	Class     string
	Clickable bool
	Checked   bool
	Focused   bool
	X, Y      int
	Area      int
}

var boundsRE = regexp.MustCompile(`\[(\d+),(\d+)\]\[(\d+),(\d+)\]`)

func (p *phone) dumpUI(ctx context.Context) ([]element, string, error) {
	out, err := p.sh(ctx, "uiautomator dump /data/local/tmp/cord-ui.xml >/dev/null 2>&1; cat /data/local/tmp/cord-ui.xml")
	if err != nil {
		return nil, "", err
	}
	start := strings.Index(out, "<hierarchy")
	if start < 0 {
		return nil, "", errors.New("could not read the UI tree (the screen may be secure or animating; try again or use screenshot)")
	}
	var root struct {
		Nodes []uiNode `xml:"node"`
	}
	if err := xml.Unmarshal([]byte(out[start:]), &root); err != nil {
		return nil, "", fmt.Errorf("parse UI tree: %w", err)
	}
	var els []element
	pkg := ""
	var walk func(n uiNode, clickableAncestor bool)
	walk = func(n uiNode, clickableAncestor bool) {
		if pkg == "" && n.Pkg != "" {
			pkg = n.Pkg
		}
		m := boundsRE.FindStringSubmatch(n.Bounds)
		label := strings.TrimSpace(n.Text)
		if label == "" {
			label = strings.TrimSpace(n.Desc)
		} else if d := strings.TrimSpace(n.Desc); d != "" && d != label {
			label += " (" + d + ")"
		}
		click := n.Clickable == "true"
		if m != nil && (label != "" || click || n.Focused == "true") {
			x1, _ := strconv.Atoi(m[1])
			y1, _ := strconv.Atoi(m[2])
			x2, _ := strconv.Atoi(m[3])
			y2, _ := strconv.Atoi(m[4])
			if x2 > x1 && y2 > y1 {
				id := n.ID
				if i := strings.LastIndex(id, "/"); i >= 0 {
					id = id[i+1:]
				}
				cls := n.Class
				if i := strings.LastIndex(cls, "."); i >= 0 {
					cls = cls[i+1:]
				}
				els = append(els, element{
					Label: label, ID: id, Class: cls,
					Clickable: click || clickableAncestor, Checked: n.Checked == "true", Focused: n.Focused == "true",
					X: (x1 + x2) / 2, Y: (y1 + y2) / 2, Area: (x2 - x1) * (y2 - y1),
				})
			}
		}
		for _, c := range n.Children {
			walk(c, click || clickableAncestor)
		}
	}
	for _, n := range root.Nodes {
		walk(n, false)
	}
	return els, pkg, nil
}

type uiTreeIn struct {
	Filter string `json:"filter,omitempty" jsonschema:"only show elements whose label or id contains this text"`
}

func (p *phone) uiTree(ctx context.Context, _ *mcp.CallToolRequest, in uiTreeIn) (*mcp.CallToolResult, any, error) {
	els, pkg, err := p.dumpUI(ctx)
	if err != nil {
		return nil, nil, err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "app: %s\n", pkg)
	f := strings.ToLower(in.Filter)
	n := 0
	for _, e := range els {
		if e.Label == "" && e.ID == "" && !e.Focused {
			continue // bare clickable containers add noise
		}
		if f != "" && !strings.Contains(strings.ToLower(e.Label+" "+e.ID), f) {
			continue
		}
		flags := []string{}
		if e.Clickable {
			flags = append(flags, "tap")
		}
		if e.Checked {
			flags = append(flags, "checked")
		}
		if e.Focused {
			flags = append(flags, "focused")
		}
		label := e.Label
		if label == "" {
			label = "#" + e.ID
		}
		fmt.Fprintf(&b, "(%d,%d) %q %s", e.X, e.Y, label, e.Class)
		if e.ID != "" && e.Label != "" {
			fmt.Fprintf(&b, " #%s", e.ID)
		}
		if len(flags) > 0 {
			fmt.Fprintf(&b, " [%s]", strings.Join(flags, ","))
		}
		b.WriteByte('\n')
		n++
	}
	if n == 0 {
		b.WriteString("(no labelled elements; try screenshot)\n")
	}
	return text(b.String()), nil, nil
}

// ---- input -----------------------------------------------------------------

type tapIn struct {
	X int `json:"x" jsonschema:"device-pixel x"`
	Y int `json:"y" jsonschema:"device-pixel y"`
}

func (p *phone) tap(ctx context.Context, _ *mcp.CallToolRequest, in tapIn) (*mcp.CallToolResult, any, error) {
	if _, err := p.sh(ctx, fmt.Sprintf("input tap %d %d", in.X, in.Y)); err != nil {
		return nil, nil, err
	}
	return text(fmt.Sprintf("tapped (%d,%d)", in.X, in.Y)), nil, nil
}

type tapTextIn struct {
	Query string `json:"query" jsonschema:"text, description or resource id to look for"`
	Index int    `json:"index,omitempty" jsonschema:"which match to tap when several match (0-based, default 0)"`
}

func (p *phone) tapText(ctx context.Context, _ *mcp.CallToolRequest, in tapTextIn) (*mcp.CallToolResult, any, error) {
	els, _, err := p.dumpUI(ctx)
	if err != nil {
		return nil, nil, err
	}
	q := strings.ToLower(strings.TrimSpace(in.Query))
	if q == "" {
		return nil, nil, errors.New("query is empty")
	}
	var matches []element
	for _, e := range els {
		if strings.Contains(strings.ToLower(e.Label), q) || strings.EqualFold(e.ID, q) {
			matches = append(matches, e)
		}
	}
	// Exact label matches first, then tappable ones, then smaller (more specific) elements.
	sort.SliceStable(matches, func(i, j int) bool {
		ei, ej := strings.EqualFold(matches[i].Label, q), strings.EqualFold(matches[j].Label, q)
		if ei != ej {
			return ei
		}
		if matches[i].Clickable != matches[j].Clickable {
			return matches[i].Clickable
		}
		return matches[i].Area < matches[j].Area
	})
	if len(matches) == 0 {
		return nil, nil, fmt.Errorf("nothing on screen matches %q; call ui_tree to see what is there", in.Query)
	}
	if in.Index < 0 || in.Index >= len(matches) {
		return nil, nil, fmt.Errorf("index %d out of range: %d matches", in.Index, len(matches))
	}
	e := matches[in.Index]
	if _, err := p.sh(ctx, fmt.Sprintf("input tap %d %d", e.X, e.Y)); err != nil {
		return nil, nil, err
	}
	msg := fmt.Sprintf("tapped %q at (%d,%d)", e.Label, e.X, e.Y)
	if len(matches) > 1 {
		msg += fmt.Sprintf("; %d other matches (use index to pick another)", len(matches)-1)
	}
	return text(msg), nil, nil
}

type swipeIn struct {
	Direction  string `json:"direction,omitempty" jsonschema:"scroll the content: up (reveal content below), down, left, right; ignored when coordinates are given"`
	X1         int    `json:"x1,omitempty"`
	Y1         int    `json:"y1,omitempty"`
	X2         int    `json:"x2,omitempty"`
	Y2         int    `json:"y2,omitempty"`
	DurationMs int    `json:"duration_ms,omitempty" jsonschema:"gesture duration (default 300)"`
}

func (p *phone) swipe(ctx context.Context, _ *mcp.CallToolRequest, in swipeIn) (*mcp.CallToolResult, any, error) {
	d := in.DurationMs
	if d <= 0 {
		d = 300
	}
	x1, y1, x2, y2 := in.X1, in.Y1, in.X2, in.Y2
	if x1 == 0 && y1 == 0 && x2 == 0 && y2 == 0 {
		size, err := p.sh(ctx, "wm size | tail -1 | sed 's/.*: //'")
		if err != nil {
			return nil, nil, err
		}
		var w, h int
		if _, err := fmt.Sscanf(size, "%dx%d", &w, &h); err != nil {
			return nil, nil, fmt.Errorf("screen size %q: %w", size, err)
		}
		cx, cy := w/2, h/2
		switch strings.ToLower(in.Direction) {
		case "up":
			x1, y1, x2, y2 = cx, h*7/10, cx, h*3/10
		case "down":
			x1, y1, x2, y2 = cx, h*3/10, cx, h*7/10
		case "left":
			x1, y1, x2, y2 = w*8/10, cy, w*2/10, cy
		case "right":
			x1, y1, x2, y2 = w*2/10, cy, w*8/10, cy
		default:
			return nil, nil, errors.New("give a direction (up/down/left/right) or x1,y1,x2,y2")
		}
	}
	if _, err := p.sh(ctx, fmt.Sprintf("input swipe %d %d %d %d %d", x1, y1, x2, y2, d)); err != nil {
		return nil, nil, err
	}
	return text(fmt.Sprintf("swiped (%d,%d) → (%d,%d)", x1, y1, x2, y2)), nil, nil
}

type typeIn struct {
	Text string `json:"text" jsonschema:"ASCII text to type"`
}

func (p *phone) typeText(ctx context.Context, _ *mcp.CallToolRequest, in typeIn) (*mcp.CallToolResult, any, error) {
	for _, r := range in.Text {
		if r > 126 || (r < 32 && r != ' ') {
			return nil, nil, fmt.Errorf("only printable ASCII can be typed via adb (got %q)", r)
		}
	}
	// `input text` treats %s as a space; quote everything else for the device shell.
	arg := strings.ReplaceAll(in.Text, " ", "%s")
	arg = "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
	if _, err := p.sh(ctx, "input text "+arg); err != nil {
		return nil, nil, err
	}
	return text(fmt.Sprintf("typed %d characters", len(in.Text))), nil, nil
}

var keyNames = map[string]string{
	"home": "KEYCODE_HOME", "back": "KEYCODE_BACK", "recents": "KEYCODE_APP_SWITCH",
	"enter": "KEYCODE_ENTER", "delete": "KEYCODE_DEL", "backspace": "KEYCODE_DEL", "tab": "KEYCODE_TAB",
	"escape": "KEYCODE_ESCAPE", "power": "KEYCODE_POWER", "wake": "KEYCODE_WAKEUP", "sleep": "KEYCODE_SLEEP",
	"volume_up": "KEYCODE_VOLUME_UP", "volume_down": "KEYCODE_VOLUME_DOWN", "mute": "KEYCODE_VOLUME_MUTE",
	"search": "KEYCODE_SEARCH", "menu": "KEYCODE_MENU",
}

var keycodeRE = regexp.MustCompile(`^KEYCODE_[A-Z0-9_]+$`)

type keyIn struct {
	Key    string `json:"key" jsonschema:"key name such as home, back, enter, or a KEYCODE_* constant"`
	Repeat int    `json:"repeat,omitempty" jsonschema:"press this many times (default 1, max 50)"`
}

func (p *phone) key(ctx context.Context, _ *mcp.CallToolRequest, in keyIn) (*mcp.CallToolResult, any, error) {
	code, ok := keyNames[strings.ToLower(in.Key)]
	if !ok {
		code = strings.ToUpper(in.Key)
		if !keycodeRE.MatchString(code) {
			return nil, nil, fmt.Errorf("unknown key %q", in.Key)
		}
	}
	n := min(max(in.Repeat, 1), 50)
	if _, err := p.sh(ctx, "input keyevent "+strings.TrimSpace(strings.Repeat(code+" ", n))); err != nil {
		return nil, nil, err
	}
	return text(fmt.Sprintf("pressed %s ×%d", code, n)), nil, nil
}

// ---- apps ------------------------------------------------------------------

type listAppsIn struct {
	Filter string `json:"filter,omitempty" jsonschema:"only packages containing this text"`
	System bool   `json:"system,omitempty" jsonschema:"include system apps (default: user-installed only)"`
}

func (p *phone) packages(ctx context.Context, system bool) ([]string, error) {
	cmd := "pm list packages -3"
	if system {
		cmd = "pm list packages"
	}
	out, err := p.sh(ctx, cmd)
	if err != nil {
		return nil, err
	}
	var pkgs []string
	for _, l := range strings.Split(out, "\n") {
		if s, ok := strings.CutPrefix(strings.TrimSpace(l), "package:"); ok {
			pkgs = append(pkgs, s)
		}
	}
	sort.Strings(pkgs)
	return pkgs, nil
}

func (p *phone) listApps(ctx context.Context, _ *mcp.CallToolRequest, in listAppsIn) (*mcp.CallToolResult, any, error) {
	pkgs, err := p.packages(ctx, in.System)
	if err != nil {
		return nil, nil, err
	}
	f := strings.ToLower(in.Filter)
	var keep []string
	for _, s := range pkgs {
		if f == "" || strings.Contains(strings.ToLower(s), f) {
			keep = append(keep, s)
		}
	}
	return text(fmt.Sprintf("%d apps\n%s", len(keep), strings.Join(keep, "\n"))), nil, nil
}

var appAliases = map[string]string{
	"gemini": "com.google.android.apps.bard", "chrome": "com.android.chrome",
	"gmail": "com.google.android.gm", "maps": "com.google.android.apps.maps",
	"youtube": "com.google.android.youtube", "play store": "com.android.vending", "playstore": "com.android.vending",
	"messages": "com.google.android.apps.messaging", "phone": "com.google.android.dialer",
	"photos": "com.google.android.apps.photos", "camera": "com.oplus.camera", "settings": "com.android.settings",
	"whatsapp": "com.whatsapp", "calendar": "com.google.android.calendar", "drive": "com.google.android.apps.docs",
}

var pkgRE = regexp.MustCompile(`^[A-Za-z][\w]*(\.[A-Za-z_][\w]*)+$`)

type openAppIn struct {
	App string `json:"app" jsonschema:"package name (com.example.app) or a common app name"`
}

func (p *phone) openApp(ctx context.Context, _ *mcp.CallToolRequest, in openAppIn) (*mcp.CallToolResult, any, error) {
	name := strings.ToLower(strings.TrimSpace(in.App))
	pkg := ""
	switch {
	case appAliases[name] != "":
		pkg = appAliases[name]
	case pkgRE.MatchString(in.App):
		pkg = in.App
	default:
		pkgs, err := p.packages(ctx, true)
		if err != nil {
			return nil, nil, err
		}
		key := strings.ReplaceAll(name, " ", "")
		var hits []string
		for _, s := range pkgs {
			if strings.Contains(strings.ToLower(s), key) {
				hits = append(hits, s)
			}
		}
		switch len(hits) {
		case 0:
			return nil, nil, fmt.Errorf("no installed package matches %q; use list_apps", in.App)
		case 1:
			pkg = hits[0]
		default:
			return nil, nil, fmt.Errorf("%q is ambiguous, pass one of: %s", in.App, strings.Join(hits, ", "))
		}
	}
	out, err := p.sh(ctx, "monkey -p "+pkg+" -c android.intent.category.LAUNCHER 1 2>&1")
	if err != nil || strings.Contains(out, "No activities found") || strings.Contains(out, "aborted") {
		return nil, nil, fmt.Errorf("could not open %s: %s", pkg, strings.TrimSpace(out))
	}
	return text("opened " + pkg), nil, nil
}
