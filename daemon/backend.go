package main

import (
	"context"
	_ "embed"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"
)

//go:embed android/display.dex
var displayDex []byte

// The open pipe is the lifetime of this display. Transfer the helper via
// stdin once, then leave the connection idle until the session is closed.
const displayCmd = `set -e
dir=$(mktemp -d /data/local/tmp/cord-display.XXXXXX)
trap 'rm -f "$dir/display.dex"; rmdir "$dir" 2>/dev/null || true' EXIT
read -r dex
printf '%s' "$dex" | base64 -d > "$dir/display.dex"
chmod 400 "$dir/display.dex"
CLASSPATH="$dir/display.dex" app_process /system/bin CordDisplay`

func (p *phone) startDisplay(ctx context.Context, sn string) (*displaySession, error) {
	mode := os.Getenv("CORD_DISPLAY_BACKEND")
	if mode == "scrcpy" {
		return p.startStream(ctx, sn)
	}
	cmd := p.adb.cmd(context.Background(), "-s", sn, "shell", "-T", displayCmd)
	pipe, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	d, err := startChild(ctx, sn, cmd, pipe)
	if err == nil || ctx.Err() != nil || mode == "native" {
		return d, err
	}
	fallback, other := p.startStream(ctx, sn)
	if other != nil {
		return nil, errors.Join(err, other)
	}
	return fallback, nil
}

func startChild(ctx context.Context, sn string, cmd *exec.Cmd, pipe io.WriteCloser) (*displaySession, error) {
	ready := make(chan int, 1)
	log := &displayLog{ready: ready}
	cmd.Stdout, cmd.Stderr = log, log
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	d := &displaySession{serial: sn, process: cmd.Process, done: make(chan struct{}), pipe: pipe}
	go func() {
		_ = cmd.Wait()
		close(d.done)
	}()
	if pipe != nil {
		go func() {
			if _, err := fmt.Fprintln(pipe, base64.StdEncoding.EncodeToString(displayDex)); err != nil {
				pipe.Close()
			}
		}()
	}
	select {
	case d.id = <-ready:
		if d.alive() {
			return d, nil
		}
	case <-ctx.Done():
		d.stop()
		return nil, ctx.Err()
	case <-time.After(12 * time.Second):
		d.stop()
	case <-d.done:
	}
	return nil, fmt.Errorf("could not create a background display: %s", log.buf.String())
}
