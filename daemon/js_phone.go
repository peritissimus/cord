package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type jsCommand struct {
	Op, App, Phone, Session, Handle, Ref, Query, Direction string
	Background, Exact, Gone, Fresh                         bool
	Start, End, Index                                      *int
	Text                                                   *string
	Timeout                                                float64
	URL, Key                                               string
	X, Y                                                   *int
	Max, Size                                              int
	Images                                                 bool
}

type appBinding struct {
	session, pkg, serial string
	phone                string // hardware serial, or before binding the caller's choice
	lifetime             <-chan struct{}
	reviewEpoch          uint64
	history              editorHistory
}

// key names the display. Session names never contain a colon.
func (b *appBinding) key() string {
	if b.session != "" {
		return b.session
	}
	return ":" + b.phone
}

type jsCell struct {
	ctx     context.Context
	cancel  context.CancelFunc
	phone   *phone
	apps    map[string]*appBinding
	targets map[string]*sequence
	images  []mcp.Content
	calls   int
	actions int
	large   int
	halted  error // a scan returned partial results, no more device calls
}

func (c *jsCell) release() {
	for name, r := range c.targets {
		if d := r.phone.owner; d != nil {
			c.phone.sessions.mu.Lock()
			d.cancelRun = nil
			c.phone.sessions.mu.Unlock()
			d.busy.Unlock()
		} else {
			c.phone.sessions.mainScreen(r.phone.id()).Unlock()
		}
		delete(c.targets, name)
	}
}

// Acquire once for the cell and never migrate an existing handle to a new
// phone or a replacement display, even if the session name is reused.
func (c *jsCell) target(b *appBinding, create bool) (*sequence, bool, error) {
	p := *c.phone
	p.want = b.phone
	var h handset
	if b.session == "" && c.targets[b.key()] == nil {
		var err error
		if h, err = p.handset(c.ctx); err != nil {
			return nil, false, err
		}
		b.phone = h.ID
	}
	if r := c.targets[b.key()]; r != nil {
		if r.app != b.pkg {
			return nil, false, errors.New("one app per display in a cell")
		}
		if b.serial != "" && (b.serial != r.phone.boundSerial || r.phone.owner != nil && (b.lifetime != r.phone.owner.done || b.reviewEpoch != r.phone.owner.reviewEpoch)) {
			return nil, false, errors.New("stale app handle")
		}
		return r, false, nil
	}
	created := false
	if b.session == "" {
		busy := p.sessions.mainScreen(h.ID)
		if !busy.TryLock() {
			return nil, false, errors.New("main screen busy")
		}
		var err error
		if b.serial != "" && h.Serial != b.serial {
			err = errors.New("connected phone changed")
		} else {
			p.phoneID, p.boundSerial = h.ID, h.Serial
			_, err = p.ensureAwake(c.ctx)
		}
		if err != nil {
			busy.Unlock()
			return nil, false, err
		}
		p.awakeChecked = true
	} else {
		d, newDisplay, err := p.acquire(c.ctx, b.session, create)
		if err != nil {
			return nil, false, err
		}
		if d.needsReview || b.serial != "" && (d.serial != b.serial || d.done != b.lifetime || d.reviewEpoch != b.reviewEpoch) {
			d.busy.Unlock()
			return nil, false, errors.New("display changed, inspect with ui_tree and bind again")
		}
		created = newDisplay
		p.display, p.phoneID, p.boundSerial, p.owner = d.id, d.phone(), d.serial, d
		d.canReuse = false
		p.sessions.mu.Lock()
		d.cancelRun = c.cancel
		p.sessions.mu.Unlock()
	}
	r := &sequence{phone: &p, app: b.pkg}
	c.targets[b.key()] = r
	return r, created, nil
}

func (c *jsCell) bind(cmd jsCommand) (any, error) {
	name := strings.TrimSpace(cmd.App)
	if alias := appAliases[strings.ToLower(name)]; alias != "" {
		name = alias
	}
	if !pkgRE.MatchString(name) {
		return nil, errors.New("use a package name or app alias")
	}
	session, seed := cmd.Session, name
	if session == "" && cmd.Background {
		if cmd.Phone != "" {
			// The same app can be open on several phones.
			h, err := c.phone.adb.resolve(c.ctx, cmd.Phone)
			if err != nil {
				return nil, err
			}
			if def, err := c.phone.adb.defaultSerial(); err != nil {
				return nil, err
			} else if h.ID != def {
				seed += "\x00" + h.ID
			}
		}
		session = fmt.Sprintf("js-%x", sha256.Sum256([]byte(seed)))[:15]
	}
	if session != "" && !nameRE.MatchString(session) {
		return nil, errors.New("invalid session name")
	}
	if len(c.apps) >= 64 {
		return nil, errors.New("app handle limit, reset the runtime")
	}
	if cmd.Op == "app" {
		if err := c.charge(); err != nil {
			return nil, err
		}
	}
	b := &appBinding{session: session, pkg: name, phone: strings.TrimSpace(cmd.Phone)}
	r, created, err := c.target(b, cmd.Op == "app")
	if err != nil {
		return nil, err
	}
	if cmd.Op == "app" {
		_, _, err = r.phone.openApp(c.ctx, nil, openAppIn{App: name, NoObserve: true})
		r.ready, r.mode = false, "launch"
	}
	if err == nil {
		err = r.read(c.ctx)
	}
	if err != nil {
		if created {
			c.closeTarget(session)
		}
		return nil, err
	}
	b.serial, b.phone = r.phone.boundSerial, r.phone.id()
	if r.phone.owner != nil {
		b.lifetime = r.phone.owner.done
		b.reviewEpoch = r.phone.owner.reviewEpoch
	}
	id := rand.Text()
	c.apps[id] = b
	return map[string]string{"app": name, "handle": id, "session": session, "phone": c.phone.adb.label(b.phone)}, nil
}

func (c *jsCell) closeTarget(session string) error {
	d := c.targets[session].phone.owner
	if d == nil {
		return errors.New("cannot close the main display")
	}
	s := c.phone.sessions
	s.mu.Lock()
	defer s.mu.Unlock()
	d.cancelRun = nil
	delete(c.targets, session)
	d.busy.Unlock()
	if err := s.closeLocked(d); err != nil {
		return err
	}
	for id, b := range c.apps {
		if b.session == session {
			delete(c.apps, id)
		}
	}
	return nil
}

func elementRef(handle string, e element) string {
	if e.Password || e.NodeKey == "" {
		return ""
	}
	hash := sha256.Sum256([]byte(handle + "\x00" + e.NodeKey))
	return fmt.Sprintf("e%x", hash[:10])
}

func describeElement(handle string, e element) map[string]any {
	return map[string]any{"ref": elementRef(handle, e), "label": e.Label, "id": e.ID, "role": e.Class, "x": e.X, "y": e.Y,
		"tappable": e.Clickable, "checked": e.Checked, "focused": e.Focused, "editable": e.Editable && !e.Password}
}

func resolveRef(handle, ref string, els []element) (element, error) {
	var found element
	if ref != "" {
		for _, e := range els {
			if elementRef(handle, e) == ref {
				if found.NodeKey != "" {
					return element{}, errors.New("ambiguous element identity")
				}
				found = e
			}
		}
	}
	if found.NodeKey == "" {
		return element{}, errors.New("stale or unknown element, request a fresh snapshot")
	}
	return found, nil
}

func (c *jsCell) command(cmd jsCommand) (any, error) {
	if cmd.Op == "app" || cmd.Op == "current" {
		return c.bind(cmd)
	}
	b := c.apps[cmd.Handle]
	if b == nil {
		return nil, errors.New("unknown app handle")
	}
	r, _, err := c.target(b, false)
	if err != nil {
		return nil, err
	}
	switch cmd.Op {
	case "close":
		return nil, c.closeTarget(b.session)
	case "read", "fill", "select", "selectText", "moveToEnd", "insert", "replace", "undo":
		if r.mode == "after" {
			if err := r.read(c.ctx); err != nil {
				return nil, err
			}
		}
		if cmd.Op != "read" {
			if err := c.charge(); err != nil {
				return nil, err
			}
		}
		return r.edit(c.ctx, &b.history, cmd)
	case "swipe":
		return nil, c.scroll(r, b, cmd.Direction)
	case "flick":
		return nil, c.flick(r, b, cmd)
	case "collect":
		return c.collect(r, b, cmd)
	case "scrollTo":
		return c.scrollTo(r, b, cmd)
	case "tapAt", "key", "open":
		step := runStep{Op: "tap", X: cmd.X, Y: cmd.Y}
		switch cmd.Op {
		case "key":
			step = runStep{Op: "key", Key: cmd.Key}
		case "open":
			step = runStep{Op: "open_link", URL: strings.TrimSpace(cmd.URL)}
		}
		if err := step.validate(0, b.pkg, b.session != ""); err != nil {
			return nil, err
		}
		if cmd.Op == "tapAt" {
			if err := c.touchable(r); err != nil {
				return nil, err
			}
		}
		if err := c.charge(); err != nil {
			return nil, err
		}
		b.history, r.verifiedField = editorHistory{}, nil
		r.ready = false
		return nil, r.execute(c.ctx, step)
	case "find", "wait", "exists":
		step := runStep{Op: "wait_for", Query: cmd.Query, Exact: cmd.Exact, Gone: cmd.Gone, TimeoutS: cmd.Timeout}
		if cmd.Op == "find" {
			step.Op = "tap_text"
			step.Index = cmd.Index
		}
		if err := step.validate(0, b.pkg, b.session != ""); err != nil {
			return nil, err
		}
		r.ready = false
		if r.mode == "" {
			r.mode = "peek"
		}
		if cmd.Op == "exists" {
			if err := r.read(c.ctx); err != nil {
				return nil, err
			}
			_, ok, err := step.match(r.els)
			return ok, err
		}
		e, err := r.wait(c.ctx, step)
		if err != nil {
			return nil, err
		}
		if cmd.Op == "wait" {
			return true, nil
		}
		if elementRef(cmd.Handle, e) == "" {
			return nil, errors.New("element has no usable reference")
		}
		return describeElement(cmd.Handle, e), nil
	case "snapshot", "click", "element", "screenshot", "longPress":
		if cmd.Op != "click" || cmd.Fresh {
			r.ready = false
		}
		if !r.ready && r.mode == "" && !cmd.Fresh && cmd.Op != "screenshot" {
			r.mode = "peek"
		}
		if err := r.read(c.ctx); err != nil {
			return nil, err
		}
	default:
		return nil, errors.New("unknown Cord method")
	}
	switch cmd.Op {
	case "screenshot":
		if err := c.shoot(c.ctx, r, cmd.Size, ""); err != nil {
			return nil, err
		}
		return "screenshot attached", nil
	case "snapshot":
		rows := make([]map[string]any, 0, len(r.els))
		for _, e := range r.els {
			if e.Label != "" || e.ID != "" || e.Editable || e.Clickable {
				rows = append(rows, describeElement(cmd.Handle, e))
			}
		}
		return map[string]any{"app": b.pkg, "session": b.session, "elements": rows}, nil
	}
	var e element
	if cmd.Op == "longPress" && cmd.Ref == "" {
		if cmd.X == nil || cmd.Y == nil || *cmd.X < 0 || *cmd.Y < 0 {
			return nil, errors.New("longPress requires nonnegative x and y")
		}
		e.X, e.Y = *cmd.X, *cmd.Y
	} else if e, err = resolveRef(cmd.Handle, cmd.Ref, r.els); err != nil {
		return nil, err
	}
	if cmd.Op == "element" {
		return describeElement(cmd.Handle, e), nil
	}
	if cmd.Op == "longPress" {
		if err := c.touchable(r); err != nil {
			return nil, err
		}
	}
	if err := c.charge(); err != nil {
		return nil, err
	}
	r.ready, r.mode = false, "after"
	r.verifiedField = nil
	b.history = editorHistory{}
	if cmd.Op == "longPress" {
		_, _, err = r.phone.longPress(c.ctx, nil, longPressIn{X: e.X, Y: e.Y, NoObserve: true})
		return nil, err
	}
	_, err = r.native(c.ctx, uiRequest{Op: "click", Value: e.NodeKey})
	return nil, err
}
