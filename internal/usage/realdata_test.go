package usage

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRealDataModelFilterConsistency(t *testing.T) {
	dir := DefaultUserDataDir()
	if _, err := os.Stat(filepath.Join(dir, "usage-scan-cache-v18.json")); err != nil {
		t.Skip("real T3 userdata not available")
	}
	store := NewStore(dir)
	all, err := store.Query(FilterParams{Range: "7d", IncludeUnlinked: true, SortBy: "total"}, time.Now())
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	for _, m := range all.Models {
		filtered, err := store.Query(FilterParams{Range: "7d", IncludeUnlinked: true, Model: m.Model}, time.Now())
		if err != nil {
			t.Fatalf("filter %s: %v", m.Model, err)
		}
		if filtered.Summary.Total != m.Stats.Total {
			t.Errorf("model %s: filtered total %d != models total %d", m.Model, filtered.Summary.Total, m.Stats.Total)
		}
		if filtered.Summary.Output != m.Stats.Output || filtered.Summary.CachedInput != m.Stats.CachedInput {
			t.Errorf("model %s: dimension mismatch filtered=%+v model=%+v", m.Model, filtered.Summary, m.Stats)
		}
		for _, th := range filtered.Threads {
			if len(th.Models) != 1 || th.Models[0] != m.Model {
				t.Errorf("model %s: thread %s leaked models %v", m.Model, th.ThreadID, th.Models)
			}
		}
	}
	t.Logf("checked %d models, threads=%d subagents=%d", len(all.Models), all.LinkedCount, all.SubagentCount)
}

// TestRealDataSideChatTotalsPreserved verifies that folding side chats into
// their parent threads never changes the grand total: we rebuild the raw sum
// of every event in the window and compare it with the dashboard summary.
func TestRealDataSideChatTotalsPreserved(t *testing.T) {
	dir := DefaultUserDataDir()
	if _, err := os.Stat(filepath.Join(dir, "usage-scan-cache-v18.json")); err != nil {
		t.Skip("real T3 userdata not available")
	}
	store := NewStore(dir)
	now := time.Now()
	for _, r := range []string{"24h", "7d", "30d"} {
		dash, err := store.Query(FilterParams{Range: r, IncludeUnlinked: true}, now)
		if err != nil {
			t.Fatalf("%s query: %v", r, err)
		}
		since, until, _, _ := resolveTimeRange(FilterParams{Range: r}, now)
		var raw TokenStats
		for _, events := range store.snap.eventsByNative {
			for _, ev := range events {
				if ev.TimestampMs < since || (until > 0 && ev.TimestampMs > until) {
					continue
				}
				if ev.UncachedInput+ev.CachedInput+ev.CacheWrite+ev.Output == 0 {
					continue
				}
				raw.Add(ev.UncachedInput, ev.CachedInput, ev.CacheWrite, ev.Output, ev.Reasoning)
			}
		}
		if dash.Summary.Total != raw.Total {
			t.Errorf("%s: summary total %d != raw event total %d (side chats double counted or dropped)", r, dash.Summary.Total, raw.Total)
		}
		if dash.Summary.Output != raw.Output || dash.Summary.CachedInput != raw.CachedInput {
			t.Errorf("%s: dimension mismatch summary=%+v raw=%+v", r, dash.Summary, raw)
		}
	}
}

