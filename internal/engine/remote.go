package engine

// Distributed operation. The central server runs this same engine:
// sessions, policies, requests, scheduling, deduplication, result reuse,
// evidence and gates are unchanged. Two things differ, both behind narrow
// seams so there is one verification engine:
//
//   - Runner: instead of the local executor, placement and execution go to
//     remote workers (internal/server). The engine still decides *what*
//     runs and in which order (agent-aware scheduling); the runner decides
//     *where* (compatible worker with capacity) and transports it.
//   - Remote sessions: the server cannot read a developer's workspace. The
//     client captures it, uploads missing content and registers the
//     snapshot; the session's workspace identity is that reported snapshot.
//
// See docs/architecture/DISTRIBUTED_ARCHITECTURE.md.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/mihnk/aheadloop/internal/config"
	"github.com/mihnk/aheadloop/internal/evidence"
	"github.com/mihnk/aheadloop/internal/executor"
	"github.com/mihnk/aheadloop/internal/policy"
	"github.com/mihnk/aheadloop/internal/protocol"
	"github.com/mihnk/aheadloop/internal/scheduler"
	"github.com/mihnk/aheadloop/internal/snapshot"
	"github.com/mihnk/aheadloop/internal/storage"
)

// EnvClass is a worker environment class: the run environment a
// verification identity is bound to (executor, runtime, profile,
// platform). Workers of one class are interchangeable for a check; image
// builds additionally need a builder whose build profile matches.
type EnvClass struct {
	Executor      string   `json:"executor"`
	Runtime       string   `json:"runtime"`
	Profile       string   `json:"profile"`
	Platform      string   `json:"platform"` // os/arch
	BuildProfiles []string `json:"build_profiles,omitempty"`
}

// RunKey identifies the class.
func (k EnvClass) RunKey() string {
	return k.Executor + "|" + k.Runtime + "|" + k.Profile + "|" + k.Platform
}

// Key identifies the class (same as RunKey).
func (k EnvClass) Key() string { return k.RunKey() }

// Matches reports whether an identity's environment belongs to the class.
func (k EnvClass) Matches(env evidence.Environment) bool {
	if env.Executor != k.Executor || env.Runtime != k.Runtime || !samePlatform(env.Platform, k.Platform) {
		return false
	}
	if env.Profile == k.Profile {
		return true
	}
	for _, b := range k.BuildProfiles {
		if env.Profile == b {
			return true
		}
	}
	return false
}

// Runner places and executes attempts on remote workers.
type Runner interface {
	// DefaultPlatform is the platform of checks that request none (server
	// configuration; never derived from which workers registered first).
	DefaultPlatform() string
	// Classes lists the registered environment classes that can run a
	// platform, in a fixed order (sorted by key): independent of
	// registration order and of current health.
	// Classes (for a project) lists only classes of workers the
	// project may use (worker pools).
	Classes(platform, project string) []EnvClass
	// ResolveFor identifies an image within one class, on a worker the
	// project may use (worker pools); BuildIn is the class's builder
	// environment (false: no builder).
	ResolveFor(ctx context.Context, k EnvClass, project, ref string) (evidence.Environment, error)
	BuildIn(k EnvClass, limits bool) (evidence.Environment, bool)
	// FreeSlots is the class's free capacity now and Available whether it
	// has a healthy enabled worker (class preference only; never part of
	// an identity).
	FreeSlots(k EnvClass) int
	Available(k EnvClass) bool
	// Fits reports, without reserving, whether a compatible worker has
	// capacity for j now (called on the engine loop: must not block).
	Fits(j *Job) Placement
	// Reserve reserves a slot and resources on a compatible worker.
	Reserve(j *Job) Placement
	// Execute runs a reserved job until it reaches a terminal state. It
	// returns promptly when ctx is cancelled; context.Cause names why.
	Execute(ctx context.Context, j *Job) RemoteResult
	// SetNotify registers the callback for capacity changes.
	SetNotify(func())
}

// Placement is a placement decision.
type Placement struct {
	OK     bool
	Never  bool // no registered worker can run the job: it fails, never weakened
	Worker string
	Reason string
}

// Job is one attempt as the runner sees it.
type Job struct {
	Attempt   string
	Project   string
	Session   string
	Check     config.Resolved
	Env       evidence.Environment
	Snapshot  string
	Sources   []string // declared inputs (empty: the whole snapshot)
	Consumes  []Consumed
	Mounts    []CacheUse
	LogPath   string
	LogLimit  int64
	ImageTag  string
	RetrySafe bool // may be reassigned after a lost worker (explicit, eligible: Resolved.RetryProblems)
	Worker    string
	// placement hints (never evidence): the input tree (the
	// identity's source digest), its size, and whether an agent waits.
	TreeKey    string
	InputBytes int64
	Blocked    bool
	// Notify (optional) reports re-placement after a lost generation,
	// so the check shows that it waits for reassignment, then the new
	// worker. Display only, never evidence; safe to call from any goroutine.
	Notify func(Notice)
}

// Notice is a runner's re-placement report for a running attempt.
type Notice struct {
	Generation int
	Worker     string // empty: lost, waiting for an eligible worker
	Scheduling string // why it waits
	Placement  string // why the new worker was chosen
}

// placeKey groups jobs whose placement feasibility is identical:
// same environment, resources and build limits. Fits is evaluated once per
// key per scheduling round instead of once per queued job.
func (j *Job) placeKey() string {
	lim := ""
	if j.Check.Build != nil {
		lim = j.Check.Build.Limits
	}
	// the project decides which worker pools may run the job.
	return fmt.Sprintf("%s|%s|%s|%s|%t|%g|%d|%s|%s", j.Env.Executor, j.Env.Runtime, j.Env.Profile, j.Env.Platform, j.Check.IsImage(), j.Check.CPUs, j.Check.MemoryMB, lim, j.Project)
}

// RemoteResult is a job's outcome as the runner validated it.
type RemoteResult struct {
	Result     executor.Result
	Outputs    []protocol.Output
	Worker     string
	Assignment string
	Generation int
	Transfer   *protocol.TransferStats
	Placement  string // the placement of the generation that produced the result
	// Ack (optional, buffered) receives the commit result of the step
	// that recorded this result: the worker's result is acknowledged only
	// after its evidence is durable.
	Ack chan<- error
}

// Errors of remote sessions.
var ErrNotReported = errors.New("the client has not reported its workspace for this session yet")

func (e *Engine) remote() bool { return e.o.Runner != nil }

// resolveEnv and buildEnv identify environments with the local executor
// (standalone). Remote identities use environment classes (classEnvs).
func (e *Engine) resolveEnv(ctx context.Context, ref string) (evidence.Environment, error) {
	return e.o.Executor.Resolve(ctx, ref)
}

func (e *Engine) buildEnv(ctx context.Context) (evidence.Environment, error) {
	return e.o.Executor.BuildEnvironment(ctx)
}

func (e *Engine) runProfile() string { return runProfile(e.o.Executor) }

// platformOf is a check's requested platform.
func (e *Engine) platformOf(c config.Resolved) string {
	p := c.Platform
	if c.IsImage() && c.Build != nil && c.Build.Platform != "" {
		p = c.Build.Platform
	}
	if p == "" {
		p = e.o.Runner.DefaultPlatform()
	}
	return p
}

// classEnvs holds, per environment class, the resolved environment of each
// check (outside the loop), so identities can be planned for any class.
type classEnvs struct {
	classes  map[string][]EnvClass                      // platform -> compatible classes (fixed order)
	envs     map[string]map[string]evidence.Environment // class key -> check -> environment
	problems map[string]map[string]string               // class key -> check -> why it cannot run there
}

// resolveClasses identifies the environment of every check in every class
// compatible with its platform.
func (e *Engine) resolveClasses(ctx context.Context, project string, checks []config.Resolved) *classEnvs {
	ce := &classEnvs{classes: map[string][]EnvClass{}, envs: map[string]map[string]evidence.Environment{}, problems: map[string]map[string]string{}}
	images := map[string]evidence.Environment{} // class|ref -> env
	failed := map[string]string{}
	for _, c := range checks {
		p := e.platformOf(c)
		if _, ok := ce.classes[p]; !ok {
			ce.classes[p] = e.o.Runner.Classes(p, project)
		}
		for _, k := range ce.classes[p] {
			key := k.Key()
			if ce.envs[key] == nil {
				ce.envs[key], ce.problems[key] = map[string]evidence.Environment{}, map[string]string{}
			}
			switch {
			case c.IsImage():
				be, ok := e.o.Runner.BuildIn(k, c.Build != nil && c.Build.Limits == config.BuildLimitsEnforced)
				if !ok {
					ce.problems[key][c.Name] = "no image builder in environment class " + k.Runtime
					continue
				}
				ce.envs[key][c.Name] = be
			case c.ImageFrom != "":
				ce.envs[key][c.Name] = evidence.Environment{Executor: k.Executor, Runtime: k.Runtime, Profile: k.Profile, ImageRef: "image_from:" + c.ImageFrom}
			default:
				ik := k.RunKey() + "|" + c.Image
				if why, bad := failed[ik]; bad {
					ce.problems[key][c.Name] = why
					continue
				}
				env, ok := images[ik]
				if !ok {
					var err error
					env, err = e.o.Runner.ResolveFor(ctx, k, project, c.Image)
					if err != nil {
						failed[ik] = err.Error()
						ce.problems[key][c.Name] = err.Error()
						continue
					}
					images[ik] = env
				}
				ce.envs[key][c.Name] = env
			}
		}
	}
	return ce
}

// classOf finds the class (of a platform) an identity's environment belongs to.
func (ce *classEnvs) classOf(platform string, env evidence.Environment) (EnvClass, bool) {
	for _, k := range ce.classes[platform] {
		if k.Matches(env) {
			return k, true
		}
	}
	return EnvClass{}, false
}

// envFor builds an envFunc from a choice of class per platform.
func (e *Engine) envFor(ce *classEnvs, choice map[string]EnvClass) envFunc {
	return func(def config.Resolved) (evidence.Environment, bool) {
		k, ok := choice[e.platformOf(def)]
		if !ok {
			return evidence.Environment{}, false
		}
		env, ok := ce.envs[k.Key()][def.Name]
		return env, ok
	}
}

// chooseClasses picks one environment class per platform for a request:
// the class under which most reuse-eligible checks have a stored result
// (reuse evaluated with that class's identities), then the class with the
// most free capacity, then the fixed class order. Registration order never
// matters; the identities follow from the chosen class.
func (e *Engine) chooseClasses(ce *classEnvs, project, revision string, checks []config.Resolved, m snapshot.Manifest, snap string) map[string]EnvClass {
	choice := map[string]EnvClass{}
	for p, ks := range ce.classes {
		if len(ks) > 0 {
			choice[p] = ks[0]
		}
	}
	for p, all := range ce.classes {
		// Only classes with a healthy, enabled worker can run what is not
		// reused; if none is available, the fixed order decides (the
		// request then waits for that class).
		var ks []EnvClass
		for _, k := range all {
			if e.o.Runner.Available(k) {
				ks = append(ks, k)
			}
		}
		if len(ks) == 0 {
			continue
		}
		choice[p] = ks[0]
		if len(ks) < 2 {
			continue
		}
		best, bestHits, bestFree := -1, -1, -1
		for i, k := range ks {
			trial := map[string]EnvClass{}
			for q, c := range choice {
				trial[q] = c
			}
			trial[p] = k
			plans := planWith(project, revision, checks, m, snap, e.envFor(ce, trial))
			hits := 0
			e.do(func() {
				now := time.Now()
				for _, c := range checks {
					if e.platformOf(c) != p {
						continue
					}
					if pl := plans[c.Name]; pl != nil && pl.identity != "" && pl.reusable {
						if ent := e.results[pl.identity]; ent != nil && ent.ProjectID == project && now.Before(ent.ExpiresAt) {
							hits++
						}
					}
				}
			})
			free := e.o.Runner.FreeSlots(k)
			if hits > bestHits || (hits == bestHits && free > bestFree) {
				best, bestHits, bestFree = i, hits, free
			}
		}
		choice[p] = ks[best]
	}
	return choice
}

// retrySafe: reassignment after a lost worker needs the
// explicit "retry": "lost" opt-in and the documented isolation rules (no
// network, no persistent writable cache, no credentials). Network
// isolation alone is not enough.
func retrySafe(c config.Resolved) bool { return len(c.RetryProblems()) == 0 }

func (e *Engine) jobOf(a *Attempt) *Job {
	j := &Job{Attempt: a.ID, Project: a.ProjectID, Session: a.Owner, Check: a.Check, Env: a.Environment, Snapshot: a.Snapshot,
		Sources: sourceSet(a.Check), Consumes: a.Consumes, Mounts: a.Mounts, LogPath: a.LogPath, LogLimit: e.o.LogLimit, RetrySafe: retrySafe(a.Check),
		InputBytes: a.InputBytes}
	if a.Inputs != nil {
		j.TreeKey = a.Inputs.SourceDigest
	}
	j.Blocked, _ = e.blockedOn(a)
	if a.Check.IsImage() {
		j.ImageTag = imageTag(a)
	}
	j.Notify = func(n Notice) { e.post(func() { e.applyNotice(a, n) }) }
	return j
}

// applyNotice updates a running attempt's worker and its consumers' check
// states (loop). Notices may arrive out of order: a later generation wins,
// and within a generation "placed" wins over "waiting". Notices for an
// attempt that already ended change nothing.
func (e *Engine) applyNotice(a *Attempt, n Notice) {
	placed := n.Worker != ""
	if a.State != AttemptRunning || n.Generation < a.noticeGen || (n.Generation == a.noticeGen && a.noticePlaced && !placed) {
		return
	}
	a.noticeGen, a.noticePlaced = n.Generation, placed
	a.Worker, a.Placement = n.Worker, n.Placement // waiting: neither (the lost generation's no longer applies)
	for _, rid := range a.Consumers {
		r, ok := e.requests[rid]
		if !ok {
			continue
		}
		if cs := r.check(a.Check.Name); cs != nil && cs.AttemptID == a.ID && cs.Status == CheckRunning {
			cs.Worker, cs.Scheduling, cs.Placement = n.Worker, n.Scheduling, n.Placement
			e.persist(storage.Requests, r.ID, r)
		}
	}
	e.persist(storage.Attempts, a.ID, a)
}

// placeable keeps the scheduler candidates a compatible worker can take
// now (or that can never run: they fail when started) and records why the
// others wait (loop).
func (e *Engine) placeable(items []scheduler.Item, atts []*Attempt) ([]scheduler.Item, []*Attempt) {
	var oi []scheduler.Item
	var oa []*Attempt
	memo := map[string]Placement{}
	for i, a := range atts {
		// The placement key is fixed for an attempt: a full job is built
		// only when a key is first seen in this round.
		if a.pkey == "" {
			a.pkey = e.jobOf(a).placeKey()
		}
		pl, ok := memo[a.pkey]
		if !ok {
			pl = e.o.Runner.Fits(e.jobOf(a))
			memo[a.pkey] = pl
		}
		if pl.OK || pl.Never {
			oi, oa = append(oi, items[i]), append(oa, a)
			continue
		}
		e.setWaiting(a, pl.Reason)
	}
	return oi, oa
}

// setWaiting records why a queued attempt is not placed (observability).
func (e *Engine) setWaiting(a *Attempt, reason string) {
	if a.Waiting == reason {
		return
	}
	a.Waiting = reason
	for _, rid := range a.Consumers {
		if r, ok := e.requests[rid]; ok {
			if cs := r.check(a.Check.Name); cs != nil && cs.AttemptID == a.ID {
				cs.Scheduling = reason
			}
		}
	}
}

// remoteExec converts a runner result into the engine's execution result.
func remoteExec(rr RemoteResult) execResult {
	xr := execResult{res: rr.Result, worker: rr.Worker, assignment: rr.Assignment, generation: rr.Generation, transfer: rr.Transfer, placement: rr.Placement, ack: rr.Ack}
	for _, o := range rr.Outputs {
		xr.outs = append(xr.outs, publishedOutput{name: o.Name, kind: o.Kind, digest: o.Digest, manifest: o.ManifestObject, path: o.Path,
			size: o.Size, files: o.Files, platform: o.Platform, builder: o.Builder, bases: o.BaseImages, identity: o.Identity,
			provenance: o.Provenance, transferObject: o.TransferObject, transferDigest: o.TransferDigest, worker: rr.Worker})
	}
	return xr
}

// ---------- remote sessions ----------

// ReportSnapshot sets a remote session's workspace identity: a snapshot
// its client registered (the server verified the manifest and that every
// object was uploaded for the project).
func (e *Engine) ReportSnapshot(sessionID, hash string) error {
	if !e.o.Snapshots.Exists(hash) {
		return fmt.Errorf("%w: snapshot %s is not registered", ErrInvalid, short(hash))
	}
	var err error
	derr := e.do(func() {
		s, ok := e.sessions[sessionID]
		switch {
		case !ok:
			err = ErrNotFound
		case !s.Remote:
			err = fmt.Errorf("%w: not a remote session", ErrInvalid)
		case s.State != SessionActive:
			err = ErrSessionEnded
		default:
			s.Reported, s.ReportedAt = hash, time.Now().UTC()
			e.ownSnapshot(hash, s.ProjectID)
			e.persist(storage.Sessions, s.ID, s)
		}
	})
	if derr != nil {
		return derr
	}
	return err
}

// ownSnapshot records that a project's client registered a snapshot (loop).
func (e *Engine) ownSnapshot(hash, project string) {
	if e.snapOwners == nil {
		e.snapOwners = map[string]map[string]bool{}
	}
	if e.snapOwners[hash] == nil {
		e.snapOwners[hash] = map[string]bool{}
	}
	e.snapOwners[hash][project] = true
}

// SnapshotOwned reports whether a project registered a snapshot.
func (e *Engine) SnapshotOwned(hash, project string) bool {
	ok := false
	e.do(func() { ok = e.snapOwners[hash][project] })
	return ok
}

// wsCheck verifies that a session's workspace is available.
func (e *Engine) wsCheck(s *Session) error {
	if s.Remote {
		if s.Reported == "" {
			return fmt.Errorf("%w: %v", ErrInvalid, ErrNotReported)
		}
		return nil
	}
	if _, err := resolveWorkspace(s.Workspace); err != nil {
		return fmt.Errorf("%w: the session's workspace %s no longer exists; start a new session", ErrInvalid, s.Workspace)
	}
	return nil
}

// wsHash returns a session's current workspace identity.
func (e *Engine) wsHash(ctx context.Context, s *Session, o snapshot.Options) (string, snapshot.Manifest, error) {
	if !s.Remote {
		return snapshot.Hash(ctx, s.Workspace, o)
	}
	if s.Reported == "" {
		return "", snapshot.Manifest{}, ErrNotReported
	}
	m, err := e.o.Snapshots.Manifest(s.Reported)
	return s.Reported, m, err
}

// wsCapture returns a session's workspace snapshot, held until release.
func (e *Engine) wsCapture(ctx context.Context, s *Session, o snapshot.Options, want string) (snapshot.Info, func(), error) {
	if !s.Remote {
		return e.captureHeld(ctx, s.Workspace, o)
	}
	h := s.Reported
	if want != "" {
		if !e.SnapshotOwned(want, s.ProjectID) {
			return snapshot.Info{}, nil, fmt.Errorf("%w: snapshot %s was not registered for project %s", ErrInvalid, short(want), s.ProjectID)
		}
		h = want
	}
	if h == "" {
		return snapshot.Info{}, nil, fmt.Errorf("%w: %v", ErrInvalid, ErrNotReported)
	}
	release := e.o.Snapshots.Hold(h)
	info, err := e.o.Snapshots.Info(h)
	if err == nil {
		info.Manifest, err = e.o.Snapshots.Manifest(h)
	}
	if err != nil {
		release()
		return snapshot.Info{}, nil, fmt.Errorf("%w: snapshot %s is not available: %v", ErrInvalid, short(h), err)
	}
	if err := checkCapture(info.Manifest, o); err != nil {
		release()
		return snapshot.Info{}, nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	info.Reused = true
	return info, release, nil
}

// checkCapture verifies that a client-registered manifest respects the
// approved policy's snapshot rules (exclusions and limits).
func checkCapture(m snapshot.Manifest, o snapshot.Options) error {
	mt := snapshot.NewMatcher(o.Exclude)
	if o.MaxFiles > 0 && len(m.Entries) > o.MaxFiles {
		return fmt.Errorf("the snapshot has %d files (limit %d)", len(m.Entries), o.MaxFiles)
	}
	if o.MaxTotal > 0 && m.Bytes > o.MaxTotal {
		return fmt.Errorf("the snapshot has %d bytes (limit %d)", m.Bytes, o.MaxTotal)
	}
	var total int64
	for _, en := range m.Entries {
		if mt.Excluded(en.Path) {
			return fmt.Errorf("the snapshot contains %s, which the approved policy excludes", en.Path)
		}
		if o.MaxFile > 0 && en.Size > o.MaxFile {
			return fmt.Errorf("%s exceeds the file size limit", en.Path)
		}
		total += en.Size
	}
	if total != m.Bytes {
		return errors.New("the snapshot's byte count does not match its entries")
	}
	return nil
}

// wsConfig reads a session's observed aheadloop.json (never used to run
// checks; compared with the approved policy).
func (e *Engine) wsConfig(s *Session) (*config.Config, []byte, error) {
	if !s.Remote {
		c, raw, _, err := loadWorkspaceConfig(s.Workspace)
		return c, raw, err
	}
	if s.Reported == "" {
		return nil, nil, ErrNotReported
	}
	m, err := e.o.Snapshots.Manifest(s.Reported)
	if err != nil {
		return nil, nil, err
	}
	for _, en := range m.Entries {
		if en.Path != config.FileName || en.Type != "file" {
			continue
		}
		rc, _, err := e.o.Snapshots.Objects().Open(en.Digest)
		if err != nil {
			return nil, nil, err
		}
		raw, err := io.ReadAll(io.LimitReader(rc, 1<<20+1))
		cerr := rc.Close() // verifies the content digest
		if err == nil {
			err = cerr
		}
		if err != nil {
			return nil, nil, err
		}
		c, perr := config.Parse(raw)
		if perr != nil {
			return nil, raw, fmt.Errorf("%w: %v", ErrInvalid, perr)
		}
		return c, raw, nil
	}
	return nil, nil, fmt.Errorf("%w: the snapshot has no %s", ErrInvalid, config.FileName)
}

// observedFor compares a session's workspace configuration with the
// approved one.
func (e *Engine) observedFor(s *Session, approved *config.Config, approvedDigest string) (string, bool, []string) {
	if !s.Remote {
		return observed(s.Workspace, approved, approvedDigest)
	}
	c, raw, err := e.wsConfig(s)
	switch {
	case raw == nil && err != nil:
		return "", true, []string{"workspace aheadloop.json is missing or unreadable"}
	case err != nil:
		return config.Digest(raw), true, []string{"workspace aheadloop.json is invalid: " + strings.TrimPrefix(err.Error(), ErrInvalid.Error()+": ")}
	}
	return compareObserved(c, raw, approved, approvedDigest)
}

// CaptureOptions returns the approved policy's snapshot rules for a
// session's project (remote clients capture with them).
func (e *Engine) CaptureOptions(sessionID string) (protocol.CaptureOptions, error) {
	s, err := e.Session(sessionID)
	if err != nil {
		return protocol.CaptureOptions{}, err
	}
	rev, cfg, err := e.approved(s.ProjectID)
	if err != nil {
		return protocol.CaptureOptions{}, err
	}
	o := snapOpts(cfg)
	return protocol.CaptureOptions{Project: s.ProjectID, Policy: rev.ID, Exclude: o.Exclude, MaxFile: o.MaxFile, MaxTotal: o.MaxTotal, MaxFiles: o.MaxFiles}, nil
}

// SnapshotObjects lists the objects a job may read: the snapshot entries in
// its scope and the consumed artifacts' manifests and content.
func (e *Engine) SnapshotObjects(j *Job) (protocol.InputsResponse, error) {
	m, err := e.o.Snapshots.Manifest(j.Snapshot)
	if err != nil {
		return protocol.InputsResponse{}, err
	}
	out := protocol.InputsResponse{Snapshot: j.Snapshot}
	var include func(string) bool
	if j.Check.IsImage() {
		ctx := j.Check.Build.Context
		if len(j.Sources) == 0 && ctx != "" && ctx != "." {
			include = func(p string) bool { return p == ctx || strings.HasPrefix(p, ctx+"/") }
		}
	}
	if len(j.Sources) > 0 {
		include = snapshot.NewInputSet(j.Sources).Match
	}
	for _, en := range m.Entries {
		if include == nil || include(en.Path) {
			out.Entries = append(out.Entries, en)
		}
	}
	return out, nil
}

// Kick asks the loop to dispatch (a runner's capacity changed).
func (e *Engine) Kick() { e.post(func() { e.dispatch() }) }

// CollectObjects reclaims unreferenced object content now (an upload hit
// the store's hard limit).
func (e *Engine) CollectObjects() { e.collectObjects() }

// submitRemote plans a remote request: environment classes are
// resolved for every check's platform and one class per platform is chosen
// before the identities are fixed.
func (e *Engine) submitRemote(ctx context.Context, s *Session, in SubmitInput, info snapshot.Info, checks []config.Resolved, rev *policy.Revision, cfg *config.Config) (*Request, error) {
	ce := e.resolveClasses(ctx, s.ProjectID, checks)
	choice := e.chooseClasses(ce, s.ProjectID, rev.ID, checks, info.Manifest, info.Hash)
	for _, c := range checks {
		p := e.platformOf(c)
		k, ok := choice[p]
		if !ok {
			why := "no registered worker environment provides it"
			if e.governed() {
				why = "no registered worker this project may use provides it (worker pools: aheadloop pool list; aheadloop project list)"
			}
			return nil, fmt.Errorf("%w: check %q requires platform %s and %s", ErrInvalid, c.Name, p, why)
		}
		if why := ce.problems[k.Key()][c.Name]; why != "" {
			return nil, fmt.Errorf("%w: check %q cannot be identified in environment class %s (%s): %s", ErrInvalid, c.Name, k.Runtime, k.Platform, why)
		}
	}
	od, mismatch, changes := e.observedFor(s, cfg, rev.Digest)
	trigger := in.Trigger
	if trigger == "" {
		trigger = "manual"
	}
	plans := planWith(s.ProjectID, rev.ID, checks, info.Manifest, info.Hash, e.envFor(ce, choice))
	inc := e.inputChanges(s.LastRequest, plans, info.Manifest)
	var out *Request
	var err error
	derr := e.do(func() {
		out, err = e.submit(s.ID, info, plans, checks, rev, od, mismatch, changes, trigger, in, inc)
		if err == nil {
			if r := e.requests[out.ID]; r != nil {
				for _, k := range choice {
					r.Classes = append(r.Classes, k)
				}
				sort.Slice(r.Classes, func(i, j int) bool { return r.Classes[i].Key() < r.Classes[j].Key() })
				e.persist(storage.Requests, r.ID, r)
				out.Classes = append([]EnvClass(nil), r.Classes...)
			}
		}
	})
	if derr != nil {
		return nil, derr
	}
	return out, err
}

// blockedOn reports whether an agent waits on the attempt (loop).
func (e *Engine) blockedOn(a *Attempt) (bool, string) {
	for _, w := range e.waits {
		if w.kind != WaitBackground && a.hasConsumer(w.req.ID) {
			return true, w.kind
		}
	}
	return false, ""
}

// CheckCaptureRules applies the approved policy's snapshot rules
// (exclusions, file, total and count limits) to a client manifest before it
// is registered (they are applied again at submission).
func (e *Engine) CheckCaptureRules(sessionID string, m snapshot.Manifest) error {
	s, err := e.Session(sessionID)
	if err != nil {
		return err
	}
	_, cfg, err := e.approved(s.ProjectID)
	if err != nil {
		return err
	}
	if err := checkCapture(m, snapOpts(cfg)); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	return nil
}
