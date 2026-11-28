package server

import (
	"io"
	"runtime"
	"sort"

	"github.com/mihnk/aheadloop/internal/metrics"
)

// writeMetrics renders /metrics. Labels are closed sets: outcomes,
// states, scope kinds, and configured names (workers, pools, teams), never
// session, request, attempt, artifact or agent identifiers.
func (s *Server) writeMetrics(out io.Writer) {
	w := metrics.NewWriter(out)
	w.Gauge("aheadloop_build_info", "Aheadloop version.", metrics.Labels{{"version", s.version}, {"role", "server"}}, 1)
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	w.Gauge("aheadloop_process_heap_bytes", "Go heap in use by the server process.", nil, float64(ms.HeapInuse))
	w.Gauge("aheadloop_process_memory_bytes", "Memory obtained from the OS by the server process (Go runtime).", nil, float64(ms.Sys))
	w.Gauge("aheadloop_process_goroutines", "Goroutines of the server process.", nil, float64(runtime.NumGoroutine()))
	if m, err := s.eng.Measures(); err == nil {
		w.Gauge("aheadloop_sessions_active", "Active verification sessions.", nil, float64(m.ActiveSessions))
		w.Gauge("aheadloop_requests_pending", "Active (not yet complete) verification requests.", nil, float64(m.PendingRequests))
		w.Gauge("aheadloop_checks_queued", "Executions waiting to start, by what holds them.", metrics.Labels{{"held_by", "none"}}, float64(m.Queued-m.QueuedQuota-m.QueuedCapacity))
		w.Gauge("aheadloop_checks_queued", "", metrics.Labels{{"held_by", "quota"}}, float64(m.QueuedQuota))
		w.Gauge("aheadloop_checks_queued", "", metrics.Labels{{"held_by", "capacity"}}, float64(m.QueuedCapacity))
		w.Gauge("aheadloop_executions_active", "Executions running now.", nil, float64(m.Running))
		w.Histogram("aheadloop_execution_duration_seconds", "Measured execution duration by outcome.", "outcome", m.Exec)
		w.Histogram("aheadloop_queue_wait_seconds", "Time from enqueue to start of an execution.", "", m.QueueLatency)
		w.Counter("aheadloop_agent_blocked_seconds_total", "Explicit agent wait time by wait kind.", "kind", m.Blocked)
		w.Counter("aheadloop_results_reused_total", "Checks satisfied by completed-result reuse (not executions).", "", m.Reused)
		w.Counter("aheadloop_admission_rejections_total", "Governance refusals by dimension and scope kind.", "reason", m.Rejected)
	}
	st := s.snaps.Objects().Stats()
	w.Gauge("aheadloop_cas_bytes", "Bytes stored in the content-addressed object store.", nil, float64(st.Bytes))
	w.Gauge("aheadloop_cas_objects", "Objects in the content-addressed object store.", nil, float64(st.Objects))
	w.Gauge("aheadloop_cas_reserved_bytes", "Bytes admitted but not yet stored (uploads in progress).", nil, float64(st.Reserved))
	w.Gauge("aheadloop_cas_limit_bytes", "Object store hard limit.", nil, float64(st.HardLimit))
	js := s.store.Stats()
	w.Histogram("aheadloop_wal_commit_seconds", "Journal batch write and fsync latency.", "", s.store.CommitLatency())
	w.CounterValue("aheadloop_wal_transactions_total", "Committed journal transactions.", nil, float64(js.Transactions))
	w.Gauge("aheadloop_wal_pending_bytes", "Committed journal bytes not yet checkpointed.", nil, float64(js.PendingBytes))
	w.CounterValue("aheadloop_wal_checkpoint_failures_total", "Failed journal checkpoints.", nil, float64(js.CheckpointFailures))
	w.Gauge("aheadloop_wal_checkpoint_failing", "Consecutive failed journal checkpoints (the journal fail-stops after a bound).", nil, float64(js.CheckpointFailing))
	failed := 0.0
	if s.store.Err() != nil {
		failed = 1
	}
	w.CounterValue("aheadloop_audit_write_failures_total", "Audit records that could not be committed (also logged and emitted as audit.failed).", nil, float64(s.org.auditFailures.Load()))
	w.Gauge("aheadloop_storage_failed", "1 if the state store refused further changes (the server fail-stops).", nil, failed)
	s.workerMetrics(w)
}

func (s *Server) workerMetrics(w *metrics.Writer) {
	workers := s.pool.Workers()
	states := map[string]int{}
	for _, wi := range workers {
		states[wi.State]++
		l := metrics.Labels{{"worker", wi.ID}}
		w.Gauge("aheadloop_worker_slots", "Configured execution slots of a worker.", l, float64(wi.Capabilities.Slots))
		w.Gauge("aheadloop_worker_reserved_slots", "Slots reserved by assignments.", l, float64(wi.UsedSlots))
		w.Gauge("aheadloop_worker_reserved_cpus", "Declared CPUs of running assignments.", l, wi.UsedCPUs)
		w.Gauge("aheadloop_worker_reserved_memory_bytes", "Declared memory of running assignments.", l, float64(int64(wi.UsedMemoryMB)<<20))
		k := wi.Capabilities.Kubernetes
		if k == nil {
			continue
		}
		for _, st := range kubeStates {
			w.Gauge("aheadloop_kubernetes_workloads", "Aheadloop Jobs by state, as read from the Kubernetes API.", metrics.Labels{{"worker", wi.ID}, {"state", st}}, float64(k.States[st]))
		}
		w.Gauge("aheadloop_kubernetes_withheld_slots", "Slots withheld because Kubernetes is not starting Jobs (backpressure).", l, float64(k.Withheld))
		w.CounterValue("aheadloop_kubernetes_jobs_created_total", "Jobs created.", l, float64(k.Created))
		w.CounterValue("aheadloop_kubernetes_api_errors_total", "Failed Kubernetes API requests.", l, float64(k.APIErrors))
	}
	keys := make([]string, 0, len(states))
	for k := range states {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		w.Gauge("aheadloop_workers", "Registered workers by state.", metrics.Labels{{"state", k}}, float64(states[k]))
	}
}

var kubeStates = []string{"pending", "unschedulable", "starting", "running", "collecting", "finished"}
