package scheduler

import (
	"fmt"
	"testing"
	"time"
)

func benchPick(b *testing.B, n int, kind Kind) {
	items := make([]Item, n)
	for i := range items {
		items[i] = Item{ID: int64(i), Seq: int64(i), Team: fmt.Sprint("t", i%8), Developer: fmt.Sprint("d", i%32), Blocked: i%5 == 0, WaitRemainingMs: int64(i % 7000), ExpectedMs: 1000}
	}
	u := NewUsage()
	cfg := Config{Kind: kind, Slack: 0.25, MaxQueueAge: time.Minute}
	now := time.Unix(0, 0)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		Pick(cfg, items, u, now)
	}
}

func BenchmarkPickAgentAware100(b *testing.B)  { benchPick(b, 100, AgentAware) }
func BenchmarkPickAgentAware1000(b *testing.B) { benchPick(b, 1000, AgentAware) }
func BenchmarkPickFIFO1000(b *testing.B)       { benchPick(b, 1000, FIFO) }
