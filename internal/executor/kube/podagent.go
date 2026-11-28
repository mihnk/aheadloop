package kube

import (
	"archive/tar"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// PodMain runs the trusted helper of an execution Pod (aheadloop
// kube-pod stage|collect). It reads its credential from the Pod Secret
// (never from the environment or arguments), talks only to the staging
// server whose certificate the Secret pins, and writes a short reason to
// the termination log on failure.
func PodMain(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: aheadloop kube-pod stage | collect --root DIR")
		return 2
	}
	var err error
	switch args[0] {
	case "stage":
		err = stage()
	case "collect":
		root := "/workspace"
		if len(args) == 3 && args[1] == "--root" {
			root = args[2]
		}
		err = collect(root)
	default:
		err = fmt.Errorf("unknown command %q", args[0])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "aheadloop kube-pod:", err)
		os.WriteFile("/dev/termination-log", []byte(err.Error()), 0o644)
		return 1
	}
	return 0
}

type podClient struct {
	url, token string
	http       *http.Client
}

func newPodClient() (*podClient, error) {
	dir := os.Getenv("AHEADLOOP_POD_SECRET")
	if dir == "" {
		dir = secretDir
	}
	read := func(n string) (string, error) {
		b, err := os.ReadFile(filepath.Join(dir, n))
		return strings.TrimSpace(string(b)), err
	}
	tok, err := read("token")
	if err != nil {
		return nil, err
	}
	u, err := read("url")
	if err != nil {
		return nil, err
	}
	ca, err := read("ca.crt")
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM([]byte(ca)) {
		return nil, errors.New("pod secret: invalid certificate")
	}
	tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS13}, ResponseHeaderTimeout: 70 * time.Second}
	return &podClient{url: u, token: tok, http: &http.Client{Transport: tr}}, nil
}

func (c *podClient) req(ctx context.Context, method, p string, body io.Reader) (*http.Response, error) {
	r, err := http.NewRequestWithContext(ctx, method, c.url+p, body)
	if err != nil {
		return nil, err
	}
	r.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.http.Do(r)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		return nil, fmt.Errorf("%s %s: %d %s", method, p, resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return resp, nil
}

// stage downloads the inputs into the Pod's workspace and artifact
// volumes, verifying each file. Files are group-writable so that the check
// (same group through fsGroup) may write a writable workspace.
func stage() error {
	syscall.Umask(0o002)
	c, err := newPodClient()
	if err != nil {
		return err
	}
	roots := map[string]*os.Root{}
	for _, n := range []string{"workspace", "artifacts"} {
		r, err := os.OpenRoot(filepath.Join(stageRoot, n))
		if err != nil {
			return err
		}
		defer r.Close()
		roots[n] = r
	}
	var resp *http.Response
	for try := 0; ; try++ { // the worker may still be registering the Job
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		resp, err = c.req(ctx, http.MethodGet, "/v1/stage", nil)
		if err == nil || try >= 10 || strings.Contains(err.Error(), ": 409 ") {
			break
		}
		time.Sleep(time.Duration(try+1) * time.Second)
	}
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	files, n, err := ExtractVerified(resp.Body, roots)
	if err != nil {
		return err
	}
	fmt.Printf("staged %d files (%d bytes), every file verified\n", files, n)
	return nil
}

// collect waits for the worker's decision and, if asked, uploads the
// declared outputs from root. It never follows a symbolic link out of root
// (os.Root): a check cannot make it read the Pod's credential.
func collect(root string) error {
	c, err := newPodClient()
	if err != nil {
		return err
	}
	var d collectDecision
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 75*time.Second)
		resp, err := c.req(ctx, http.MethodGet, "/v1/collect", nil)
		if err != nil {
			cancel()
			time.Sleep(2 * time.Second)
			continue // the worker decides; it deletes the Job if it gives up
		}
		var raw map[string]json.RawMessage
		err = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&raw)
		resp.Body.Close()
		cancel()
		if err != nil {
			return err
		}
		if _, wait := raw["wait"]; wait {
			continue
		}
		b, _ := json.Marshal(raw)
		if err := json.Unmarshal(b, &d); err != nil {
			return err
		}
		break
	}
	if !d.Collect {
		fmt.Println("nothing to collect:", d.Reason)
		return nil
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer r.Close()
	pr, pw := io.Pipe()
	go func() {
		tw := tar.NewWriter(pw)
		var err error
		for _, p := range d.Paths {
			if err = writeRooted(tw, r, path.Clean(p)); err != nil {
				break
			}
		}
		if err == nil {
			err = tw.Close()
		}
		pw.CloseWithError(err)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	resp, err := c.req(ctx, http.MethodPut, "/v1/outputs", pr)
	if err != nil {
		return err
	}
	resp.Body.Close()
	fmt.Printf("collected %d declared outputs\n", len(d.Paths))
	return nil
}

// writeRooted writes p (inside r) to the archive: directories, regular
// files and symlinks (as links, never followed).
func writeRooted(tw *tar.Writer, r *os.Root, p string) error {
	if !filepath.IsLocal(p) {
		return fmt.Errorf("output %q is not inside the workspace", p)
	}
	fi, err := r.Lstat(p)
	if err != nil {
		return fmt.Errorf("output %q: %w", p, err)
	}
	if fi.IsDir() {
		return fs.WalkDir(r.FS(), p, func(q string, de fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := r.Lstat(q)
			if err != nil {
				return err
			}
			return writeRootedEntry(tw, r, q, info)
		})
	}
	return writeRootedEntry(tw, r, p, fi)
}

func writeRootedEntry(tw *tar.Writer, r *os.Root, name string, fi fs.FileInfo) error {
	switch {
	case fi.IsDir():
		return tw.WriteHeader(&tar.Header{Name: name + "/", Typeflag: tar.TypeDir, Mode: 0o755})
	case fi.Mode()&fs.ModeSymlink != 0:
		t, err := r.Readlink(name)
		if err != nil {
			return err
		}
		return tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeSymlink, Linkname: t})
	case fi.Mode().IsRegular():
		f, err := r.Open(name)
		if err != nil {
			return err
		}
		defer f.Close()
		mode := int64(0o644)
		if fi.Mode()&0o111 != 0 {
			mode = 0o755
		}
		if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: mode, Size: fi.Size()}); err != nil {
			return err
		}
		n, err := io.Copy(tw, io.LimitReader(f, fi.Size()))
		if err == nil && n != fi.Size() {
			err = fmt.Errorf("%s changed while it was collected", name)
		}
		return err
	}
	// Devices, FIFOs and sockets are never collected (and never opened).
	return fmt.Errorf("output %s is not a regular file, directory or symlink", name)
}
