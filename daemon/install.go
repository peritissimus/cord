package main

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const daemonPlist = "/Library/LaunchDaemons/" + label + ".plist"

func agentPlist(home string) string {
	return filepath.Join(home, "Library/LaunchAgents", appLabel+".plist")
}

// Earlier name of this project; removed on install so the two never fight
// over the TUN, ports and the network service.
var legacy = struct{ daemon, agent, lib string }{
	"local.usbtether", "local.usbtether.menubar", "/usr/local/lib/usbtether",
}

// install copies the daemon into a root-owned directory (so nothing in the
// user's home runs as root), installs Cord.app, and registers launchd jobs.
//
// Expected layout (what `make` produces):
//
//	<repo>/build/cordd              this binary
//	<repo>/build/Cord.app           the menu bar app
//	<repo>/vendor/sing-box-darwin   sing-box for the Mac
//	<repo>/vendor/sing-box-android  sing-box for the phone
func install() error {
	if os.Geteuid() != 0 {
		return errors.New("run with sudo")
	}
	u, err := sudoUser()
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	repo := filepath.Dir(filepath.Dir(exe))
	gui := "gui/" + u.Uid

	if payload == nil {
		appSrc := filepath.Join(repo, "build", appName)
		if _, err := os.Stat(appSrc); err != nil {
			return fmt.Errorf("%s not built (run make): %w", appSrc, err)
		}
	}

	removeLegacy(u)
	_ = exec.Command("launchctl", "bootout", "system/"+label).Run()
	_ = exec.Command("launchctl", "bootout", gui+"/"+appLabel).Run()
	// bootout returns before the old daemon has finished tearing down the
	// tunnel; bootstrapping the same label meanwhile fails with "5: I/O error".
	waitGone("system/" + label)
	waitGone(gui + "/" + appLabel)

	// Daemon + sing-box binaries root-owned in libDir; Cord.app in /Applications.
	if err := os.MkdirAll(libDir, 0o755); err != nil {
		return err
	}
	if err := copyFile(exe, filepath.Join(libDir, "cordd"), 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(varDir, 0o755); err != nil {
		return err
	}
	appDst := filepath.Join("/Applications", appName)
	_ = os.RemoveAll(appDst)
	if payload != nil {
		err = installPayload(libDir, appDst)
	} else {
		err = installFromRepo(repo, appDst)
	}
	if err != nil {
		return err
	}
	_ = exec.Command("/usr/sbin/chown", "-R", u.Uid+":"+u.Gid, appDst).Run()

	if err := os.WriteFile(daemonPlist, []byte(fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>Label</key><string>%s</string>
  <key>ProgramArguments</key><array>
    <string>%s</string><string>daemon</string><string>-user</string><string>%s</string>
  </array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>StandardOutPath</key><string>%s/daemon.log</string>
  <key>StandardErrorPath</key><string>%s/daemon.log</string>
</dict></plist>
`, label, filepath.Join(libDir, "cordd"), u.Username, varDir, varDir)), 0o644); err != nil {
		return err
	}

	agent := agentPlist(u.HomeDir)
	_ = os.MkdirAll(filepath.Dir(agent), 0o755)
	if err := os.WriteFile(agent, []byte(fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>Label</key><string>%s</string>
  <key>ProgramArguments</key><array><string>%s/Contents/MacOS/Cord</string></array>
  <key>RunAtLoad</key><true/>
  <key>ProcessType</key><string>Interactive</string>
  <key>LimitLoadToSessionType</key><string>Aqua</string>
</dict></plist>
`, appLabel, appDst)), 0o644); err != nil {
		return err
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	_ = os.Chown(agent, uid, gid)

	if err := bootstrap("system", daemonPlist); err != nil {
		return fmt.Errorf("load daemon: %w", err)
	}
	if err := bootstrap(gui, agent); err != nil {
		return fmt.Errorf("load app: %w", err)
	}
	// Bootstrapping from root doesn't fire RunAtLoad in the GUI domain; start it now.
	_ = exec.Command("launchctl", "kickstart", gui+"/"+appLabel).Run()

	fmt.Println("Cord", version, "installed. Plug in the phone (USB debugging on, USB mode: File transfer).")
	fmt.Println("If macOS asks to allow the phone (\"Allow accessory to connect?\"), click Allow.")
	fmt.Println("Logs:", varDir)
	fmt.Println("Phone control for AI agents: run `cordd mcp-register` (without sudo) to add it to Claude Code and Codex.")
	return nil
}

func uninstall() error {
	if os.Geteuid() != 0 {
		return errors.New("run with sudo")
	}
	if u, err := sudoUser(); err == nil {
		_ = exec.Command("launchctl", "bootout", "gui/"+u.Uid+"/"+appLabel).Run()
		_ = os.Remove(agentPlist(u.HomeDir))
		removeLegacy(u)
	}
	_ = exec.Command("launchctl", "bootout", "system/"+label).Run()
	_ = os.Remove(daemonPlist)
	_ = os.RemoveAll(libDir)
	_ = os.RemoveAll(filepath.Join("/Applications", appName))
	fmt.Println("Cord uninstalled. Logs left in", varDir)
	return nil
}

// waitGone waits (up to 15s) until launchd no longer knows the service.
func waitGone(target string) {
	for i := 0; i < 60; i++ {
		if exec.Command("launchctl", "print", target).Run() != nil {
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// bootstrap loads a launchd job, retrying while a previous instance is still
// shutting down (launchd reports that as error 5).
func bootstrap(domain, plist string) error {
	var out []byte
	var err error
	for i := 0; i < 10; i++ {
		out, err = exec.Command("launchctl", "bootstrap", domain, plist).CombinedOutput()
		if err == nil {
			return nil
		}
		time.Sleep(time.Second)
	}
	return fmt.Errorf("%v: %s", err, out)
}

func removeLegacy(u *user.User) {
	_ = exec.Command("launchctl", "bootout", "gui/"+u.Uid+"/"+legacy.agent).Run()
	_ = exec.Command("launchctl", "bootout", "system/"+legacy.daemon).Run()
	_ = os.Remove(filepath.Join(u.HomeDir, "Library/LaunchAgents", legacy.agent+".plist"))
	_ = os.Remove("/Library/LaunchDaemons/" + legacy.daemon + ".plist")
	_ = os.RemoveAll(legacy.lib)
}

func sudoUser() (*user.User, error) {
	u, err := user.Lookup(os.Getenv("SUDO_USER"))
	if err != nil || u.Uid == "0" {
		return nil, errors.New("run via sudo from your normal user account")
	}
	return u, nil
}

func copyFile(from, to string, mode os.FileMode) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	return writeFile(to, in, mode)
}

// writeFile writes r to a root-owned file, replacing any old one atomically
// (a running binary is never overwritten in place).
func writeFile(to string, r io.Reader, mode os.FileMode) error {
	tmp := to + ".new"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, r); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	_ = os.Chown(tmp, 0, 0)
	_ = os.Chmod(tmp, mode)
	return os.Rename(tmp, to)
}

// installFromRepo installs from a source build: <repo>/vendor and <repo>/build.
func installFromRepo(repo, appDst string) error {
	for from, to := range map[string]string{
		filepath.Join(repo, "vendor/sing-box-darwin"):  "sing-box",
		filepath.Join(repo, "vendor/sing-box-android"): "sing-box-android",
	} {
		if err := copyFile(from, filepath.Join(libDir, to), 0o755); err != nil {
			return err
		}
	}
	if out, err := exec.Command("/usr/bin/ditto", filepath.Join(repo, "build", appName), appDst).CombinedOutput(); err != nil {
		return fmt.Errorf("copy app: %v: %s", err, out)
	}
	return nil
}

// installPayload installs from the files embedded by `make dist`:
//
//	sing-box.gz, sing-box-android.gz  -> lib
//	scrcpy.tar.gz (official release)  -> lib/scrcpy (scrcpy, scrcpy-server, adb)
//	Cord.app.zip (ditto archive)      -> /Applications
func installPayload(lib, appDst string) error {
	for from, to := range map[string]string{"sing-box.gz": "sing-box", "sing-box-android.gz": "sing-box-android"} {
		if err := withGzip(from, func(r io.Reader) error {
			return writeFile(filepath.Join(lib, to), r, 0o755)
		}); err != nil {
			return fmt.Errorf("%s: %w", from, err)
		}
	}

	dir := filepath.Join(lib, "scrcpy")
	_ = os.RemoveAll(dir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := withGzip("scrcpy.tar.gz", func(r io.Reader) error {
		tr := tar.NewReader(r)
		for {
			h, err := tr.Next()
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return err
			}
			// Drop the top-level "scrcpy-macos-aarch64-vX/" directory.
			_, rest, ok := strings.Cut(h.Name, "/")
			if h.Typeflag != tar.TypeReg || !ok || rest == "" || strings.Contains(rest, "/") || rest == ".." {
				continue
			}
			if err := writeFile(filepath.Join(dir, rest), tr, os.FileMode(h.Mode)&0o755); err != nil {
				return err
			}
		}
	}); err != nil {
		return fmt.Errorf("scrcpy: %w", err)
	}

	zip, err := os.CreateTemp("", "cord-app-*.zip")
	if err != nil {
		return err
	}
	defer os.Remove(zip.Name())
	src, err := payload.Open("Cord.app.zip")
	if err != nil {
		return err
	}
	_, err = io.Copy(zip, src)
	src.Close()
	if cerr := zip.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if out, err := exec.Command("/usr/bin/ditto", "-x", "-k", zip.Name(), filepath.Dir(appDst)).CombinedOutput(); err != nil {
		return fmt.Errorf("unpack app: %v: %s", err, out)
	}
	return nil
}

func withGzip(name string, fn func(io.Reader) error) error {
	f, err := payload.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer zr.Close()
	return fn(zr)
}
