package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type jsIn struct {
	Code      string `json:"code,omitempty" jsonschema:"JavaScript cell. Top-level await and named bindings persist on this connection. Last expression or console.log returns output."`
	Reset     bool   `json:"reset,omitempty" jsonschema:"discard the interpreter, variables, references and undo history before evaluating. Does not close displays."`
	TimeoutMS int    `json:"timeout_ms,omitempty" jsonschema:"maximum cell time in ms, 30000 by default and at most 60000. Timeout resets the runtime."`
}

// One interpreter per MCP connection. The worker only has a typed request
// pipe. It never owns a display, a device serial, or an adb command.
type jsRuntime struct {
	mu      sync.Mutex
	process *exec.Cmd
	stdin   io.WriteCloser
	send    *json.Encoder
	recv    *bufio.Scanner
	apps    map[string]*appBinding
}

func (j *jsRuntime) start() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, "js-worker")
	cmd.Env = []string{"GOMAXPROCS=2"}
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		in.Close()
		return err
	}
	if err = cmd.Start(); err != nil {
		in.Close()
		out.Close()
		return err
	}
	j.apps = make(map[string]*appBinding)
	j.process, j.stdin, j.send, j.recv = cmd, in, json.NewEncoder(in), bufio.NewScanner(out)
	j.recv.Buffer(make([]byte, 65536), 4<<20)
	return nil
}

func (j *jsRuntime) stop() {
	if j.process != nil {
		j.stdin.Close()
		_ = j.process.Process.Kill()
		_ = j.process.Wait()
		j.process, j.stdin, j.send, j.recv, j.apps = nil, nil, nil, nil, nil
	}
}
func (j *jsRuntime) close() {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.stop()
}

func (p *phone) js(ctx context.Context, req *mcp.CallToolRequest, in jsIn) (*mcp.CallToolResult, any, error) {
	if len(in.Code) > 65536 || in.TimeoutMS < 0 || in.TimeoutMS > 60000 || (strings.TrimSpace(in.Code) == "" && !in.Reset) {
		return nil, nil, errors.New("provide up to 65536 bytes of code or reset, with a timeout up to 60000 ms")
	}
	j := p.runtime
	if !j.mu.TryLock() {
		return nil, nil, errors.New("JavaScript cell already running on this connection")
	}
	defer j.mu.Unlock()
	if in.Reset {
		j.stop()
		if strings.TrimSpace(in.Code) == "" {
			return text("JavaScript runtime reset"), nil, nil
		}
	}
	if j.process == nil {
		if err := j.start(); err != nil {
			return nil, nil, err
		}
	}
	if in.TimeoutMS == 0 {
		in.TimeoutMS = 30000
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(in.TimeoutMS)*time.Millisecond)
	defer cancel()
	device := *p
	device.agent = agentName(req)
	c := jsCell{ctx: ctx, cancel: cancel, phone: &device, apps: j.apps, targets: make(map[string]*sequence)}
	defer c.release()
	proc := j.process.Process
	abort := context.AfterFunc(ctx, func() { _ = proc.Kill() })
	result, err := j.exchange(&c, in.Code)
	stopped := abort()
	if !stopped || ctx.Err() != nil || err != nil {
		j.stop()
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return nil, nil, fmt.Errorf("JavaScript worker reset after %d device calls (%v). Inspect before retrying", c.calls, err)
	}
	return result, nil, nil
}

func (j *jsRuntime) exchange(c *jsCell, code string) (*mcp.CallToolResult, error) {
	if err := j.send.Encode(code); err != nil {
		return nil, err
	}
	var log strings.Builder
	var stopped error
	for j.recv.Scan() {
		if err := c.ctx.Err(); err != nil {
			return nil, err
		}
		var frame jsFrame
		if err := json.Unmarshal(j.recv.Bytes(), &frame); err != nil {
			return nil, err
		}
		if frame.Call == nil {
			if stopped != nil {
				frame.Error = stopped.Error()
			}
			if frame.Error != "" {
				// Keep prior logs visible but never imply rollback or retry.
				return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("%s%s (%d device calls). Inspect before retrying.", log.String(), frame.Error, c.calls)}}}, nil
			}
			log.WriteString(frame.Result)
			if log.Len() == 0 {
				log.WriteString(`""`)
			}
			res := text(log.String())
			res.Content = append(res.Content, c.images...)
			return res, nil
		}
		var cmd jsCommand
		var value any
		if err := json.Unmarshal(frame.Call, &cmd); err != nil {
			stopped = errors.New("invalid Cord arguments")
		}
		if stopped == nil {
			switch {
			case cmd.Op == "log":
				if cmd.Text == nil || log.Len()+len(*cmd.Text)+1 > 65536 {
					stopped = errors.New("invalid or excessive console output")
				} else {
					log.WriteString(*cmd.Text)
					log.WriteByte('\n')
				}
			case c.halted != nil:
				stopped = c.halted
			case c.calls >= maxCalls:
				stopped = fmt.Errorf("%d device calls per cell, inspect before continuing", maxCalls)
			default:
				c.calls++
				value, stopped = c.command(cmd)
			}
		}
		response := map[string]any{"value": value}
		if stopped != nil {
			response = map[string]any{"error": stopped.Error()}
		}
		if err := j.send.Encode(response); err != nil {
			return nil, err
		}
	}
	return nil, io.ErrUnexpectedEOF
}
