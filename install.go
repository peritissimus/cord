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
)

const daemonPlist = "/Library/LaunchDaemons/" + label + ".plist"

func agentPlist(home string) string {
	return filepath.Join(home, "Library/LaunchAgents", menubarLabel+".plist")
}

// install copies binaries into a root-owned directory (so nothing in the
// user's home runs as root) and registers both launchd jobs.
func install() error {
	if os.Geteuid() != 0 {
		return errors.New("run with sudo")
	}
	u, err := user.Lookup(os.Getenv("SUDO_USER"))
	if err != nil || u.Uid == "0" {
		return errors.New("run via sudo from your normal user account")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	src := filepath.Dir(filepath.Dir(exe)) // <repo>/bin/usbtether -> <repo>

	if err := os.MkdirAll(libDir, 0o755); err != nil {
		return err
	}
	for from, to := range map[string]string{
		exe:                                "usbtether",
		filepath.Join(src, "bin/sing-box"): "sing-box",
		filepath.Join(src, "assets/sing-box-android"): "sing-box-android",
	} {
		if err := copyFile(from, filepath.Join(libDir, to), 0o755); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(varDir, 0o755); err != nil {
		return err
	}

	bin := filepath.Join(libDir, "usbtether")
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
`, label, bin, u.Username, varDir, varDir)), 0o644); err != nil {
		return err
	}

	agent := agentPlist(u.HomeDir)
	_ = os.MkdirAll(filepath.Dir(agent), 0o755)
	if err := os.WriteFile(agent, []byte(fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>Label</key><string>%s</string>
  <key>ProgramArguments</key><array><string>%s</string><string>menubar</string></array>
  <key>RunAtLoad</key><true/>
  <key>ProcessType</key><string>Interactive</string>
  <key>LimitLoadToSessionType</key><string>Aqua</string>
</dict></plist>
`, menubarLabel, bin)), 0o644); err != nil {
		return err
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	_ = os.Chown(agent, uid, gid)

	gui := "gui/" + u.Uid
	_ = exec.Command("launchctl", "bootout", "system/"+label).Run()
	_ = exec.Command("launchctl", "bootout", gui+"/"+menubarLabel).Run()
	if out, err := exec.Command("launchctl", "bootstrap", "system", daemonPlist).CombinedOutput(); err != nil {
		return fmt.Errorf("load daemon: %v: %s", err, out)
	}
	if out, err := exec.Command("launchctl", "bootstrap", gui, agent).CombinedOutput(); err != nil {
		return fmt.Errorf("load menu bar: %v: %s", err, out)
	}
	// Bootstrapping from root doesn't fire RunAtLoad in the GUI domain; start it now.
	_ = exec.Command("launchctl", "kickstart", gui+"/"+menubarLabel).Run()
	fmt.Println("Installed. Plug in the phone (USB debugging on, USB mode: File transfer).")
	fmt.Println("Logs:", varDir)
	return nil
}

func uninstall() error {
	if os.Geteuid() != 0 {
		return errors.New("run with sudo")
	}
	if u, err := user.Lookup(os.Getenv("SUDO_USER")); err == nil {
		_ = exec.Command("launchctl", "bootout", "gui/"+u.Uid+"/"+menubarLabel).Run()
		_ = os.Remove(agentPlist(u.HomeDir))
	}
	_ = exec.Command("launchctl", "bootout", "system/"+label).Run()
	_ = os.Remove(daemonPlist)
	_ = os.RemoveAll(libDir)
	fmt.Println("Uninstalled. Logs left in", varDir)
	return nil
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
