package worker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mihnk/aheadloop/internal/api"
	"github.com/mihnk/aheadloop/internal/artifact"
	"github.com/mihnk/aheadloop/internal/cas"
	"github.com/mihnk/aheadloop/internal/config"
	"github.com/mihnk/aheadloop/internal/evidence"
	"github.com/mihnk/aheadloop/internal/executor"
	"github.com/mihnk/aheadloop/internal/imagearchive"
	"github.com/mihnk/aheadloop/internal/protocol"
	"github.com/mihnk/aheadloop/internal/snapshot"
)

type job struct {
	w     *Worker
	a     protocol.AssignmentMsg
	r     *running
	fence protocol.Fence
	q     string // fence query
	work  string
	ws    string
	log   string
	in    int64 // bytes downloaded
	out   int64 // bytes uploaded

	logBytes int64
	stats    protocol.TransferStats
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func (w *Worker) execute(ctx context.Context, a protocol.AssignmentMsg, r *running) {
	j := &job{w: w, a: a, r: r, fence: protocol.Fence{Generation: a.Generation, Instance: w.instance},
		q:    "?generation=" + strconv.Itoa(a.Generation) + "&instance=" + url.QueryEscape(w.instance),
		work: filepath.Join(w.cfg.Home, "work", a.ID+"-"+strconv.Itoa(a.Generation))}
	j.ws, j.log = filepath.Join(j.work, "workspace"), filepath.Join(j.work, "log.txt")
	defer os.RemoveAll(j.work)
	var st protocol.StatusResponse
	if err := w.conn.Do(ctx, "POST", "/v2/assignments/"+a.ID+"/accept", protocol.StatusUpdate{Fence: j.fence, State: protocol.StateAccepted}, &st); err != nil {
		w.log.Printf("%s: not accepted: %v", a.ID, err)
		return
	}
	w.log.Printf("%s gen %d: %s %s/%s", a.ID, a.Generation, a.Job.Kind, a.Job.Project, a.Job.Check.Name)
	res, outs, observed := j.run(ctx)
	if cause := context.Cause(ctx); cause != nil && res.Outcome == evidence.Cancelled && !strings.Contains(cause.Error(), "cancelled by the server") {
		// Stopped by the worker itself (shutdown, lost contact): not a
		// verdict and not the request's cancellation.
		res.Outcome, res.Reason = evidence.Interrupted, cause.Error()
	}
	w.mu.Lock()
	discard := r.discard
	w.mu.Unlock()
	if discard {
		w.log.Printf("%s gen %d: result discarded (the server released this generation)", a.ID, a.Generation)
		return
	}
	j.submit(ctx, res, outs, observed)
	w.enforceCaches()
	if w.objs.Pressure() {
		go w.collect()
	}
}

func (j *job) failed(reason string) (executor.Result, []protocol.Output, evidence.Environment) {
	now := time.Now().UTC()
	return executor.Result{Outcome: evidence.Errored, ExitCode: -1, Reason: reason, StartedAt: now, FinishedAt: now}, nil, evidence.Environment{}
}

func (j *job) run(ctx context.Context) (executor.Result, []protocol.Output, evidence.Environment) {
	w, a := j.w, j.a
	if err := os.MkdirAll(j.ws, 0o700); err != nil {
		return j.failed(err.Error())
	}
	var in protocol.InputsResponse
	if err := w.conn.Do(ctx, "GET", "/v2/assignments/"+a.ID+"/inputs"+j.q, nil, &in); err != nil {
		return j.failed("inputs: " + err.Error())
	}
	// The store lease is held while inputs are fetched, verified and
	// materialized (collection must not remove an object between its
	// download and its use) and again while outputs are published and
	// uploaded (publish), but not while the check runs: the materialized
	// workspace, artifacts and caches are copies, never store objects, so a
	// long check never holds up collection (and, with it, new jobs).
	release := sync.OnceFunc(w.objs.Lease())
	defer release()
	need := map[string]bool{}
	for _, e := range in.Entries {
		if e.Type == "file" {
			need[e.Digest] = true
		}
	}
	for _, ai := range in.Artifacts {
		mo := ai.ManifestObject
		if ai.Mount == "(image)" {
			mo = ai.TransferObject
		}
		need[mo] = true
		for _, e := range ai.Entries {
			if e.Type == "file" {
				need[e.Digest] = true
			}
		}
	}
	t0 := time.Now()
	if err := j.fetch(ctx, need); err != nil {
		return j.failed("download inputs: " + err.Error())
	}
	j.stats.FetchMs = ms(time.Since(t0))
	t1 := time.Now()
	job := a.Job
	spec := executor.Spec{AttemptID: job.Attempt, Check: job.Check, Env: job.Environment, Workspace: j.ws, LogPath: j.log, LogLimit: job.LogLimit,
		CacheDirs: map[string]string{}, Assignment: a.ID, Generation: a.Generation}
	if treeKeyRE.MatchString(job.TreeKey) && w.trees != nil {
		// reuse a verified read-only input tree; copy it (reflink
		// where possible) only for checks that may write their workspace.
		tree, reused, releaseTree, err := w.trees.acquire(w.objs, job.TreeKey, in.Entries)
		if err != nil {
			return j.failed("materialize snapshot: " + err.Error())
		}
		defer releaseTree()
		j.stats.TreeReused = reused
		w.noteTree()
		if job.Check.Workspace == "readonly" {
			spec.Workspace, spec.ReadOnlyWorkspace = tree, true
			j.stats.MaterializeMode = "readonly-shared"
		} else {
			mode, err := copyTree(tree, j.ws)
			if err != nil {
				return j.failed("materialize snapshot: " + err.Error())
			}
			j.stats.MaterializeMode = mode
		}
	} else {
		root, err := os.OpenRoot(j.ws)
		if err != nil {
			return j.failed(err.Error())
		}
		err = snapshot.MaterializeManifest(w.objs, snapshot.Manifest{Entries: in.Entries}, root, nil)
		root.Close()
		if err != nil {
			return j.failed("materialize snapshot: " + err.Error())
		}
		j.stats.MaterializeMode = "copy"
		// The check's declared isolation never depends on the worker's
		// materialization path: a private copy is mounted read-only too.
		spec.ReadOnlyWorkspace = job.Check.Workspace == "readonly"
	}
	j.stats.MaterializeMs = ms(time.Since(t1))
	for i, ai := range in.Artifacts {
		if ai.Mount == "(image)" {
			ref, err := j.loadImage(ctx, ai)
			if err != nil {
				return j.failed(fmt.Sprintf("image %s.%s: %v", ai.Producer, ai.Output, err))
			}
			spec.RunImage = ref
			w.note(&w.locImages, ai.Digest, protocol.MaxLocalityImages)
			continue
		}
		if rel, ok := strings.CutPrefix(ai.Mount, "/workspace/"); ok {
			if _, err := os.Lstat(filepath.Join(j.ws, filepath.FromSlash(rel))); err == nil {
				return j.failed(fmt.Sprintf("artifact %s.%s: the workspace already contains %s", ai.Producer, ai.Output, rel))
			}
		}
		dst := filepath.Join(j.work, "artifacts", strconv.Itoa(i))
		if ai.Kind == evidence.ArtifactFile {
			dst = filepath.Join(dst, path.Base(ai.Mount))
		}
		if err := artifact.Materialize(w.objs, ai.Kind, ai.ManifestObject, ai.Digest, dst); err != nil {
			return j.failed(fmt.Sprintf("artifact %s.%s: %v", ai.Producer, ai.Output, err))
		}
		w.note(&w.locArts, ai.Digest, protocol.MaxLocalityArtifacts)
		spec.Mounts = append(spec.Mounts, executor.Mount{Source: dst, Target: ai.Mount})
	}
	for _, mt := range job.Mounts {
		dir := filepath.Join(j.work, "caches", mt.Name)
		if mt.Scope == config.ScopeProject && mt.Instance != "" {
			dir = w.cacheDir(job.Project, mt.Instance)
			w.useCache(dir, +1)
			defer w.useCache(dir, -1)
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return j.failed(err.Error())
		}
		spec.CacheDirs[mt.Name] = dir
	}
	release() // inputs are materialized: the check reads no store object
	observed, err := j.environment(ctx, spec)
	if err != nil {
		return j.failed(err.Error())
	}
	var st protocol.StatusResponse
	if err := w.conn.Do(ctx, "POST", "/v2/assignments/"+a.ID+"/status", protocol.StatusUpdate{Fence: j.fence, State: protocol.StateRunning}, &st); err != nil {
		return j.failed("status: " + err.Error())
	}
	stream := j.streamLog(ctx)
	var res executor.Result
	var outs []protocol.Output
	if job.Kind == protocol.KindBuild {
		res, outs = j.build(ctx, spec)
	} else {
		res = w.ex.Run(ctx, spec)
		if res.Outcome == evidence.Passed {
			outs, err = j.publish(ctx, job.Check.Outputs, j.ws, artifact.PublishOptions{VerifiedModules: job.Check.Verify == config.VerifyGoModules})
			if err != nil {
				res.Outcome, res.Reason = evidence.Errored, err.Error()
			}
		}
	}
	stream()
	return res, outs, observed
}

// environment verifies that this worker runs exactly the environment the
// server identified (the identity's image, runtime and profile).
func (j *job) environment(ctx context.Context, spec executor.Spec) (evidence.Environment, error) {
	w, job := j.w, j.a.Job
	if job.Kind == protocol.KindBuild {
		be, err := w.ex.BuildEnvironment(ctx)
		return be, err
	}
	if spec.RunImage != "" {
		rt, err := w.ex.RuntimeID(ctx)
		return evidence.Environment{Executor: "docker", Runtime: rt, Profile: w.ex.RunProfile(), ImageID: job.Environment.ImageID,
			ImageRef: job.Environment.ImageRef, Platform: job.Environment.Platform}, err
	}
	env, err := w.ex.Resolve(ctx, job.Environment.ImageRef)
	if err != nil {
		return env, err
	}
	if env.ImageID != job.Environment.ImageID {
		return env, fmt.Errorf("image %s is %s on this worker, but the request identified %s (pin images by digest)", job.Environment.ImageRef, short(env.ImageID), short(job.Environment.ImageID))
	}
	return env, nil
}

func short(d string) string {
	d = strings.TrimPrefix(d, "sha256:")
	if len(d) > 12 {
		return d[:12]
	}
	return d
}

// fetch downloads the needed objects that are not in the local store; each
// is verified against its digest before it is published locally.
func (j *job) fetch(ctx context.Context, need map[string]bool) error {
	var todo []string
	for d := range need {
		if !j.w.objs.Has(d) {
			todo = append(todo, d)
		} else {
			j.stats.ObjectsReused++
		}
	}
	j.stats.ObjectsFetched = len(todo)
	sort.Strings(todo)
	return parallel(ctx, 8, todo, func(ctx context.Context, d string) error {
		rc, size, err := j.w.conn.Get(ctx, "/v2/assignments/"+j.a.ID+"/objects/"+d+j.q)
		if err != nil {
			return err
		}
		defer rc.Close()
		release, err := j.w.objs.Reserve(max(size, 0))
		if errors.Is(err, cas.ErrCapacity) {
			go j.w.collect() // after the jobs that hold leases finish
			return fmt.Errorf("the worker's object store is full (store_max_mb): %w", err)
		}
		if err != nil {
			return err
		}
		defer release()
		_, n, _, err := j.w.objs.Put(rc, d)
		if errors.Is(err, cas.ErrMismatch) {
			return fmt.Errorf("object %s: downloaded content does not match its digest", short(d))
		}
		j.w.mu.Lock()
		j.in += n
		j.stats.BytesDownloaded += n
		j.w.mu.Unlock()
		return err
	})
}

func parallel(ctx context.Context, n int, items []string, f func(context.Context, string) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ch := make(chan string)
	var mu sync.Mutex
	var first error
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for it := range ch {
				if err := f(ctx, it); err != nil {
					mu.Lock()
					if first == nil {
						first = err
						cancel()
					}
					mu.Unlock()
				}
			}
		}()
	}
loop:
	for _, it := range items {
		select {
		case ch <- it:
		case <-ctx.Done():
			break loop
		}
	}
	close(ch)
	wg.Wait()
	if first == nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return first
}

// loadImage loads a consumed image from its verified archive and returns
// the local reference to run; the loaded image must be the identified one.
func (j *job) loadImage(ctx context.Context, ai protocol.ArtifactInput) (string, error) {
	if len(ai.Entries) != 1 || ai.Entries[0].Type != "file" {
		return "", errors.New("invalid image archive")
	}
	tar := filepath.Join(j.work, "image.tar")
	if err := artifact.Materialize(j.w.objs, evidence.ArtifactFile, ai.TransferObject, ai.TransferDigest, tar); err != nil {
		return "", err
	}
	f, err := os.Open(tar)
	if err != nil {
		return "", err
	}
	info, err := imagearchive.Inspect(f)
	f.Close()
	if err != nil {
		return "", err
	}
	img, ok := info.Find(ai.Digest)
	if !ok {
		return "", fmt.Errorf("the archive does not contain image %s", short(ai.Digest))
	}
	if err := j.w.ex.LoadImage(ctx, tar); err != nil {
		return "", err
	}
	ref := info.TopDigest
	id, err := j.w.ex.ImageIdentity(ctx, ref, img.Platform)
	if err != nil {
		return "", err
	}
	if id.ManifestDigest != ai.Digest && id.ConfigDigest != ai.Digest {
		return "", fmt.Errorf("the loaded image is not %s", short(ai.Digest))
	}
	return ref, nil
}

// build runs an image build; an image output is exported as a portable
// archive (docker save) and uploaded, and the local tag is removed.
func (j *job) build(ctx context.Context, spec executor.Spec) (executor.Result, []protocol.Output) {
	w, job := j.w, j.a.Job
	b := job.Check.Build
	bs := executor.BuildSpec{AttemptID: job.Attempt, Check: job.Check, Context: filepath.Join(j.ws, filepath.FromSlash(b.Context)),
		Tag: job.ImageTag, LogPath: spec.LogPath, LogLimit: spec.LogLimit, Assignment: spec.Assignment, Generation: spec.Generation}
	outDir := filepath.Join(j.work, "out")
	os.MkdirAll(outDir, 0o700)
	if b.Output == config.ImageOutputOCI {
		bs.OCIDest = filepath.Join(outDir, "image.oci.tar")
	}
	br := w.ex.Build(ctx, bs)
	if br.Outcome != evidence.Passed {
		return br.Result, nil
	}
	errored := func(why string) (executor.Result, []protocol.Output) {
		br.Outcome, br.Reason = evidence.Errored, why
		return br.Result, nil
	}
	if b.Output == config.ImageOutputOCI {
		outs, err := j.publish(ctx, []config.Output{{Name: "image", Path: "image.oci.tar", MaxMB: config.MaxOutputMB}}, outDir, artifact.PublishOptions{})
		if err != nil {
			return errored("OCI output: " + err.Error())
		}
		outs[0].Kind = evidence.ArtifactOCI
		return br.Result, outs
	}
	defer w.ex.RemoveImage(context.Background(), bs.Tag) // local cleanup: consumers load the archive
	if err := w.ex.SaveImage(ctx, bs.Tag, filepath.Join(outDir, "image.tar")); err != nil {
		return errored("export image: " + err.Error())
	}
	outs, err := j.publish(ctx, []config.Output{{Name: "image", Path: "image.tar", MaxMB: config.MaxOutputMB}}, outDir, artifact.PublishOptions{})
	if err != nil {
		return errored("image archive: " + err.Error())
	}
	o := protocol.Output{Name: "image", Kind: evidence.ArtifactImage, Digest: br.ImageID, Platform: br.Platform, Builder: br.Builder,
		BaseImages: br.BaseImages, Identity: br.Identity, TransferObject: outs[0].ManifestObject, TransferDigest: outs[0].Digest, Size: outs[0].Size}
	if len(br.Provenance) > 0 {
		d, err := j.uploadBytes(ctx, br.Provenance)
		if err == nil {
			o.Provenance = d
		}
	}
	return br.Result, []protocol.Output{o}
}

// publish stores declared outputs locally (the publication rules:
// containment, secrets, bounds) and uploads what the server is missing.
func (j *job) publish(ctx context.Context, outs []config.Output, dir string, opt artifact.PublishOptions) ([]protocol.Output, error) {
	// Leased from storing the outputs until they are uploaded: collection
	// cannot remove an output object (it may be an older object with the
	// same content) before the server has it.
	release := j.w.objs.Lease()
	defer release()
	var res []protocol.Output
	for _, o := range outs {
		p, err := artifact.PublishWith(j.w.objs, dir, o, opt)
		if err != nil {
			return nil, fmt.Errorf("output %q: %v", o.Name, err)
		}
		m, err := artifact.Load(j.w.objs, p.ManifestObject, p.Digest)
		if err != nil {
			return nil, fmt.Errorf("output %q: %v", o.Name, err)
		}
		digests := []string{p.ManifestObject}
		for _, e := range m.Entries {
			if e.Type == "file" {
				digests = append(digests, e.Digest)
			}
		}
		if err := j.upload(ctx, digests); err != nil {
			return nil, fmt.Errorf("output %q: upload: %v", o.Name, err)
		}
		res = append(res, protocol.Output{Name: o.Name, Kind: p.Kind, Digest: p.Digest, ManifestObject: p.ManifestObject, Path: o.Path, Size: p.Size, Files: p.Files,
			Platform: j.a.Job.Environment.Platform})
	}
	return res, nil
}

func (j *job) upload(ctx context.Context, digests []string) error {
	var mr protocol.MissingResponse
	if err := j.w.conn.Do(ctx, "POST", "/v2/assignments/"+j.a.ID+"/missing"+j.q, protocol.MissingRequest{Assignment: j.a.ID, Generation: j.a.Generation, Digests: digests}, &mr); err != nil {
		return err
	}
	return parallel(ctx, 8, mr.Missing, func(ctx context.Context, d string) error {
		rc, size, err := j.w.objs.Open(d)
		if err != nil {
			return err
		}
		defer rc.Close()
		if err := j.w.conn.Put(ctx, "/v2/assignments/"+j.a.ID+"/objects/"+d+j.q, rc, size); err != nil {
			return err
		}
		j.w.mu.Lock()
		j.out += size
		j.stats.BytesUploaded += size
		j.w.mu.Unlock()
		return nil
	})
}

func (j *job) uploadBytes(ctx context.Context, b []byte) (string, error) {
	release := j.w.objs.Lease()
	defer release()
	d, _, _, err := j.w.objs.Put(strings.NewReader(string(b)), "")
	if err != nil {
		return "", err
	}
	return d, j.upload(ctx, []string{d})
}

// streamLog sends the log to the server while the job runs; the returned
// function flushes the rest and stops.
func (j *job) streamLog(ctx context.Context) func() {
	stop := make(chan struct{})
	done := make(chan struct{})
	var off int64
	send := func() {
		f, err := os.Open(j.log)
		if err != nil {
			return
		}
		defer f.Close()
		for {
			f.Seek(off, io.SeekStart)
			buf := make([]byte, protocol.MaxLogChunk)
			n, _ := io.ReadFull(f, buf)
			if n == 0 {
				return
			}
			var ack protocol.LogAck
			err := j.w.conn.DoRaw(ctx, "POST", fmt.Sprintf("/v2/assignments/%s/log%s&offset=%d", j.a.ID, j.q, off), buf[:n], &ack)
			if err != nil {
				var ae *api.Error
				if errors.As(err, &ae) && ae.Code == protocol.CodeStale {
					j.w.mu.Lock()
					j.r.discard = true
					j.w.mu.Unlock()
					j.r.cancel(errors.New("the server no longer recognizes this generation"))
				}
				return
			}
			if ack.Cancel {
				j.r.cancel(errors.New("cancelled by the server"))
			}
			off += int64(n)
			if n < protocol.MaxLogChunk {
				return
			}
		}
	}
	go func() {
		defer close(done)
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-stop:
				send()
				return
			case <-t.C:
				send()
			}
		}
	}()
	return func() {
		close(stop)
		<-done
		j.logBytes = off
	}
}

// submit reports the result, retrying transient failures while the lease
// may still be valid; a stale answer ends it (the server has moved on).
func (j *job) submit(ctx context.Context, res executor.Result, outs []protocol.Output, observed evidence.Environment) {
	st := j.stats
	sub := protocol.ResultSubmission{Fence: j.fence, Result: res, Outputs: outs, Observed: observed, LogBytes: j.logBytes, Transfer: &st}
	deadline := time.Now().Add(time.Duration(j.w.lease.Load()))
	for {
		var rr protocol.ResultResponse
		err := j.w.conn.Do(context.WithoutCancel(ctx), "POST", "/v2/assignments/"+j.a.ID+"/result", sub, &rr)
		if err == nil {
			j.w.log.Printf("%s gen %d: %s (%s) accepted=%v", j.a.ID, j.a.Generation, res.Outcome, rr.State, rr.Accepted)
			return
		}
		var ae *api.Error
		if errors.As(err, &ae) && ae.Code != protocol.CodeNotRecorded {
			j.w.log.Printf("%s gen %d: result refused: %v", j.a.ID, j.a.Generation, err)
			return
		}
		if time.Now().After(deadline) {
			j.w.log.Printf("%s gen %d: result not delivered: %v", j.a.ID, j.a.Generation, err)
			return
		}
		time.Sleep(time.Second)
	}
}

// ---------- worker-local caches ----------

func (w *Worker) cacheDir(project, instance string) string {
	h := sha256.Sum256([]byte(project + "\x00" + instance))
	return filepath.Join(w.cfg.Home, "caches", project, hex.EncodeToString(h[:12]))
}

func (w *Worker) useCache(dir string, d int) {
	w.cacheMu.Lock()
	defer w.cacheMu.Unlock()
	w.inUse[dir] += d
	if w.inUse[dir] <= 0 {
		delete(w.inUse, dir)
	}
	now := time.Now()
	os.Chtimes(dir, now, now)
}

// enforceCaches removes the least recently used idle cache instances
// while worker-local dependency caches exceed cache_max_mb. Caches are
// mutable, project-scoped and never evidence; they are never shared
// between projects.
func (w *Worker) enforceCaches() {
	if w.cfg.CacheMaxMB <= 0 {
		return
	}
	w.cacheMu.Lock()
	defer w.cacheMu.Unlock()
	type inst struct {
		dir  string
		at   time.Time
		size int64
	}
	var all []inst
	var total int64
	projects, _ := os.ReadDir(filepath.Join(w.cfg.Home, "caches"))
	for _, p := range projects {
		ents, _ := os.ReadDir(filepath.Join(w.cfg.Home, "caches", p.Name()))
		for _, e := range ents {
			dir := filepath.Join(w.cfg.Home, "caches", p.Name(), e.Name())
			fi, err := os.Stat(dir)
			if err != nil {
				continue
			}
			n := dirSize(dir)
			total += n
			all = append(all, inst{dir, fi.ModTime(), n})
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].at.Before(all[j].at) })
	for _, c := range all {
		if total <= w.cfg.CacheMaxMB<<20 {
			return
		}
		if w.inUse[c.dir] > 0 {
			continue
		}
		if os.RemoveAll(c.dir) == nil {
			total -= c.size
		}
	}
}

// collect frees the local object store, a cache of server content: any
// object older than a minute may go. Collection runs only while no job
// holds the store's lease (fetching and materializing inputs, publishing
// outputs; never while a check runs); it waits for that a bounded time
// without holding up new leases, and otherwise skips this round.
func (w *Worker) collect() {
	if !w.gcBusy.CompareAndSwap(false, true) {
		return
	}
	defer w.gcBusy.Store(false)
	w.objs.GC(func(mark func(string)) {}, time.Minute, false)
}
