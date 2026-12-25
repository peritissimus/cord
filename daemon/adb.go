package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ADB runs adb as the desktop user (not root), so the user's ~/.android keys
// are used and the phone does not ask for authorisation again.
type ADB struct {
	path string
	cred *syscall.Credential
	env  []string

	known    handsets
	bookPath string // phone keys and the default, see phoneBook
}

func newADB(username string) (*ADB, error) {
	a := &ADB{path: findADB()}
	home := os.Getenv("HOME")
	if username != "" {
		u, err := user.Lookup(username)
		if err != nil {
			return nil, err
		}
		home = u.HomeDir
		if os.Geteuid() == 0 {
			uid, _ := strconv.Atoi(u.Uid)
			gid, _ := strconv.Atoi(u.Gid)
			a.cred = &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}
		}
	}
	a.bookPath = filepath.Join(home, "Library", "Application Support", "Cord", "phones.json")
	a.env = []string{
		"HOME=" + home,
		"USER=" + username,
		"PATH=/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin",
		"TMPDIR=/tmp",
	}
	return a, nil
}

func (a *ADB) cmd(ctx context.Context, args ...string) *exec.Cmd {
	c := exec.CommandContext(ctx, a.path, args...)
	c.Env = a.env
	if a.cred != nil {
		c.SysProcAttr = &syscall.SysProcAttr{Credential: a.cred}
	}
	return c
}

func (a *ADB) run(ctx context.Context, timeout time.Duration, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out, err := a.cmd(ctx, args...).CombinedOutput()
	s := strings.TrimSpace(string(out))
	if err != nil {
		return s, fmt.Errorf("adb %s: %v: %s", strings.Join(args, " "), err, s)
	}
	return s, nil
}

func (a *ADB) shell(ctx context.Context, serial, script string) (string, error) {
	return a.run(ctx, 30*time.Second, "-s", serial, "shell", script)
}

// writeFile streams data to a path on the phone without a temp file.
func (a *ADB) writeFile(ctx context.Context, serial, path string, data io.Reader) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	c := a.cmd(ctx, "-s", serial, "shell", "cat > "+path)
	c.Stdin = data
	if out, err := c.CombinedOutput(); err != nil {
		return fmt.Errorf("write %s: %v: %s", path, err, out)
	}
	return nil
}

type device struct {
	Serial string
	State  string // device, unauthorized, offline, ...
	Model  string

	Transport string // new for each connection
}

func (a *ADB) devices(ctx context.Context) ([]device, error) {
	out, err := a.run(ctx, 10*time.Second, "devices", "-l")
	if err != nil {
		return nil, err
	}
	var devs []device
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 2 || strings.HasPrefix(sc.Text(), "List of") || strings.HasPrefix(f[0], "*") {
			continue
		}
		d := device{Serial: f[0], State: f[1]}
		for _, kv := range f[2:] {
			if m, ok := strings.CutPrefix(kv, "model:"); ok {
				d.Model = m
			} else if id, ok := strings.CutPrefix(kv, "transport_id:"); ok {
				d.Transport = id
			}
		}
		devs = append(devs, d)
	}
	return devs, nil
}

// rndisPhonePresent reports whether a phone is plugged in with USB tethering
// (RNDIS) active, which hides adb on many vendor builds.
func rndisPhonePresent(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/sbin/ioreg", "-c", "IOUSBHostInterface", "-w0").Output()
	return err == nil && strings.Contains(string(out), "RNDIS Communications Control")
}

// findADB prefers an adb the user already has (Homebrew or PATH), so Cord
// and the user's own adb commands share one adb server version; otherwise it
// falls back to the adb bundled with scrcpy by the prebuilt installer.
// Cord.app's Mirror (PhoneMirror.swift) searches in the same order.
func findADB() string {
	if p, err := exec.LookPath("adb"); err == nil {
		return p
	}
	for _, p := range []string{"/opt/homebrew/bin/adb", "/usr/local/bin/adb", filepath.Join(libDir, "scrcpy", "adb")} {
		if st, err := os.Stat(p); err == nil && st.Mode()&0o111 != 0 {
			return p
		}
	}
	return "/opt/homebrew/bin/adb" // not installed; the error will name this path
}
