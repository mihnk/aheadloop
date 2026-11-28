package engine

import (
	"strings"

	"github.com/mihnk/aheadloop/internal/metrics"
)

// engineMetrics are cumulative measurements for /metrics. Labels
// are closed sets only: outcomes, scope kinds and dimensions.
type engineMetrics struct {
	execSeconds  *metrics.Histogram // by outcome
	queueSeconds *metrics.Histogram // enqueue to start
	blocked      metrics.Counter    // agent blocked seconds by wait kind
	reused       metrics.Counter    // checks satisfied by result reuse
	rejected     metrics.Counter    // admission refusals by "<dimension>,<scope kind>"
}

func newEngineMetrics() *engineMetrics {
	return &engineMetrics{execSeconds: metrics.NewHistogram(metrics.DefaultBuckets), queueSeconds: metrics.NewHistogram(metrics.DefaultBuckets)}
}

// Measures is a point-in-time view of the engine for /metrics.
type Measures struct {
	ActiveSessions  int
	PendingRequests int // active verification requests
	Queued          int // attempts waiting to start
	QueuedQuota     int // ... held by a quota
	QueuedCapacity  int // ... waiting for compatible capacity
	Running         int
	Exec            *metrics.Histogram
	QueueLatency    *metrics.Histogram
	Blocked         *metrics.Counter
	Reused          *metrics.Counter
	Rejected        *metrics.Counter
}

// Measures returns the current measurements.
func (e *Engine) Measures() (Measures, error) {
	m := Measures{Exec: e.m.execSeconds, QueueLatency: e.m.queueSeconds, Blocked: &e.m.blocked, Reused: &e.m.reused, Rejected: &e.m.rejected}
	err := e.do(func() {
		for _, s := range e.sessions {
			if s.State == SessionActive {
				m.ActiveSessions++
			}
		}
		for _, r := range e.requests {
			if r.State == RequestActive {
				m.PendingRequests++
			}
		}
		m.Queued, m.Running = len(e.queue), e.running
		for _, a := range e.queue {
			switch {
			case strings.HasPrefix(a.Waiting, "quota"):
				m.QueuedQuota++
			case a.Waiting != "":
				m.QueuedCapacity++
			}
		}
	})
	return m, err
}

// scopeKind maps a scope ("team/backend") to its kind ("team").
func scopeKind(scope string) string {
	k, _, _ := strings.Cut(scope, "/")
	switch k {
	case "org", "team", "project", "developer":
		return k
	}
	return "other"
}
