package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sync"
	"time"
)

// One adb shell connection per phone, shared by the MCP clients in this host.
// Per-session busy locks serialize actions. UI reads on distinct displays can
// complete out of order. No listening port or long-lived app on the phone.
type uiBridge struct {
	mu     sync.Mutex
	phones map[string]*uiWorker
	closed bool
}

type uiRequest struct {
	Before  *fieldState `json:"before,omitempty"`
	After   *fieldState `json:"after,omitempty"`
	ID      uint64      `json:"id"`
	Display int         `json:"display"`
	Op      string      `json:"op"`
	Pkg     string      `json:"pkg,omitempty"`
	Value   string      `json:"value,omitempty"`
}

type uiReply struct {
	Field   *fieldState
	ID      uint64
	Display *int
	Root    *uiNode
	Result  string
	Error   string
}

type uiWorker struct {
	cmd      *exec.Cmd
	in       io.WriteCloser
	ready    chan struct{}
	done     chan struct{}
	send     sync.Mutex
	mu       sync.Mutex
	seq      uint64
	pending  map[uint64]chan uiReply
	idle     *time.Timer
	stopping bool
}

const idleUI = 15 * time.Second

func (b *uiBridge) shutdown() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	for _, w := range b.phones {
		w.stop()
	}
}

// Release Android's single automation connection when the last display
// closes, unless another client is using it for an in-flight main-screen call.
func (b *uiBridge) stopIdle() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, w := range b.phones {
		w.mu.Lock()
		if len(w.pending) == 0 && w.idle != nil {
			w.stopLocked()
		}
		w.mu.Unlock()
	}
}

func (w *uiWorker) stop() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stopLocked()
}

func (w *uiWorker) stopLocked() {
	if !w.stopping {
		w.stopping = true
		if w.idle != nil {
			w.idle.Stop()
		}
		w.in.Close() // EOF releases UiAutomation
		time.AfterFunc(time.Second, func() { _ = w.cmd.Process.Kill() })
	}
}

func (b *uiBridge) connect(ctx context.Context, adb *ADB, sn string) (*uiWorker, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if b.closed {
		return nil, errors.New("session host closing")
	}
	if w := b.phones[sn]; w != nil {
		w.mu.Lock()
		stopping := w.stopping
		w.mu.Unlock()
		if !stopping {
			return w, nil
		}
		select {
		case <-w.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	cmd := adb.cmd(context.Background(), "-s", sn, "shell", "-T", fieldShell+" serve")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		stdout.Close()
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	w := &uiWorker{
		cmd: cmd, in: in, ready: make(chan struct{}), done: make(chan struct{}),
		pending: make(map[uint64]chan uiReply),
	}
	if b.phones == nil {
		b.phones = make(map[string]*uiWorker)
	}
	b.phones[sn] = w
	// A client can disconnect even before the startup handshake finishes.
	w.mu.Lock()
	w.armIdleLocked()
	w.mu.Unlock()
	go w.receive(stdout)
	go func() {
		if _, err := fmt.Fprintln(in, base64.StdEncoding.EncodeToString(fieldDex)); err != nil {
			w.stop()
		}
	}()
	return w, nil
}

func (w *uiWorker) armIdleLocked() {
	var timer *time.Timer
	timer = time.AfterFunc(idleUI, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.idle == timer && len(w.pending) == 0 {
			w.stopLocked()
		}
	})
	w.idle = timer
}

func (w *uiWorker) receive(stdout io.ReadCloser) {
	defer func() {
		w.stop()
		stdout.Close()
		_ = w.cmd.Wait()
		close(w.done)
	}()
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 65536), 8<<20)
	if !scanner.Scan() || scanner.Text() != "CORD_UI_1" {
		return
	}
	close(w.ready)
	for scanner.Scan() {
		var r uiReply
		if json.Unmarshal(scanner.Bytes(), &r) != nil || r.ID == 0 || r.Display == nil {
			return
		}
		w.mu.Lock()
		ch := w.pending[r.ID]
		w.mu.Unlock()
		if ch != nil {
			select {
			case ch <- r:
			default:
				return
			}
		}
	}
}

var errUIUnavailable = errors.New("persistent UI helper unavailable")
var errUIStalled = errors.New("Android UI helper stalled")

// Only a failure before dispatch may use the one-shot helper for an edit.
// A lost acknowledgement is never an instruction to repeat a write.
func (b *uiBridge) call(ctx context.Context, adb *ADB, sn string, req uiRequest) (uiReply, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, 8*time.Second, errUIStalled)
	defer cancel()
	w, err := b.connect(ctx, adb, sn)
	if err != nil {
		if ctx.Err() != nil {
			return uiReply{}, ctx.Err()
		}
		return uiReply{}, errUIUnavailable
	}
	select {
	case <-w.ready:
	case <-w.done:
		return uiReply{}, errUIUnavailable
	case <-ctx.Done():
		if context.Cause(ctx) == errUIStalled {
			w.stop()
		}
		return uiReply{}, ctx.Err()
	}
	ch := make(chan uiReply, 1)
	w.mu.Lock()
	if w.stopping || ctx.Err() != nil {
		w.mu.Unlock()
		if ctx.Err() != nil {
			return uiReply{}, ctx.Err()
		}
		return uiReply{}, errUIUnavailable
	}
	if w.idle != nil {
		w.idle.Stop()
		w.idle = nil
	}
	w.seq++
	req.ID = w.seq
	w.pending[req.ID] = ch
	w.mu.Unlock()
	defer func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		delete(w.pending, req.ID)
		if !w.stopping && len(w.pending) == 0 {
			w.armIdleLocked()
		}
	}()
	// One complete JSON line per request. Cancellation also unblocks a
	// stalled USB write, including one larger than the pipe buffer.
	w.send.Lock()
	if err := ctx.Err(); err != nil {
		w.send.Unlock()
		return uiReply{}, err
	}
	abort := context.AfterFunc(ctx, func() { _ = w.cmd.Process.Kill() })
	err = json.NewEncoder(w.in).Encode(req)
	abort()
	w.send.Unlock()
	if err != nil {
		w.stop()
		return uiReply{}, err
	}
	select {
	case reply := <-ch:
		if *reply.Display != req.Display {
			w.stop()
			return uiReply{}, errors.New("wrong display in UI response")
		}
		if reply.Error != "" {
			return uiReply{}, fmt.Errorf("Android UI helper: %s", reply.Error)
		}
		return reply, nil
	case <-ctx.Done():
		// Discard late read replies by ID. A cancelled read must not
		// interrupt other displays sharing this connection.
		if context.Cause(ctx) == errUIStalled || req.Op == "click" || req.Before != nil || req.Op == "swipe" || req.Op == "insert" || req.Op == "clear" || req.Op == "replace" {
			w.stop()
		}
		return uiReply{}, ctx.Err()
	case <-w.done:
		return uiReply{}, errors.New("Android UI connection closed")
	}
}
