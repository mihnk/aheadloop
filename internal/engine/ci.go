package engine

import (
	"io"

	"github.com/mihnk/aheadloop/internal/config"
	"github.com/mihnk/aheadloop/internal/gitsource"
	"github.com/mihnk/aheadloop/internal/snapshot"
)

// verifySource recomputes the claimed commit's tree from the snapshot's
// stored content (docs/ci.md). Paths the snapshot rules
// exclude for every snapshot are not compared (checks never see them).
func (e *Engine) verifySource(c *gitsource.Claim, info snapshot.Info, cfg *config.Config) *gitsource.Source {
	matcher := snapshot.NewMatcher(cfg.Snapshot.Exclude)
	var allowed func(string) bool
	if cfg.CI != nil && len(cfg.CI.AllowExcluded) > 0 {
		allowed = snapshot.NewMatcherOnly(cfg.CI.AllowExcluded).Excluded
	}
	objects := e.o.Snapshots.Objects()
	return e.gitv.VerifyAllowing(c, info.Hash, info.Manifest, matcher.Excluded, allowed, func(d string) (io.ReadCloser, error) {
		rc, _, err := objects.Open(d)
		return rc, err
	})
}

// gateRequirement is whether a check is required (and must be fresh) in
// the session's gate: CI sessions use the policy's CI gate.
func gateRequirement(s *Session, cfg *config.Config, c config.Resolved) (required, fresh bool) {
	if s != nil && s.Kind == KindCI {
		return cfg.CIRequirement(c)
	}
	return c.Required, false
}
