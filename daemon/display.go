package main

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Claude and Codex run separate servers. Android permits one UiAutomation
// connection at a time, and two launches can otherwise race to move a task.
// Closing the descriptor releases the lock, including on process exit.
func phoneLock(ctx context.Context, operation string) (*os.File, error) {
	path := filepath.Join(os.TempDir(), fmt.Sprintf("cord-%d-%s.lock", os.Getuid(), operation))
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return f, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			f.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

const windowsCmd = `f=$(mktemp /data/local/tmp/cord-ui.XXXXXX) || exit 1
trap 'rm -f "$f"' EXIT
uiautomator dump --windows "$f" >/dev/null 2>&1 && test -s "$f" && cat "$f"`

type uiWindow struct {
	Type    string   `xml:"type,attr"`
	Active  bool     `xml:"active,attr"`
	Focused bool     `xml:"focused,attr"`
	Nodes   []uiNode `xml:"hierarchy>node"`
}

type uiDisplays struct {
	XMLName  xml.Name `xml:"displays"`
	Displays []struct {
		ID      string     `xml:"id,attr"`
		Windows []uiWindow `xml:"window"`
	} `xml:"display"`
}

func (p *phone) displayNodes(ctx context.Context) ([]uiNode, error) {
	if p.sessions != nil && p.sessions.ui != nil {
		sn, err := p.serial(ctx)
		if err != nil {
			return nil, err
		}
		mode := p.readMode
		if mode == "" {
			mode = "tree"
		}
		r, err := p.sessions.ui.call(ctx, p.adb, sn, uiRequest{Display: p.display, Op: mode})
		if err == nil {
			if r.Root == nil || r.Root.Pkg == "" {
				return nil, errors.New("missing display root")
			}
			if _, err := p.serial(ctx); err != nil {
				return nil, err
			}
			return []uiNode{*r.Root}, nil
		}
		if !errors.Is(err, errUIUnavailable) {
			return nil, err
		}
	}
	lock, err := p.lock(ctx, "ui")
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	if p.display > 0 {
		if nodes, err := p.directTree(ctx); err == nil {
			return nodes, nil
		}
	}
	out, err := p.sh(ctx, windowsCmd)
	if err != nil {
		return nil, fmt.Errorf("could not read Android windows, retry or use screenshot: %w", err)
	}
	return windowNodes(out, p.display)
}

func windowNodes(out string, id int) ([]uiNode, error) {
	var tree uiDisplays
	if err := xml.Unmarshal([]byte(out), &tree); err != nil {
		return nil, fmt.Errorf("expected a display-specific UI tree from uiautomator dump --windows: %w", err)
	}
	for _, d := range tree.Displays {
		if d.ID != strconv.Itoa(id) {
			continue
		}
		// Windows are in front-to-back order. The main app may have
		// neither active nor focused set while another display has focus.
		var app []uiNode
		for _, w := range d.Windows {
			if w.Active || w.Focused {
				if len(w.Nodes) == 0 {
					return nil, fmt.Errorf("focused window on display %d has no readable UI", id)
				}
				return w.Nodes, nil
			}
			if app == nil && w.Type == "TYPE_APPLICATION" {
				app = w.Nodes
			}
		}
		if len(app) > 0 {
			return app, nil
		}
		return nil, fmt.Errorf("no readable app on display %d, retry or use screenshot", id)
	}
	return nil, fmt.Errorf("display %d missing from UI dump", id)
}

var (
	sfHeader    = regexp.MustCompile(`^Display ([0-9]+) \(([^,)]+)[,)]`)
	layerFilter = regexp.MustCompile(`layerFilter=\{\s*layerStack=\s*([0-9]+)\b`)
)

var errNoCapture = errors.New("cannot map the display to a screenshot target")

func captureArgs(id string) []string {
	if id == "main" {
		return []string{"screencap", "-p"}
	}
	return []string{"screencap", "-d", id, "-p"}
}

// Android 13 screencap expects the compositor ID, not the logical display
// used by am and input. A takeover mirror shares the source layer stack,
// so also match the backend that created the original display.
func captureID(out string, id int, native bool) (string, error) {
	name := `"scrcpy"`
	if native {
		name = `"Cord"`
	}
	var candidate, match string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "Display ") {
			candidate = ""
			m := sfHeader.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			if (id == 0 && (m[2] == "physical" || m[2] == "internal")) ||
				(id > 0 && m[2] == "virtual" && strings.Contains(line, name)) {
				candidate = m[1]
			}
		}
		if m := layerFilter.FindStringSubmatch(line); m != nil && candidate != "" && m[1] == strconv.Itoa(id) {
			if match != "" && candidate != match {
				return "", fmt.Errorf("ambiguous screenshot mapping for display %d", id)
			}
			match = candidate
		}
	}
	if match == "" {
		return "", fmt.Errorf("display %d: %w", id, errNoCapture)
	}
	n, err := strconv.ParseUint(match, 10, 64)
	if err != nil {
		return "", err
	}
	// Some devices parse -d as a signed 64-bit decimal even for virtual
	// IDs with the high bit set. Preserve the bit pattern.
	return strconv.FormatInt(int64(n), 10), nil
}

func (p *phone) capture(ctx context.Context) ([]byte, error) {
	if p.captureID == "" {
		out, err := p.sh(ctx, `dumpsys SurfaceFlinger | grep -E '^ *Display [0-9]+ |layerFilter='`)
		if err != nil {
			return nil, err
		}
		id, err := captureID(out, p.display, p.owner != nil && p.owner.backend() == "native")
		if errors.Is(err, errNoCapture) && p.display == 0 {
			// Android 12 lists displays in another format. Without an ID,
			// screencap takes the main display.
			id, err = "main", nil
		}
		if err != nil {
			return nil, err
		}
		p.captureID = id
	}
	return p.execOut(ctx, captureArgs(p.captureID)...)
}

var (
	activityDisplay = regexp.MustCompile(`^Display #([0-9]+)\b`)
	// Android 12 has only mResumedActivity, one for each task from the top.
	resumedPkg = regexp.MustCompile(`\b(top|m)ResumedActivity[=:].*\bu[0-9]+\s+([A-Za-z0-9_.]+)/`)
)

func (p *phone) activeApps(ctx context.Context) (map[int]string, error) {
	out, err := p.sh(ctx, `dumpsys activity activities | grep -E '^Display #|topResumedActivity=|mResumedActivity:'`)
	if err != nil {
		return nil, err
	}
	active := make(map[int]string)
	id := -1
	for _, line := range strings.Split(out, "\n") {
		if m := activityDisplay.FindStringSubmatch(line); m != nil {
			id, err = strconv.Atoi(m[1])
			if err != nil {
				return nil, err
			}
			active[id] = ""
		} else if m := resumedPkg.FindStringSubmatch(line); m != nil && id >= 0 && (m[1] == "top" || active[id] == "") {
			active[id] = m[2]
		}
	}
	if _, ok := active[0]; !ok {
		return nil, errors.New("could not identify main display")
	}
	return active, nil
}

// Android may move an existing task across displays. Avoid taking an app
// from another visible screen, then verify where Android actually put it.
func (p *phone) launch(ctx context.Context, pkg, intent string) error {
	lock, err := p.lock(ctx, "launch")
	if err != nil {
		return err
	}
	defer lock.Close()
	if p.display != 0 {
		active, err := p.activeApps(ctx)
		if err != nil {
			return err
		}
		for id, app := range active {
			if id != p.display && app == pkg {
				return fmt.Errorf("%s is already open on display %d", pkg, id)
			}
		}
	}
	out, err := p.sh(ctx, fmt.Sprintf("am start -W --display %d %s 2>&1", p.display, intent))
	if err != nil {
		return err
	}
	if strings.Contains(out, "unable to resolve") {
		return fmt.Errorf("%s has no screen for this, so check app_links", pkg)
	}
	if strings.Contains(out, "Error") || strings.Contains(out, "Exception") {
		return fmt.Errorf("could not start %s on display %d: %s", pkg, p.display, out)
	}
	if p.display != 0 {
		active, err := p.activeApps(ctx)
		if err != nil {
			return err
		}
		if active[p.display] != pkg {
			return fmt.Errorf("could not verify %s on display %d, Android may have redirected the launch", pkg, p.display)
		}
		if p.owner != nil {
			p.owner.lastApp = pkg
		}
	}
	return nil
}
