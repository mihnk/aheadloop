package webui

import (
	"embed"
	"io/fs"
)

// The built web UI (frontend/dist), copied by `make build-ui`.
//
//go:embed all:dist
var embedded embed.FS

// Embedded returns the UI assets compiled into the binary (it may hold only
// a placeholder; see Server.HasAssets).
func Embedded() fs.FS {
	sub, err := fs.Sub(embedded, "dist")
	if err != nil {
		panic(err)
	}
	return sub
}
