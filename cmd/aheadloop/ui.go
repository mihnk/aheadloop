package main

import (
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"runtime"

	"github.com/mihnk/aheadloop/internal/webui"
)

// cmdUI serves the local web UI. It is a separate process from the
// daemon: the UI reports a stopped daemon instead of disappearing with it.
func (c *cli) cmdUI(args []string) error {
	fs := newFlags("ui")
	port := fs.Int("port", 7420, "loopback port (127.0.0.1 only; 0 picks a free port)")
	noOpen := fs.Bool("no-open", false, "print the sign-in link instead of opening a browser")
	assets := fs.String("assets", "", "serve a web UI build from this directory instead of the embedded one (development)")
	devOrigin := fs.String("dev-origin", "", "also accept this loopback origin, e.g. http://localhost:5173 for the Vite dev server (development)")
	if err := parse(fs, args); err != nil {
		return err
	}
	if *port < 0 || *port > 65535 {
		return fail(exitUsage, "--port must be 0..65535")
	}
	if *devOrigin != "" && !webui.ValidDevOrigin(*devOrigin) {
		return fail(exitUsage, "--dev-origin must be http://localhost:PORT or http://127.0.0.1:PORT")
	}
	open := openBrowser
	if *noOpen {
		open = nil
	}
	// A UI already running for this home hands out a fresh link.
	if link, ok := webui.Existing(c.paths.Run()); ok {
		fmt.Fprintf(c.out, "Aheadloop UI is already running. New sign-in link (one-time, valid 2 minutes):\n  %s\n", link)
		if open != nil {
			if err := open(link); err != nil {
				fmt.Fprintf(c.out, "could not open a browser (%v); open the link above\n", err)
			}
		}
		return nil
	}
	var files = webui.Embedded()
	if *assets != "" {
		st, err := os.Stat(*assets)
		if err != nil || !st.IsDir() {
			return fail(exitUsage, "--assets %s is not a directory (build the UI with: cd frontend && pnpm build)", *assets)
		}
		files = os.DirFS(*assets)
	}
	bin, _ := selfBinary()
	ctx, stop := interruptible()
	defer stop()
	err := webui.Launch(ctx, webui.RunOptions{Run: c.paths.Run(), Port: *port, DevOrigin: *devOrigin, Assets: files, Version: version,
		Binary: bin, Upstream: c.client, Remote: c.remoteCfg.Server, Logger: log.New(os.Stderr, "aheadloop ui: ", log.LstdFlags), Out: c.out, Open: open})
	if errors.Is(err, webui.ErrNoAssets) {
		return fail(exitUsage, "%v", err)
	}
	if err != nil {
		return fail(exitUsage, "%v", err)
	}
	return nil
}

func openBrowser(url string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "linux":
		cmd = exec.Command("xdg-open", url)
	default:
		return errors.New("unsupported platform")
	}
	cmd.Stdout, cmd.Stderr = nil, nil
	return cmd.Start()
}
