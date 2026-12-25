package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type runIn struct {
	screenInput
	App         string    `json:"app,omitempty" jsonschema:"expected app package or alias for the entire run, required for open_app and open_link"`
	Steps       []runStep `json:"steps" jsonschema:"1–16 ordered steps on one display. Use an existing named session or omit session for the main screen."`
	ChangesOnly bool      `json:"changes_only,omitempty" jsonschema:"only changed rows since the previous run or checkpoint on this display, full screen if no baseline"`
	Filter      string    `json:"filter,omitempty" jsonschema:"limit returned UI rows by label or id. Does not affect targeting."`
}

type runStep struct {
	Op         string  `json:"op" jsonschema:"open_app or open_link (first only), wait_for, tap_text, tap, swipe, type_text (direct insert), set_text (replace), clear_field, key (main only), ui_tree (checkpoint)"`
	URL        string  `json:"url,omitempty" jsonschema:"open_link URL"`
	Query      string  `json:"query,omitempty" jsonschema:"wait_for or tap_text label substring or id, case insensitive"`
	Exact      bool    `json:"exact,omitempty" jsonschema:"match the complete label or id"`
	Index      *int    `json:"index,omitempty" jsonschema:"zero-based tap_text match, required for ambiguous targets"`
	Gone       bool    `json:"gone,omitempty" jsonschema:"wait_for disappearance"`
	TimeoutS   float64 `json:"timeout_s,omitempty" jsonschema:"time to wait for wait_for or tap_text, default 5s, maximum 30s"`
	X          *int    `json:"x,omitempty" jsonschema:"tap x in device pixels"`
	Y          *int    `json:"y,omitempty" jsonschema:"tap y in device pixels"`
	Direction  string  `json:"direction,omitempty" jsonschema:"swipe up, down, left or right"`
	DurationMs int     `json:"duration_ms,omitempty" jsonschema:"swipe duration up to 2000 ms"`
	Text       string  `json:"text,omitempty" jsonschema:"Unicode text to insert or replace in the focused field, never submits"`
	Key        string  `json:"key,omitempty" jsonschema:"back, enter, tab, escape or delete on the main display"`
}

// Validate the whole plan before even waking the phone. Reject misplaced options
// so an invalid condition can never silently turn into an unconditional tap.
func (in runIn) validate() (string, error) {
	if len(in.Steps) < 1 || len(in.Steps) > 16 {
		return "", errors.New("give 1–16 steps")
	}
	app := strings.TrimSpace(in.App)
	if alias := appAliases[strings.ToLower(app)]; alias != "" {
		app = alias
	}
	if in.App != "" && !pkgRE.MatchString(app) {
		return "", errors.New("invalid app package or alias")
	}
	for i, step := range in.Steps {
		if err := step.validate(i, app, in.Session != ""); err != nil {
			return "", fmt.Errorf("invalid step %d: %w", i+1, err)
		}
	}
	return app, nil
}

func (s runStep) validate(i int, app string, background bool) error {
	rest := s
	rest.Op = ""
	switch s.Op {
	case "open_app", "open_link":
		if i != 0 || app == "" {
			return errors.New("launch requires app and must be the first step")
		}
		if s.Op == "open_link" {
			if !schemeRE.MatchString(s.URL) || strings.ContainsRune(s.URL, 0) {
				return errors.New("invalid URL")
			}
			rest.URL = ""
		}
	case "wait_for", "tap_text":
		if strings.TrimSpace(s.Query) == "" {
			return errors.New("missing query")
		}
		if s.TimeoutS < 0 || s.TimeoutS > 30 {
			return errors.New("invalid timeout_s")
		}
		rest.Query, rest.Exact, rest.TimeoutS = "", false, 0
		if s.Op == "wait_for" {
			rest.Gone = false
		} else {
			if s.Index != nil && *s.Index < 0 {
				return errors.New("negative index")
			}
			rest.Index = nil
		}
	case "tap":
		if s.X == nil || s.Y == nil || *s.X < 0 || *s.Y < 0 {
			return errors.New("tap requires nonnegative x and y")
		}
		rest.X, rest.Y = nil, nil
	case "swipe":
		if !slices.Contains([]string{"up", "down", "left", "right"}, s.Direction) || s.DurationMs < 0 || s.DurationMs > 2000 {
			return errors.New("invalid swipe direction or duration")
		}
		rest.Direction, rest.DurationMs = "", 0
	case "type_text", "set_text":
		if !validFieldText(s.Text) {
			return errors.New("give 1–65536 bytes of text without NUL")
		}
		rest.Text = ""
	case "key":
		if background {
			return errors.New("keys are disabled on background displays")
		}
		if !slices.Contains([]string{"back", "enter", "tab", "escape", "delete"}, s.Key) {
			return errors.New("unsupported key")
		}
		rest.Key = ""
	case "ui_tree", "clear_field":
	default:
		return errors.New("unsupported operation")
	}
	if rest != (runStep{}) {
		return errors.New("unexpected option for " + s.Op)
	}
	return nil
}

// Keep only fingerprints of returned rows, never a transcript. The main
// baseline belongs to one MCP connection. Named displays reset at handback.
type runSnapshot struct {
	serial, app string
	filter      [32]byte
	at          time.Time
	rows        map[[32]byte]int
}

func (p *phone) renderRun(els []element, app string, in runIn) string {
	full := formatTree(els, app, in.Filter, 70)
	prev := p.previous
	if prev == nil {
		return full
	}
	now := time.Now()
	next := runSnapshot{serial: p.boundSerial, app: app, filter: sha256.Sum256([]byte(in.Filter)), at: now, rows: make(map[[32]byte]int)}
	diff := in.ChangesOnly && prev.serial == next.serial && prev.app == app && prev.filter == next.filter && now.Sub(prev.at) < time.Minute
	_, body, _ := strings.Cut(full, "\n")
	var added strings.Builder
	for line := range strings.Lines(body) {
		key := sha256.Sum256([]byte(line))
		next.rows[key]++
		if diff && next.rows[key] > prev.rows[key] {
			added.WriteString(line)
		}
	}
	removed := 0
	if diff {
		for id, count := range prev.rows {
			removed += max(0, count-next.rows[id])
		}
	}
	*prev = next
	if !diff {
		return full
	}
	if removed == 0 && added.Len() == 0 {
		return "app: " + app + " (unchanged)\n"
	}
	return fmt.Sprintf("app: %s (changes, %d previous rows removed)\n%s", app, removed, added.String())
}

// A first launch on a slow phone can show the previous app for several seconds.
var launchWait = 8 * time.Second

// Between two screens there can be no window at all. Reads are safe to repeat.
func noWindow(err error) bool {
	return err != nil && strings.Contains(err.Error(), "IllegalStateException")
}

type sequence struct {
	verifiedField *fieldState // last confirmed value in this cell, checked on the device before every write
	phone         *phone
	app           string
	els           []element
	ready         bool
	mode          string
}

// Each mutation invalidates the snapshot. A wait and its following tap can
// share the very same fresh tree without a second lookup over USB.
func (r *sequence) read(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if r.ready {
		return nil
	}
	r.phone.readMode = r.mode
	els, pkg, err := r.phone.dumpUI(ctx)
	// The previous app can stay in front for a moment after a launch.
	launching := r.mode == "launch" && r.app != ""
	limit := min(launchWait, 3*time.Second)
	if launching {
		limit = launchWait
	}
	for end := time.Now().Add(limit); (noWindow(err) || launching && err == nil && pkg != r.app) && time.Now().Before(end); {
		select {
		case <-ctx.Done():
			err = ctx.Err()
		case <-time.After(150 * time.Millisecond):
			els, pkg, err = r.phone.dumpUI(ctx)
		}
	}
	r.phone.readMode = ""
	if err != nil {
		return err
	}
	if pkg == "" {
		return errors.New("missing foreground app")
	}
	if r.app == "" {
		r.app = pkg
	}
	if pkg != r.app {
		return fmt.Errorf("expected %s, found %s on display %d", r.app, pkg, r.phone.display)
	}
	r.els, r.ready, r.mode = els, true, ""
	return nil
}

func (s runStep) match(els []element) (element, bool, error) {
	matches := findMatches(els, s.Query)
	q := strings.TrimSpace(s.Query)
	exact := func(e element) bool { return strings.EqualFold(e.Label, q) || strings.EqualFold(e.ID, q) }
	if s.Exact {
		matches = slices.DeleteFunc(matches, func(e element) bool { return !exact(e) })
	}
	if s.Op == "wait_for" {
		return element{}, (len(matches) > 0) != s.Gone, nil
	}
	if s.Index != nil {
		if *s.Index >= len(matches) {
			return element{}, false, nil
		}
		return matches[*s.Index], true, nil
	}
	// Prefer an exact label over a substring. Android often exposes a button
	// and its child text at the same tap centre.
	if slices.ContainsFunc(matches, exact) {
		matches = slices.DeleteFunc(matches, func(e element) bool { return !exact(e) })
	}
	if len(matches) == 0 {
		return element{}, false, nil
	}
	target := matches[0]
	for _, m := range matches[1:] {
		if m.X != target.X || m.Y != target.Y {
			return element{}, false, errors.New("ambiguous tap_text, specify index or a more precise query")
		}
	}
	return target, true, nil
}

// missing names the target, so a script with many steps shows which one failed.
func (s runStep) missing(els []element, timeout time.Duration, err error) error {
	verb, hint := "appear", ""
	if s.Gone {
		verb = "disappear"
	} else if s.Exact {
		// Apps often add words to a label once a control is selected.
		loose := s
		loose.Exact, loose.Index = false, new(int)
		if _, ok, _ := loose.match(els); ok {
			hint = ", but a longer label contains it, so try without exact"
		}
	}
	return fmt.Errorf("%q did not %s within %v%s: %w", s.Query, verb, timeout, hint, err)
}

func (r *sequence) wait(ctx context.Context, s runStep) (element, error) {
	timeout := 5 * time.Second
	if s.TimeoutS > 0 {
		timeout = time.Duration(s.TimeoutS * float64(time.Second))
	}
	wait, stop := context.WithTimeout(ctx, timeout)
	defer stop()
	for {
		if err := r.read(wait); err != nil {
			if wait.Err() != nil && ctx.Err() == nil {
				return element{}, s.missing(r.els, timeout, err)
			}
			return element{}, err
		}
		e, ok, err := s.match(r.els)
		if err != nil || ok {
			return e, err
		}
		select {
		case <-wait.Done():
			return element{}, s.missing(r.els, timeout, wait.Err())
		case <-time.After(120 * time.Millisecond):
			r.ready = false
		}
	}
}

func (r *sequence) execute(ctx context.Context, s runStep) error {
	p := r.phone
	var err error
	switch s.Op {
	case "open_app", "open_link":
		if s.Op == "open_app" {
			_, _, err = p.openApp(ctx, nil, openAppIn{App: r.app, NoObserve: true})
		} else {
			_, _, err = p.openLink(ctx, nil, openLinkIn{URL: s.URL, App: r.app, NoObserve: true})
		}
		if err != nil {
			return fmt.Errorf("could not confirm launch of %s: %w", r.app, err)
		}
		r.mode = "launch"
		return nil
	case "wait_for", "tap_text":
		target, err := r.wait(ctx, s)
		if err != nil || s.Op == "wait_for" {
			return err
		}
		s.X, s.Y = &target.X, &target.Y
	default:
		if err := r.read(ctx); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	switch s.Op {
	case "ui_tree":
		return nil
	case "tap", "tap_text":
		_, _, err = p.tap(ctx, nil, tapIn{X: *s.X, Y: *s.Y, NoObserve: true})
	case "swipe":
		_, _, err = p.swipe(ctx, nil, swipeIn{Direction: s.Direction, DurationMs: s.DurationMs, NoObserve: true})
	case "key":
		_, _, err = p.key(ctx, nil, keyIn{Key: s.Key, NoObserve: true})
	case "type_text", "set_text", "clear_field":
		action := map[string]string{"type_text": "insert", "set_text": "replace", "clear_field": "clear"}[s.Op]
		err = p.runField(ctx, action, s.Text, r.app)
	default:
		return errors.New("unknown step")
	}
	r.ready, r.mode = false, "after"
	return err
}

func (p *phone) run(ctx context.Context, _ *mcp.CallToolRequest, in runIn) (*mcp.CallToolResult, any, error) {
	app, err := in.validate()
	if err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if d := p.owner; d != nil {
		p.sessions.mu.Lock()
		d.cancelRun = cancel
		p.sessions.mu.Unlock()
		defer func() {
			p.sessions.mu.Lock()
			d.cancelRun = nil
			p.sessions.mu.Unlock()
		}()
	}
	start := time.Now()
	if _, err := p.ensureAwake(ctx); err != nil {
		return nil, nil, err
	}
	p.awakeChecked = true
	r := sequence{phone: p, app: app}
	var out strings.Builder
	for i, s := range in.Steps {
		if err := r.execute(ctx, s); err != nil {
			// Include an already observed matching app on an unmet condition.
			// Do not launch another read after losing focus or the connection.
			if r.ready && (s.Op == "wait_for" || s.Op == "tap_text") && ctx.Err() == nil {
				fmt.Fprintf(&out, "--- last observed screen ---\n%s", formatTree(r.els, r.app, in.Filter, 70))
			}
			return nil, nil, fmt.Errorf("stopped at step %d (%s), %d completed: %w. Inspect before retrying.\n%s", i+1, s.Op, i, err, out.String())
		}
		if s.Op == "ui_tree" && i+1 < len(in.Steps) {
			fmt.Fprintf(&out, "--- step %d ---\n%s", i+1, p.renderRun(r.els, r.app, in))
		}
	}
	if err := r.read(ctx); err != nil {
		return nil, nil, fmt.Errorf("all %d steps dispatched, final screen unverified: %w. Inspect before retrying.\n%s", len(in.Steps), err, out.String())
	}
	fmt.Fprintf(&out, "completed %d steps in %d ms\n--- screen now ---\n%s", len(in.Steps), time.Since(start).Milliseconds(), p.renderRun(r.els, r.app, in))
	return text(out.String()), nil, nil
}
