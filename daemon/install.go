package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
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

	appSrc := filepath.Join(repo, "build", appName)
	if _, err := os.Stat(appSrc); err != nil {
		return fmt.Errorf("%s not built (run make): %w", appSrc, err)
	}

	removeLegacy(u)
	_ = exec.Command("launchctl", "bootout", "system/"+label).Run()
	_ = exec.Command("launchctl", "bootout", gui+"/"+appLabel).Run()
	// bootout returns before the old daemon has finished tearing down the
	// tunnel; bootstrapping the same label meanwhile fails with "5: I/O error".
	waitGone("system/" + label)
	waitGone(gui + "/" + appLabel)

	// Daemon + sing-box binaries, root-owned.
	if err := os.MkdirAll(libDir, 0o755); err != nil {
		return err
	}
	for from, to := range map[string]string{
		exe: "cordd",
		filepath.Join(repo, "vendor/sing-box-darwin"):  "sing-box",
		filepath.Join(repo, "vendor/sing-box-android"): "sing-box-android",
	} {
		if err := copyFile(from, filepath.Join(libDir, to), 0o755); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(varDir, 0o755); err != nil {
		return err
	}

	// Cord.app into /Applications, owned by the user like any other app.
	appDst := filepath.Join("/Applications", appName)
	_ = os.RemoveAll(appDst)
	if out, err := exec.Command("/usr/bin/ditto", appSrc, appDst).CombinedOutput(); err != nil {
		return fmt.Errorf("copy app: %v: %s", err, out)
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

	fmt.Println("Cord installed. Plug in the phone (USB debugging on, USB mode: File transfer).")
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
	tmp := to + ".new"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	_ = os.Chown(tmp, 0, 0)
	return os.Rename(tmp, to)
}
