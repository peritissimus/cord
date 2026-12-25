package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	maxCalls   = 120 // device calls per cell, including reads
	maxActions = 32  // calls that touch the phone, including each scroll of a scan
	maxImages  = 24
	maxLarge   = 3 // images with a side longer than smallSide
	smallSide  = 800
)

// Charge an input before it is sent. Scans charge every swipe, so a loop in
// Go and a loop in JavaScript have the same limit.
func (c *jsCell) charge() error {
	if c.actions >= maxActions {
		return fmt.Errorf("%d actions per cell, inspect before continuing", maxActions)
	}
	c.actions++
	return nil
}

func (c *jsCell) shoot(ctx context.Context, r *sequence, side int, caption string) error {
	if side == 0 {
		side = 1000
	}
	if side < 100 || side > 2400 {
		return errors.New("screenshot size must be 100–2400")
	}
	if len(c.images)/2 >= maxImages {
		return fmt.Errorf("limit of %d screenshots per cell", maxImages)
	}
	if side > smallSide {
		if c.large >= maxLarge {
			return fmt.Errorf("limit of %d screenshots over %d pixels per cell, pass a smaller size", maxLarge, smallSide)
		}
		c.large++
	}
	shot, _, err := r.phone.screenshot(ctx, nil, screenshotIn{MaxSide: side})
	if err != nil {
		return err
	}
	if caption != "" {
		// The note follows its image, so a reader can match it to a page.
		shot.Content[1] = text(caption).Content[0]
	}
	c.images = append(c.images, shot.Content...)
	return nil
}

// Android drops touches on every display while the phone sleeps, without an
// error. Launches, reads and accessibility clicks still work, so a hidden
// display looks alive. Waking the main screen is the user's choice.
func (c *jsCell) touchable(r *sequence) error {
	if r.phone.display == 0 || r.phone.sessions.recentlyAwake(r.phone.boundSerial) {
		return nil // for the main display, see target
	}
	awake, err := r.phone.isAwake(c.ctx)
	if err == nil {
		r.phone.sessions.setAwake(r.phone.boundSerial, awake)
	}
	if err == nil && !awake {
		err = errors.New("the phone is asleep and Android ignores touches on background displays, wake it first")
	}
	return err
}

// Scroll once, after checking that the app is still in front.
func (c *jsCell) scroll(r *sequence, b *appBinding, direction string) error {
	step := runStep{Op: "swipe", Direction: direction}
	if err := step.validate(0, b.pkg, b.session != ""); err != nil {
		return err
	}
	if err := c.charge(); err != nil {
		return err
	}
	b.history, r.verifiedField = editorHistory{}, nil
	r.ready = false
	if r.mode == "" {
		r.mode = "peek"
	}
	return r.execute(c.ctx, step)
}

// flick lifts the finger at full speed. A scroll slows to a stop, which games,
// cards and pagers that need a fling ignore.
func (c *jsCell) flick(r *sequence, b *appBinding, cmd jsCommand) error {
	if err := (runStep{Op: "swipe", Direction: cmd.Direction}).validate(0, b.pkg, b.session != ""); err != nil {
		return err
	}
	value := "flick " + cmd.Direction
	if cmd.X != nil || cmd.Y != nil {
		if cmd.X == nil || cmd.Y == nil || *cmd.X < 0 || *cmd.Y < 0 {
			return errors.New("flick needs both x and y, or neither")
		}
		value += fmt.Sprintf(" %d %d", *cmd.X, *cmd.Y)
	}
	// Check the app in front, and that the phone will not drop the touch.
	if r.mode == "" {
		r.mode = "peek"
	}
	if err := r.read(c.ctx); err != nil {
		return err
	}
	if err := c.touchable(r); err != nil {
		return err
	}
	if err := c.charge(); err != nil {
		return err
	}
	b.history, r.verifiedField = editorHistory{}, nil
	// Not "after": a game animates for longer than its next move needs.
	r.ready, r.mode = false, ""
	_, err := r.native(c.ctx, uiRequest{Op: "swipe", Value: value})
	return err
}

type scanPage struct {
	Page int      `json:"page"`
	Text []string `json:"text"`
}

type scanResult struct {
	Pages   []scanPage `json:"pages"`
	Stopped string     `json:"stopped"` // count, end, time, actions or error
	Error   string     `json:"error,omitempty"`
}

// collect reads a list page by page. A failure after the first page returns
// what was already read, and blocks the rest of the cell from acting.
func (c *jsCell) collect(r *sequence, b *appBinding, cmd jsCommand) (any, error) {
	if cmd.Max < 1 || cmd.Max > maxActions {
		return nil, fmt.Errorf("pages must be 1–%d", maxActions)
	}
	if cmd.Images && cmd.Max > maxImages-len(c.images)/2 {
		return nil, fmt.Errorf("at most %d screenshots per cell, ask for fewer pages", maxImages)
	}
	if cmd.Images && (cmd.Size < 100 || cmd.Size > smallSide) {
		return nil, fmt.Errorf("scan image size must be 100–%d", smallSide)
	}
	if err := (runStep{Op: "swipe", Direction: cmd.Direction}).validate(0, b.pkg, b.session != ""); err != nil {
		return nil, err
	}
	var out scanResult
	fail := func(err error) (any, error) {
		if len(out.Pages) == 0 {
			return nil, err
		}
		c.halted = fmt.Errorf("scan stopped: %w", err)
		out.Stopped, out.Error = "error", err.Error()
		return out, nil
	}
	var prev []element
	var slowest time.Duration
	r.ready = false
	for {
		start := time.Now()
		if len(out.Pages) > 0 {
			if err := c.scroll(r, b, cmd.Direction); err != nil {
				return fail(err)
			}
		}
		if err := r.read(c.ctx); err != nil {
			return fail(err)
		}
		if len(out.Pages) > 0 && samePage(prev, r.els) {
			if err := c.touchable(r); err != nil {
				return fail(err)
			}
			out.Stopped = "end"
			return out, nil
		}
		page := scanPage{Page: len(out.Pages) + 1, Text: []string{}}
		for _, e := range freshRows(prev, r.els) {
			if e.Label != "" {
				page.Text = append(page.Text, e.Label)
			}
		}
		out.Pages = append(out.Pages, page)
		prev = r.els
		if cmd.Images {
			if err := c.shoot(c.ctx, r, cmd.Size, fmt.Sprintf("page %d", page.Page)); err != nil {
				return fail(err)
			}
		}
		slowest = max(slowest, time.Since(start))
		switch deadline, ok := c.ctx.Deadline(); {
		case len(out.Pages) >= cmd.Max:
			out.Stopped = "count"
		case c.actions >= maxActions:
			out.Stopped = "actions"
		case ok && time.Until(deadline) < 2*slowest+2*time.Second:
			// A timeout would reset the interpreter and lose every page.
			out.Stopped = "time"
		default:
			continue
		}
		return out, nil
	}
}

// scrollTo brings a match on screen and leaves the tap to the caller.
func (c *jsCell) scrollTo(r *sequence, b *appBinding, cmd jsCommand) (any, error) {
	if cmd.Max < 1 || cmd.Max > maxActions {
		return nil, fmt.Errorf("max must be 1–%d swipes", maxActions)
	}
	step := runStep{Op: "tap_text", Query: cmd.Query, Exact: cmd.Exact, Index: cmd.Index}
	if err := step.validate(0, b.pkg, b.session != ""); err != nil {
		return nil, err
	}
	var prev []element
	r.ready = false
	for swipes := 0; ; swipes++ {
		if err := r.read(c.ctx); err != nil {
			return nil, err
		}
		e, ok, err := step.match(r.els)
		if err != nil {
			return nil, err
		}
		if ok {
			if elementRef(cmd.Handle, e) == "" {
				return nil, errors.New("element has no usable reference")
			}
			return describeElement(cmd.Handle, e), nil
		}
		if swipes > 0 && samePage(prev, r.els) {
			if err := c.touchable(r); err != nil {
				return nil, err
			}
			return nil, fmt.Errorf("reached the end after %d swipes without a match", swipes)
		}
		if swipes >= cmd.Max {
			return nil, fmt.Errorf("no match after %d swipes", swipes)
		}
		prev = r.els
		if err := c.scroll(r, b, cmd.Direction); err != nil {
			return nil, err
		}
	}
}

type rowKey struct{ label, id, class string }

func (e element) row() rowKey { return rowKey{e.Label, e.ID, e.Class} }

func samePage(a, b []element) bool {
	return slices.EqualFunc(a, b, func(x, y element) bool {
		return x.row() == y.row() && x.X == y.X && x.Y == y.Y
	})
}

// freshRows drops the rows that a scroll only moved. Rows vote for the
// distance when their label occurs once on both pages. A row is dropped only
// if the same row was at that exact distance, so equal prices or buttons on
// different items are kept. When unsure it repeats a row, never loses one.
func freshRows(prev, cur []element) []element {
	type point struct{ x, y int }
	once := func(els []element) map[rowKey]point {
		at, seen := map[rowKey]point{}, map[rowKey]int{}
		for _, e := range els {
			if strings.TrimSpace(e.Label) != "" {
				seen[e.row()]++
				at[e.row()] = point{e.X, e.Y}
			}
		}
		for k, n := range seen {
			if n > 1 {
				delete(at, k)
			}
		}
		return at
	}
	before, votes := once(prev), map[point]int{}
	for k, now := range once(cur) {
		if old, ok := before[k]; ok && old != now {
			votes[point{now.x - old.x, now.y - old.y}]++
		}
	}
	var shift point
	best, tie := 1, false // one matching row can be a coincidence
	for d, n := range votes {
		if n > best {
			shift, best, tie = d, n, false
		} else if n == best {
			tie = true
		}
	}
	if best < 2 || tie {
		return cur
	}
	type placed struct {
		rowKey
		point
	}
	moved := map[placed]bool{}
	for _, e := range prev {
		moved[placed{e.row(), point{e.X + shift.x, e.Y + shift.y}}] = true
	}
	return slices.DeleteFunc(slices.Clone(cur), func(e element) bool {
		return moved[placed{e.row(), point{e.X, e.Y}}]
	})
}
