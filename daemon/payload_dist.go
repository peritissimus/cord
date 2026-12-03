//go:build dist

package main

import (
	"embed"
	"io/fs"
)

// Filled by `make dist`; not in git.
//
//go:embed payload
var payloadFS embed.FS

func init() {
	sub, err := fs.Sub(payloadFS, "payload")
	if err != nil {
		panic(err)
	}
	payload = sub
}
