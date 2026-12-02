package main

// `cordd mcp-register`: add (or remove) Cord's MCP server in AI coding clients,
// using each client's own CLI so their config formats stay theirs to manage.

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

type mcpClient struct {
	name    string   // shown to the user
	bin     string   // CLI name
	extra   []string // fallback locations when not on PATH
	add     func(cli, server string) []string
	remove  func(cli string) []string
	checkFn func(cli string) []string
}

var mcpClients = []mcpClient{
	{
		name:  "Claude Code",
		bin:   "claude",
		extra: []string{"~/.local/bin/claude", "/opt/homebrew/bin/claude", "/usr/local/bin/claude"},
		add: func(cli, server string) []string {
			return []string{cli, "mcp", "add", "--scope", "user", "cord", "--", server, "mcp"}
		},
		remove:  func(cli string) []string { return []string{cli, "mcp", "remove", "--scope", "user", "cord"} },
		checkFn: func(cli string) []string { return []string{cli, "mcp", "get", "cord"} },
	},
	{
		name:  "Codex",
		bin:   "codex",
		extra: []string{"~/.bun/bin/codex", "/opt/homebrew/bin/codex", "/usr/local/bin/codex", "~/.npm-global/bin/codex"},
		add: func(cli, server string) []string {
			return []string{cli, "mcp", "add", "cord", "--", server, "mcp"}
		},
		remove:  func(cli string) []string { return []string{cli, "mcp", "remove", "cord"} },
		checkFn: func(cli string) []string { return []string{cli, "mcp", "get", "cord"} },
	},
}

func findCLI(c mcpClient) string {
	if p, err := exec.LookPath(c.bin); err == nil {
		return p
	}
	home, _ := os.UserHomeDir()
	for _, p := range c.extra {
		p = strings.Replace(p, "~", home, 1)
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return p
		}
	}
	return ""
}

func run(argv []string) (string, error) {
	out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func mcpRegister(args []string) error {
	fs := flag.NewFlagSet("mcp-register", flag.ExitOnError)
	claude := fs.Bool("claude", false, "register with Claude Code")
	codex := fs.Bool("codex", false, "register with Codex")
	remove := fs.Bool("remove", false, "unregister instead")
	server := fs.String("bin", filepath.Join(libDir, "cordd"), "path to the cordd binary clients should run")
	_ = fs.Parse(args)

	if os.Geteuid() == 0 {
		return errors.New("run without sudo: client configs live in your home directory")
	}
	if !*claude && !*codex {
		*claude, *codex = true, true // default: every client that is installed
	}
	if !*remove {
		if _, err := os.Stat(*server); err != nil {
			return fmt.Errorf("%s not found (run `sudo cordd install` first, or pass -bin): %w", *server, err)
		}
	}

	failed := false
	for _, c := range mcpClients {
		if (c.bin == "claude" && !*claude) || (c.bin == "codex" && !*codex) {
			continue
		}
		cli := findCLI(c)
		if cli == "" {
			fmt.Printf("– %s: not installed, skipped\n", c.name)
			continue
		}
		// Re-registering replaces a stale entry (e.g. an old path).
		_, _ = run(c.remove(cli))
		if *remove {
			fmt.Printf("✓ %s: removed cord\n", c.name)
			continue
		}
		if out, err := run(c.add(cli, *server)); err != nil {
			fmt.Printf("✗ %s: %v\n  %s\n", c.name, err, out)
			failed = true
			continue
		}
		if out, err := run(c.checkFn(cli)); err != nil {
			fmt.Printf("✗ %s: registered but not visible: %v\n  %s\n", c.name, err, out)
			failed = true
			continue
		}
		fmt.Printf("✓ %s: cord → %s mcp\n", c.name, *server)
	}
	if failed {
		return errors.New("some clients failed")
	}
	if !*remove {
		fmt.Println("Start a new session in each client to load the cord tools.")
	}
	return nil
}
