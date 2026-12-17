package usage

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func liveRolloutLineMeta(sessionID string) string {
	return `{"type":"session_meta","payload":{"id":"` + sessionID + `","session_id":"` + sessionID + `","model_provider":"magpie"}}`
}

func liveRolloutLineReq(ts int64, cum rolloutTokenUsage, model string) string {
	return fmt.Sprintf(`{"type":"turn_context","payload":{"model":%q}}`+"\n"+`{"type":"event_msg","timestamp":%q,"payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":%d,"cached_input_tokens":%d,"cache_write_input_tokens":%d,"output_tokens":%d,"reasoning_output_tokens":%d,"total_tokens":%d}}}}`,
		model, time.UnixMilli(ts).UTC().Format("2006-01-02T15:04:05.000Z"),
		cum.InputTokens, cum.CachedInputTokens, cum.CacheWriteInputTokens, cum.OutputTokens, cum.ReasoningOutputTokens, cum.TotalTokens)
}

func writeLiveTestRollout(t *testing.T, dir, sessionID string, lines []string) string {
	t.Helper()
	name := "rollout-2026-12-16T10-00-00-" + sessionID + ".jsonl"
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func appendLiveTestLines(t *testing.T, path string, lines []string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(strings.Join(lines, "\n") + "\n"); err != nil {
		t.Fatal(err)
	}
}

func seedLiveSchema(t *testing.T, dataDir, nativeID string) {
	t.Helper()
	db := openTestDB(t, filepath.Join(dataDir, "statev2.sqlite"))
	execAll(t, db, sideChatTestSchema)
	execAll(t, db, `
INSERT INTO projection_projects VALUES ('p1', 'selfWork', 'E:\selfWork');
INSERT INTO orchestration_v2_projection_threads VALUES
  ('parent-1', 'p1', '实时会话', 'magpie-codex', 'magpie-codex', '2026-12-15T10:00:00Z', '2026-12-15T12:00:00Z', NULL, '{}');
INSERT INTO orchestration_v2_projection_provider_threads VALUES
  ('pt-1', 'parent-1', 'magpie-codex', '{"nativeThreadRef":{"nativeId":"`+nativeID+`"}}');
`)
	db.Close()
}

func TestLiveRolloutReplacesStaleScanAndIncrements(t *testing.T) {
	dataDir := t.TempDir()
	liveDir := t.TempDir()
	archDir := t.TempDir()
	sess := "11111111-2222-3333-4444-555555555555"
	seedLiveSchema(t, dataDir, sess)

	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.Local)
	t1 := now.Add(-3 * time.Hour).UnixMilli()
	t2 := now.Add(-2 * time.Hour).UnixMilli()
	t3 := now.Add(-1 * time.Hour).UnixMilli()

	// Scan cache only saw the first request (100 tokens).
	scan := `{"files":{"C:\\x\\` + sess + `.jsonl":{"p":"codex","cs":{"model":"m1","sessionId":"` + sess + `"},"r":[[` + itoa(t1) + `,0,0,100,0,0,0,0,null,null,0,null]]}}}`
	writeFileT(t, filepath.Join(dataDir, "usage-scan-cache-v18.json"), scan)

	cum1 := rolloutTokenUsage{InputTokens: 100, TotalTokens: 100}
	// input_tokens is cumulative total input (cached included).  The 2nd
	// request adds 80 uncached + 100 cached input and 10 output = 190 tokens.
	cum2 := rolloutTokenUsage{InputTokens: 280, CachedInputTokens: 100, OutputTokens: 10, TotalTokens: 290}
	path := writeLiveTestRollout(t, liveDir, sess, []string{
		liveRolloutLineMeta(sess),
		liveRolloutLineReq(t1, cum1, "m1"),
		liveRolloutLineReq(t2, cum2, "m1"),
	})
	_ = path

	store := NewStoreWithPaths(Paths{UserDataDir: dataDir, CodexSessions: liveDir, CodexArchived: archDir})
	d, err := store.Query(FilterParams{Range: "today", IncludeUnlinked: true}, now)
	if err != nil {
		t.Fatal(err)
	}
	if d.Summary.Total != 290 {
		t.Fatalf("live total = %d, want 290 (scan 100 replaced by live 100+190)", d.Summary.Total)
	}
	if d.Health.LiveUsedFiles == 0 {
		t.Fatalf("expected live used files > 0")
	}

	// Append a third request; a non-forced refresh must read only the tail and
	// produce 290+130=420 without double counting earlier events.
	cum3 := rolloutTokenUsage{InputTokens: 400, CachedInputTokens: 100, OutputTokens: 20, TotalTokens: 420}
	appendLiveTestLines(t, path, []string{
		liveRolloutLineReq(t3, cum3, "m1"),
	})
	if err := store.Refresh(false); err != nil {
		t.Fatal(err)
	}
	d2, err := store.Query(FilterParams{Range: "today", IncludeUnlinked: true}, now)
	if err != nil {
		t.Fatal(err)
	}
	if d2.Summary.Total != 420 {
		t.Fatalf("after tail append total = %d, want 420", d2.Summary.Total)
	}
}

func TestLiveRolloutAllowsIncompleteScanRows(t *testing.T) {
	dataDir := t.TempDir()
	liveDir := t.TempDir()
	archDir := t.TempDir()
	sess := "22222222-3333-4444-5555-666666666666"
	seedLiveSchema(t, dataDir, sess)
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.Local)
	t1 := now.Add(-4 * time.Hour).UnixMilli()
	t2 := now.Add(-3 * time.Hour).UnixMilli()
	t3 := now.Add(-2 * time.Hour).UnixMilli()
	t4 := now.Add(-1 * time.Hour).UnixMilli()

	// Scan stream is missing the second live request entirely.
	scan := `{"files":{"C:\\x\\` + sess + `.jsonl":{"p":"codex","cs":{"model":"m1","sessionId":"` + sess + `"},"r":[[` + itoa(t1) + `,0,0,100,0,0,0,0,null,null,0,null],[` + itoa(t3) + `,0,0,30,0,0,0,0,null,null,0,null],[` + itoa(t4) + `,0,0,40,0,0,0,0,null,null,0,null]]}}}`
	writeFileT(t, filepath.Join(dataDir, "usage-scan-cache-v18.json"), scan)
	writeLiveTestRollout(t, liveDir, sess, []string{
		liveRolloutLineMeta(sess),
		liveRolloutLineReq(t1, rolloutTokenUsage{InputTokens: 100}, "m1"),
		liveRolloutLineReq(t2, rolloutTokenUsage{InputTokens: 120}, "m1"),
		liveRolloutLineReq(t3, rolloutTokenUsage{InputTokens: 150}, "m1"),
		liveRolloutLineReq(t4, rolloutTokenUsage{InputTokens: 190}, "m1"),
	})
	store := NewStoreWithPaths(Paths{UserDataDir: dataDir, CodexSessions: liveDir, CodexArchived: archDir})
	d, err := store.Query(FilterParams{Range: "today", IncludeUnlinked: true}, now)
	if err != nil {
		t.Fatal(err)
	}
	if d.Summary.Total != 190 {
		t.Fatalf("incomplete scan total = %d, want 190 (live authoritative, no double count)", d.Summary.Total)
	}
}

func TestLiveRolloutPerEventModelAttribution(t *testing.T) {
	dataDir := t.TempDir()
	liveDir := t.TempDir()
	archDir := t.TempDir()
	sess := "33333333-4444-5555-6666-777777777777"
	seedLiveSchema(t, dataDir, sess)
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.Local)
	t1 := now.Add(-2 * time.Hour).UnixMilli()
	t2 := now.Add(-1 * time.Hour).UnixMilli()

	writeLiveTestRollout(t, liveDir, sess, []string{
		liveRolloutLineMeta(sess),
		liveRolloutLineReq(t1, rolloutTokenUsage{InputTokens: 100}, "model-a"),
		liveRolloutLineReq(t2, rolloutTokenUsage{InputTokens: 100, CachedInputTokens: 50, OutputTokens: 10, TotalTokens: 160}, "model-b"),
	})
	store := NewStoreWithPaths(Paths{UserDataDir: dataDir, CodexSessions: liveDir, CodexArchived: archDir})
	all, err := store.Query(FilterParams{Range: "today", IncludeUnlinked: true}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(all.Models) != 2 {
		t.Fatalf("expected 2 models from live per-event attribution, got %+v", all.Models)
	}
	filtered, err := store.Query(FilterParams{Range: "today", IncludeUnlinked: true, Model: "model-b"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if filtered.Summary.Total != 60 {
		t.Fatalf("model-b filtered total = %d, want 60 (50 uncached + 10 output)", filtered.Summary.Total)
	}
}

