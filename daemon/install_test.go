package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"testing/fstest"
)

func gz(t *testing.T, b []byte) []byte {
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	w.Write(b)
	w.Close()
	return buf.Bytes()
}

// installPayload unpacks what `make dist` embeds into the right places.
func TestInstallPayload(t *testing.T) {
	tmp := t.TempDir()

	// A tiny app bundle, archived the way the Makefile does.
	app := filepath.Join(tmp, "src", appName)
	os.MkdirAll(filepath.Join(app, "Contents/MacOS"), 0o755)
	os.WriteFile(filepath.Join(app, "Contents/MacOS/Cord"), []byte("app"), 0o755)
	zip := filepath.Join(tmp, "app.zip")
	if out, err := exec.Command("/usr/bin/ditto", "-c", "-k", "--keepParent", app, zip).CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	appZip, _ := os.ReadFile(zip)

	// scrcpy release layout: one top-level directory.
	var tb bytes.Buffer
	tw := tar.NewWriter(&tb)
	for _, f := range []struct {
		name string
		mode int64
		typ  byte
	}{
		{"scrcpy-macos-aarch64-v9/", 0o755, tar.TypeDir},
		{"scrcpy-macos-aarch64-v9/scrcpy", 0o755, tar.TypeReg},
		{"scrcpy-macos-aarch64-v9/adb", 0o755, tar.TypeReg},
		{"scrcpy-macos-aarch64-v9/scrcpy-server", 0o644, tar.TypeReg},
		{"scrcpy-macos-aarch64-v9/sub/../../escape", 0o644, tar.TypeReg},
	} {
		body := []byte(filepath.Base(f.name))
		h := &tar.Header{Name: f.name, Mode: f.mode, Typeflag: f.typ}
		if f.typ == tar.TypeReg {
			h.Size = int64(len(body))
		}
		tw.WriteHeader(h)
		if f.typ == tar.TypeReg {
			tw.Write(body)
		}
	}
	tw.Close()

	payload = fstest.MapFS{
		"sing-box.gz":         {Data: gz(t, []byte("mac"))},
		"sing-box-android.gz": {Data: gz(t, []byte("phone"))},
		"scrcpy.tar.gz":       {Data: gz(t, tb.Bytes())},
		"Cord.app.zip":        {Data: appZip},
	}
	defer func() { payload = nil }()

	lib := filepath.Join(tmp, "lib")
	apps := filepath.Join(tmp, "Applications")
	os.MkdirAll(lib, 0o755)
	os.MkdirAll(apps, 0o755)
	if err := installPayload(lib, filepath.Join(apps, appName)); err != nil {
		t.Fatal(err)
	}

	for path, want := range map[string]string{
		"lib/sing-box":                              "mac",
		"lib/sing-box-android":                      "phone",
		"lib/scrcpy/scrcpy":                         "scrcpy",
		"lib/scrcpy/adb":                            "adb",
		"lib/scrcpy/scrcpy-server":                  "scrcpy-server",
		"Applications/Cord.app/Contents/MacOS/Cord": "app",
	} {
		b, err := os.ReadFile(filepath.Join(tmp, path))
		if err != nil || string(b) != want {
			t.Errorf("%s = %q, %v; want %q", path, b, err, want)
		}
	}
	for path, exec := range map[string]bool{"lib/sing-box": true, "lib/scrcpy/adb": true, "lib/scrcpy/scrcpy-server": false} {
		st, _ := os.Stat(filepath.Join(tmp, path))
		if got := st.Mode()&0o111 != 0; got != exec {
			t.Errorf("%s executable = %v, want %v", path, got, exec)
		}
	}
	for _, p := range []string{"escape", "lib/escape", "lib/scrcpy/sub"} {
		if _, err := os.Stat(filepath.Join(tmp, p)); err == nil {
			t.Errorf("%s should not exist", p)
		}
	}
}
