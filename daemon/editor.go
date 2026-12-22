package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// JavaScript and Android both count UTF-16 code units. Reject a cursor
// inside a surrogate pair rather than corrupting the surrounding text.
type fieldState struct {
	Key   string `json:"key"`
	Text  string `json:"text"`
	Start int    `json:"start"`
	End   int    `json:"end"`
}

func units(s string) int {
	n := 0
	for _, r := range s {
		n++
		if r > 0xffff {
			n++
		}
	}
	return n
}
func byteAt(s string, index int) (int, error) {
	n := 0
	for pos, r := range s {
		if n == index {
			return pos, nil
		}
		n++
		if r > 0xffff {
			n++
		}
	}
	if n == index {
		return len(s), nil
	}
	return 0, errors.New("invalid UTF-16 offset or split surrogate pair")
}

type editorHistory struct {
	key  string
	last string
	undo []fieldState
}

func (h *editorHistory) plan(old fieldState, cmd jsCommand) (fieldState, error) {
	next := old
	if old.Key == "" || (h.key != "" && h.key != old.Key) {
		return old, errors.New("focused field changed, inspect it and tap the intended field")
	}
	if h.last != old.Text {
		*h = editorHistory{key: old.Key}
	}
	next.Start, next.End = 0, units(old.Text)
	switch cmd.Op {
	case "undo":
		if len(h.undo) == 0 {
			return old, errors.New("no matching edit to undo")
		}
		return h.undo[len(h.undo)-1], nil
	case "select":
		if cmd.Start == nil || cmd.End == nil || *cmd.Start > *cmd.End {
			return old, errors.New("select requires start and end in order")
		}
		next.Start, next.End = *cmd.Start, *cmd.End
		if _, err := byteAt(old.Text, next.Start); err != nil {
			return old, err
		}
		if _, err := byteAt(old.Text, next.End); err != nil {
			return old, err
		}
		return next, nil
	case "moveToEnd":
		next.Start = next.End
		return next, nil
	case "insert":
		next.Start, next.End = min(old.Start, old.End), max(old.Start, old.End)
	case "replace", "selectText":
		if cmd.Query == "" {
			return old, errors.New("missing search text")
		}
		n := strings.Count(old.Text, cmd.Query)
		if n == 0 {
			return old, errors.New("text not found in focused field")
		}
		if n > 1 && cmd.Index == nil {
			return old, errors.New("multiple occurrences, give a zero-based index")
		}
		pos := 0
		if cmd.Index != nil {
			if *cmd.Index < 0 || *cmd.Index >= n {
				return old, errors.New("occurrence out of range")
			}
			for i := 0; i < *cmd.Index; i++ {
				pos += strings.Index(old.Text[pos:], cmd.Query) + len(cmd.Query)
			}
		}
		pos += strings.Index(old.Text[pos:], cmd.Query)
		next.Start = units(old.Text[:pos])
		next.End = next.Start + units(cmd.Query)
		if cmd.Op == "selectText" {
			return next, nil
		}
	case "fill":
	default:
		return old, errors.New("unknown editor operation")
	}
	if cmd.Text == nil || !utf8.ValidString(*cmd.Text) || strings.ContainsRune(*cmd.Text, 0) {
		return old, errors.New("expected Unicode text without NUL")
	}
	a, err := byteAt(old.Text, next.Start)
	if err != nil {
		return old, err
	}
	b, err := byteAt(old.Text, next.End)
	if err != nil {
		return old, err
	}
	next.Text = old.Text[:a] + *cmd.Text + old.Text[b:]
	if len(next.Text) > 65536 {
		return old, errors.New("field would exceed 65536 bytes")
	}
	next.Start += units(*cmd.Text)
	next.End = next.Start
	return next, nil
}

func (h *editorHistory) commit(old, next fieldState, op string) {
	if op == "undo" {
		h.undo = h.undo[:len(h.undo)-1]
	} else if old.Text != next.Text {
		h.undo = append(h.undo, old)
		if len(h.undo) > 10 {
			h.undo = append([]fieldState(nil), h.undo[1:]...)
		}
	}
	h.last, h.key = next.Text, next.Key
}

// Send the value over the existing private pipe. No clipboard, command-line
// text, simulated keys or retry if a write loses its acknowledgement.
func (r *sequence) native(ctx context.Context, req uiRequest) (uiReply, error) {
	p := r.phone
	if p.sessions == nil || p.sessions.ui == nil {
		return uiReply{}, errors.New("live Android helper required")
	}
	sn, err := p.serial(ctx)
	if err != nil {
		return uiReply{}, err
	}
	req.Display, req.Pkg = p.display, r.app
	res, err := p.sessions.ui.call(ctx, p.adb, sn, req)
	if err != nil {
		return uiReply{}, fmt.Errorf("%s unconfirmed, inspect before retrying: %w", req.Op, err)
	}
	if res.Result != "OK" {
		return uiReply{}, fmt.Errorf("%s: %s", req.Op, res.Result)
	}
	return res, nil
}

func (r *sequence) edit(ctx context.Context, h *editorHistory, cmd jsCommand) (any, error) {
	if r.verifiedField == nil || cmd.Op == "read" {
		res, err := r.native(ctx, uiRequest{Op: "editor"})
		if err != nil {
			return nil, err
		}
		if res.Field == nil || res.Field.Key == "" {
			return nil, errors.New("missing focused field")
		}
		r.verifiedField = res.Field
	}
	old := *r.verifiedField
	if cmd.Op == "read" {
		if h.key != old.Key || h.last != old.Text {
			*h = editorHistory{key: old.Key, last: old.Text}
		}
		return map[string]any{"text": old.Text, "start": old.Start, "end": old.End}, nil
	}
	next, err := h.plan(old, cmd)
	if err != nil {
		return nil, err
	}
	r.mode, r.ready, r.verifiedField = "", false, nil
	if _, err = r.native(ctx, uiRequest{Op: "editor", Before: &old, After: &next}); err != nil {
		return nil, err
	}
	r.verifiedField = &next
	h.commit(old, next, cmd.Op)
	return map[string]int{"start": next.Start, "end": next.End, "length": units(next.Text)}, nil
}
