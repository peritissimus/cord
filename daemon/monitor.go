package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// One private Unix socket per live display. A menu action refers to the
// specific instance, even if a client has since recycled its session name.
type monitorReply struct {
	Notice     string `json:"notice,omitempty"`
	Agent      string `json:"agent"`
	State      string `json:"state"`
	Persistent bool   `json:"persistent"`
	Backend    string `json:"backend"`
	Name       string `json:"name"`
	Display    int    `json:"display"`
	Package    string `json:"package,omitempty"`
	MemoryKB   int    `json:"memoryKB,omitempty"`
	Preview    []byte `json:"preview,omitempty"`
	Error      string `json:"error,omitempty"`
}

func (p *phone) monitor(name string, d *displaySession) error {
	dir, err := cordCache()
	if err != nil {
		return err
	}
	dir = filepath.Join(dir, "sessions")
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if err = os.Chmod(dir, 0700); err != nil {
		return err
	}
	var id [8]byte
	if _, err = rand.Read(id[:]); err != nil {
		return err
	}
	path := filepath.Join(dir, fmt.Sprintf("%x.sock", id))
	listener, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	d.unlinked = make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	d.stopMonitor = cancel
	go p.recoverDisplay(ctx, d)
	go func() {
		<-ctx.Done()
		listener.Close()
		close(d.unlinked)
	}()
	target := &phone{adb: p.adb, sessions: p.sessions, display: d.id, phoneID: d.phone(), boundSerial: d.serial, owner: d}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go target.handlePanel(conn, name)
		}
	}()
	return nil
}

func (p *phone) handlePanel(conn net.Conn, name string) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	cmd, err := bufio.NewReaderSize(conn, 64).ReadSlice('\n')
	if err != nil {
		return
	}
	s, d := p.sessions, p.owner
	result := monitorReply{Name: name, Display: p.display, Agent: d.agent, Backend: d.backend(), Persistent: d.persistent}
	s.mu.Lock()
	result.State = d.status()
	result.Notice = d.notice
	switch string(cmd) {
	case "info\n", "preview\n":
	case "close\n":
		if err := s.closeLocked(d); err != nil {
			result.Error = err.Error()
		}
	case "takeover\n":
		if s.live[d.key] != d {
			result.Error = "session changed"
		} else if err := p.takeOver(d); err != nil {
			result.Error = err.Error()
		}
	case "release\n":
		if s.live[d.key] != d || d.manual == nil {
			result.Error = "manual window already closed"
		} else {
			d.handingBack = true
			_ = d.manual.Process.Kill()
		}
	default:
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	if string(cmd) == "preview\n" && d.alive() && d.preview.TryLock() {
		defer d.preview.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		p.readPreview(ctx, &result)
	}
	_ = json.NewEncoder(conn).Encode(result)
}

var pssRE = regexp.MustCompile(`TOTAL PSS:\s*([0-9]+)`)

func (p *phone) readPreview(ctx context.Context, result *monitorReply) {
	apps, err := p.activeApps(ctx)
	if err == nil && pkgRE.MatchString(apps[p.display]) {
		result.Package = apps[p.display]
		// Android PSS is an estimate for the app, not the display encoder.
		d := p.owner
		if result.Package != d.sampleApp || time.Since(d.sampleTime) > 15*time.Second {
			d.sampleApp, d.sampleTime, d.sampleKB = result.Package, time.Now(), 0
			out, err := p.sh(ctx, "dumpsys meminfo --local "+result.Package+" | grep 'TOTAL PSS:'")
			if m := pssRE.FindStringSubmatch(out); err == nil && m != nil {
				d.sampleKB, _ = strconv.Atoi(m[1])
			}
		}
		result.MemoryKB = d.sampleKB
	}
	res, _, err := p.screenshot(ctx, nil, screenshotIn{MaxSide: 480})
	if err == nil {
		result.Preview = res.Content[0].(*mcp.ImageContent).Data
	}
}
