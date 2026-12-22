package main

import (
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

//go:embed android/field.dex
var fieldDex []byte

// Use stdin for both the dex and the user's text. Neither belongs in process
// arguments or error messages. The directory is private to this invocation.
const fieldShell = `set -e
dir=$(mktemp -d /data/local/tmp/cord-field.XXXXXX)
trap 'rm -f "$dir/field.dex"; rmdir "$dir" 2>/dev/null || true' EXIT
read -r dex
printf '%s' "$dex" | base64 -d > "$dir/field.dex"
chmod 400 "$dir/field.dex"
CLASSPATH="$dir/field.dex" app_process /system/bin CordField`

func (p *phone) editField(ctx context.Context, value string, clear, noObserve bool) (*mcp.CallToolResult, any, error) {
	if p.display <= 0 || p.owner == nil || p.owner.id != p.display {
		return nil, nil, errors.New("a live background display is required")
	}
	action := "insert"
	msg := fmt.Sprintf("typed %d characters", utf8.RuneCountInString(value))
	if clear {
		action, msg, value = "clear", "cleared the field", ""
	} else if !validFieldText(value) {
		return nil, nil, errors.New("give 1–65536 bytes of text without NUL")
	}
	if err := p.runField(ctx, action, value, ""); err != nil {
		return nil, nil, err
	}
	return p.act(ctx, "", msg, noObserve)
}

type setTextIn struct {
	screenInput
	Text      string `json:"text" jsonschema:"replacement Unicode text, without submitting"`
	NoObserve bool   `json:"no_observe,omitempty"`
}

func validFieldText(value string) bool {
	return len(value) > 0 && len(value) <= 65536 && utf8.ValidString(value) && !strings.ContainsRune(value, 0)
}

func (p *phone) setText(ctx context.Context, _ *mcp.CallToolRequest, in setTextIn) (*mcp.CallToolResult, any, error) {
	if !validFieldText(in.Text) {
		return nil, nil, errors.New("give 1–65536 bytes of text without NUL")
	}
	if _, err := p.ensureAwake(ctx); err != nil {
		return nil, nil, err
	}
	p.awakeChecked = true
	if err := p.runField(ctx, "replace", in.Text, ""); err != nil {
		return nil, nil, err
	}
	return p.act(ctx, "", "replaced focused text and verified it", in.NoObserve)
}

func (p *phone) runField(ctx context.Context, action, value, expected string) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	apps, err := p.activeApps(ctx)
	if err != nil {
		return err
	}
	pkg := apps[p.display]
	if expected != "" && pkg != expected {
		return errors.New("foreground app changed before editing")
	}
	if !pkgRE.MatchString(pkg) {
		return errors.New("cannot identify the app on this display")
	}
	if p.sessions != nil && p.sessions.ui != nil {
		sn, err := p.serial(ctx)
		if err != nil {
			return err
		}
		r, err := p.sessions.ui.call(ctx, p.adb, sn, uiRequest{Display: p.display, Op: action, Pkg: pkg, Value: value})
		if !errors.Is(err, errUIUnavailable) {
			if err != nil {
				return fmt.Errorf("edit unconfirmed, inspect before retrying: %w", err)
			}
			if r.Result != "OK" {
				return fmt.Errorf("direct edit: %s", r.Result)
			}
			return nil
		}
	}
	lock, err := phoneLock(ctx, "ui")
	if err != nil {
		return err
	}
	defer lock.Close()
	out, err := p.runHelper(ctx, pkg, action, value)
	if err != nil {
		return fmt.Errorf("direct edit unconfirmed, inspect before retrying: %w", err)
	}
	if result := strings.TrimSpace(string(out)); result != "OK" {
		return fmt.Errorf("direct edit: %s", result)
	}
	return nil
}

func (p *phone) runHelper(ctx context.Context, pkg, action, value string) ([]byte, error) {
	sn, err := p.serial(ctx)
	if err != nil {
		return nil, err
	}
	cmd := p.adb.cmd(ctx, "-s", sn, "shell", "-T", fieldShell+fmt.Sprintf(" %d %s %s", p.display, pkg, action))
	cmd.Stdin = strings.NewReader(base64.StdEncoding.EncodeToString(fieldDex) + "\n" + base64.StdEncoding.EncodeToString([]byte(value)) + "\n")
	return cmd.Output()
}

// Caller holds the phone's UiAutomation lock. Never accept an unscoped root.
func (p *phone) directTree(ctx context.Context) ([]uiNode, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	data, err := p.runHelper(ctx, "-", "tree", "")
	if err != nil {
		return nil, err
	}
	var tree struct {
		Display int
		Root    uiNode
	}
	if json.Unmarshal(data, &tree) != nil || tree.Display != p.display || tree.Root.Pkg == "" {
		return nil, errors.New("unavailable display tree")
	}
	return []uiNode{tree.Root}, nil
}
