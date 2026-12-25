package main

import (
	"context"
	"embed"
	"fmt"
	"path"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// One file per package. They ship with cordd and hold only what was tested on
// a phone, never text copied from a screen.
//
//go:embed apps/*.md
var appNoteFiles embed.FS

type appNotesIn struct {
	App string `json:"app,omitempty" jsonschema:"package name or common name, omit to list covered apps"`
}

func (p *phone) appNotes(_ context.Context, _ *mcp.CallToolRequest, in appNotesIn) (*mcp.CallToolResult, any, error) {
	files, err := appNoteFiles.ReadDir("apps")
	if err != nil {
		return nil, nil, err
	}
	var covered []string
	for _, f := range files {
		covered = append(covered, strings.TrimSuffix(f.Name(), ".md"))
	}
	name := strings.ToLower(strings.TrimSpace(in.App))
	if alias := appAliases[name]; alias != "" {
		name = alias
	}
	if name != "" {
		for _, pkg := range covered {
			if pkg == name {
				b, err := appNoteFiles.ReadFile(path.Join("apps", pkg+".md"))
				return text(string(b)), nil, err
			}
		}
		return text(fmt.Sprintf("no notes for %q. Use app_links for its links and ui_tree for its screens.\ncovered: %s", in.App, strings.Join(covered, ", "))), nil, nil
	}
	return text("covered: " + strings.Join(covered, ", ")), nil, nil
}
