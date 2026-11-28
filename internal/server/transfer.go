package server

// Shared content-addressed storage over HTTPS. The server's object
// store (internal/cas) is the single authority; content moves in
// content-addressed objects:
//
//   - uploads stream into the store and are published only if the bytes
//     hash to the digest named in the URL (never trusted otherwise);
//   - every upload is admitted against the store's hard limit first
//     (reservation of the declared length);
//   - downloads are verified reads; a corrupted object is quarantined and
//     the transfer fails;
//   - access is scoped: a client uploads for its session's project, a
//     worker reads only the objects of its current assignment generation and
//     uploads only while it runs. Knowing a digest grants nothing: an
//     object counts as present for a project only after content with that
//     digest was uploaded or produced for the project (ACL).

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mihnk/aheadloop/internal/artifact"
	"github.com/mihnk/aheadloop/internal/cas"
	"github.com/mihnk/aheadloop/internal/config"
	"github.com/mihnk/aheadloop/internal/engine"
	"github.com/mihnk/aheadloop/internal/events"
	"github.com/mihnk/aheadloop/internal/evidence"
	"github.com/mihnk/aheadloop/internal/executor"
	"github.com/mihnk/aheadloop/internal/pki"
	"github.com/mihnk/aheadloop/internal/protocol"
	"github.com/mihnk/aheadloop/internal/snapshot"
)

// ---------- per-project object ownership ----------

// acl records which objects each project's clients and workers supplied
// (append-only files, one digest per line, loaded at start; not fsynced:
// a lost entry makes the content "missing" again, which is safe).
type acl struct {
	dir  string
	size func(digest string) (int64, error) // object size (the object store)
	mu   sync.Mutex
	sets map[string]map[string]int64 // project -> owned digest -> size
	// Storage governance: logical bytes each project owns (shared
	// content counts for every owner) and bytes reserved by admissions in
	// progress.
	bytes    map[string]int64
	reserved map[string]int64
}

// openACL loads project ownership. Lines are "digest size" or a
// bare digest (earlier versions; the size is read from the store). A line
// that is not complete (no final newline: an append torn by a crash) or
// not well formed is ignored: that content is not owned (fail closed; it
// is uploaded again).
func openACL(dir string, size func(string) (int64, error)) (*acl, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	a := &acl{dir: dir, size: size, sets: map[string]map[string]int64{}, bytes: map[string]int64{}, reserved: map[string]int64{}}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, e := range ents {
		p, ok := strings.CutSuffix(e.Name(), ".txt")
		if !ok || !config.ValidProjectID(p) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		if i := bytes.LastIndexByte(b, '\n'); i < len(b)-1 {
			b = b[:i+1] // drop an incomplete last line
		}
		set := map[string]int64{}
		sc := bufio.NewScanner(bytes.NewReader(b))
		for sc.Scan() {
			d, n, hasSize := strings.Cut(sc.Text(), " ")
			if !cas.ValidDigest(d) {
				continue
			}
			var sz int64 = -1
			if hasSize {
				v, err := strconv.ParseInt(n, 10, 64)
				if err != nil || v < 0 {
					continue // malformed (for example a torn append continued by the next one)
				}
				sz = v
			}
			if sz < 0 {
				if v, err := size(d); err == nil {
					sz = v
				} else {
					continue // collected meanwhile: not owned content any more
				}
			}
			set[d] = sz
		}
		a.sets[p] = set
		for _, n := range set {
			a.bytes[p] += n
		}
	}
	return a, nil
}

func (a *acl) has(project, d string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, ok := a.sets[project][d]
	return ok
}

// sizeOf is the size recorded when the project's ownership of d was
// recorded (false: not owned).
func (a *acl) sizeOf(project, d string) (int64, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	n, ok := a.sets[project][d]
	return n, ok
}

// add records ownership of objects already in the store.
func (a *acl) add(project string, ds ...string) error {
	if !config.ValidProjectID(project) {
		return fmt.Errorf("invalid project")
	}
	sizes := map[string]int64{}
	for _, d := range ds {
		if !cas.ValidDigest(d) || a.has(project, d) {
			continue
		}
		if n, err := a.size(d); err == nil {
			sizes[d] = n
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	set := a.sets[project]
	if set == nil {
		set = map[string]int64{}
		a.sets[project] = set
	}
	var b strings.Builder
	for _, d := range ds {
		n, ok := sizes[d]
		if _, own := set[d]; own || !ok {
			continue
		}
		set[d] = n
		a.bytes[project] += n
		fmt.Fprintf(&b, "%s %d\n", d, n)
	}
	if b.Len() == 0 {
		return nil
	}
	f, err := os.OpenFile(filepath.Join(a.dir, project+".txt"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	// No fsync per object: an entry lost in a crash only means the project
	// must upload that content again (it fails closed, never open).
	_, err = f.WriteString(b.String())
	return err
}

// newBytes is the logical size the project does not own yet among ds.
func (a *acl) newBytes(project string, ds map[string]int64) int64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	var n int64
	for d, sz := range ds {
		if _, own := a.sets[project][d]; !own {
			n += sz
		}
	}
	return n
}

// usage returns a project's owned and reserved bytes.
func (a *acl) usage(project string) (owned, reserved int64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.bytes[project], a.reserved[project]
}

// compact forgets ownership of objects the store no longer holds (object
// collection) and rewrites the project files: logical usage then counts
// only present content, and the files stay bounded.
func (a *acl) compact(present func(string) bool) (dropped int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for p, set := range a.sets {
		n := 0
		var b strings.Builder
		for d, sz := range set {
			if !present(d) {
				delete(set, d)
				a.bytes[p] -= sz
				n++
				continue
			}
			fmt.Fprintf(&b, "%s %d\n", d, sz)
		}
		if n == 0 {
			continue
		}
		dropped += n
		writeDurable(filepath.Join(a.dir, p+".txt"), []byte(b.String()))
	}
	return dropped
}

// writeDurable replaces name with b: a temporary file, fsynced, renamed,
// and the directory fsynced (a crash leaves the old or the new file).
func writeDurable(name string, b []byte) error {
	dir := filepath.Dir(name)
	f, err := os.CreateTemp(dir, "."+filepath.Base(name)+".*.tmp")
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), name)
	}
	if err != nil {
		os.Remove(f.Name())
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// ---------- client transfer endpoints ----------

func (s *Server) transferRoutes(m *http.ServeMux) {
	m.HandleFunc("POST /v2/objects/missing", s.authed(s.clientMissing))
	m.HandleFunc("PUT /v2/objects/{digest}", s.authed(s.clientUpload))
	m.HandleFunc("GET /v2/artifacts/{id}/objects/{digest}", s.authed(s.artifactDownload))
	m.HandleFunc("GET /v2/artifacts/{id}/manifest", s.authed(s.artifactManifest))
	m.HandleFunc("POST /v2/sessions/{id}/snapshot", s.authed(s.registerSnapshot))
	m.HandleFunc("GET /v2/sessions/{id}/capture", s.authed(s.captureOptions))
}

// clientSession authorizes a developer for one of its own sessions.
func (s *Server) clientSession(rw http.ResponseWriter, r *http.Request, id pki.Identity, sid string) (*engine.Session, bool) {
	if id.Role != pki.RoleDeveloper && id.Role != pki.RoleAdmin && id.Role != pki.RoleCI {
		s.deny(rw, r, id, "only developer or CI credentials transfer workspace content")
		return nil, false
	}
	sess, err := s.eng.Session(sid)
	if err != nil {
		writeEngineErr(rw, err)
		return nil, false
	}
	if !s.ownsSession(id, sess) {
		s.deny(rw, r, id, "session "+sid+" belongs to another identity or project")
		return nil, false
	}
	return sess, true
}

func (s *Server) clientMissing(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
	var in protocol.MissingRequest
	if !decodeJSON(rw, r, &in) {
		return
	}
	sess, ok := s.clientSession(rw, r, id, in.Session)
	if !ok {
		return
	}
	s.missing(rw, sess.ProjectID, in.Digests)
}

func (s *Server) missing(rw http.ResponseWriter, project string, digests []string) {
	if len(digests) > protocol.MaxMissingList {
		writeError(rw, 413, "invalid", fmt.Sprintf("at most %d digests per request", protocol.MaxMissingList))
		return
	}
	out := protocol.MissingResponse{Missing: []string{}}
	seen := map[string]bool{}
	var check []string
	for _, d := range digests {
		if !cas.ValidDigest(d) {
			writeError(rw, 400, "invalid", "invalid digest "+d)
			return
		}
		if seen[d] {
			continue
		}
		seen[d] = true
		if !s.acl.has(project, d) { // not owned by the project: missing, whatever the store holds
			out.Missing = append(out.Missing, d)
			continue
		}
		check = append(check, d)
	}
	// Owned content must still be present (collection may have removed it)
	// with the size recorded when it was stored: an object damaged since
	// (truncated by a power loss; objects are not fsynced by default) is
	// missing, so the client uploads it again and the store replaces it.
	// Confined lookups run concurrently, the answer keeps request order.
	objs := s.snaps.Objects()
	absent := make([]bool, len(check))
	snapshot.ParallelEach(len(check), func(i int) {
		want, _ := s.acl.sizeOf(project, check[i])
		got, err := objs.Size(check[i])
		absent[i] = err != nil || !objs.Has(check[i]) || got != want
	})
	for i, d := range check {
		if absent[i] {
			out.Missing = append(out.Missing, d)
		}
	}
	writeJSON(rw, 200, out)
}

func (s *Server) clientUpload(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
	sess, ok := s.clientSession(rw, r, id, r.URL.Query().Get("session"))
	if !ok {
		return
	}
	if sess.State != engine.SessionActive {
		writeError(rw, 409, "session_ended", "session has ended")
		return
	}
	d := r.PathValue("digest")
	release, ok := s.transfers.acquire(r, id.Name)
	if !ok {
		writeError(rw, http.StatusServiceUnavailable, "busy", "too many concurrent transfers; retry")
		return
	}
	defer release()
	if s.acl.has(sess.ProjectID, d) {
		s.upload(rw, r, d, s.maxObject) // already owned: no new logical bytes
		return
	}
	// The declared length is reserved against the project's, team's and
	// organization's logical storage quotas before any byte is written.
	unreserve, err := s.admitStorage(sess.ProjectID, max(r.ContentLength, 0))
	if err != nil {
		storageError(rw, err)
		return
	}
	defer unreserve()
	if d, ok := s.upload(rw, r, d, s.maxObject); ok {
		s.acl.add(sess.ProjectID, d)
	}
}

// Upload body bounds: every upload gets uploadBase plus the time its
// declared length takes at uploadMinRate (64 KiB/s: a 64 MiB workspace
// object may take about 18 minutes, a 4 GiB output about 18 hours).
const (
	uploadBase    = 60 * time.Second
	uploadMinRate = 64 << 10 // bytes per second
)

func (s *Server) uploadDeadline(size int64) time.Duration {
	base := time.Duration(s.uploadBaseNs.Load())
	if base <= 0 {
		base = uploadBase
	}
	return base + time.Duration(max(size, 0)/uploadMinRate)*time.Second
}

// upload stores one object; ok reports success (the response is written).
func (s *Server) upload(rw http.ResponseWriter, r *http.Request, want string, max int64) (string, bool) {
	if !cas.ValidDigest(want) {
		writeError(rw, 400, "invalid", "invalid digest")
		return "", false
	}
	if r.ContentLength < 0 {
		writeError(rw, http.StatusLengthRequired, "invalid", "Content-Length is required")
		return "", false
	}
	if r.ContentLength > max {
		writeError(rw, 413, "invalid", fmt.Sprintf("object of %d bytes exceeds the server's upload limit of %d", r.ContentLength, max))
		return "", false
	}
	objs := s.snaps.Objects()
	release, err := objs.Reserve(r.ContentLength)
	if errors.Is(err, cas.ErrCapacity) {
		s.collectNow()
		release, err = objs.Reserve(r.ContentLength)
	}
	if err != nil {
		s.pool.emit(events.StorageLimit, nil, map[string]any{"store": "objects", "bytes": r.ContentLength, "error": err.Error()})
		writeError(rw, http.StatusInsufficientStorage, protocol.CodeCapacity, "object store capacity: "+err.Error())
		return "", false
	}
	defer release()
	// The body must arrive within a bound derived from its declared length:
	// a client that sends headers and stalls (or a half-open connection)
	// ends with 408 instead of holding a transfer slot, a reservation and
	// the store lease for ever.
	http.NewResponseController(rw).SetReadDeadline(time.Now().Add(s.uploadDeadline(r.ContentLength)))
	lease := objs.Lease() // collection never runs while an object is being published
	defer lease()
	d, n, _, err := objs.Put(io.LimitReader(r.Body, r.ContentLength), want)
	var ne net.Error
	switch {
	case errors.As(err, &ne) && ne.Timeout():
		writeError(rw, http.StatusRequestTimeout, "timeout", fmt.Sprintf("the %d-byte upload did not arrive within %s", r.ContentLength, s.uploadDeadline(r.ContentLength).Round(time.Second)))
		return "", false
	case errors.Is(err, cas.ErrMismatch):
		s.pool.emit(events.TransferRejected, nil, map[string]any{"digest": want, "reason": "content does not match its digest"})
		writeError(rw, 422, protocol.CodeMismatch, "uploaded content does not hash to "+want)
		return "", false
	case err != nil:
		writeError(rw, 500, "internal", err.Error())
		return "", false
	case n != r.ContentLength:
		writeError(rw, 400, "invalid", "short upload")
		return "", false
	}
	writeJSON(rw, 201, map[string]any{"digest": d, "size": n})
	return d, true
}

func (s *Server) captureOptions(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
	if _, ok := s.clientSession(rw, r, id, r.PathValue("id")); !ok {
		return
	}
	o, err := s.eng.CaptureOptions(r.PathValue("id"))
	if err != nil {
		writeEngineErr(rw, err)
		return
	}
	writeJSON(rw, 200, o)
}

// registerSnapshot validates a client's manifest and makes it the
// session's workspace identity.
func (s *Server) registerSnapshot(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
	sess, ok := s.clientSession(rw, r, id, r.PathValue("id"))
	if !ok {
		return
	}
	var in protocol.SnapshotRegistration
	if !decodeJSON(rw, r, &in) {
		return
	}
	m := in.Manifest
	if len(m.Entries) > config.DefaultMaxFiles*10 {
		writeError(rw, 413, "invalid", "manifest too large")
		return
	}
	if err := snapshot.ValidateManifest(m); err != nil {
		writeError(rw, 400, "invalid", "malformed manifest: "+err.Error())
		return
	}
	for i := 1; i < len(m.Entries); i++ {
		if m.Entries[i].Path <= m.Entries[i-1].Path {
			writeError(rw, 400, "invalid", "malformed manifest: entries not in canonical order or duplicated at "+m.Entries[i].Path)
			return
		}
	}
	// the identity is recomputed here, never taken from
	// the client; a client that computed another identity is refused.
	if in.Snapshot == "" || m.Hash() != in.Snapshot {
		// Attributed to the session's project: only its readers see it.
		s.ev.Emit(events.Event{Type: events.TransferRejected, Project: sess.ProjectID, Session: sess.ID,
			Data: map[string]any{"session": sess.ID, "reason": "manifest does not hash to the declared snapshot"}})
		writeError(rw, 409, "manifest_mismatch", "the manifest does not hash to the snapshot identity the client declared")
		return
	}
	if err := s.eng.CheckCaptureRules(sess.ID, m); err != nil {
		writeError(rw, 400, "invalid", err.Error())
		return
	}
	// Ownership is checked here (in memory); presence and size of every
	// object are verified by Register against the object store (one read of
	// each object's metadata instead of three).
	for _, e := range m.Entries {
		if e.Type == "file" && !s.acl.has(sess.ProjectID, e.Digest) {
			writeError(rw, 409, "missing_content", "object "+e.Digest+" ("+e.Path+") was not uploaded for this project")
			return
		}
	}
	info, err := s.snaps.Register(m)
	if errors.Is(err, snapshot.ErrMissingObject) {
		writeError(rw, 409, "missing_content", err.Error())
		return
	}
	if err != nil {
		writeError(rw, 400, "invalid", err.Error())
		return
	}
	if err := s.eng.ReportSnapshot(sess.ID, info.Hash); err != nil {
		writeEngineErr(rw, err)
		return
	}
	writeJSON(rw, 200, protocol.SnapshotRegistered{Snapshot: info.Hash, Files: info.Files, Bytes: info.Bytes})
}

// artifactDownload streams an object of an artifact the caller may read.
func (s *Server) artifactObjects(rw http.ResponseWriter, r *http.Request, id pki.Identity) (*engine.ArtifactDetail, map[string]bool, bool) {
	d, err := s.eng.Artifact(r.PathValue("id"))
	if err != nil {
		writeEngineErr(rw, err)
		return nil, nil, false
	}
	if !id.Can(d.ProjectID) || id.Role == pki.RoleWorker {
		s.deny(rw, r, id, "artifact "+d.ID+" belongs to a project this identity is not authorized for")
		return nil, nil, false
	}
	set := map[string]bool{}
	for _, pair := range [][2]string{{d.ManifestObject, d.Digest}, {d.TransferObject, d.TransferDigest}} {
		if pair[0] == "" {
			continue
		}
		set[pair[0]] = true
		artifact.Objects(s.snaps.Objects(), pair[0], pair[1], func(o string) { set[o] = true })
	}
	return d, set, true
}

func (s *Server) artifactManifest(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
	d, _, ok := s.artifactObjects(rw, r, id)
	if !ok {
		return
	}
	mo, dg := d.ManifestObject, d.Digest
	if mo == "" {
		mo, dg = d.TransferObject, d.TransferDigest
	}
	if mo == "" {
		writeError(rw, 404, "not_found", "the artifact has no content in the object store (local image)")
		return
	}
	m, err := artifact.Load(s.snaps.Objects(), mo, dg)
	if err != nil {
		writeError(rw, 409, "missing_content", err.Error())
		return
	}
	writeJSON(rw, 200, map[string]any{"kind": d.Kind, "digest": d.Digest, "manifest_object": mo, "manifest_digest": dg, "entries": m.Entries})
}

func (s *Server) artifactDownload(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
	_, set, ok := s.artifactObjects(rw, r, id)
	if !ok {
		return
	}
	dg := r.PathValue("digest")
	if !set[dg] {
		s.deny(rw, r, id, "object is not part of this artifact")
		return
	}
	s.download(rw, dg)
}

// download streams a verified object. A digest mismatch is detected at the
// end of the stream: the connection is then aborted so the client never
// sees a complete, wrong object.
func (s *Server) download(rw http.ResponseWriter, d string) {
	rc, size, err := s.snaps.Objects().Open(d)
	if err != nil {
		writeError(rw, 404, "not_found", "object is not stored")
		return
	}
	rw.Header().Set("Content-Type", "application/octet-stream")
	rw.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	rw.Header().Set(protocol.DigestHeader, d)
	_, cerr := io.Copy(rw, rc)
	if err := rc.Close(); err != nil || cerr != nil {
		s.pool.emit(events.TransferRejected, nil, map[string]any{"digest": d, "reason": "stored object failed verification during download"})
		panic(http.ErrAbortHandler)
	}
}

// ---------- worker transfer endpoints ----------

func (s *Server) workerScope(rw http.ResponseWriter, r *http.Request, id pki.Identity, running bool) (*assignment, bool) {
	g, _ := strconv.Atoi(r.URL.Query().Get("generation"))
	p := s.pool
	p.mu.Lock()
	defer p.mu.Unlock()
	a, err := p.held(id, r.PathValue("id"), protocol.Fence{Generation: g, Instance: r.URL.Query().Get("instance")})
	if err != nil {
		fenceErr(rw, err)
		return nil, false
	}
	if running && a.info.State != protocol.StateRunning {
		writeError(rw, 409, protocol.CodeStale, "assignment is not running")
		return nil, false
	}
	p.renew(a)
	return a, true
}

func (s *Server) workerDownload(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
	a, ok := s.workerScope(rw, r, id, false)
	if !ok {
		return
	}
	d := r.PathValue("digest")
	s.pool.mu.Lock()
	allowed := a.allowed[d]
	s.pool.mu.Unlock()
	if !allowed {
		s.deny(rw, r, id, "object is not an input of this assignment")
		return
	}
	s.download(rw, d)
}

func (s *Server) workerMissing(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
	var in protocol.MissingRequest
	if !decodeJSON(rw, r, &in) {
		return
	}
	q := r.URL.Query()
	q.Set("generation", strconv.Itoa(in.Generation))
	r.URL.RawQuery = q.Encode()
	a, ok := s.workerScope(rw, r, id, true)
	if !ok {
		return
	}
	s.missing(rw, a.info.Project, in.Digests)
}

func (s *Server) workerUpload(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
	a, ok := s.workerScope(rw, r, id, true)
	if !ok {
		return
	}
	s.pool.mu.Lock()
	gen := a.info.Generation
	s.pool.mu.Unlock()
	// Output content: stored now, owned by the project (ACL) only once the
	// server accepted the result that references it.
	release, ok := s.transfers.acquire(r, id.Name)
	if !ok {
		writeError(rw, http.StatusServiceUnavailable, "busy", "too many concurrent transfers; retry")
		return
	}
	defer release()
	if d, ok := s.upload(rw, r, r.PathValue("digest"), s.maxOutput); ok {
		// Recorded for this generation only: a result may reference content
		// its own generation uploaded (the worker proved it holds the
		// bytes), never content it merely names by digest.
		s.pool.mu.Lock()
		if a.info.Generation == gen && !protocol.Terminal(a.info.State) {
			if a.uploaded == nil {
				a.uploaded = map[string]bool{}
			}
			a.uploaded[d] = true
		}
		s.pool.mu.Unlock()
	}
}

// ---------- assignment inputs ----------

// inputsFor computes what a job's worker may read: its snapshot entries in
// scope and the manifests and content of the artifacts it consumes.
func (s *Server) inputsFor(j *engine.Job) (protocol.InputsResponse, map[string]bool, error) {
	in, err := s.eng.SnapshotObjects(j)
	if err != nil {
		return in, nil, err
	}
	allowed := map[string]bool{}
	for _, e := range in.Entries {
		if e.Type == "file" {
			allowed[e.Digest] = true
		}
	}
	objs := s.snaps.Objects()
	for _, c := range j.Consumes {
		inp := protocol.Input{Mount: c.Mount, Producer: c.Producer, Output: c.Output, Kind: c.Kind, Digest: c.Digest,
			ManifestObject: c.ManifestObject, TransferObject: c.TransferObject, TransferDigest: c.TransferDigest}
		mo, dg := c.ManifestObject, c.Digest
		if c.Mount == "(image)" {
			if c.TransferObject == "" {
				return in, nil, fmt.Errorf("image %s.%s has no portable copy in the object store (built outside remote execution)", c.Producer, c.Output)
			}
			mo, dg = c.TransferObject, c.TransferDigest
		}
		m, err := artifact.Load(objs, mo, dg)
		if err != nil {
			return in, nil, fmt.Errorf("artifact %s.%s: %w", c.Producer, c.Output, err)
		}
		allowed[mo] = true
		for _, e := range m.Entries {
			if e.Type == "file" {
				if !objs.Has(e.Digest) {
					return in, nil, fmt.Errorf("artifact %s.%s: content is missing", c.Producer, c.Output)
				}
				allowed[e.Digest] = true
			}
		}
		in.Artifacts = append(in.Artifacts, protocol.ArtifactInput{Input: inp, Entries: m.Entries})
	}
	return in, allowed, nil
}

// ---------- result validation ----------

// validateResult checks a worker's result against server-owned state. A
// passed result whose environment or outputs cannot be verified is turned
// into an error: it never becomes passed evidence. may reports whether an
// object may be referenced by the result's outputs (see validateOutputs).
func (s *Server) validateResult(j *engine.Job, in protocol.ResultSubmission, logSize int64, logTrunc bool, may func(string) bool) (executor.Result, []protocol.Output, string) {
	res := in.Result
	if !validOutcome(res.Outcome) {
		res.Outcome, res.Reason = evidence.Errored, "worker reported an unknown outcome"
	}
	if len(res.Tail) > 16<<10 {
		res.Tail = res.Tail[len(res.Tail)-16<<10:]
	}
	if len(res.Reason) > 2000 {
		res.Reason = res.Reason[:2000]
	}
	// The server's copy of the log is authoritative.
	res.LogBytes, res.LogTruncated, res.LogDigest = logSize, logTrunc || res.LogTruncated, fileDigest(j.LogPath)
	errored := func(why string) (executor.Result, []protocol.Output, string) {
		res.Outcome, res.ExitCode, res.Reason = evidence.Errored, -1, why
		return res, nil, why
	}
	if res.Outcome == evidence.Passed && in.LogBytes != logSize && !logTrunc {
		return errored(fmt.Sprintf("worker log incomplete (%d of %d bytes received)", logSize, in.LogBytes))
	}
	if res.Outcome != evidence.Passed {
		return res, nil, ""
	}
	if why := envMismatch(j, in.Observed); why != "" {
		return errored("worker environment does not match the expected identity: " + why)
	}
	outs, why := s.validateOutputs(j, in.Outputs, may)
	if why != "" {
		return errored("output validation failed: " + why)
	}
	return res, outs, ""
}

func validOutcome(o evidence.Outcome) bool {
	switch o {
	case evidence.Passed, evidence.Failed, evidence.TimedOut, evidence.Errored, evidence.Cancelled, evidence.Interrupted:
		return true
	}
	return false
}

func envMismatch(j *engine.Job, got evidence.Environment) string {
	want := j.Env
	switch {
	case got.Executor != want.Executor:
		return "executor " + got.Executor
	case got.Runtime != want.Runtime:
		return "runtime " + got.Runtime
	case got.Profile != want.Profile:
		return "profile " + got.Profile
	case !j.Check.IsImage() && got.ImageID != want.ImageID:
		return "image " + got.ImageID + " instead of " + want.ImageID
	}
	return ""
}

// validateOutputs checks reported outputs and records the project's
// ownership of their content. Every object an output references (its
// manifest, its files, its provenance) must be one the assignment's
// current generation uploaded, one of the generation's inputs, or one the
// project already owns (may): presence in the global store is not enough,
// since knowing a digest is never access to another project's content.
func (s *Server) validateOutputs(j *engine.Job, outs []protocol.Output, may func(string) bool) ([]protocol.Output, string) {
	objs := s.snaps.Objects()
	permitted := func(d string) bool { return may != nil && may(d) || s.acl.has(j.Project, d) }
	want := map[string]config.Output{}
	for _, o := range j.Check.Outputs {
		want[o.Name] = o
	}
	if j.Check.IsImage() {
		want["image"] = config.Output{Name: "image", MaxMB: config.MaxOutputMB}
	}
	if len(outs) != len(want) {
		return nil, fmt.Sprintf("%d outputs reported, %d declared", len(outs), len(want))
	}
	seen := map[string]bool{}
	var acl []string
	for i, o := range outs {
		decl, ok := want[o.Name]
		if !ok || seen[o.Name] {
			return nil, "unexpected output " + o.Name
		}
		seen[o.Name] = true
		mo, dg := o.ManifestObject, o.Digest
		if o.Kind == evidence.ArtifactImage {
			mo, dg = o.TransferObject, o.TransferDigest
		}
		if !cas.ValidDigest(mo) || !permitted(mo) {
			return nil, o.Name + ": the manifest object was not uploaded by this assignment"
		}
		m, err := artifact.Load(objs, mo, dg)
		if err != nil {
			return nil, o.Name + ": " + err.Error()
		}
		var size int64
		for _, e := range m.Entries {
			if e.Type == "file" {
				if !permitted(e.Digest) {
					return nil, o.Name + ": content " + e.Digest[:12] + " was not uploaded by this assignment"
				}
				if !objs.Has(e.Digest) {
					return nil, o.Name + ": content " + e.Digest[:12] + " was not uploaded"
				}
				acl = append(acl, e.Digest)
			}
			size += e.Size
		}
		acl = append(acl, mo)
		max := int64(decl.MaxMB)
		if max <= 0 {
			max = 1024
		}
		if size > max<<20 {
			return nil, fmt.Sprintf("%s: %d bytes exceed max_mb %d", o.Name, size, max)
		}
		outs[i].Size, outs[i].Files = size, len(m.Entries)
		switch o.Kind {
		case evidence.ArtifactFile:
			if len(m.Entries) != 1 {
				return nil, o.Name + ": a file artifact has exactly one entry"
			}
		case evidence.ArtifactDirectory, evidence.ArtifactOCI:
		case evidence.ArtifactImage:
			if len(m.Entries) != 1 || m.Entries[0].Type != "file" {
				return nil, o.Name + ": the image archive must be one file"
			}
			if err := verifyImageArchive(objs, m.Entries[0].Digest, o); err != nil {
				return nil, o.Name + ": " + err.Error()
			}
			outs[i].Size = m.Entries[0].Size
		default:
			return nil, o.Name + ": unknown kind " + o.Kind
		}
		if o.Provenance != "" {
			if !cas.ValidDigest(o.Provenance) || !permitted(o.Provenance) || !objs.Has(o.Provenance) {
				return nil, o.Name + ": provenance object was not uploaded"
			}
			acl = append(acl, o.Provenance)
		}
	}
	if err := s.own(j.Project, acl); err != nil {
		if errors.Is(err, ErrStorageQuota) {
			return nil, err.Error()
		}
		return nil, "recording ownership: " + err.Error()
	}
	return outs, ""
}

func fileDigest(name string) string {
	f, err := os.Open(name)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := newHash()
	io.Copy(h, f)
	return hexSum(h)
}
