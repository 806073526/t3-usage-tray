package usage

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestScanCacheUpdatedAndStaleFlag(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 16, 16, 50, 0, 0, time.Local)
	start := time.Date(2026, 12, 16, 0, 0, 0, 0, time.Local).UnixMilli()
	scanJSON := `{"files":{"C:\\x\\rollout-2026-12-16-a.jsonl":{"p":"codex","cs":{"model":"m","sessionId":"s"},"r":[[` + int64Str(start+int64(10*time.Minute/time.Millisecond)) + `,0,0,10,90,0,5,1,null,null,0,null]]}}}`
	scanPath := filepath.Join(dir, "usage-scan-cache-v18.json")
	if err := os.WriteFile(scanPath, []byte(scanJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	// Pin mtime in the past so the query sees a stale cache.
	past := now.Add(-10 * time.Minute)
	if err := os.Chtimes(scanPath, past, past); err != nil {
		t.Fatal(err)
	}
	store := NewStore(dir)
	dash, err := store.Query(FilterParams{Range: "today"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if dash.Health.ScanCacheUpdatedMs != past.UnixMilli() {
		t.Fatalf("cache updated ms = %d, want %d", dash.Health.ScanCacheUpdatedMs, past.UnixMilli())
	}
	if !dash.Health.ScanCacheStale {
		t.Fatalf("expected stale cache flag for 10-minute-old cache")
	}
	// Fresh mtime clears the stale flag.
	if err := os.Chtimes(scanPath, now, now); err != nil {
		t.Fatal(err)
	}
	dash2, err := store.Query(FilterParams{Range: "today"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if dash2.Health.ScanCacheStale {
		t.Fatalf("expected fresh cache not to be marked stale")
	}
	if dash2.Health.ScanCacheUpdatedMs != now.UnixMilli() {
		t.Fatalf("cache updated ms after touch = %d, want %d", dash2.Health.ScanCacheUpdatedMs, now.UnixMilli())
	}
}
