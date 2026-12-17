package usage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestResolveCustomRange(t *testing.T) {
	now := time.Date(2026, 12, 15, 11, 30, 0, 0, time.Local)
	since := time.Date(2026, 12, 13, 0, 0, 0, 0, time.Local)
	until := time.Date(2026, 12, 14, 23, 59, 0, 0, time.Local)

	gotSince, gotUntil, label, err := resolveTimeRange(FilterParams{
		Range:   "custom",
		SinceMs: since.UnixMilli(),
		UntilMs: until.UnixMilli(),
	}, now)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if gotSince != since.UnixMilli() || gotUntil != until.UnixMilli() {
		t.Fatalf("unexpected window: %d ~ %d", gotSince, gotUntil)
	}
	if !strings.Contains(label, "自定义") {
		t.Fatalf("unexpected label: %q", label)
	}

	// UntilMs=0 means "up to now".
	_, openEnded, _, err := resolveTimeRange(FilterParams{Range: "custom", SinceMs: since.UnixMilli()}, now)
	if err != nil {
		t.Fatalf("open-ended resolve: %v", err)
	}
	if openEnded != now.UnixMilli() {
		t.Fatalf("expected open-ended until=now, got %d", openEnded)
	}

	if _, _, _, err := resolveTimeRange(FilterParams{Range: "custom"}, now); err == nil {
		t.Fatal("expected error when custom range has no start")
	}
	if _, _, _, err := resolveTimeRange(FilterParams{
		Range:   "custom",
		SinceMs: until.UnixMilli(),
		UntilMs: since.UnixMilli(),
	}, now); err == nil {
		t.Fatal("expected error when until precedes since")
	}
}

func TestResolveTimeRangePresetsUnchanged(t *testing.T) {
	now := time.Date(2026, 12, 15, 11, 30, 0, 0, time.Local)
	since, until, label, err := resolveTimeRange(FilterParams{Range: "7d"}, now)
	if err != nil {
		t.Fatalf("7d: %v", err)
	}
	if since != now.Add(-7*24*time.Hour).UnixMilli() || until != now.UnixMilli() || label != "近 7 天" {
		t.Fatalf("7d preset changed: %d %d %q", since, until, label)
	}
	if _, _, label, _ := resolveTimeRange(FilterParams{Range: "today"}, now); label != "今天" {
		t.Fatalf("today label changed: %q", label)
	}
}

func TestCustomRangeFiltersEvents(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 15, 11, 30, 0, 0, time.Local)
	inWindow := now.Add(-30 * time.Hour)
	outWindow := now.Add(-70 * time.Hour)
	doc := `{"files":{"C:\\a\\rollout-2026-12-14-aaaaaaaa-1111-2222-3333-4444-5555-6666.jsonl":{"p":"codex","cs":{"model":"m1","sessionId":"s1"},"r":[[` +
		itoa(inWindow.UnixMilli()) + `,0,0,100,900,0,10,5,null,null,0,null],[` +
		itoa(outWindow.UnixMilli()) + `,0,0,200,800,0,20,5,null,null,0,null]]}}}`
	if err := os.WriteFile(filepath.Join(dir, "usage-scan-cache-v18.json"), []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}

	store := NewStore(dir)
	since := now.Add(-48 * time.Hour)
	custom, err := store.Query(FilterParams{
		Range:           "custom",
		SinceMs:         since.UnixMilli(),
		UntilMs:         now.UnixMilli(),
		IncludeUnlinked: true,
	}, now)
	if err != nil {
		t.Fatalf("custom query: %v", err)
	}
	if custom.Summary.Total != 1010 || custom.Summary.Requests != 1 {
		t.Fatalf("custom window should keep only the in-window event, got %+v", custom.Summary)
	}

	all, err := store.Query(FilterParams{Range: "all", IncludeUnlinked: true}, now)
	if err != nil {
		t.Fatalf("all query: %v", err)
	}
	if all.Summary.Total != 2030 || all.Summary.Requests != 2 {
		t.Fatalf("all range should see both events, got %+v", all.Summary)
	}
}

