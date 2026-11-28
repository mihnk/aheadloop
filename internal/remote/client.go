package remote

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/mihnk/aheadloop/internal/api"
	"github.com/mihnk/aheadloop/internal/artifact"
	"github.com/mihnk/aheadloop/internal/cas"
	"github.com/mihnk/aheadloop/internal/config"
	"github.com/mihnk/aheadloop/internal/engine"
	"github.com/mihnk/aheadloop/internal/evidence"
	"github.com/mihnk/aheadloop/internal/protocol"
	"github.com/mihnk/aheadloop/internal/snapshot"
)

// SyncStats describes one workspace synchronization.
type SyncStats struct {
	Snapshot      string  `json:"snapshot"`
	Files         int     `json:"files"`
	Bytes         int64   `json:"bytes"`
	Objects       int     `json:"objects"`
	Missing       int     `json:"missing"`
	UploadedBytes int64   `json:"uploaded_bytes"`
	HashMs        float64 `json:"hash_ms"`
	TransferMs    float64 `json:"transfer_ms"`
	Retries       int     `json:"retries,omitempty"`
	// files read and hashed (the rest reused an indexed digest) and
	// whether the sync was authoritative (every file read).
	FilesRead     int  `json:"files_read"`
	Authoritative bool `json:"authoritative"`
}

// Client speaks the local API (Do) to its callers and performs the
// client's part of remote verification.
type Client struct {
	*Conn
	// Parallel uploads (default 8).
	Parallel int
	// IndexDir holds per-workspace digest indexes; empty: every
	// sync reads every file.
	IndexDir string

	mu   sync.Mutex
	last SyncStats
}

// NewClient wraps a connection.
func NewClient(c *Conn) *Client { return &Client{Conn: c, Parallel: 8} }

// LastSync returns the statistics of the latest synchronization.
func (c *Client) LastSync() SyncStats {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.last
}

func readConfig(ws string) ([]byte, *config.Config, error) {
	raw, err := os.ReadFile(filepath.Join(ws, config.FileName))
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %s: %v", engine.ErrInvalid, config.FileName, err)
	}
	c, err := config.Parse(raw)
	return raw, c, err
}

func projectOf(ws string) (string, error) {
	_, c, err := readConfig(ws)
	if err != nil {
		return "", fmt.Errorf("the workspace configuration is invalid: %w", err)
	}
	return c.Project.ID, nil
}

// Do implements the local API for callers, translating the calls that need
// the workspace.
func (c *Client) Do(ctx context.Context, method, path string, in, out any) error {
	switch {
	case method == "POST" && path == "/v1/sessions":
		if v, ok := deref[engine.StartSessionInput](in); ok {
			p, err := projectOf(v.Workspace)
			if err != nil {
				return err
			}
			if v.Project != "" && v.Project != p {
				// a pinned project (ci verify --project) is never replaced
				return fmt.Errorf("the workspace's aheadloop.json names project %q, but the session is pinned to project %q", p, v.Project)
			}
			v.Project = p
			in = v
		}
	case method == "POST" && path == "/v1/integrations/attach":
		if v, ok := deref[engine.AttachInput](in); ok {
			p, err := projectOf(v.Workspace)
			if err != nil {
				return err
			}
			v.Project = p
			in = v
		}
	case method == "POST" && path == "/v1/requests":
		if v, ok := deref[engine.SubmitInput](in); ok {
			if v.Snapshot == "" {
				// CI submissions (with a source claim) read every file.
				st, err := c.SyncWith(ctx, v.Session, v.Source != nil)
				if err != nil {
					return err
				}
				v.Snapshot = st.Snapshot
			}
			if v.IdempotencyKey == "" {
				v.IdempotencyKey = newIdempotencyKey()
			}
			// a submission whose answer was lost (connection reset,
			// server restart) is retried with the same key, so it returns
			// the request that was durably admitted instead of a second one.
			var err error
			for attempt, wait := 0, 500*time.Millisecond; ; attempt, wait = attempt+1, wait*2 {
				err = c.Conn.Do(ctx, method, path, v, out)
				var ue *UnavailableError
				if !errors.As(err, &ue) || attempt == 3 || ctx.Err() != nil {
					return err
				}
				select {
				case <-time.After(wait):
				case <-ctx.Done():
					return err
				}
			}
		}
	case method == "POST" && path == "/v1/gate":
		if v, ok := deref[api.GateBody](in); ok && v.Snapshot == "" && v.Request == "" {
			if v.Observe {
				// Observers (the console) only identify the workspace; an
				// unregistered snapshot is reported as not verified.
				h, err := c.hashOnly(ctx, v.Session)
				if err != nil {
					return err
				}
				v.Snapshot = h
			} else {
				// A gate is authoritative: every file is read.
				st, err := c.SyncWith(ctx, v.Session, true)
				if err != nil {
					return err
				}
				v.Snapshot = st.Snapshot
			}
			in = v
		}
	case method == "POST" && (path == "/v1/integrations/change" || path == "/v1/integrations/boundary" || path == "/v1/feedback"):
		var sid string
		switch v := in.(type) {
		case engine.ChangeInput:
			sid = v.Session
		case *engine.ChangeInput:
			sid = v.Session
		case engine.BoundaryInput:
			sid = v.Session
		case *engine.BoundaryInput:
			sid = v.Session
		case engine.FeedbackInput:
			sid = v.Session
		case *engine.FeedbackInput:
			sid = v.Session
		}
		if sid != "" {
			// The completion boundary is authoritative (every file read);
			// change signals and feedback may use the index.
			if _, err := c.SyncWith(ctx, sid, path == "/v1/integrations/boundary"); err != nil {
				return err
			}
		}
	case method == "POST" && (path == "/v1/policy" || path == "/v1/policy/approve"):
		if v, ok := deref[engine.PolicyInput](in); ok && v.Config == nil {
			raw, cfg, err := readConfig(v.Workspace)
			if raw == nil {
				return err
			}
			v.Config = raw
			if cfg != nil {
				v.Project = cfg.Project.ID
			}
			in = v
		}
		if v, ok := deref[engine.ApproveInput](in); ok && v.Config == nil {
			raw, _, err := readConfig(v.Workspace)
			if raw == nil {
				return err
			}
			v.Config = raw
			in = v
		}
	case method == "POST" && strings.HasPrefix(path, "/v1/artifacts/") && strings.HasSuffix(path, "/export"):
		if v, ok := deref[api.ExportBody](in); ok {
			id := strings.TrimSuffix(strings.TrimPrefix(path, "/v1/artifacts/"), "/export")
			if err := c.Export(ctx, id, v.Output); err != nil {
				return err
			}
			if o, ok := out.(*map[string]any); ok {
				*o = map[string]any{"artifact": id, "output": v.Output}
			}
			return nil
		}
	}
	return c.Conn.Do(ctx, method, path, in, out)
}

func newIdempotencyKey() string {
	b := make([]byte, 16)
	rand.Read(b)
	return "c-" + hex.EncodeToString(b)
}

func deref[T any](in any) (T, bool) {
	switch v := in.(type) {
	case T:
		return v, true
	case *T:
		if v != nil {
			return *v, true
		}
	}
	var zero T
	return zero, false
}

func (c *Client) workspace(ctx context.Context, sid string) (string, snapshot.Options, error) {
	var s engine.Session
	if err := c.Conn.Do(ctx, "GET", "/v1/sessions/"+sid, nil, &s); err != nil {
		return "", snapshot.Options{}, err
	}
	if fi, err := os.Stat(s.Workspace); err != nil || !fi.IsDir() {
		return "", snapshot.Options{}, fmt.Errorf("%w: session %s's workspace %s is not on this machine", engine.ErrInvalid, sid, s.Workspace)
	}
	var o protocol.CaptureOptions
	if err := c.Conn.Do(ctx, "GET", "/v2/sessions/"+sid+"/capture", nil, &o); err != nil {
		return "", snapshot.Options{}, err
	}
	return s.Workspace, snapshot.Options{Exclude: o.Exclude, MaxFile: o.MaxFile, MaxTotal: o.MaxTotal, MaxFiles: o.MaxFiles}, nil
}

func (c *Client) hashOnly(ctx context.Context, sid string) (string, error) {
	ws, o, err := c.workspace(ctx, sid)
	if err != nil {
		return "", err
	}
	h, _, err := snapshot.Hash(ctx, ws, o)
	return h, err
}

// Sync captures a session's workspace (reading every file, with the
// approved policy's snapshot rules), uploads the objects the server does
// not hold for the project, and registers the snapshot as the session's
// workspace identity. A file that changes during the upload is detected
// (its content no longer hashes to its digest) and the capture is retried.
func (c *Client) Sync(ctx context.Context, sid string) (SyncStats, error) {
	return c.SyncWith(ctx, sid, true)
}

// SyncWith is Sync; authoritative reads every file, otherwise unchanged
// files (by size, times, inode and device, outside the racy window) reuse
// their indexed digest. Retries after a detected change always read every
// file. Gates and completion boundaries are always authoritative.
func (c *Client) SyncWith(ctx context.Context, sid string, authoritative bool) (SyncStats, error) {
	ws, o, err := c.workspace(ctx, sid)
	if err != nil {
		return SyncStats{}, err
	}
	index := ""
	if c.IndexDir != "" {
		sum := sha256.Sum256([]byte(ws))
		index = filepath.Join(c.IndexDir, hex.EncodeToString(sum[:12])+".json")
	}
	var st SyncStats
	for attempt := 0; ; attempt++ {
		st = SyncStats{Retries: attempt}
		t0 := time.Now()
		full := authoritative || index == "" || attempt > 0
		var h string
		var m snapshot.Manifest
		if full {
			h, m, err = snapshot.Hash(ctx, ws, o)
			st.FilesRead = len(m.Entries)
			if err == nil && index != "" {
				snapshot.HashIndexed(ctx, ws, o, index) // refresh the index (reads only changed files)
			}
		} else {
			h, m, st.FilesRead, err = snapshot.HashIndexed(ctx, ws, o, index)
		}
		st.Authoritative = full
		if err != nil {
			return st, fmt.Errorf("%w: %v", engine.ErrInvalid, err)
		}
		st.HashMs = float64(time.Since(t0).Microseconds()) / 1000
		st.Snapshot, st.Files, st.Bytes = h, len(m.Entries), m.Bytes
		paths := map[string]snapshot.Entry{}
		var digests []string
		for _, e := range m.Entries {
			if e.Type != "file" {
				continue
			}
			if _, ok := paths[e.Digest]; !ok {
				paths[e.Digest] = e
				digests = append(digests, e.Digest)
			}
		}
		st.Objects = len(digests)
		t1 := time.Now()
		var missing []string
		for i := 0; i < len(digests); i += 10000 {
			var mr protocol.MissingResponse
			if err := c.Conn.Do(ctx, "POST", "/v2/objects/missing", protocol.MissingRequest{Session: sid, Digests: digests[i:min(i+10000, len(digests))]}, &mr); err != nil {
				return st, err
			}
			missing = append(missing, mr.Missing...)
		}
		st.Missing = len(missing)
		changed, err := c.upload(ctx, ws, sid, missing, paths, &st)
		if err != nil {
			return st, err
		}
		if changed {
			if attempt >= 2 {
				return st, fmt.Errorf("%w: the workspace kept changing during upload; try again", engine.ErrInvalid)
			}
			continue
		}
		var reg protocol.SnapshotRegistered
		if err := c.Conn.Do(ctx, "POST", "/v2/sessions/"+sid+"/snapshot", protocol.SnapshotRegistration{Manifest: m, Snapshot: h}, &reg); err != nil {
			return st, err
		}
		st.Snapshot = reg.Snapshot
		st.TransferMs = float64(time.Since(t1).Microseconds()) / 1000
		c.mu.Lock()
		c.last = st
		c.mu.Unlock()
		return st, nil
	}
}

// upload sends missing objects in parallel; changed reports a file whose
// content no longer matches the captured digest.
func (c *Client) upload(ctx context.Context, ws, sid string, missing []string, paths map[string]snapshot.Entry, st *SyncStats) (changed bool, err error) {
	par := c.Parallel
	if par <= 0 {
		par = 8
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	work := make(chan string)
	var mu sync.Mutex
	var first error
	var wg sync.WaitGroup
	for i := 0; i < par; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for d := range work {
				e := paths[d]
				f, err := os.Open(filepath.Join(ws, filepath.FromSlash(e.Path)))
				if err == nil {
					var fi os.FileInfo
					if fi, err = f.Stat(); err == nil && fi.Size() != e.Size {
						err = cas.ErrMismatch
					}
					if err == nil {
						err = c.Put(ctx, "/v2/objects/"+d+"?session="+sid, io.LimitReader(f, e.Size), e.Size)
					}
					f.Close()
				}
				var ae *api.Error
				if errors.Is(err, cas.ErrMismatch) || errors.As(err, &ae) && ae.Code == protocol.CodeMismatch || errors.Is(err, os.ErrNotExist) {
					mu.Lock()
					changed = true
					mu.Unlock()
					cancel()
					continue
				}
				mu.Lock()
				if err != nil && first == nil && ctx.Err() == nil {
					first = err
					cancel()
				}
				if err == nil {
					st.UploadedBytes += e.Size
				}
				mu.Unlock()
			}
		}()
	}
	for _, d := range missing {
		select {
		case work <- d:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
	}
	close(work)
	wg.Wait()
	if changed {
		return true, nil
	}
	return false, first
}

// Export downloads an artifact the identity may read, verifying every
// object, into a new path (it never overwrites).
func (c *Client) Export(ctx context.Context, id, dst string) error {
	if !filepath.IsAbs(dst) {
		return fmt.Errorf("%w: output must be an absolute path", engine.ErrInvalid)
	}
	if _, err := os.Lstat(dst); err == nil {
		return fmt.Errorf("%w: %s already exists", engine.ErrInvalid, dst)
	}
	var d engine.ArtifactDetail
	if err := c.Conn.Do(ctx, "GET", "/v1/artifacts/"+id, nil, &d); err != nil {
		return err
	}
	var man struct {
		Kind           string           `json:"kind"`
		ManifestObject string           `json:"manifest_object"`
		ManifestDigest string           `json:"manifest_digest"`
		Entries        []snapshot.Entry `json:"entries"`
	}
	if err := c.Conn.Do(ctx, "GET", "/v2/artifacts/"+id+"/manifest", nil, &man); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(filepath.Dir(dst), ".aheadloop-export-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	objs, err := cas.Open(filepath.Join(tmp, "objects"))
	if err != nil {
		return err
	}
	defer objs.Close()
	fetch := func(dg string) error {
		rc, _, err := c.Get(ctx, "/v2/artifacts/"+id+"/objects/"+dg)
		if err != nil {
			return err
		}
		defer rc.Close()
		_, _, _, err = objs.Put(rc, dg) // verified against the digest
		return err
	}
	if err := fetch(man.ManifestObject); err != nil {
		return err
	}
	for _, e := range man.Entries {
		if e.Type == "file" && !objs.Has(e.Digest) {
			if err := fetch(e.Digest); err != nil {
				return err
			}
		}
	}
	kind := d.Kind
	if kind == evidence.ArtifactImage || kind == evidence.ArtifactOCI {
		kind = evidence.ArtifactFile // the archive
	}
	return artifact.Materialize(objs, kind, man.ManifestObject, man.ManifestDigest, dst)
}
