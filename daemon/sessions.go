package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The host shares displays, never action targets, between client connections.
const maxSessions = 5

type sessionPool struct {
	mainMu   sync.Mutex
	mainBusy map[string]*sync.RWMutex // main display locks, by phone
	ui       *uiBridge
	mu       sync.Mutex
	live     map[string]*displaySession
	closed   bool
	awakeAt  map[string]time.Time // last confirmed wake state, by phone
}

// Reuse a wake check for a moment, so a run of quick actions pays for one.
const awakeFor = 3 * time.Second

func (s *sessionPool) recentlyAwake(sn string) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	at, ok := s.awakeAt[sn]
	return ok && time.Since(at) < awakeFor
}

func (s *sessionPool) setAwake(sn string, awake bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !awake {
		delete(s.awakeAt, sn)
		return
	}
	if s.awakeAt == nil {
		s.awakeAt = map[string]time.Time{}
	}
	s.awakeAt[sn] = time.Now()
}

type displaySession struct {
	previous    runSnapshot        // protected by busy
	cancelRun   context.CancelFunc // protected by pool.mu
	notice      string
	handingBack bool
	// key is stable across detach/reconnect. client is the current connection.
	key, name, agent, client string
	persistent               bool
	manual                   *exec.Cmd
	stopMonitor              func()
	// busy serializes app actions. A new owner must observe before acting.
	canReuse      bool
	needsReview   bool
	reviewEpoch   uint64 // invalidates app handles after manual control or reattachment
	restoreFailed bool
	lastApp       string
	phoneID       string // hardware serial, kept when the connection changes
	serial        string
	id            int
	process       *os.Process
	pipe          io.WriteCloser
	done          chan struct{}
	unlinked      chan struct{}
	busy          sync.Mutex
	preview       sync.Mutex
	sampleApp     string
	sampleTime    time.Time
	sampleKB      int
}

func (d *displaySession) alive() bool {
	select {
	case <-d.done:
		return false
	default:
		return true
	}
}

func (d *displaySession) stop() {
	// scrcpy can ignore SIGTERM. Kill only the child we started. Its socket
	// closing releases the Android virtual display and destroys its contents.
	if d.pipe != nil && d.alive() {
		d.pipe.Close()
		select {
		case <-d.done:
		case <-time.After(2 * time.Second):
		}
	}
	if d.alive() {
		_ = d.process.Kill()
		<-d.done
	}
	if d.manual != nil {
		_ = d.manual.Process.Kill()
	}
	if d.stopMonitor != nil {
		d.stopMonitor()
	}
	if d.unlinked != nil {
		<-d.unlinked
	}
}

func (s *sessionPool) prune() {
	for name, d := range s.live {
		if !d.alive() && d.stopMonitor == nil {
			delete(s.live, name)
		}
	}
}

func (s *sessionPool) shutdown() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	if s.ui != nil {
		s.ui.shutdown()
	}
	for _, d := range s.live {
		d.stop()
	}
	clear(s.live)
}

func agentName(req *mcp.CallToolRequest) string {
	if req != nil && req.Session != nil {
		if params := req.Session.InitializeParams(); params != nil && params.ClientInfo != nil {
			name := strings.TrimSpace(params.ClientInfo.Name)
			if name != "" && len(name) <= 100 && !strings.ContainsAny(name, "/\n\r\x00") {
				return name
			}
		}
	}
	return "MCP"
}

// All map lookups and changes of ownership are protected by the pool lock.
func (s *sessionPool) find(client, name string) *displaySession {
	for _, d := range s.live {
		if d.client == client && d.name == name {
			return d
		}
	}
	return nil
}

func (s *sessionPool) count(client string) int {
	n := 0
	for _, d := range s.live {
		if d.client == client {
			n++
		}
	}
	return n
}

func (s *sessionPool) stopIdleUI() {
	if s.ui != nil && len(s.live) == 0 {
		s.ui.stopIdle()
	}
}

func (s *sessionPool) release(client string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.stopIdleUI()
	for k, d := range s.live {
		if d.client != client {
			continue
		}
		if d.persistent || d.manual != nil {
			d.client = ""
		} else {
			delete(s.live, k)
			d.stop()
		}
	}
}

func (p *phone) listSessions(_ context.Context, req *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
	s := p.sessions
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prune()
	var lines []string
	for _, d := range s.live {
		if d.client != p.client && !(d.persistent && d.client == "" && d.agent == agentName(req)) {
			continue
		}
		mode := "temporary"
		if d.persistent {
			mode = "persistent"
		}
		lines = append(lines, fmt.Sprintf("%s (display %d, %s, %s, %s, %s, phone %s)", d.name, d.id, d.agent, mode, d.status(), d.backend(), p.adb.label(d.phone())))
	}
	sort.Strings(lines)
	return text(fmt.Sprintf("%d background sessions\n%s", len(lines), strings.Join(lines, "\n"))), nil, nil
}

func (d *displaySession) status() string {
	switch {
	case !d.alive():
		return "recovering"
	case d.manual != nil:
		return "manual"
	case d.restoreFailed:
		return "reopen app"
	case d.client == "":
		return "detached"
	default:
		return "active"
	}
}

func (d *displaySession) phone() string {
	if d.phoneID != "" {
		return d.phoneID
	}
	return d.serial
}

func (d *displaySession) backend() string {
	if d.pipe != nil {
		return "native"
	}
	return "scrcpy"
}

type closeSessionIn struct {
	Session string `json:"session" jsonschema:"background session name"`
}

func (p *phone) resumeSession(_ context.Context, req *mcp.CallToolRequest, in closeSessionIn) (*mcp.CallToolResult, any, error) {
	s := p.sessions
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.find(p.client, in.Session) != nil || s.count(p.client) >= maxSessions {
		return nil, nil, errors.New("session already attached or client limit reached")
	}
	for _, d := range s.live {
		if d.name != in.Session || !d.persistent || d.agent != agentName(req) || d.client != "" {
			continue
		}
		if !d.busy.TryLock() {
			return nil, nil, errors.New("display busy, try again")
		}
		defer d.busy.Unlock()
		d.client = p.client
		d.needsReview = true
		return text(fmt.Sprintf("resumed %s (display %d, %s). Inspect ui_tree or screenshot before acting", d.name, d.id, d.status())), nil, nil
	}
	return nil, nil, errors.New("no detached session with that name for this agent")
}

func (p *phone) closeSession(_ context.Context, _ *mcp.CallToolRequest, in closeSessionIn) (*mcp.CallToolResult, any, error) {
	s := p.sessions
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.find(p.client, in.Session)
	if d == nil {
		return nil, nil, fmt.Errorf("no background session %q", in.Session)
	}
	if d.manual != nil {
		return nil, nil, errors.New("cannot close while the user has manual control")
	}
	if err := s.closeLocked(d); err != nil {
		return nil, nil, err
	}
	return text("closed " + in.Session), nil, nil
}

func (s *sessionPool) closeLocked(d *displaySession) error {
	if !d.busy.TryLock() {
		return fmt.Errorf("session %q is busy, retry after the current action", d.name)
	}
	defer d.busy.Unlock()
	for key, current := range s.live {
		if current == d {
			delete(s.live, key)
			d.stop()
			s.stopIdleUI()
			return nil
		}
	}
	return errors.New("session already closed")
}

type screenInput struct {
	phoneInput
	Session sessionName `json:"session,omitempty" jsonschema:"named background display from open_app. Omit for the main screen"`
}

type sessionName string

var nameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$`)

// Only an omitted field means the main screen.
func (n *sessionName) UnmarshalJSON(b []byte) error {
	var name string
	if err := json.Unmarshal(b, &name); err != nil || !nameRE.MatchString(name) {
		return errors.New("session must be 1–32 letters, digits, underscores or hyphens, starting with a letter or digit")
	}
	*n = sessionName(name)
	return nil
}

func (in screenInput) sessionName() string { return string(in.Session) }

// Bind the entire operation, including any waits and follow-up observation,
// to one phone and display. The server's default target is never mutated.
func onScreen[T interface {
	sessionName() string
	phoneName() string
}](p *phone, fn func(*phone, context.Context, *mcp.CallToolRequest, T) (*mcp.CallToolResult, any, error)) mcp.ToolHandlerFor[T, any] {
	return func(ctx context.Context, req *mcp.CallToolRequest, in T) (*mcp.CallToolResult, any, error) {
		target := *p
		name := in.sessionName()
		app, create := any(in).(openAppIn)
		target.agent = agentName(req)
		target.want = in.phoneName()
		target.persistent = app.Persistent
		if name == "" && app.Persistent {
			return nil, nil, errors.New("persistent requires a named session")
		}
		if name != "" {
			switch any(in).(type) {
			case keyIn:
				return nil, nil, errors.New("key events can affect the main screen and are disabled in background sessions")
			}
			d, created, err := target.acquire(ctx, name, create)
			if err != nil {
				return nil, nil, err
			}
			defer d.busy.Unlock()
			target.display, target.phoneID, target.boundSerial, target.owner = d.id, d.phone(), d.serial, d
			_, tree := any(in).(uiTreeIn)
			_, shot := any(in).(screenshotIn)
			if d.needsReview && !tree && !shot && !(create && d.restoreFailed) {
				return nil, nil, errors.New("session changed, inspect ui_tree or screenshot before acting")
			}
			if d.needsReview {
				d.previous = runSnapshot{}
			}
			target.previous = &d.previous
			if tree && d.canReuse && !d.needsReview {
				target.readMode = "peek"
			}
			d.canReuse = false
			res, out, err := fn(&target, ctx, req, in)
			d.canReuse = tree && err == nil
			if err == nil && (tree || shot) {
				if d.needsReview {
					d.reviewEpoch++
				}
				d.needsReview = false
			}
			if err == nil && create {
				p.sessions.mu.Lock()
				d.restoreFailed = false
				p.sessions.mu.Unlock()
			}
			if err != nil && created {
				p.sessions.mu.Lock()
				if p.sessions.live[d.key] == d {
					delete(p.sessions.live, d.key)
					d.stop()
				}
				p.sessions.mu.Unlock()
			}
			if res != nil {
				res.Content = append(res.Content, &mcp.TextContent{Text: fmt.Sprintf("session %s (display %d)", name, d.id)})
			}
			return res, out, err
		}
		h, err := target.handset(ctx)
		if err != nil {
			return nil, nil, err
		}
		// A main-screen run must not interleave with other clients' input.
		if p.sessions != nil {
			lock := p.sessions.mainScreen(h.ID)
			if _, batch := any(in).(runIn); batch {
				if !lock.TryLock() {
					return nil, nil, errors.New("main screen is busy")
				}
				defer lock.Unlock()
			} else {
				if !lock.TryRLock() {
					return nil, nil, errors.New("main screen run in progress")
				}
				defer lock.RUnlock()
			}
		}
		target.phoneID, target.boundSerial = h.ID, h.Serial
		return fn(&target, ctx, req, in)
	}
}

func (p *phone) acquire(ctx context.Context, name string, create bool) (*displaySession, bool, error) {
	s := p.sessions
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prune()
	if s.closed {
		return nil, false, errors.New("server closing")
	}
	if d := s.find(p.client, name); d != nil {
		if !d.alive() {
			return nil, false, errors.New("display recovering, inspect it again when ready")
		}
		if d.manual != nil {
			return nil, false, errors.New("manual control active, wait for the user to return control")
		}
		if p.persistent && !d.persistent {
			return nil, false, errors.New("choose persistence when creating a session")
		}
		if p.want != "" {
			if h, err := p.adb.resolve(ctx, p.want); err != nil {
				return nil, false, err
			} else if h.ID != d.phone() {
				return nil, false, fmt.Errorf("session %q is on phone %s, not %s", name, p.adb.label(d.phone()), p.adb.label(h.ID))
			}
		}
		if !d.busy.TryLock() {
			return nil, false, fmt.Errorf("session %q is busy, retry after the current action", name)
		}
		return d, false, nil
	}
	if !create {
		return nil, false, fmt.Errorf("no background session %q, use open_app with session first", name)
	}
	for _, other := range s.live {
		if other.agent == p.agent && other.name == name && other.persistent && (p.persistent || other.client == "") {
			return nil, false, errors.New("persistent session exists, use resume_session when detached")
		}
	}
	if s.count(p.client) >= maxSessions {
		return nil, false, fmt.Errorf("limit of %d sessions reached, close a session first", maxSessions)
	}
	h, err := p.handset(ctx)
	if err != nil {
		return nil, false, err
	}
	d, err := p.startDisplay(ctx, h.Serial)
	if err != nil {
		return nil, false, err
	}
	d.phoneID = h.ID
	d.key, d.name, d.agent, d.client, d.persistent = p.client+"/"+name, name, p.agent, p.client, p.persistent
	if err := p.monitor(name, d); err != nil {
		d.stop()
		return nil, false, fmt.Errorf("start session manager: %w", err)
	}
	d.busy.Lock()
	if s.live == nil {
		s.live = make(map[string]*displaySession)
	}
	s.live[d.key] = d
	return d, true, nil
}

func findScrcpy() (string, error) {
	for _, path := range []string{"scrcpy", "/opt/homebrew/bin/scrcpy", "/usr/local/bin/scrcpy", filepath.Join(libDir, "scrcpy", "scrcpy")} {
		if bin, err := exec.LookPath(path); err == nil {
			return bin, nil
		}
	}
	return "", errors.New("background sessions require scrcpy (bundled with Cord or brew install scrcpy)")
}

var newDisplayRE = regexp.MustCompile(`New display: [0-9]+x[0-9]+[^\r\n]*\(id=([1-9][0-9]*)\)`)

// os/exec serializes writes when stdout and stderr share this writer.
type displayLog struct {
	buf   strings.Builder
	ready chan int
}

func (l *displayLog) Write(b []byte) (int, error) {
	if l.ready != nil && l.buf.Len() < 16384 {
		l.buf.Write(b)
		if m := newDisplayRE.FindStringSubmatch(l.buf.String()); m != nil {
			if id, err := strconv.Atoi(m[1]); err == nil {
				l.ready <- id
				l.ready = nil
			}
		}
	}
	return len(b), nil
}

func (p *phone) startStream(ctx context.Context, sn string) (*displaySession, error) {
	bin, err := findScrcpy()
	if err != nil {
		return nil, err
	}
	// Keep the video stream alive without saving frames or opening a window.
	cmd := exec.Command(bin, "--serial="+sn, "--no-window", "--no-audio", "--no-power-on",
		"--no-clipboard-autosync", "--no-vd-system-decorations", "--display-ime-policy=local",
		"--new-display=720x1600/320", "--max-fps=5", "--video-bit-rate=200K",
		"--record=/dev/null", "--record-format=mkv")
	cmd.Env = append(os.Environ(), "ADB="+p.adb.path)
	return startChild(ctx, sn, cmd, nil)
}
