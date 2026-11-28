The built web console (frontend/dist) is copied into this directory by
`make ui-assets` (or `make build-ui`) and embedded into the binary by go:embed
(internal/webui/embed.go). Only this file is part of the repository: it keeps
the directory present, so a plain `go build` works; such a binary has no web
console (`aheadloop ui` says so).
