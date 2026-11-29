// Package evidence defines verification outcomes, input identity and
// evidence records.
package evidence

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"
)

// Outcome of one check execution.
type Outcome string

const (
	Passed      Outcome = "passed"
	Failed      Outcome = "failed"    // the check ran and reported failure
	TimedOut    Outcome = "timed_out" // exceeded its timeout (counts as failure)
	Errored     Outcome = "error"     // infrastructure error: no verdict
	Cancelled   Outcome = "cancelled" // stopped on request: no verdict
	Interrupted Outcome = "interrupted"
	Skipped     Outcome = "skipped" // a dependency did not pass: no verdict
	Superseded  Outcome = "superseded"
)

// IsVerdict reports whether the outcome says something about the code.
func (o Outcome) IsVerdict() bool { return o == Passed || o == Failed || o == TimedOut }

// IsFailure reports a negative verdict.
func (o Outcome) IsFailure() bool { return o == Failed || o == TimedOut }

// Environment identifies where a check ran.
type Environment struct {
	Executor string `json:"executor"` // "docker"
	ImageRef string `json:"image_ref"`
	ImageID  string `json:"image_id"` // content digest of the resolved image
	// the image platform (os/arch[/variant]), the execution runtime
	// (for Docker: server version and platform) and the executor's
	// execution profile version (isolation flags, mounts, limits). Each is
	// part of the verification identity; a change invalidates results.
	Platform string `json:"platform,omitempty"`
	Runtime  string `json:"runtime,omitempty"`
	Profile  string `json:"profile,omitempty"`
}

// IdentitySchema is the current verification identity schema. Identities
// of earlier schemas never equal a current identity, so their
// evidence never satisfies a current gate.
// v3: the resolved check may carry tmp_mb, complete_on_failure and verify.
const IdentitySchema = "aheadloop/identity/v3"

// Source input kinds.
const (
	SourceSnapshot = "snapshot" // the whole snapshot (conservative default)
	SourceDeclared = "declared" // only the check's declared inputs (materialised alone)
)

// Inputs are the components of a verification identity. Every field that
// can change what a check computes is here; anything else that can (state
// outside the snapshot, cache directory contents, clocks) is not
// identified, which is why reuse needs an explicit, validated opt-in.
// Nothing secret is stored: environment values enter only through the
// check digest.
type Inputs struct {
	Schema  string `json:"schema"`
	Project string `json:"project"`
	// Policy is the approved policy revision the check definition comes from.
	Policy      string `json:"policy"`
	Check       string `json:"check"`
	CheckDigest string `json:"check_digest"` // command, args, image ref, env, limits, network, user, caches, inputs, reuse
	// Source is snapshot or declared; SourceDigest the snapshot hash or the
	// digest of the declared inputs' manifest entries.
	Source       string `json:"source"`
	SourceDigest string `json:"source_digest"`
	SourceFiles  int    `json:"source_files"`
	// Upstream maps each ordering dependency (depends_on) to its identity.
	Upstream map[string]string `json:"upstream,omitempty"`
	// Artifacts maps each consumed artifact's mount path to its content
	// digest. A consumer depends on what its producer published, not
	// on the producer's identity: an identical artifact gives an identical
	// consumer identity. For image_from checks the image is in Environment.
	Artifacts   map[string]string `json:"artifacts,omitempty"`
	Environment Environment       `json:"environment"`
}

// Artifact kinds.
const (
	ArtifactFile      = "file"
	ArtifactDirectory = "directory"
	ArtifactImage     = "image" // in the local Docker image store; Digest is the image ID
	ArtifactOCI       = "oci"   // an OCI image layout tarball (a file artifact)
)

// OutputRef is an artifact an execution published. Digest is the
// content identity: the tree hash of a file or directory artifact, or the
// image ID of an image. It describes what was produced; it says nothing
// about whether the check passed (that is Outcome).
type OutputRef struct {
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	Digest   string `json:"digest"`
	Artifact string `json:"artifact"` // artifact record id
	Size     int64  `json:"size"`
	Files    int    `json:"files,omitempty"`
}

// Identity is the verification identity: a result applies only to an
// execution with exactly these inputs.
func (in Inputs) Identity() string {
	in.Schema = IdentitySchema
	b, _ := json.Marshal(in) // map keys are sorted by encoding/json
	h := sha256.New()
	h.Write([]byte(IdentitySchema))
	h.Write([]byte{0})
	h.Write(b)
	return hex.EncodeToString(h.Sum(nil))
}

// Changes lists which identity components differ between two input sets
// (for invalidation and cache-miss reasons). Nil inputs yield nil.
func Changes(old, cur *Inputs) []string {
	if old == nil || cur == nil {
		return nil
	}
	var out []string
	if old.Schema != cur.Schema {
		out = append(out, "identity schema")
	}
	if old.Policy != cur.Policy {
		out = append(out, "policy revision")
	}
	if old.CheckDigest != cur.CheckDigest {
		out = append(out, "check definition")
	}
	if old.Source != cur.Source || old.SourceDigest != cur.SourceDigest {
		out = append(out, "source inputs")
	}
	if old.Environment.ImageID != cur.Environment.ImageID {
		out = append(out, "container image")
	}
	if old.Environment.Platform != cur.Environment.Platform {
		out = append(out, "image platform")
	}
	if old.Environment.Executor != cur.Environment.Executor || old.Environment.Runtime != cur.Environment.Runtime || old.Environment.Profile != cur.Environment.Profile {
		out = append(out, "execution environment")
	}
	for k, v := range cur.Upstream {
		if old.Upstream[k] != v {
			out = append(out, "dependency "+k)
		}
	}
	for k := range old.Upstream {
		if _, ok := cur.Upstream[k]; !ok {
			out = append(out, "dependency "+k)
		}
	}
	for k, v := range cur.Artifacts {
		if old.Artifacts[k] != v {
			out = append(out, "artifact at "+k)
		}
	}
	for k := range old.Artifacts {
		if _, ok := cur.Artifacts[k]; !ok {
			out = append(out, "artifact at "+k)
		}
	}
	return out
}

// Evidence is an immutable record of one check execution.
type Evidence struct {
	ID           string      `json:"id"`
	Identity     string      `json:"identity"`
	ProjectID    string      `json:"project_id"`
	Check        string      `json:"check"`
	CheckDigest  string      `json:"check_digest"`
	ConfigDigest string      `json:"config_digest"`
	Snapshot     string      `json:"snapshot"`
	Environment  Environment `json:"environment"`
	AttemptID    string      `json:"attempt_id"`
	RequestIDs   []string    `json:"request_ids"`
	// Session is the session whose request originated the execution.
	// NonCacheable marks results that may satisfy only Request, the one
	// verification request whose own execution produced them. All
	// three are omitted when empty so records sealed earlier still verify.
	Session      string `json:"session,omitempty"`
	NonCacheable bool   `json:"non_cacheable,omitempty"`
	Request      string `json:"request,omitempty"`
	// Inputs are the identity components (absent on older records).
	// Reusable records that the check was eligible for completed-result
	// reuse when it ran; only such passed evidence can be reused.
	Inputs   *Inputs `json:"inputs,omitempty"`
	Reusable bool    `json:"reusable,omitempty"`
	// Outputs are the artifacts the execution published; only
	// passed executions publish.
	Outputs    []OutputRef `json:"outputs,omitempty"`
	Outcome    Outcome     `json:"outcome"`
	ExitCode   int         `json:"exit_code"`
	Reason     string      `json:"reason,omitempty"`
	StartedAt  time.Time   `json:"started_at"`
	FinishedAt time.Time   `json:"finished_at"`
	LogDigest  string      `json:"log_digest,omitempty"`
	LogBytes   int64       `json:"log_bytes"`
	// Distributed execution: the worker identity and the assignment
	// generation whose result the server accepted. Recorded provenance;
	// authentication of a worker does not prove its claims (trusted worker
	// model, docs/architecture/DISTRIBUTED_SECURITY.md).
	Worker       string `json:"worker,omitempty"`
	Assignment   string `json:"assignment,omitempty"`
	Generation   int    `json:"generation,omitempty"`
	RecordDigest string `json:"record_digest"`
}

// Seal computes RecordDigest over all other fields. It detects accidental
// corruption of stored records; it is not a signature and does not protect
// against a local user with write access to the state directory.
func (e *Evidence) Seal() {
	e.RecordDigest = e.digest()
}

// Intact reports whether RecordDigest matches the record.
func (e Evidence) Intact() bool { return e.RecordDigest != "" && e.RecordDigest == e.digest() }

func (e Evidence) digest() string {
	c := e
	c.RecordDigest = ""
	b, _ := json.Marshal(c)
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}
