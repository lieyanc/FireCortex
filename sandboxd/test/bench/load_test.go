package bench_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/lieyanc/FireCortex/sandboxd/test/bench"
)

func TestLoad300ConcurrentConversations(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	report, err := bench.Run(ctx, bench.Config{
		Conversations: 300,
		ShellRatio:    0.20,
		MaxSandboxes:  40,
		WarmPool:      8,
		MaxQueue:      300,
		Rounds:        2,
		IdleTTL:       30 * time.Second,
		QueueTimeout:  30 * time.Second,
		ThinkDelay:    10 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("bench.Run failed: %v", err)
	}

	t.Log("\n" + report.FormatText())

	if report.Conversations != 300 || report.ShellConversations != 60 || report.FSConversations != 240 {
		t.Fatalf("unexpected workload split: %+v", report)
	}
	if report.FailedOps != 0 {
		t.Fatalf("expected 0 failed ops under 300 concurrent conversations, got %d (samples: %v)",
			report.FailedOps, report.SampleErrors)
	}
	if report.ShellOps != 120 || report.FSOps != 480 || report.TotalOps != 600 {
		t.Fatalf("unexpected op counts: total=%d shell=%d fs=%d", report.TotalOps, report.ShellOps, report.FSOps)
	}
	if report.Scheduler.TotalExecs != 120 {
		t.Fatalf("expected 120 total execs, got %d", report.Scheduler.TotalExecs)
	}
	if report.Scheduler.WarmHits <= 0 {
		t.Fatalf("expected warm pool hits > 0, got %d", report.Scheduler.WarmHits)
	}
	if report.Scheduler.SessionReuses <= 0 {
		t.Fatalf("expected session reuses > 0 across 2 rounds, got %d", report.Scheduler.SessionReuses)
	}
	if report.Scheduler.LRUEvictions <= 0 {
		t.Fatalf("expected LRU evictions > 0 (60 shell sessions contending for 40 slots), got %d", report.Scheduler.LRUEvictions)
	}
	if report.Scheduler.Timeouts != 0 || report.Scheduler.OOMKills != 0 || report.Scheduler.QuotaRejections != 0 {
		t.Fatalf("unexpected anomaly counters: timeouts=%d oom=%d quota=%d",
			report.Scheduler.Timeouts, report.Scheduler.OOMKills, report.Scheduler.QuotaRejections)
	}
	if report.WaitQueueLatency.Count != 120 || report.ExecLatency.Count != 120 || report.FSLatency.Count != 480 {
		t.Fatalf("unexpected latency sample counts: wait=%d exec=%d fs=%d",
			report.WaitQueueLatency.Count, report.ExecLatency.Count, report.FSLatency.Count)
	}

	raw, err := report.FormatJSON()
	if err != nil {
		t.Fatalf("FormatJSON failed: %v", err)
	}
	var decoded bench.Report
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal bench JSON: %v", err)
	}
	if decoded.SucceededOps != report.SucceededOps || decoded.FailedOps != 0 {
		t.Fatalf("unexpected decoded JSON report: %+v", decoded)
	}
}
