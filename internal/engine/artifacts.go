package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/mihnk/aheadloop/internal/artifact"
	"github.com/mihnk/aheadloop/internal/config"
	"github.com/mihnk/aheadloop/internal/events"
	"github.com/mihnk/aheadloop/internal/evidence"
	"github.com/mihnk/aheadloop/internal/executor"
	"github.com/mihnk/aheadloop/internal/ids"
	"github.com/mihnk/aheadloop/internal/storage"
)

// ArtifactRecord is one published artifact (docs/artifacts.md):
// a declared output of a passed execution, stored immutably and identified
// by content. Its existence is not evidence that a check passed: the
// producing evidence is.
type ArtifactRecord struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"` // output name
	Kind           string    `json:"kind"` // file | directory | image | oci
	Digest         string    `json:"digest"`
	ManifestObject string    `json:"manifest_object,omitempty"` // file/directory/oci
	Size           int64     `json:"size"`
	Files          int       `json:"files,omitempty"`
	ProjectID      string    `json:"project_id"`
	Check          string    `json:"check"`
	Attempt        string    `json:"attempt"`
	Evidence       string    `json:"evidence"`
	Policy         string    `json:"policy_revision"`
	Platform       string    `json:"platform,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	// Image builds: the local tag, the builder and the base images resolved
	// after the build (provenance, best effort), and the build context.
	Image      string                `json:"image,omitempty"`
	Builder    string                `json:"builder,omitempty"`
	BaseImages []executor.BaseImage  `json:"base_images,omitempty"`
	Context    string                `json:"context_digest,omitempty"`
	Snapshot   string                `json:"snapshot,omitempty"`
	Path       string                `json:"path,omitempty"` // declared output path
	Consumers  []string              `json:"-"`
	Source     *evidence.Environment `json:"environment,omitempty"`
	// the image's identifiers (the content identity is
	// Digest; the others are recorded, never compared with it) and the
	// builder's provenance attestation, stored as an object (metadata).
	ImageIdentity    *executor.ImageIdentity `json:"image_identity,omitempty"`
	ProvenanceObject string                  `json:"provenance_object,omitempty"`
	// Remote execution: a portable copy of an image (docker save
	// archive, stored as a file artifact) so a worker without the image can
	// load it; its manifest object and manifest hash.
	TransferObject string `json:"transfer_object,omitempty"`
	TransferDigest string `json:"transfer_digest,omitempty"`
	// Worker that produced it (remote execution).
	Worker string `json:"worker,omitempty"`
}

// Consumed is an artifact a check of a request consumed.
type Consumed struct {
	Mount    string `json:"mount"` // container path
	Producer string `json:"producer"`
	Output   string `json:"output"`
	Artifact string `json:"artifact"`
	Kind     string `json:"kind"`
	Digest   string `json:"digest"`
	Size     int64  `json:"size"`
	// ManifestObject locates the content (file and directory artifacts).
	ManifestObject string `json:"manifest_object,omitempty"`
	// Image archive (remote execution).
	TransferObject string `json:"transfer_object,omitempty"`
	TransferDigest string `json:"transfer_digest,omitempty"`
	// LocalRef is how the local image store names a consumed image (its
	// local image ID): the identity (Digest) is a manifest or configuration
	// digest, which a container runtime does not accept as a reference.
	LocalRef string `json:"local_ref,omitempty"`
}

// loadArtifacts restores artifact records (recovery).
func (e *Engine) loadArtifacts() {
	e.o.Store.List(storage.Artifacts, func(id string, raw []byte) error {
		var a ArtifactRecord
		if json.Unmarshal(raw, &a) != nil || a.ID != id || a.Digest == "" {
			return nil
		}
		e.artifacts[id] = &a
		return nil
	}, nil)
}

// pruneArtifacts removes records whose producing evidence is no longer
// retained (loop). Image tags are removed outside the loop.
func (e *Engine) pruneArtifacts(all bool) (removed []*ArtifactRecord) {
	for id, a := range e.artifacts {
		if all || e.evidence[a.Evidence] == nil {
			delete(e.artifacts, id)
			e.persistDelete(storage.Artifacts, id)
			removed = append(removed, a)
		}
	}
	if images := imageTags(removed); len(images) > 0 {
		if rm, ok := e.o.Executor.(interface {
			RemoveImage(context.Context, string) error
		}); ok {
			e.wg.Add(1)
			go func() {
				defer e.wg.Done()
				for _, t := range images {
					ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
					rm.RemoveImage(ctx, t)
					cancel()
				}
			}()
		}
	}
	return removed
}

func imageTags(as []*ArtifactRecord) []string {
	var out []string
	for _, a := range as {
		if a.Kind == evidence.ArtifactImage && a.Image != "" {
			out = append(out, a.Image)
		}
	}
	return out
}

// artifactMarks returns the object references of every retained artifact
// (loop: copies the record fields; the marks are read outside the loop).
func (e *Engine) artifactRefs() [][2]string {
	var out [][2]string
	for _, a := range e.artifacts {
		if a.ManifestObject != "" {
			out = append(out, [2]string{a.ManifestObject, a.Digest})
		}
		if a.TransferObject != "" {
			out = append(out, [2]string{a.TransferObject, a.TransferDigest})
		}
		if a.ProvenanceObject != "" {
			out = append(out, [2]string{a.ProvenanceObject, ""}) // a single object
		}
	}
	return out
}

// applies reports whether a producer's evidence applies to request r for
// check cs (loop): produced by r's own (or joined) execution, or a
// recorded reuse of an intact passed reusable result.
func applies(r *Request, cs *CheckState, ev *evidence.Evidence) bool {
	if ev == nil || !ev.Intact() || ev.Outcome != evidence.Passed || ev.Identity != cs.Identity {
		return false
	}
	if cs.Disposition == DispReused {
		return ev.Reusable && !ev.NonCacheable
	}
	return slices.Contains(ev.RequestIDs, r.ID)
}

// finalize computes the identity of a pending check from what its
// producers published in request r (loop): consumed artifacts enter the
// identity by content digest, an image_from image by image ID. It fails
// (problem) when a producer did not pass, published nothing applicable,
// the artifact record or its manifest is gone, or platforms differ.
func (e *Engine) finalize(r *Request, def config.Resolved, base evidence.Inputs, idOf func(check string) (string, string)) (evidence.Inputs, []Consumed, string) {
	in := base
	in.Artifacts = nil
	in.Upstream = nil
	prods := producerSet(def)
	for _, d := range def.DependsOn {
		if prods[d] {
			continue
		}
		id, problem := idOf(d)
		if problem != "" {
			return in, nil, problem
		}
		if in.Upstream == nil {
			in.Upstream = map[string]string{}
		}
		in.Upstream[d] = id
	}
	output := func(producer, name string) (*ArtifactRecord, evidence.OutputRef, string) {
		pcs := r.check(producer)
		if pcs == nil {
			return nil, evidence.OutputRef{}, "producer " + producer + " is not part of the request"
		}
		ev := e.evidence[pcs.EvidenceID]
		want, problem := idOf(producer)
		if problem != "" {
			return nil, evidence.OutputRef{}, problem
		}
		if !applies(r, pcs, ev) || ev.Identity != want {
			return nil, evidence.OutputRef{}, "producer " + producer + " has no applicable passed result"
		}
		for _, o := range ev.Outputs {
			if o.Name == name {
				a := e.artifacts[o.Artifact]
				if a == nil || a.Digest != o.Digest {
					return nil, o, "artifact " + producer + "." + name + " is no longer stored"
				}
				if a.ManifestObject != "" && !e.o.Snapshots.Objects().Has(a.ManifestObject) {
					return nil, o, "artifact " + producer + "." + name + " content is missing"
				}
				return a, o, ""
			}
		}
		return nil, evidence.OutputRef{}, "producer " + producer + " published no output " + name
	}
	var consumed []Consumed
	if def.ImageFrom != "" {
		a, o, problem := output(def.ImageFrom, "image")
		if problem != "" {
			return in, nil, problem
		}
		if a.Kind != evidence.ArtifactImage {
			return in, nil, "image_from " + def.ImageFrom + " did not produce a local image"
		}
		// The identity names the image by content (ID), never by its tag,
		// which is per build attempt.
		in.Environment.ImageID, in.Environment.ImageRef, in.Environment.Platform = o.Digest, "image_from:"+def.ImageFrom, a.Platform
		if in.Environment.Executor == "" { // remote plans carry the chosen class
			if b, ok := e.anyEnv(); ok {
				in.Environment.Executor, in.Environment.Runtime, in.Environment.Profile = b.Executor, b.Runtime, b.Profile
			}
		}
		consumed = append(consumed, Consumed{Mount: "(image)", Producer: def.ImageFrom, Output: "image", Artifact: a.ID, Kind: a.Kind, Digest: o.Digest, Size: a.Size,
			TransferObject: a.TransferObject, TransferDigest: a.TransferDigest, LocalRef: localRef(a)})
	}
	for _, u := range def.Uses {
		a, o, problem := output(u.Producer, u.Output)
		if problem != "" {
			return in, nil, problem
		}
		if a.Kind == evidence.ArtifactImage {
			return in, nil, "artifact " + u.Producer + "." + u.Output + " is an image; use image_from"
		}
		if !samePlatform(a.Platform, in.Environment.Platform) {
			return in, nil, fmt.Sprintf("artifact %s.%s was produced on %s; this check runs on %s", u.Producer, u.Output, a.Platform, in.Environment.Platform)
		}
		if in.Artifacts == nil {
			in.Artifacts = map[string]string{}
		}
		in.Artifacts[u.ContainerPath()] = o.Digest
		consumed = append(consumed, Consumed{Mount: u.ContainerPath(), Producer: u.Producer, Output: u.Output, Artifact: a.ID, Kind: a.Kind, Digest: o.Digest, Size: a.Size, ManifestObject: a.ManifestObject})
	}
	return in, consumed, ""
}

// samePlatform compares os/arch (variants and unknown platforms are not
// compared: an unknown platform is accepted only if both are unknown).
func samePlatform(a, b string) bool {
	trim := func(p string) string {
		f := strings.SplitN(p, "/", 3)
		if len(f) >= 2 {
			return f[0] + "/" + f[1]
		}
		return p
	}
	return trim(a) == trim(b)
}

// anyEnv returns the execution environment of a recent attempt (the
// runtime and profile of image_from checks come from the executor).
func (e *Engine) anyEnv() (evidence.Environment, bool) {
	if e.runtimeEnv.Executor != "" {
		return e.runtimeEnv, true
	}
	return evidence.Environment{}, false
}

// requestIdentity resolves identities of a request's checks for finalize
// (loop): final identities as recorded.
func requestIdentity(r *Request) func(string) (string, string) {
	return func(check string) (string, string) {
		cs := r.check(check)
		if cs == nil || cs.Identity == "" {
			return "", "dependency " + check + " has no identity"
		}
		return cs.Identity, ""
	}
}

// publishRecords turns published outputs into artifact records (loop).
func (e *Engine) publishRecords(a *Attempt, ev *evidence.Evidence, outs []publishedOutput) {
	for _, o := range outs {
		rec := &ArtifactRecord{ID: ids.New("art"), Name: o.name, Kind: o.kind, Digest: o.digest, ManifestObject: o.manifest, Size: o.size, Files: o.files,
			ProjectID: a.ProjectID, Check: a.Check.Name, Attempt: a.ID, Evidence: ev.ID, Policy: policyOf(a), Platform: o.platform,
			CreatedAt: time.Now().UTC(), Image: o.image, Builder: o.builder, BaseImages: o.bases, Snapshot: a.Snapshot, Path: o.path,
			ImageIdentity: o.identity, ProvenanceObject: o.provenance, TransferObject: o.transferObject, TransferDigest: o.transferDigest, Worker: o.worker}
		if a.Inputs != nil {
			rec.Context = a.Inputs.SourceDigest
		}
		e.artifacts[rec.ID] = rec
		e.persist(storage.Artifacts, rec.ID, rec)
		ev.Outputs = append(ev.Outputs, evidence.OutputRef{Name: o.name, Kind: o.kind, Digest: o.digest, Artifact: rec.ID, Size: o.size, Files: o.files})
		e.emit(events.Event{Type: events.ArtifactPublished, Project: a.ProjectID, Session: a.Owner, Attempt: a.ID, Check: a.Check.Name, Snapshot: a.Snapshot,
			Data: map[string]any{"artifact": rec.ID, "name": o.name, "kind": o.kind, "digest": o.digest, "size": o.size, "files": o.files, "new_bytes": o.newBytes}})
	}
}

func policyOf(a *Attempt) string {
	if a.Inputs != nil {
		return a.Inputs.Policy
	}
	return ""
}

// publishedOutput is an output stored by a worker (before the loop records it).
type publishedOutput struct {
	name, kind, digest, manifest, path string
	size, newBytes                     int64
	files                              int
	platform, image, builder           string
	bases                              []executor.BaseImage
	identity                           *executor.ImageIdentity
	provenance                         string // object holding the provenance attestation
	transferObject, transferDigest     string
	worker                             string
}

// ArtifactFilter selects artifacts.
type ArtifactFilter struct {
	Project string
	Check   string
	Limit   int
}

// Artifacts lists artifact records, newest first.
func (e *Engine) Artifacts(f ArtifactFilter) []ArtifactRecord {
	var out []ArtifactRecord
	e.do(func() {
		for _, a := range e.artifacts {
			if (f.Project == "" || a.ProjectID == f.Project) && (f.Check == "" || a.Check == f.Check) {
				out = append(out, *a)
			}
		}
	})
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return page(out, 0, f.Limit)
}

// ArtifactDetail is a record with its consumers and file list.
type ArtifactDetail struct {
	ArtifactRecord
	Present   bool     `json:"present"` // every object is in the store
	Entries   []string `json:"entries,omitempty"`
	More      int      `json:"more,omitempty"`
	Consumers []string `json:"consumers"` // requests whose checks consumed it
}

// Artifact returns one artifact with its consumers and (up to 200) paths.
func (e *Engine) Artifact(id string) (*ArtifactDetail, error) {
	var d *ArtifactDetail
	e.do(func() {
		a := e.artifacts[id]
		if a == nil {
			return
		}
		d = &ArtifactDetail{ArtifactRecord: *a, Consumers: []string{}}
		for _, r := range e.requests {
			for _, cs := range r.Checks {
				for _, c := range cs.Consumes {
					if c.Artifact == id && !slices.Contains(d.Consumers, r.ID) {
						d.Consumers = append(d.Consumers, r.ID)
					}
				}
			}
		}
	})
	if d == nil {
		return nil, ErrNotFound
	}
	sort.Strings(d.Consumers)
	if d.ManifestObject != "" {
		objs := e.o.Snapshots.Objects()
		if m, err := artifact.Load(objs, d.ManifestObject, d.Digest); err == nil {
			d.Present = true
			for i, en := range m.Entries {
				if en.Type == "file" && !objs.Has(en.Digest) {
					d.Present = false
				}
				if i < 200 {
					d.Entries = append(d.Entries, en.Path)
				} else {
					d.More++
				}
			}
		}
	} else {
		d.Present = true // images live in the Docker image store
	}
	return d, nil
}

// Export writes an artifact to dst, which must not exist (never
// overwrites). Directory artifacts become a directory, file artifacts a
// file; images are exported with the executor (docker save).
func (e *Engine) Export(ctx context.Context, id, dst string) error {
	d, err := e.Artifact(id)
	if err != nil {
		return err
	}
	if !strings.HasPrefix(dst, "/") {
		return fmt.Errorf("%w: the destination must be an absolute path", ErrInvalid)
	}
	if exists(dst) {
		return fmt.Errorf("%w: %s already exists (artifacts are never exported over existing files)", ErrInvalid, dst)
	}
	if d.Kind == evidence.ArtifactImage {
		s, ok := e.o.Executor.(interface {
			SaveImage(context.Context, string, string) error
		})
		if !ok {
			return fmt.Errorf("%w: this executor cannot export images", ErrInvalid)
		}
		return s.SaveImage(ctx, d.Digest, dst)
	}
	return artifact.Materialize(e.o.Snapshots.Objects(), kindOf(d.Kind), d.ManifestObject, d.Digest, dst)
}

// kindOf maps the oci kind (a file holding the layout tarball) to file.
func kindOf(k string) string {
	if k == evidence.ArtifactOCI {
		return evidence.ArtifactFile
	}
	return k
}

// ArtifactPruneItem is an artifact prune would remove (or removed).
type ArtifactPruneItem struct {
	ID     string `json:"id"`
	Check  string `json:"check"`
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	Size   int64  `json:"size"`
	Reason string `json:"reason"`
}

// PruneArtifacts removes artifact records whose producing evidence is no
// longer retained, then collects unreferenced object content. Artifacts
// that retained requests or stored results still reference are kept.
func (e *Engine) PruneArtifacts(dryRun bool) ([]ArtifactPruneItem, error) {
	items := []ArtifactPruneItem{}
	if err := e.do(func() {
		for _, a := range e.artifacts {
			if e.evidence[a.Evidence] == nil {
				items = append(items, ArtifactPruneItem{ID: a.ID, Check: a.Check, Name: a.Name, Kind: a.Kind, Size: a.Size, Reason: "its producing evidence is no longer retained"})
			}
		}
		if !dryRun {
			e.pruneArtifacts(false)
		}
	}); err != nil {
		return nil, err
	}
	if !dryRun {
		e.collectObjects()
	}
	return items, nil
}

// artifactStorage counts retained artifacts (loop).
func (e *Engine) artifactStorage() (n int, bytes int64) {
	for _, a := range e.artifacts {
		n++
		bytes += a.Size
	}
	return
}

// localRef names a built image in the local image store: its local ID
// (content addressed), else the tag, else the identity (older records,
// whose identity was the local ID).
func localRef(a *ArtifactRecord) string {
	switch {
	case a.ImageIdentity != nil && a.ImageIdentity.LocalID != "":
		return a.ImageIdentity.LocalID
	case a.ImageIdentity != nil && a.Image != "":
		return a.Image
	}
	return a.Digest
}
