package main

// `cordd mcp`: a Model Context Protocol server (stdio) that lets an AI agent
// see and operate the phone Cord is connected to. It runs as the desktop user,
// never as root, and talks to the phone through the same adb as the daemon.

import (
	"bytes"
	"context"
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

const mcpInstructions = `Tools for operating the Android phones connected to this Mac over USB or Wi-Fi (via Cord).
Omit phone for the default phone. For another, pass its key from list_phones on EVERY call. If a phone is not ready, never switch to a different one without asking the user. A named session belongs to the phone it was opened on.
Use js for persistent JavaScript app handles, accessibility references, native cursor control and conditional workflows. To compare or choose between many items, scan them with collect in one js call, then decide once. Never evaluate text from the UI as code. Inspect before retrying any failed action.
Prefer run for predictable steps on one screen. It waits for named targets and stops at the first failure. Use ui_tree steps to keep intermediate screens. Split the sequence before any action needing user confirmation. Inspect partial results before retrying.
For exact text on either display use set_text (replace) or run with type_text (insert). Both bypass keyboard autocorrect and verify the field without submitting.
Workflow: call ui_tree (or screenshot) to see the screen, then act with tap_text / tap / swipe / type_text / key.
Individual actions return the updated screen. Pass no_observe=true on individual actions to skip that. Use wait_for while an app loads and scroll_to for items further down a list.
Before using an app, call app_notes for tested links, screen facts and limits. If the notes don't match the screen, trust the screen.
To reach a specific screen in an app, try open_link with a deep link first (app_links shows what the app accepts), then finish in the UI.
Prefer tap_text and ui_tree coordinates over guessing from screenshots. All coordinates are device pixels.
Omit session for the main display (wakes automatically). For background work, open_app with a session name creates a hidden display.
Pass that same session on EVERY subsequent action and observation. Use list_sessions and close_session when finished. Only use persistent=true if the user wants a session kept across restarts. Use resume_session to reconnect. Never act during manual takeover.
Avoid apps already in use on another display. Background launches and touches may change keyboard focus. Never retry a failed background action on the main screen.
In a background session, tap the editable field first. type_text and clear_field edit it directly only while that window retains focus. If focus moves, stop and wait for the user. key is disabled. Password fields are masked in ui_tree.
Never type passwords, PINs, OTPs or payment details; ask the user to do that.
Confirm with the user before sending messages, purchasing, deleting, or changing account settings.`

type phone struct {
	runtime       *jsRuntime
	awakeChecked  bool
	captureID     string // compositor ID, reused within one call
	previous      *runSnapshot
	readMode      string
	adb           *ADB
	sessions      *sessionPool
	want          string // phone named by the caller, empty for the only one
	phoneID       string
	boundSerial   string
	display       int
	owner         *displaySession
	client, agent string
	persistent    bool
}

func (p *phone) server() *mcp.Server {
	p.previous = &runSnapshot{}
	p.runtime = &jsRuntime{}
	s := mcp.NewServer(&mcp.Implementation{
		Name:    "cord",
		Title:   "Cord phone control",
		Version: "1.11.0",
	}, &mcp.ServerOptions{Instructions: mcpInstructions})

	mcp.AddTool(s, &mcp.Tool{Name: "js", Description: `Persistent JavaScript, no shell. Example: const a=await cord.app("settings",{background:true}); await a.snapshot(). Use cord.current("x") to bind without launching. Options session, background and phone. a.find(query,{exact,index,timeout}).tap(), a.ref(ref).read(), a.waitFor(query,{gone:true}), a.exists(query), a.swipe("up") scrolls and stops, a.flick("left",{x,y}) is a fast fling for games, cards and pagers, element.tap({expect:"text"}) waits for a result and fails as uncertain without tapping again, a.snapshot({fresh:true}), a.screenshot({size:600}), a.close() for named displays. a.collect({pages:20,direction:"up",images:true}) scrolls a list and returns the new text of each page (plus small images) in one call, a.scrollTo(query,{direction,max}) returns the element, a.open(url), a.tap(x,y), a.longPress(x,y), element.longPress(), a.key("back") on the main display. a.editor.read(), fill(text), insert(text), clear(), select(start,end), selectText(text,index), moveTo(offset), moveToEnd(), replace(old,new,index), undo(). UTF-16 offsets. Last expression and console.log returned. 32 actions, 120 device calls and 24 screenshots (3 over 800px) per cell. Stop before any step needing confirmation. Never type secrets.`}, p.js)

	// Looking
	mcp.AddTool(s, &mcp.Tool{Name: "list_phones",
		Description: "List the phones with their key, model, serial and connection, and which is the default. Pass a key as phone to other tools."},
		p.listPhones)
	mcp.AddTool(s, &mcp.Tool{Name: "device_info",
		Description: "Phone model, Android version, battery, network type, signal, storage, screen state and the app in front."},
		p.deviceInfo)
	mcp.AddTool(s, &mcp.Tool{Name: "screenshot",
		Description: "Capture the phone screen as an image (downscaled; the text part gives the factor to convert image pixels to device pixels)."},
		onScreen(p, (*phone).screenshot))
	mcp.AddTool(s, &mcp.Tool{Name: "ui_tree",
		Description: "List on-screen elements (text, descriptions, ids) with device-pixel tap centres. Cheaper and more precise than a screenshot."},
		onScreen(p, (*phone).uiTree))
	mcp.AddTool(s, &mcp.Tool{Name: "wait_for",
		Description: "Wait until an element whose text, description or id contains the query appears (or, with gone=true, disappears). Use while apps load instead of sleeping."},
		onScreen(p, (*phone).waitFor))

	mcp.AddTool(s, &mcp.Tool{Name: "run",
		Description: "Execute 1–16 structured steps in order on one display (30s total). Optional app pins the package. Launch only as step 1 with app. Stops on error or app change. Returns progress and the final UI plus any ui_tree checkpoints. Direct edits never submit. Use only for approved steps. Never replay a partially completed batch."}, onScreen(p, (*phone).run))
	mcp.AddTool(s, &mcp.Tool{Name: "set_text",
		Description: "Replace the focused field on either display with exact Unicode text, bypassing autocorrect. Verifies readback, never presses Enter or edits password fields."}, onScreen(p, (*phone).setText))

	// Acting (each returns the updated screen unless no_observe is set)
	mcp.AddTool(s, &mcp.Tool{Name: "tap",
		Description: "Tap at device-pixel coordinates."},
		onScreen(p, (*phone).tap))
	mcp.AddTool(s, &mcp.Tool{Name: "tap_text",
		Description: "Find an on-screen element whose text, description or id contains the query (case-insensitive) and tap its centre."},
		onScreen(p, (*phone).tapText))
	mcp.AddTool(s, &mcp.Tool{Name: "long_press",
		Description: "Long-press an element found by query, or at device-pixel coordinates (menus, selection, drag handles)."},
		onScreen(p, (*phone).longPress))
	mcp.AddTool(s, &mcp.Tool{Name: "swipe",
		Description: "Swipe between two device-pixel points, or scroll the screen by direction (up/down/left/right)."},
		onScreen(p, (*phone).swipe))
	mcp.AddTool(s, &mcp.Tool{Name: "scroll_to",
		Description: "Scroll until an element matching the query is on screen, optionally tapping it. Stops at the end of the list."},
		onScreen(p, (*phone).scrollTo))
	mcp.AddTool(s, &mcp.Tool{Name: "type_text",
		Description: "In a background session, insert Unicode text directly into the focused editable field while its window has focus. No submit or key events. On the main screen, type ASCII. A \\n in the text presses Enter (a new line in a multi-line field such as a post composer; it may submit a single-line field). Use clear_field first to replace existing text."},
		onScreen(p, (*phone).typeText))
	mcp.AddTool(s, &mcp.Tool{Name: "clear_field",
		Description: "Delete all text in the focused input field. Background sessions require a focused non-password field."},
		onScreen(p, (*phone).clearField))
	mcp.AddTool(s, &mcp.Tool{Name: "key",
		Description: "Press a key: home, back, recents, enter, delete, tab, escape, power, wake, sleep, volume_up, volume_down, mute, or any KEYCODE_* name."},
		onScreen(p, (*phone).key))
	mcp.AddTool(s, &mcp.Tool{Name: "list_apps",
		Description: "List installed app package names, optionally filtered."},
		p.listApps)
	mcp.AddTool(s, &mcp.Tool{Name: "open_app",
		Description: "Open an app by package name or a common name (e.g. chrome, gemini, settings, camera). Supply session to create or reuse a hidden display (up to five per client)."},
		onScreen(p, (*phone).openApp))
	mcp.AddTool(s, &mcp.Tool{Name: "open_link",
		Description: "Open a URL or deep link (https://…, scheme://…) as an Android VIEW intent, optionally in a specific app. " +
			"Jumps straight to a screen (a search, a product, a pre-filled ride) instead of navigating there by taps. Use app_links to find what an app accepts. In an existing background session, specify app."},
		onScreen(p, (*phone).openLink))
	mcp.AddTool(s, &mcp.Tool{Name: "app_links",
		Description: "List the deep-link schemes, hosts and paths an installed app handles, for building open_link URLs."},
		p.appLinks)

	mcp.AddTool(s, &mcp.Tool{Name: "app_notes",
		Description: "Tested notes for an app: links that jump to a screen, how its lists read, and what doesn't work. Omit app to list the apps covered."},
		p.appNotes)

	mcp.AddTool(s, &mcp.Tool{Name: "list_sessions", Description: "List attached displays and detached persistent sessions available to resume."}, p.listSessions)
	mcp.AddTool(s, &mcp.Tool{Name: "resume_session", Description: "Reattach a detached persistent session from this client type. Inspect ui_tree or screenshot before acting."}, p.resumeSession)
	mcp.AddTool(s, &mcp.Tool{Name: "close_session", Description: "Close a background display and destroy the activities on it. Unsaved work may be lost."}, p.closeSession)
	return s
}

// ---- helpers ---------------------------------------------------------------

func text(s string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
}

// serial is the adb name of the phone this call acts on.
func (p *phone) serial(ctx context.Context) (string, error) {
	h, err := p.handset(ctx)
	return h.Serial, err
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

func (p *phone) isAwake(ctx context.Context) (bool, error) {
	out, err := p.sh(ctx, `P=$(dumpsys power 2>/dev/null); echo "$P" | grep -m1 -o 'mWakefulness=[A-Za-z]*'`)
	return strings.Contains(out, "Awake"), err
}

// ensureAwake wakes the screen if it is asleep, so taps and screenshots don't
// land on a black display. It reports whether it had to wake the phone.
func (p *phone) ensureAwake(ctx context.Context) (bool, error) {
	if p.display != 0 || p.awakeChecked {
		return false, nil
	}
	sn, err := p.serial(ctx)
	if err != nil {
		return false, err
	}
	if p.sessions.recentlyAwake(sn) {
		p.awakeChecked = true
		return false, nil
	}
	awake, err := p.isAwake(ctx)
	if err != nil {
		return false, err
	}
	// onScreen hands each call its own copy, so this lasts for one call.
	if awake {
		p.awakeChecked = true
		p.sessions.setAwake(sn, true)
		return false, nil
	}
	if _, err := p.sh(ctx, "input -d 0 keyevent KEYCODE_WAKEUP"); err != nil {
		return false, err
	}
	time.Sleep(700 * time.Millisecond)
	p.awakeChecked = true
	return true, nil
}

// act wakes the phone, runs an input command, and (unless noObserve) returns
// the screen as it looks afterwards so the agent can confirm the result.
func (p *phone) act(ctx context.Context, cmd, msg string, noObserve bool) (*mcp.CallToolResult, any, error) {
	woke, err := p.ensureAwake(ctx)
	if err != nil {
		return nil, nil, err
	}
	if cmd != "" {
		if _, err := p.sh(ctx, cmd); err != nil {
			return nil, nil, err
		}
	}
	if woke {
		msg = "(woke the screen first) " + msg
	}
	if noObserve {
		return text(msg), nil, nil
	}
	if p.readMode == "" {
		p.readMode = "after"
	}
	return text(msg + "\n\n--- screen now ---\n" + p.observe(ctx)), nil, nil
}

func (p *phone) observe(ctx context.Context) string {
	els, pkg, err := p.dumpUI(ctx)
	if err != nil {
		return "(could not read the screen: " + err.Error() + ")"
	}
	return formatTree(els, pkg, "", 70)
}

// ---- device_info -----------------------------------------------------------

func (p *phone) deviceInfo(ctx context.Context, _ *mcp.CallToolRequest, in phoneInput) (*mcp.CallToolResult, any, error) {
	h, err := p.on(in).handset(ctx)
	if err != nil {
		return nil, nil, err
	}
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
		`dumpsys window displays 2>/dev/null | sed -n '/Display: mDisplayId=0 /,/Display: mDisplayId=/s/^ *mFocusedApp=/focus=/p'`
	out, err := p.adb.shell(ctx, h.Serial, script)
	if err != nil {
		return nil, nil, err
	}
	return text("phone=" + p.adb.label(h.ID) + "\nserial=" + h.ID + "\n" + out), nil, nil
}

// ---- screenshot ------------------------------------------------------------

type screenshotIn struct {
	screenInput
	MaxSide int `json:"max_side,omitempty" jsonschema:"longest side of the returned image in pixels (default 1000, max 2400)"`
}

func (p *phone) screenshot(ctx context.Context, _ *mcp.CallToolRequest, in screenshotIn) (*mcp.CallToolResult, any, error) {
	woke, err := p.ensureAwake(ctx)
	if err != nil {
		return nil, nil, err
	}
	raw, err := p.capture(ctx)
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
	scale := min(float64(maxSide)/float64(max(b.Dx(), b.Dy())), 1)
	w, h := int(float64(b.Dx())*scale), int(float64(b.Dy())*scale)
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.CatmullRom.Scale(dst, dst.Bounds(), src, b, draw.Src, nil)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: 80}); err != nil {
		return nil, nil, err
	}
	note := fmt.Sprintf("Device screen %dx%d; image %dx%d. Device pixel = image pixel × %.4f.",
		b.Dx(), b.Dy(), w, h, 1/scale)
	if woke {
		note = "(woke the screen first) " + note
	}
	return &mcp.CallToolResult{Content: []mcp.Content{
		&mcp.ImageContent{Data: buf.Bytes(), MIMEType: "image/jpeg"},
		&mcp.TextContent{Text: note},
	}}, nil, nil
}

// ---- UI tree ---------------------------------------------------------------

type uiNode struct {
	NodeKey   string   `xml:"-"`
	Editable  bool     `xml:"-"`
	Text      string   `xml:"text,attr"`
	Desc      string   `xml:"content-desc,attr"`
	ID        string   `xml:"resource-id,attr"`
	Class     string   `xml:"class,attr"`
	Pkg       string   `xml:"package,attr"`
	Clickable string   `xml:"clickable,attr"`
	Checked   string   `xml:"checked,attr"`
	Focused   string   `xml:"focused,attr"`
	Password  string   `xml:"password,attr"`
	Bounds    string   `xml:"bounds,attr"`
	Children  []uiNode `xml:"node"`
}

type element struct {
	NodeKey   string
	Editable  bool
	Label     string
	ID        string
	Class     string
	Clickable bool
	Checked   bool
	Focused   bool
	Password  bool
	TextLen   int // length of the raw text (for clearing fields)
	X, Y      int
	Area      int
}

var boundsRE = regexp.MustCompile(`\[(\d+),(\d+)\]\[(\d+),(\d+)\]`)

func (p *phone) dumpUI(ctx context.Context) ([]element, string, error) {
	nodes, err := p.displayNodes(ctx)
	if err != nil {
		return nil, "", err
	}
	return elements(nodes)
}

// Some translations wrap labels in invisible direction marks, which break
// exact matches. Joiners stay, because Indian scripts and emoji need them.
var hiddenMarks = regexp.MustCompile("[\u200e\u200f\u202a-\u202e\u2066-\u2069\ufeff]")

func labelText(s string) string { return strings.TrimSpace(hiddenMarks.ReplaceAllString(s, "")) }

func elements(nodes []uiNode) ([]element, string, error) {
	var els []element
	pkg := ""
	var walk func(n uiNode, clickableAncestor bool)
	walk = func(n uiNode, clickableAncestor bool) {
		if pkg == "" && n.Pkg != "" {
			pkg = n.Pkg
		}
		m := boundsRE.FindStringSubmatch(n.Bounds)
		password := n.Password == "true"
		label := labelText(n.Text)
		if password {
			label = "•••• (password field)" // never let the contents leave the phone
		} else if label == "" {
			label = labelText(n.Desc)
		} else if d := labelText(n.Desc); d != "" && d != label {
			label += " (" + d + ")"
		}
		click := n.Clickable == "true"
		if m != nil && (label != "" || click || n.Focused == "true" || n.Editable) {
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
					Label: label, ID: id, Class: cls, NodeKey: n.NodeKey, Editable: n.Editable,
					Clickable: click || clickableAncestor, Checked: n.Checked == "true",
					Focused: n.Focused == "true", Password: password, TextLen: len([]rune(n.Text)),
					X: (x1 + x2) / 2, Y: (y1 + y2) / 2, Area: (x2 - x1) * (y2 - y1),
				})
			}
		}
		for _, c := range n.Children {
			walk(c, click || clickableAncestor)
		}
	}
	for _, n := range nodes {
		walk(n, false)
	}
	return els, pkg, nil
}

// formatTree renders elements one per line: (x,y) "label" Class #id [flags].
// limit caps the number of lines (0 = no cap).
func formatTree(els []element, pkg, filter string, limit int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "app: %s\n", pkg)
	f := strings.ToLower(filter)
	n, more := 0, 0
	for _, e := range els {
		if e.Label == "" && e.ID == "" && !e.Focused {
			continue // bare clickable containers add noise
		}
		if f != "" && !strings.Contains(strings.ToLower(e.Label+" "+e.ID), f) {
			continue
		}
		if limit > 0 && n >= limit {
			more++
			continue
		}
		var flags []string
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
	if more > 0 {
		fmt.Fprintf(&b, "… %d more (call ui_tree with a filter)\n", more)
	}
	return b.String()
}

// findMatches returns elements whose label contains q or whose id equals q,
// best first: exact label, then tappable, then smallest (most specific).
func findMatches(els []element, query string) []element {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return nil
	}
	var m []element
	for _, e := range els {
		if strings.Contains(strings.ToLower(e.Label), q) || strings.EqualFold(e.ID, q) {
			m = append(m, e)
		}
	}
	sort.SliceStable(m, func(i, j int) bool {
		ei, ej := strings.EqualFold(m[i].Label, q), strings.EqualFold(m[j].Label, q)
		if ei != ej {
			return ei
		}
		if m[i].Clickable != m[j].Clickable {
			return m[i].Clickable
		}
		return m[i].Area < m[j].Area
	})
	return m
}

func pick(matches []element, query string, index int) (element, string, error) {
	if len(matches) == 0 {
		return element{}, "", fmt.Errorf("nothing on screen matches %q; call ui_tree to see what is there", query)
	}
	if index < 0 || index >= len(matches) {
		return element{}, "", fmt.Errorf("index %d out of range: %d matches", index, len(matches))
	}
	note := ""
	if len(matches) > 1 {
		note = fmt.Sprintf("; %d other matches (use index to pick another)", len(matches)-1)
	}
	return matches[index], note, nil
}

type uiTreeIn struct {
	screenInput
	Filter string `json:"filter,omitempty" jsonschema:"only show elements whose label or id contains this text"`
}

func (p *phone) uiTree(ctx context.Context, _ *mcp.CallToolRequest, in uiTreeIn) (*mcp.CallToolResult, any, error) {
	woke, err := p.ensureAwake(ctx)
	if err != nil {
		return nil, nil, err
	}
	els, pkg, err := p.dumpUI(ctx)
	if err != nil {
		return nil, nil, err
	}
	out := formatTree(els, pkg, in.Filter, 0)
	if woke {
		out = "(woke the screen first)\n" + out
	}
	return text(out), nil, nil
}

type waitForIn struct {
	screenInput
	Query    string  `json:"query" jsonschema:"text, description or id to wait for"`
	Gone     bool    `json:"gone,omitempty" jsonschema:"wait for it to disappear instead"`
	TimeoutS float64 `json:"timeout_s,omitempty" jsonschema:"give up after this many seconds (default 10, max 60)"`
}

func (p *phone) waitFor(ctx context.Context, _ *mcp.CallToolRequest, in waitForIn) (*mcp.CallToolResult, any, error) {
	if strings.TrimSpace(in.Query) == "" {
		return nil, nil, errors.New("query is empty")
	}
	if _, err := p.ensureAwake(ctx); err != nil {
		return nil, nil, err
	}
	timeout := in.TimeoutS
	if timeout <= 0 {
		timeout = 10
	}
	deadline := time.Now().Add(time.Duration(min(timeout, 60) * float64(time.Second)))
	start := time.Now()
	var els []element
	var pkg string
	for {
		var err error
		els, pkg, err = p.dumpUI(ctx)
		if err == nil {
			found := len(findMatches(els, in.Query)) > 0
			if found != in.Gone {
				verb := "appeared"
				if in.Gone {
					verb = "is gone"
				}
				return text(fmt.Sprintf("%q %s after %.1fs\n\n--- screen now ---\n%s",
					in.Query, verb, time.Since(start).Seconds(), formatTree(els, pkg, "", 70))), nil, nil
			}
		}
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		if time.Now().After(deadline) {
			if err != nil {
				return nil, nil, err
			}
			state := "did not appear"
			if in.Gone {
				state = "is still there"
			}
			return nil, nil, fmt.Errorf("%q %s after %.0fs; screen now:\n%s", in.Query, state, timeout, formatTree(els, pkg, "", 70))
		}
		time.Sleep(150 * time.Millisecond)
	}
}

// ---- input -----------------------------------------------------------------

type tapIn struct {
	screenInput
	X         int  `json:"x" jsonschema:"device-pixel x"`
	Y         int  `json:"y" jsonschema:"device-pixel y"`
	NoObserve bool `json:"no_observe,omitempty" jsonschema:"don't return the updated screen"`
}

func (p *phone) tap(ctx context.Context, _ *mcp.CallToolRequest, in tapIn) (*mcp.CallToolResult, any, error) {
	return p.act(ctx, fmt.Sprintf("input -d %d tap %d %d", p.display, in.X, in.Y), fmt.Sprintf("tapped (%d,%d)", in.X, in.Y), in.NoObserve)
}

type tapTextIn struct {
	screenInput
	Query     string `json:"query" jsonschema:"text, description or resource id to look for"`
	Index     int    `json:"index,omitempty" jsonschema:"which match to tap when several match (0-based, default 0)"`
	NoObserve bool   `json:"no_observe,omitempty" jsonschema:"don't return the updated screen"`
}

func (p *phone) tapText(ctx context.Context, _ *mcp.CallToolRequest, in tapTextIn) (*mcp.CallToolResult, any, error) {
	if _, err := p.ensureAwake(ctx); err != nil {
		return nil, nil, err
	}
	els, _, err := p.dumpUI(ctx)
	if err != nil {
		return nil, nil, err
	}
	e, note, err := pick(findMatches(els, in.Query), in.Query, in.Index)
	if err != nil {
		return nil, nil, err
	}
	return p.act(ctx, fmt.Sprintf("input -d %d tap %d %d", p.display, e.X, e.Y),
		fmt.Sprintf("tapped %q at (%d,%d)%s", e.Label, e.X, e.Y, note), in.NoObserve)
}

type longPressIn struct {
	screenInput
	Query      string `json:"query,omitempty" jsonschema:"element to long-press (text, description or id); or give x and y"`
	Index      int    `json:"index,omitempty" jsonschema:"which match when several match (0-based)"`
	X          int    `json:"x,omitempty"`
	Y          int    `json:"y,omitempty"`
	DurationMs int    `json:"duration_ms,omitempty" jsonschema:"press length (default 800)"`
	NoObserve  bool   `json:"no_observe,omitempty" jsonschema:"don't return the updated screen"`
}

func (p *phone) longPress(ctx context.Context, _ *mcp.CallToolRequest, in longPressIn) (*mcp.CallToolResult, any, error) {
	if _, err := p.ensureAwake(ctx); err != nil {
		return nil, nil, err
	}
	x, y, what := in.X, in.Y, fmt.Sprintf("(%d,%d)", in.X, in.Y)
	if in.Query != "" {
		els, _, err := p.dumpUI(ctx)
		if err != nil {
			return nil, nil, err
		}
		e, note, err := pick(findMatches(els, in.Query), in.Query, in.Index)
		if err != nil {
			return nil, nil, err
		}
		x, y, what = e.X, e.Y, fmt.Sprintf("%q at (%d,%d)%s", e.Label, e.X, e.Y, note)
	} else if x == 0 && y == 0 {
		return nil, nil, errors.New("give a query or x and y")
	}
	d := in.DurationMs
	if d <= 0 {
		d = 800
	}
	return p.act(ctx, fmt.Sprintf("input -d %d swipe %d %d %d %d %d", p.display, x, y, x, y, d), "long-pressed "+what, in.NoObserve)
}

type swipeIn struct {
	screenInput
	Direction  string `json:"direction,omitempty" jsonschema:"scroll the content: up (reveal content below), down, left, right; ignored when coordinates are given"`
	X1         int    `json:"x1,omitempty"`
	Y1         int    `json:"y1,omitempty"`
	X2         int    `json:"x2,omitempty"`
	Y2         int    `json:"y2,omitempty"`
	DurationMs int    `json:"duration_ms,omitempty" jsonschema:"gesture duration (default 300 ms, adaptive for directional swipes in background sessions)"`
	NoObserve  bool   `json:"no_observe,omitempty" jsonschema:"don't return the updated screen"`
}

// scrollCmd builds the swipe for scrolling content in a direction.
func (p *phone) scrollCmd(ctx context.Context, direction string, durationMs int) (string, error) {
	size, err := p.sh(ctx, fmt.Sprintf("wm size -d %d | tail -1 | sed 's/.*: //'", p.display))
	if err != nil {
		return "", err
	}
	var w, h int
	if _, err := fmt.Sscanf(size, "%dx%d", &w, &h); err != nil {
		return "", fmt.Errorf("screen size %q: %w", size, err)
	}
	cx, cy := w/2, h/2
	var x1, y1, x2, y2 int
	switch strings.ToLower(direction) {
	case "up", "":
		x1, y1, x2, y2 = cx, h*7/10, cx, h*3/10
	case "down":
		x1, y1, x2, y2 = cx, h*3/10, cx, h*7/10
	case "left":
		x1, y1, x2, y2 = w*8/10, cy, w*2/10, cy
	case "right":
		x1, y1, x2, y2 = w*2/10, cy, w*8/10, cy
	default:
		return "", fmt.Errorf("unknown direction %q (up/down/left/right)", direction)
	}
	return fmt.Sprintf("input -d %d swipe %d %d %d %d %d", p.display, x1, y1, x2, y2, durationMs), nil
}

// sent=false with a nil error means the caller may safely use adb input.
// Never repeat a gesture after losing the acknowledgement.
func (p *phone) defaultSwipe(ctx context.Context, direction string) (sent bool, err error) {
	if p.sessions == nil || p.sessions.ui == nil {
		return false, nil
	}
	sn, err := p.serial(ctx)
	if err != nil {
		return false, err
	}
	r, err := p.sessions.ui.call(ctx, p.adb, sn, uiRequest{Display: p.display, Op: "swipe", Value: strings.ToLower(direction)})
	if errors.Is(err, errUIUnavailable) || (err == nil && r.Result == "unsupported") {
		return false, nil
	}
	if err != nil || r.Result != "OK" {
		return false, errors.New("swipe unconfirmed, inspect the display before retrying")
	}
	return true, nil
}

func (p *phone) swipe(ctx context.Context, _ *mcp.CallToolRequest, in swipeIn) (*mcp.CallToolResult, any, error) {
	d := in.DurationMs
	if d <= 0 {
		d = 300
	}
	if in.X1 == 0 && in.Y1 == 0 && in.X2 == 0 && in.Y2 == 0 {
		switch strings.ToLower(in.Direction) {
		case "up", "down", "left", "right":
		default:
			return nil, nil, errors.New("give a direction (up/down/left/right) or x1,y1,x2,y2")
		}
		if in.DurationMs == 0 {
			if sent, err := p.defaultSwipe(ctx, in.Direction); err != nil {
				return nil, nil, err
			} else if sent {
				return p.act(ctx, "", "scrolled "+in.Direction, in.NoObserve)
			}
		}
		cmd, err := p.scrollCmd(ctx, in.Direction, d)
		if err != nil {
			return nil, nil, err
		}
		return p.act(ctx, cmd, "scrolled "+in.Direction, in.NoObserve)
	}
	return p.act(ctx, fmt.Sprintf("input -d %d swipe %d %d %d %d %d", p.display, in.X1, in.Y1, in.X2, in.Y2, d),
		fmt.Sprintf("swiped (%d,%d) → (%d,%d)", in.X1, in.Y1, in.X2, in.Y2), in.NoObserve)
}

type scrollToIn struct {
	screenInput
	Query     string `json:"query" jsonschema:"text, description or id to bring on screen"`
	Direction string `json:"direction,omitempty" jsonschema:"which way to scroll the content: up (default, reveals content below), down, left, right"`
	MaxSwipes int    `json:"max_swipes,omitempty" jsonschema:"give up after this many swipes (default 8, max 30)"`
	Tap       bool   `json:"tap,omitempty" jsonschema:"tap the element once found"`
	NoObserve bool   `json:"no_observe,omitempty" jsonschema:"don't return the updated screen"`
}

func (p *phone) scrollTo(ctx context.Context, _ *mcp.CallToolRequest, in scrollToIn) (*mcp.CallToolResult, any, error) {
	if strings.TrimSpace(in.Query) == "" {
		return nil, nil, errors.New("query is empty")
	}
	if _, err := p.ensureAwake(ctx); err != nil {
		return nil, nil, err
	}
	if in.Direction == "" {
		in.Direction = "up"
	}
	switch strings.ToLower(in.Direction) {
	case "up", "down", "left", "right":
	default:
		return nil, nil, fmt.Errorf("unknown direction %q (up/down/left/right)", in.Direction)
	}
	var cmd string
	maxSwipes := in.MaxSwipes
	if maxSwipes <= 0 {
		maxSwipes = 8
	}
	maxSwipes = min(maxSwipes, 30)
	prev := ""
	for swipes := 0; ; swipes++ {
		els, pkg, err := p.dumpUI(ctx)
		if err != nil {
			return nil, nil, err
		}
		if m := findMatches(els, in.Query); len(m) > 0 {
			e := m[0]
			msg := fmt.Sprintf("found %q at (%d,%d) after %d swipes", e.Label, e.X, e.Y, swipes)
			if in.Tap {
				return p.act(ctx, fmt.Sprintf("input -d %d tap %d %d", p.display, e.X, e.Y), msg+"; tapped it", in.NoObserve)
			}
			if in.NoObserve {
				return text(msg), nil, nil
			}
			return text(msg + "\n\n--- screen now ---\n" + formatTree(els, pkg, "", 70)), nil, nil
		}
		sig := formatTree(els, pkg, "", 0)
		if sig == prev {
			return nil, nil, fmt.Errorf("reached the end of the list after %d swipes without finding %q", swipes, in.Query)
		}
		if swipes >= maxSwipes {
			return nil, nil, fmt.Errorf("%q not found after %d swipes", in.Query, swipes)
		}
		prev = sig
		sent, err := p.defaultSwipe(ctx, in.Direction)
		if err != nil {
			return nil, nil, err
		}
		if !sent {
			if cmd == "" {
				cmd, err = p.scrollCmd(ctx, in.Direction, 350)
				if err != nil {
					return nil, nil, err
				}
			}
			if _, err := p.sh(ctx, cmd); err != nil {
				return nil, nil, err
			}
		}
		p.readMode = "after"
	}
}

type typeIn struct {
	screenInput
	Text      string `json:"text" jsonschema:"Unicode in a background session. Main screen accepts ASCII, \n presses Enter (a new line in multi-line fields), \t presses Tab"`
	NoObserve bool   `json:"no_observe,omitempty" jsonschema:"don't return the updated screen"`
}

func (p *phone) typeText(ctx context.Context, _ *mcp.CallToolRequest, in typeIn) (*mcp.CallToolResult, any, error) {
	if p.display != 0 {
		return p.editField(ctx, in.Text, false, in.NoObserve)
	}
	cmd, err := typeCommand(in.Text)
	if err != nil {
		return nil, nil, err
	}
	return p.act(ctx, cmd, fmt.Sprintf("typed %d characters", len(in.Text)), in.NoObserve)
}

// typeCommand builds the device shell command that types s. `input text`
// takes only printable ASCII on one line, so a line break becomes
// KEYCODE_ENTER and a tab KEYCODE_TAB between the typed runs. \r\n and a
// lone \r count as one line break.
func typeCommand(s string) (string, error) {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	if s == "" {
		return "", errors.New("no text to type")
	}
	var cmds []string
	var run strings.Builder
	flush := func() {
		if run.Len() == 0 {
			return
		}
		// `input text` treats %s as a space; quote everything else for the device shell.
		cmds = append(cmds, "input -d 0 text "+shellQuote(strings.ReplaceAll(run.String(), " ", "%s")))
		run.Reset()
	}
	for _, r := range s {
		switch {
		case r == '\n':
			flush()
			cmds = append(cmds, "input -d 0 keyevent KEYCODE_ENTER")
		case r == '\t':
			flush()
			cmds = append(cmds, "input -d 0 keyevent KEYCODE_TAB")
		case r < 32 || r > 126:
			return "", fmt.Errorf("only printable ASCII, \\n and \\t can be typed via adb (got %q)", r)
		default:
			run.WriteRune(r)
		}
	}
	flush()
	return strings.Join(cmds, "; "), nil
}

type clearFieldIn struct {
	screenInput
	NoObserve bool `json:"no_observe,omitempty" jsonschema:"don't return the updated screen"`
}

func (p *phone) clearField(ctx context.Context, _ *mcp.CallToolRequest, in clearFieldIn) (*mcp.CallToolResult, any, error) {
	if p.display != 0 {
		return p.editField(ctx, "", true, in.NoObserve)
	}
	if _, err := p.ensureAwake(ctx); err != nil {
		return nil, nil, err
	}
	els, _, err := p.dumpUI(ctx)
	if err != nil {
		return nil, nil, err
	}
	isField := func(e element) bool {
		return strings.Contains(e.Class, "Edit") || strings.Contains(e.Class, "AutoComplete")
	}
	// Prefer the focused field; otherwise the only field holding text (search
	// boxes often drop focus once results appear but keep their text).
	var target *element
	for i, e := range els {
		if e.Focused && isField(e) {
			target = &els[i]
			break
		}
	}
	refocus := false
	if target == nil {
		var withText []int
		for i, e := range els {
			if isField(e) && (e.TextLen > 0 || e.Password) {
				withText = append(withText, i)
			}
		}
		switch len(withText) {
		case 0:
			return nil, nil, errors.New("no text field with content on screen; tap the field first")
		case 1:
			target, refocus = &els[withText[0]], true
		default:
			return nil, nil, errors.New("several text fields have content; tap the one to clear first")
		}
	}
	n := target.TextLen
	if target.Password {
		n = 64 // length is hidden; delete generously
	}
	if n == 0 {
		return text("field is already empty"), nil, nil
	}
	n = min(n+2, 500)
	cmd := "input -d 0 keyevent KEYCODE_MOVE_END " + strings.TrimSpace(strings.Repeat("KEYCODE_DEL ", n))
	if refocus {
		cmd = fmt.Sprintf("input -d %d tap %d %d; sleep 0.3; %s", p.display, target.X, target.Y, cmd)
	}
	return p.act(ctx, cmd, fmt.Sprintf("cleared the field (%d deletes)", n), in.NoObserve)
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
	screenInput
	Key       string `json:"key" jsonschema:"key name such as home, back, enter, or a KEYCODE_* constant"`
	Repeat    int    `json:"repeat,omitempty" jsonschema:"press this many times (default 1, max 50)"`
	NoObserve bool   `json:"no_observe,omitempty" jsonschema:"don't return the updated screen"`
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
	cmd := "input -d 0 keyevent " + strings.TrimSpace(strings.Repeat(code+" ", n))
	msg := fmt.Sprintf("pressed %s ×%d", code, n)
	if code == "KEYCODE_SLEEP" || code == "KEYCODE_POWER" || code == "KEYCODE_WAKEUP" {
		// Don't auto-wake around power keys; that would undo them.
		if sn, err := p.serial(ctx); err == nil {
			p.sessions.setAwake(sn, false)
		}
		if _, err := p.sh(ctx, cmd); err != nil {
			return nil, nil, err
		}
		return text(msg), nil, nil
	}
	return p.act(ctx, cmd, msg, in.NoObserve)
}

// ---- apps ------------------------------------------------------------------

type listAppsIn struct {
	phoneInput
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
	pkgs, err := p.on(in.phoneInput).packages(ctx, in.System)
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
	"blinkit": "com.grofers.customerapp", "x": "com.twitter.android", "twitter": "com.twitter.android",
}

var pkgRE = regexp.MustCompile(`^[A-Za-z][\w]*(\.[A-Za-z_][\w]*)+$`)
var activityRE = regexp.MustCompile(`^[A-Za-z0-9_.$]+$`)

type openAppIn struct {
	Persistent bool `json:"persistent,omitempty" jsonschema:"keep this named session alive across agent restarts. Resume with resume_session"`
	screenInput
	App       string `json:"app" jsonschema:"package name (com.example.app) or a common app name"`
	NoObserve bool   `json:"no_observe,omitempty" jsonschema:"don't return the updated screen"`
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
	if _, err := p.ensureAwake(ctx); err != nil {
		return nil, nil, err
	}
	// A launcher need not advertise CATEGORY_DEFAULT. Resolve the explicit
	// component before am start, which otherwise skips those activities.
	const launcher = "-a android.intent.action.MAIN -c android.intent.category.LAUNCHER"
	out, err := p.sh(ctx, "cmd package resolve-activity --brief "+launcher+" -p "+pkg)
	if err != nil {
		return nil, nil, err
	}
	lines := strings.Split(out, "\n")
	component := strings.TrimSpace(lines[len(lines)-1])
	activity, ok := strings.CutPrefix(component, pkg+"/")
	if !ok || !activityRE.MatchString(activity) {
		return nil, nil, fmt.Errorf("could not resolve a launcher activity for %s", pkg)
	}
	if err := p.launch(ctx, pkg, launcher+" -n "+shellQuote(component)); err != nil {
		return nil, nil, err
	}
	if in.NoObserve {
		return text("opened " + pkg), nil, nil
	}
	p.readMode = "launch"
	return p.act(ctx, "", "opened "+pkg, false)
}

// ---- deep links ------------------------------------------------------------

// shellQuote wraps s in single quotes for the phone's sh.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

var schemeRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:`)

type openLinkIn struct {
	screenInput
	URL       string `json:"url" jsonschema:"URL or deep link, e.g. https://blinkit.com/s/?q=milk or geo:0,0?q=coffee"`
	App       string `json:"app,omitempty" jsonschema:"package to open it in (skips the app chooser); default lets Android pick"`
	NoObserve bool   `json:"no_observe,omitempty" jsonschema:"don't return the updated screen"`
}

func (p *phone) openLink(ctx context.Context, _ *mcp.CallToolRequest, in openLinkIn) (*mcp.CallToolResult, any, error) {
	u := strings.TrimSpace(in.URL)
	if !schemeRE.MatchString(u) {
		return nil, nil, fmt.Errorf("%q is not a URL: it needs a scheme such as https:// or myapp://", in.URL)
	}
	cmd := "-a android.intent.action.VIEW -c android.intent.category.BROWSABLE -d " + shellQuote(u)
	target := "the default handler"
	if in.App != "" {
		pkg := strings.TrimSpace(in.App)
		if a := appAliases[strings.ToLower(pkg)]; a != "" {
			pkg = a
		}
		if !pkgRE.MatchString(pkg) {
			return nil, nil, fmt.Errorf("%q is not a package name; use list_apps", in.App)
		}
		cmd += " -p " + pkg
		target = pkg
	}
	if _, err := p.ensureAwake(ctx); err != nil {
		return nil, nil, err
	}
	if in.App == "" && p.display != 0 {
		return nil, nil, errors.New("give an explicit app for a background link")
	}
	if err := p.launch(ctx, target, cmd); err != nil {
		return nil, nil, err
	}
	msg := "opened " + u + " in " + target
	if in.NoObserve {
		return text(msg), nil, nil
	}
	p.readMode = "launch"
	return p.act(ctx, "", msg, false)
}

type appLinksIn struct {
	phoneInput
	App string `json:"app" jsonschema:"package name or common app name"`
}

var (
	linkSchemeRE = regexp.MustCompile(`^\s*Scheme: "([^"]*)"`)
	linkAuthRE   = regexp.MustCompile(`^\s*Authority: "([^"]*)"`)
	linkPathRE   = regexp.MustCompile(`^\s*Path: "PatternMatcher\{(\w+): ([^}]*)\}"`)
)

func (p *phone) appLinks(ctx context.Context, _ *mcp.CallToolRequest, in appLinksIn) (*mcp.CallToolResult, any, error) {
	pkg := strings.TrimSpace(in.App)
	if a := appAliases[strings.ToLower(pkg)]; a != "" {
		pkg = a
	}
	if !pkgRE.MatchString(pkg) {
		return nil, nil, fmt.Errorf("%q is not a package name; use list_apps", in.App)
	}
	out, err := p.on(in.phoneInput).sh(ctx, "dumpsys package "+pkg)
	if err != nil {
		return nil, nil, err
	}
	if strings.Contains(out, "Unable to find package") {
		return nil, nil, fmt.Errorf("%s is not installed", pkg)
	}
	// Only activity intent filters matter for VIEW links.
	if i := strings.Index(out, "Activity Resolver Table:"); i >= 0 {
		out = out[i:]
		if j := strings.Index(out, "Receiver Resolver Table:"); j >= 0 {
			out = out[:j]
		}
	} else {
		return text(pkg + " declares no activity intent filters"), nil, nil
	}
	schemes, hosts, paths := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, l := range strings.Split(out, "\n") {
		if m := linkSchemeRE.FindStringSubmatch(l); m != nil {
			schemes[m[1]] = true
		} else if m := linkAuthRE.FindStringSubmatch(l); m != nil {
			hosts[m[1]] = true
		} else if m := linkPathRE.FindStringSubmatch(l); m != nil {
			v := m[2]
			switch m[1] {
			case "PREFIX":
				v += "…"
			case "GLOB", "ADVANCED_GLOB", "SIMPLE_GLOB":
				v += " (pattern)"
			}
			paths[v] = true
		}
	}
	keys := func(m map[string]bool) string {
		var s []string
		for k := range m {
			s = append(s, k)
		}
		sort.Strings(s)
		if len(s) == 0 {
			return "(none)"
		}
		return strings.Join(s, ", ")
	}
	return text(fmt.Sprintf("%s handles:\nschemes: %s\nhosts: %s\npaths: %s\n"+
		"Paths are not tied to a host here; combine plausibly (e.g. https://<host><path>). Query parameters are app-specific.",
		pkg, keys(schemes), keys(hosts), keys(paths))), nil, nil
}
