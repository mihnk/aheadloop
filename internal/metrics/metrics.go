// Package metrics writes Prometheus text exposition format (version 0.0.4)
// with the standard library. It holds only what Aheadloop measures:
// fixed-bucket histograms and labelled counters with bounded label values.
// Label values are always from small closed sets (outcomes, states,
// reasons, configured team, pool and worker names); never session,
// request, attempt or artifact identifiers.
package metrics

import (
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Histogram is a fixed-bucket histogram (seconds).
type Histogram struct {
	mu      sync.Mutex
	bounds  []float64
	counts  []uint64 // per bucket (not cumulative); last is +Inf
	sum     float64
	count   uint64
	byLabel map[string]*Histogram
}

// DefaultBuckets covers 5 ms to 30 min.
var DefaultBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300, 600, 1800}

// NewHistogram creates a histogram with the given upper bounds.
func NewHistogram(bounds []float64) *Histogram {
	return &Histogram{bounds: bounds, counts: make([]uint64, len(bounds)+1)}
}

// Observe records a value.
func (h *Histogram) Observe(v float64) {
	if math.IsNaN(v) || v < 0 {
		return
	}
	h.mu.Lock()
	i := sort.SearchFloat64s(h.bounds, v)
	h.counts[i]++
	h.sum += v
	h.count++
	h.mu.Unlock()
}

// With returns the child histogram for one label value (created on first
// use). Callers pass only values from closed sets.
func (h *Histogram) With(label string) *Histogram {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.byLabel == nil {
		h.byLabel = map[string]*Histogram{}
	}
	c := h.byLabel[label]
	if c == nil {
		c = NewHistogram(h.bounds)
		h.byLabel[label] = c
	}
	return c
}

// Counter is a set of monotonically increasing values by label value.
type Counter struct {
	mu sync.Mutex
	v  map[string]float64
}

// Add increases the counter for a label value ("" for none).
func (c *Counter) Add(label string, d float64) {
	c.mu.Lock()
	if c.v == nil {
		c.v = map[string]float64{}
	}
	c.v[label] += d
	c.mu.Unlock()
}

// Snapshot returns the current values.
func (c *Counter) Snapshot() map[string]float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string]float64, len(c.v))
	for k, v := range c.v {
		out[k] = v
	}
	return out
}

// Writer emits metric families.
type Writer struct {
	w    io.Writer
	seen map[string]bool
}

// NewWriter writes to w.
func NewWriter(w io.Writer) *Writer { return &Writer{w: w, seen: map[string]bool{}} }

func (w *Writer) header(name, typ, help string) {
	if w.seen[name] {
		return
	}
	w.seen[name] = true
	fmt.Fprintf(w.w, "# HELP %s %s\n# TYPE %s %s\n", name, escHelp(help), name, typ)
}

// Labels is an ordered label set.
type Labels [][2]string

func (l Labels) String() string {
	if len(l) == 0 {
		return ""
	}
	parts := make([]string, len(l))
	for i, kv := range l {
		parts[i] = kv[0] + `="` + escLabel(kv[1]) + `"`
	}
	return "{" + strings.Join(parts, ",") + "}"
}

// Gauge writes one gauge sample.
func (w *Writer) Gauge(name, help string, l Labels, v float64) {
	w.header(name, "gauge", help)
	fmt.Fprintf(w.w, "%s%s %s\n", name, l, num(v))
}

// CounterValue writes one counter sample.
func (w *Writer) CounterValue(name, help string, l Labels, v float64) {
	w.header(name, "counter", help)
	fmt.Fprintf(w.w, "%s%s %s\n", name, l, num(v))
}

// Counter writes every label value of a counter (label key k).
func (w *Writer) Counter(name, help, k string, c *Counter) {
	w.header(name, "counter", help)
	snap := c.Snapshot()
	keys := make([]string, 0, len(snap))
	for x := range snap {
		keys = append(keys, x)
	}
	sort.Strings(keys)
	for _, x := range keys {
		var l Labels
		if x != "" {
			l = Labels{{k, x}}
		}
		fmt.Fprintf(w.w, "%s%s %s\n", name, l, num(snap[x]))
	}
}

// Histogram writes a histogram; with label key k, its children instead.
func (w *Writer) Histogram(name, help, k string, h *Histogram) {
	w.header(name, "histogram", help)
	h.mu.Lock()
	children := map[string]*Histogram{}
	for x, c := range h.byLabel {
		children[x] = c
	}
	h.mu.Unlock()
	if k == "" || len(children) == 0 {
		w.hist(name, nil, h)
		return
	}
	keys := make([]string, 0, len(children))
	for x := range children {
		keys = append(keys, x)
	}
	sort.Strings(keys)
	for _, x := range keys {
		w.hist(name, Labels{{k, x}}, children[x])
	}
}

func (w *Writer) hist(name string, l Labels, h *Histogram) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var cum uint64
	for i, b := range h.bounds {
		cum += h.counts[i]
		fmt.Fprintf(w.w, "%s_bucket%s %d\n", name, append(append(Labels{}, l...), [2]string{"le", num(b)}), cum)
	}
	cum += h.counts[len(h.bounds)]
	fmt.Fprintf(w.w, "%s_bucket%s %d\n", name, append(append(Labels{}, l...), [2]string{"le", "+Inf"}), cum)
	fmt.Fprintf(w.w, "%s_sum%s %s\n", name, l, num(h.sum))
	fmt.Fprintf(w.w, "%s_count%s %d\n", name, l, h.count)
}

func num(v float64) string {
	switch {
	case math.IsInf(v, 1):
		return "+Inf"
	case math.IsInf(v, -1):
		return "-Inf"
	case math.IsNaN(v):
		return "NaN"
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}

func escLabel(s string) string {
	return strings.NewReplacer(`\`, `\\`, "\n", `\n`, `"`, `\"`).Replace(s)
}

func escHelp(s string) string {
	return strings.NewReplacer(`\`, `\\`, "\n", `\n`).Replace(s)
}
