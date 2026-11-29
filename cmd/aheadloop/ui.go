package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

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
	open := func(link string) error { return openViaFile(c.paths.Run(), link, startBrowser) }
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
			time.Sleep(openFileGrace) // the browser reads the hand-off file before it is removed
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

// openFileGrace is how long a hand-off file exists: long enough for the
// browser to load it, far shorter than the sign-in code's 2 minutes.
var openFileGrace = 10 * time.Second

// openViaFile opens the sign-in link without putting it on a command line:
// other local users can read process arguments (/proc on Linux), and the
// link carries the one-time sign-in code. The link goes into an owner-only
// file in the home's run directory (0700) that redirects the browser to it;
// the browser's command line names only the file, which is removed after
// openFileGrace.
func openViaFile(dir, link string, start func(path string) error) error {
	// Hand-off files a previous run left behind (interrupted within the
	// grace period) are removed; their codes have expired or soon will.
	if old, _ := filepath.Glob(filepath.Join(dir, "ui-open-*.html")); len(old) > 0 {
		for _, p := range old {
			if fi, err := os.Lstat(p); err == nil && time.Since(fi.ModTime()) > openFileGrace {
				os.Remove(p)
			}
		}
	}
	f, err := os.CreateTemp(dir, "ui-open-*.html") // mode 0600
	if err != nil {
		return err
	}
	js, _ := json.Marshal(link)
	page := "<!doctype html><meta charset=\"utf-8\"><meta name=\"referrer\" content=\"no-referrer\">" +
		"<meta http-equiv=\"refresh\" content=\"0;url=" + html.EscapeString(link) + "\"><title>Aheadloop</title>" +
		"<p>Opening the Aheadloop console…</p><script>location.replace(" + string(js) + ")</script>\n"
	_, werr := f.WriteString(page)
	cerr := f.Close()
	if werr != nil || cerr != nil {
		os.Remove(f.Name())
		return errors.Join(werr, cerr)
	}
	time.AfterFunc(openFileGrace, func() { os.Remove(f.Name()) })
	if err := start(f.Name()); err != nil {
		os.Remove(f.Name())
		return err
	}
	return nil
}

// startBrowser opens a local file with the platform's opener.
func startBrowser(path string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", path)
	case "linux":
		cmd = exec.Command("xdg-open", path)
	default:
		return errors.New("unsupported platform")
	}
	cmd.Stdout, cmd.Stderr = nil, nil
	return cmd.Start()
}
