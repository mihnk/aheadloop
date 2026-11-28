package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/mihnk/aheadloop/internal/api"
	"github.com/mihnk/aheadloop/internal/engine"
	"github.com/mihnk/aheadloop/internal/evidence"
	"github.com/mihnk/aheadloop/internal/gate"
	"github.com/mihnk/aheadloop/internal/gitsource"
)

// exitProvenance: the CI snapshot is not exactly the checked-out commit.
const exitProvenance = 10

// CIReportSchema versions the machine-readable CI report.
const CIReportSchema = "aheadloop.ci/v1"

// ciReport is the machine-readable result of `aheadloop ci verify`.
type ciReport struct {
	Schema   string             `json:"schema"`
	Status   string             `json:"status"` // passed failed incomplete timeout cancelled rejected unauthorized error
	ExitCode int                `json:"exit_code"`
	Message  string             `json:"message,omitempty"`
	Project  string             `json:"project,omitempty"`
	Mode     string             `json:"mode"` // standalone | remote (the server address is not reported)
	Session  string             `json:"session,omitempty"`
	Request  string             `json:"request,omitempty"`
	Policy   string             `json:"policy_revision,omitempty"`
	Commit   string             `json:"commit,omitempty"`
	Source   *gitsource.Source  `json:"source,omitempty"`
	CI       *gitsource.Context `json:"ci,omitempty"`
	Gate     *ciGate            `json:"gate,omitempty"`
	Checks   []ciCheck          `json:"checks,omitempty"`
	Counts   ciCounts           `json:"counts"`
	Timing   ciTiming           `json:"timing"`
	Sync     *ciSync            `json:"sync,omitempty"`
}

type ciGate struct {
	State    string         `json:"state"`
	Problems []string       `json:"problems,omitempty"`
	Verdicts []gate.Verdict `json:"verdicts"`
}

type ciCheck struct {
	Check       string                `json:"check"`
	Required    bool                  `json:"required"`
	Fresh       bool                  `json:"fresh,omitempty"`
	Status      string                `json:"status"`
	Disposition string                `json:"disposition,omitempty"` // executed | shared | reused
	Attempt     string                `json:"attempt,omitempty"`
	Origin      *engine.Origin        `json:"origin,omitempty"` // reused: the execution that produced the result
	Cache       string                `json:"cache,omitempty"`
	DurationMs  int64                 `json:"duration_ms,omitempty"`
	Reason      string                `json:"reason,omitempty"`
	Worker      string                `json:"worker,omitempty"`
	Outputs     []evidence.OutputRef  `json:"outputs,omitempty"`
	Environment *evidence.Environment `json:"environment,omitempty"`
}

type ciCounts struct {
	Checks   int `json:"checks"`
	Required int `json:"required"`
	Fresh    int `json:"fresh"`
	Executed int `json:"executed"`
	Shared   int `json:"shared"`
	Reused   int `json:"reused"`
	Failed   int `json:"failed"`
}

type ciTiming struct {
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
	TotalMs    int64     `json:"total_ms"`
	CaptureMs  int64     `json:"capture_ms"` // Git claim
	SubmitMs   int64     `json:"submit_ms"`  // snapshot synchronization and admission
	WaitMs     int64     `json:"wait_ms"`
	GateMs     int64     `json:"gate_ms"`
}

type ciSync struct {
	Files         int     `json:"files"`
	Bytes         int64   `json:"bytes"`
	Missing       int     `json:"missing_objects"`
	UploadedBytes int64   `json:"uploaded_bytes"`
	HashMs        float64 `json:"hash_ms"`
	TransferMs    float64 `json:"transfer_ms"`
}

func (c *cli) cmdCI(args []string) error {
	if len(args) == 0 || args[0] != "verify" {
		return fail(exitUsage, "usage: aheadloop ci verify [flags] (see: aheadloop ci verify -h)")
	}
	fs := newFlags("ci verify")
	dir := fs.String("dir", ".", "the Git checkout to verify (its aheadloop.json names the project)")
	timeout := fs.Duration("timeout", time.Hour, "give up (and cancel the request) after this long")
	report := fs.String("report", "", "also write the JSON report to this file")
	summary := fs.String("summary", "", "write a Markdown summary to this file (default: $GITHUB_STEP_SUMMARY when set)")
	runKey := fs.String("run-key", "", "identifies this CI job attempt; a retried step with the same key resumes the same request (default: from the CI environment)")
	repo := fs.String("repository", "", "repository label (default: from the CI environment)")
	runID := fs.String("run-id", "", "CI run label (default: from the CI environment)")
	pr := fs.String("pull-request", "", "pull request label (default: from the CI environment)")
	headSHA := fs.String("head-sha", "", "pull request head commit (default: from the CI environment)")
	project := fs.String("project", os.Getenv("AHEADLOOP_PROJECT"), "the project this job verifies (default: $AHEADLOOP_PROJECT); a checkout whose aheadloop.json names another project is refused. Set it in the CI configuration, not from the checkout")
	if err := parse(fs, args[1:]); err != nil {
		return err
	}
	if *summary == "" {
		*summary = os.Getenv("GITHUB_STEP_SUMMARY")
	}
	rep := &ciReport{Schema: CIReportSchema, Mode: "standalone"}
	if c.remote != nil {
		rep.Mode = "remote"
	}
	rep.Timing.StartedAt = time.Now().UTC()
	err := c.ciVerify(rep, *dir, *project, *timeout, *runKey, func(x *gitsource.Context) *gitsource.Context {
		if *repo != "" || *runID != "" || *pr != "" || *headSHA != "" {
			if x == nil {
				x = &gitsource.Context{Provider: "generic"}
			}
			for _, o := range []struct{ dst, v *string }{{&x.Repository, repo}, {&x.RunID, runID}, {&x.PullRequest, pr}, {&x.HeadSHA, headSHA}} {
				if *o.v != "" {
					*o.dst = *o.v
				}
			}
		}
		return gitsource.SanitizeContext(x)
	})
	rep.Timing.FinishedAt = time.Now().UTC()
	rep.Timing.TotalMs = rep.Timing.FinishedAt.Sub(rep.Timing.StartedAt).Milliseconds()
	if err != nil {
		rep.Status, rep.ExitCode = ciClassify(err)
		if rep.Message == "" {
			rep.Message = err.Error()
		}
	}
	if *report != "" {
		if werr := writeJSONFile(*report, rep); werr != nil {
			fmt.Fprintln(c.errOut, "aheadloop: report:", werr)
		}
	}
	if *summary != "" {
		if werr := appendFile(*summary, ciMarkdown(rep)); werr != nil {
			fmt.Fprintln(c.errOut, "aheadloop: summary:", werr)
		}
	}
	if c.json {
		enc := json.NewEncoder(c.out)
		enc.SetIndent("", "  ")
		enc.Encode(rep)
	} else {
		c.ciHuman(rep)
	}
	if rep.ExitCode != 0 {
		return &exitErr{rep.ExitCode, ""} // already reported
	}
	return nil
}

// ciVerify fills rep; an error leaves the classification to ciClassify,
// every other outcome sets Status and ExitCode itself.
func (c *cli) ciVerify(rep *ciReport, dir, project string, timeout time.Duration, runKey string, ctxOf func(*gitsource.Context) *gitsource.Context) error {
	root, err := projectRoot(dir)
	if err != nil {
		return err
	}
	sigCtx, stopSig := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSig()
	ctx, cancel := context.WithTimeout(sigCtx, timeout)
	defer cancel()

	t0 := time.Now()
	claim, err := gitsource.Capture(ctx, root)
	if err != nil {
		if ctx.Err() != nil {
			return c.interrupted(rep, sigCtx, ctx, err, "")
		}
		return &exitErr{exitProvenance, err.Error()}
	}
	claim.Context = ctxOf(gitsource.DetectContext(os.Getenv))
	rep.Commit, rep.CI = claim.Commit, claim.Context
	rep.Timing.CaptureMs = time.Since(t0).Milliseconds()
	if runKey == "" {
		runKey = gitsource.RunKey(claim.Context)
	}
	sessKey, reqKey := "", ""
	if runKey != "" {
		sum := sha256.Sum256([]byte(runKey))
		sessKey = "ci-" + hex.EncodeToString(sum[:16])
		sum = sha256.Sum256([]byte(runKey + "\x00" + claim.Commit))
		reqKey = "ci-" + hex.EncodeToString(sum[:20])
	}

	// Session: one per CI job attempt.
	var s engine.Session
	if err := c.client.Do(ctx, "POST", "/v1/sessions", engine.StartSessionInput{Workspace: root, Agent: "ci", Kind: engine.KindCI,
		CIKey: sessKey, CI: claim.Context, Developer: "ci", Project: project}, &s); err != nil {
		return c.interrupted(rep, sigCtx, ctx, err, "")
	}
	rep.Session, rep.Project = s.ID, s.ProjectID
	ended := false
	end := func(cancelPending bool) {
		if ended {
			return
		}
		ended = true
		ectx, ecancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer ecancel()
		var out engine.Session
		c.client.Do(ectx, "POST", "/v1/sessions/"+s.ID+"/end", api.SessionEnd{CancelPending: cancelPending}, &out)
	}
	defer end(true)

	t1 := time.Now()
	var req engine.Request
	if err := c.client.Do(ctx, "POST", "/v1/requests", engine.SubmitInput{Session: s.ID, Source: claim, IdempotencyKey: reqKey, Trigger: "ci"}, &req); err != nil {
		return c.interrupted(rep, sigCtx, ctx, err, "")
	}
	rep.Timing.SubmitMs = time.Since(t1).Milliseconds()
	rep.Request, rep.Policy, rep.Source = req.ID, req.PolicyRevision, req.Source
	if c.remote != nil {
		st := c.remote.LastSync()
		rep.Sync = &ciSync{Files: st.Files, Bytes: st.Bytes, Missing: st.Missing, UploadedBytes: st.UploadedBytes, HashMs: st.HashMs, TransferMs: st.TransferMs}
	}
	if !c.json {
		fmt.Fprintf(c.errOut, "ci: request %s for commit %s (%s), policy %s, %d checks\n", req.ID, short(claim.Commit), req.Source.Summary(), req.PolicyRevision, len(req.Checks))
	}

	// Wait for every required check (a lost connection is retried: the
	// wait is a read).
	t2 := time.Now()
	var res engine.WaitResult
	for attempt := 0; ; {
		left := time.Until(deadlineOf(ctx))
		res = engine.WaitResult{}
		err = c.client.Do(ctx, "POST", "/v1/requests/"+req.ID+"/wait", api.WaitBody{TimeoutSeconds: max(1, int(left.Seconds())), Kind: engine.WaitDeclared}, &res)
		if err == nil && res.Released == "timeout" && ctx.Err() == nil {
			continue // the server's wait ended (whole seconds) before ours
		}
		if err == nil || ctx.Err() != nil || !errors.Is(err, api.ErrUnavailable) || attempt == 5 {
			break
		}
		attempt++
		select {
		case <-time.After(time.Duration(attempt+1) * 2 * time.Second):
		case <-ctx.Done():
		}
	}
	rep.Timing.WaitMs = time.Since(t2).Milliseconds()
	if err != nil || ctx.Err() != nil {
		return c.interrupted(rep, sigCtx, ctx, err, req.ID)
	}
	c.fillChecks(rep, res.Request)

	// The gate decides, never the wait: it recomputes every identity and
	// checks that each result applies to this request under the CI policy.
	t3 := time.Now()
	var g engine.GateResult
	if err := c.client.Do(ctx, "POST", "/v1/gate", api.GateBody{Session: s.ID, Request: req.ID}, &g); err != nil {
		return c.interrupted(rep, sigCtx, ctx, err, req.ID)
	}
	rep.Timing.GateMs = time.Since(t3).Milliseconds()
	rep.Gate = &ciGate{State: string(g.State), Problems: g.Problems, Verdicts: g.Verdicts}
	// The gate is decided: executions still running for this job (optional
	// checks, or the rest after a failure) are cancelled with the session.
	end(true)
	switch {
	case g.State == gate.Passed:
		rep.Status, rep.ExitCode = "passed", exitOK
	case g.State == gate.Failed:
		rep.Status, rep.ExitCode = "failed", exitFailed
	case res.Request.State == engine.RequestCancelled || res.Request.State == engine.RequestSuperseded || res.Request.State == engine.RequestInterrupted:
		rep.Status, rep.ExitCode, rep.Message = "cancelled", exitEnded, "the request ended "+res.Request.State
	default:
		rep.Status, rep.ExitCode = "incomplete", exitIncomplete
		rep.Message = "the gate is " + string(g.State) + ": no complete evidence applies to this request"
	}
	return nil
}

// interrupted cancels the request after a timeout or a CI cancellation,
// and classifies the outcome.
func (c *cli) interrupted(rep *ciReport, sigCtx, ctx context.Context, err error, reqID string) error {
	cancelled, timedOut := sigCtx.Err() != nil, ctx.Err() != nil && sigCtx.Err() == nil
	if !cancelled && !timedOut {
		return err
	}
	if reqID != "" {
		cctx, ccancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer ccancel()
		var r engine.Request
		if cerr := c.client.Do(cctx, "POST", "/v1/requests/"+reqID+"/cancel", nil, &r); cerr != nil {
			fmt.Fprintln(c.errOut, "aheadloop: cancelling the request failed:", cerr)
		}
	}
	if cancelled {
		rep.Status, rep.ExitCode, rep.Message = "cancelled", exitEnded, "the CI job was cancelled; the request was cancelled"
	} else {
		rep.Status, rep.ExitCode, rep.Message = "timeout", exitIncomplete, "timed out; the request was cancelled"
	}
	return nil
}

func deadlineOf(ctx context.Context) time.Time {
	d, ok := ctx.Deadline()
	if !ok {
		return time.Now().Add(time.Hour)
	}
	return d
}

func (c *cli) fillChecks(rep *ciReport, r *engine.Request) {
	if r == nil {
		return
	}
	rep.Checks = nil
	rep.Counts = ciCounts{}
	for _, cs := range r.Checks {
		x := ciCheck{Check: cs.Check, Required: cs.Required, Fresh: cs.Fresh, Status: cs.Status, Disposition: cs.Disposition,
			Attempt: cs.AttemptID, DurationMs: cs.DurationMs, Reason: cs.Reason, Worker: cs.Worker, Outputs: cs.Outputs}
		if cs.Inputs != nil {
			env := cs.Inputs.Environment
			x.Environment = &env
		}
		if cs.Cache != nil {
			x.Cache = cs.Cache.Status
			if cs.Disposition == engine.DispReused {
				x.Origin = cs.Cache.Origin
			}
		}
		rep.Checks = append(rep.Checks, x)
		rep.Counts.Checks++
		if cs.Required {
			rep.Counts.Required++
		}
		if cs.Fresh {
			rep.Counts.Fresh++
		}
		switch cs.Disposition {
		case engine.DispExecuted:
			rep.Counts.Executed++
		case engine.DispShared:
			rep.Counts.Shared++
		case engine.DispReused:
			rep.Counts.Reused++
		}
		if evidence.Outcome(cs.Status).IsFailure() {
			rep.Counts.Failed++
		}
	}
}

// ciClassify maps an error to the report status and exit code. Nothing
// here can produce success.
func ciClassify(err error) (string, int) {
	var ee *exitErr
	var ae *api.Error
	switch {
	case errors.As(err, &ee):
		if ee.code == exitProvenance {
			return "rejected", exitProvenance
		}
		return "error", max(ee.code, 1)
	case errors.Is(err, api.ErrUnavailable), errors.Is(err, api.ErrSocketDenied):
		return "error", exitUnavailable
	}
	if code, ok := remoteExit(err); ok {
		if code == exitAuth {
			return "unauthorized", exitAuth
		}
		return "rejected", code
	}
	if errors.As(err, &ae) {
		switch ae.Code {
		case api.CodeProvenance:
			return "rejected", exitProvenance
		case api.CodePolicy:
			return "rejected", exitPolicy
		case api.CodeQueueFull, api.CodeLimit, api.CodeSessionEnded, api.CodeStopping:
			return "rejected", exitRejected
		case api.CodeInvalid, api.CodeNotFound:
			return "error", exitUsage
		}
	}
	return "error", exitInternal
}

func (c *cli) ciHuman(r *ciReport) {
	fmt.Fprintf(c.out, "aheadloop ci: %s (exit %d)\n", strings.ToUpper(r.Status), r.ExitCode)
	if r.Message != "" {
		fmt.Fprintln(c.out, r.Message)
	}
	if r.Source != nil {
		fmt.Fprintf(c.out, "source   %s\n", r.Source.Summary())
	}
	if r.Request != "" {
		fmt.Fprintf(c.out, "request  %s  session %s  project %s  policy %s\n", r.Request, r.Session, r.Project, r.Policy)
	}
	for _, x := range r.Checks {
		how := x.Disposition
		if x.Origin != nil {
			how += " from " + short(x.Origin.Attempt)
		}
		flags := ""
		if x.Required {
			flags += " required"
		}
		if x.Fresh {
			flags += " fresh"
		}
		fmt.Fprintf(c.out, "  %-16s %-10s %-26s%s\n", x.Check, x.Status, how, flags)
	}
	if r.Gate != nil {
		fmt.Fprintf(c.out, "gate     %s\n", r.Gate.State)
		for _, v := range r.Gate.Verdicts {
			if v.Status != "passed" {
				fmt.Fprintf(c.out, "  %s: %s %s\n", v.Check, v.Status, v.Reason)
			}
		}
		for _, p := range r.Gate.Problems {
			fmt.Fprintln(c.out, "  problem: "+p)
		}
	}
	fmt.Fprintf(c.out, "checks %d: executed %d, shared %d, reused %d, failed %d; %s\n", r.Counts.Checks, r.Counts.Executed, r.Counts.Shared,
		r.Counts.Reused, r.Counts.Failed, (time.Duration(r.Timing.TotalMs) * time.Millisecond).Round(10*time.Millisecond))
}

// ciMarkdown is the job summary. Every value comes from the report; labels
// from the CI environment are escaped.
func ciMarkdown(r *ciReport) string {
	esc := mdEscape
	var b strings.Builder
	fmt.Fprintf(&b, "### Aheadloop verification: %s\n\n", strings.ToUpper(r.Status))
	if r.Message != "" {
		fmt.Fprintf(&b, "%s\n\n", esc(r.Message))
	}
	if r.Commit != "" {
		src := "not verified"
		if r.Source != nil {
			src = esc(r.Source.Summary())
		}
		fmt.Fprintf(&b, "- Commit `%s`: %s\n", short(r.Commit), src)
	}
	if r.Request != "" {
		fmt.Fprintf(&b, "- Project `%s`, request `%s`, policy `%s`\n", esc(r.Project), r.Request, r.Policy)
	}
	fmt.Fprintf(&b, "- Checks: %d executed, %d shared, %d reused, %d failed (%d required, %d fresh)\n\n",
		r.Counts.Executed, r.Counts.Shared, r.Counts.Reused, r.Counts.Failed, r.Counts.Required, r.Counts.Fresh)
	if len(r.Checks) > 0 {
		b.WriteString("| Check | Status | Source | Duration | Note |\n|---|---|---|---|---|\n")
		for _, x := range r.Checks {
			how := x.Disposition
			if x.Origin != nil {
				how = "reused (execution " + short(x.Origin.Attempt) + ")"
			}
			if x.Fresh {
				how += ", fresh required"
			}
			dur := ""
			if x.DurationMs > 0 {
				dur = (time.Duration(x.DurationMs) * time.Millisecond).Round(10 * time.Millisecond).String()
			}
			note := ""
			if !x.Required {
				note = "optional"
			}
			if evidence.Outcome(x.Status).IsFailure() && x.Reason != "" {
				note = strings.TrimSpace(note + " " + esc(x.Reason))
			}
			fmt.Fprintf(&b, "| %s | %s | %s | %s | %s |\n", esc(x.Check), x.Status, how, dur, note)
		}
		b.WriteString("\n")
	}
	if r.Gate != nil {
		fmt.Fprintf(&b, "Gate: **%s**\n", r.Gate.State)
		for _, v := range r.Gate.Verdicts {
			if v.Status != "passed" {
				fmt.Fprintf(&b, "- %s: %s (%s)\n", esc(v.Check), v.Status, esc(v.Reason))
			}
		}
	}
	return b.String()
}

func writeJSONFile(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

func appendFile(path, s string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = io.WriteString(f, s)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// mdEscape makes untrusted text (paths, labels, reasons) inert in Markdown:
// control characters become spaces, HTML brackets become entities and every
// other CommonMark punctuation character is backslash-escaped, so no
// heading, link, image, emphasis or table cell can be formed.
func mdEscape(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r < 0x20 || r == 0x7f || r == '\u2028' || r == '\u2029':
			b.WriteByte(' ')
		case r == '<':
			b.WriteString("&lt;")
		case r == '>':
			b.WriteString("&gt;")
		case r == '&':
			b.WriteString("&amp;")
		case strings.ContainsRune("\\`*_{}[]()#+-.!|~:\"'=", r):
			b.WriteByte('\\')
			b.WriteRune(r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
