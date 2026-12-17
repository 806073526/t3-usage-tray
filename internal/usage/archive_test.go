package usage

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

func writeArchiveRollout(t *testing.T, dir, name, sessionID string, perReq []rolloutTokenUsage, timestamps []int64, models []string) {
	t.Helper()
	var buf bytes.Buffer
	meta := map[string]any{"type": "session_meta", "payload": map[string]any{"id": sessionID, "model_provider": "magpie"}}
	b, _ := json.Marshal(meta)
	buf.Write(b)
	buf.WriteByte('\n')
	for i, u := range perReq {
		m := models[i%len(models)]
		tc := map[string]any{"type": "turn_context", "payload": map[string]any{"model": m}}
		b, _ = json.Marshal(tc)
		buf.Write(b)
		buf.WriteByte('\n')
		cum := rolloutTokenUsage{}
		for j := 0; j <= i; j++ {
			cum.InputTokens += perReq[j].InputTokens
			cum.CachedInputTokens += perReq[j].CachedInputTokens
			cum.OutputTokens += perReq[j].OutputTokens
			cum.ReasoningOutputTokens += perReq[j].ReasoningOutputTokens
			cum.TotalTokens += perReq[j].TotalTokens
		}
		ev := map[string]any{
			"type":      "event_msg",
			"timestamp": time.UnixMilli(timestamps[i]).UTC().Format(time.RFC3339Nano),
			"payload": map[string]any{
				"type": "token_count",
				"info": map[string]any{"total_token_usage": cum, "last_token_usage": u},
			},
		}
		b, _ = json.Marshal(ev)
		buf.Write(b)
		buf.WriteByte('\n')
	}
	if filepath.Ext(name) == ".zst" {
		var comp bytes.Buffer
		zw, _ := zstd.NewWriter(&comp)
		_, _ = zw.Write(buf.Bytes())
		_ = zw.Close()
		buf = comp
	}
	if err := os.WriteFile(filepath.Join(dir, name), buf.Bytes(), 0o644); err != nil {
		t.Fatalf("write archive: %v", err)
	}
}

func TestArchivedSessionsFillMissingAndStaleScan(t *testing.T) {
	dataDir := t.TempDir()
	archDir := t.TempDir()
	liveDir := t.TempDir()
	dbDir := dataDir
	db := openTestDB(t, filepath.Join(dbDir, "statev2.sqlite"))
	execAll(t, db, sideChatTestSchema)
	execAll(t, db, `
INSERT INTO projection_projects VALUES ('p1', 'selfWork', 'E:\selfWork');
INSERT INTO orchestration_v2_projection_threads VALUES
  ('parent-1', 'p1', '有归档的主会话', 'magpie-codex', 'magpie-codex', '2026-12-14T10:00:00Z', '2026-12-14T12:00:00Z', NULL, '{}'),
  ('child-arch', 'p1', '完全在归档的子任务', 'magpie-codex', 'magpie-codex', '2026-12-14T10:05:00Z', '2026-12-14T10:30:00Z', NULL, '{}'),
  ('child-stale', 'p1', '扫描落后的子任务', 'magpie-codex', 'magpie-codex', '2026-12-14T10:05:00Z', '2026-12-14T10:30:00Z', NULL, '{}');
INSERT INTO orchestration_v2_projection_provider_threads VALUES
  ('pt-parent', 'parent-1', 'magpie-codex', '{"nativeThreadRef":{"nativeId":"sess-parent"}}'),
  ('pt-arch', 'child-arch', 'magpie-codex', '{"nativeThreadRef":{"nativeId":"aaaaaaaa-1111-1111-1111-111111111111"}}'),
  ('pt-stale', 'child-stale', 'magpie-codex', '{"nativeThreadRef":{"nativeId":"bbbbbbbb-2222-2222-2222-222222222222"}}');
INSERT INTO orchestration_v2_projection_subagents VALUES
  ('sub-arch', 'parent-1', 'child-arch', 'magpie-codex', 'magpie-codex', 'pt-arch', 'completed', '2026-12-14T10:05:00Z', '2026-12-14T10:30:00Z', '2026-12-14T10:30:00Z'),
  ('sub-stale', 'parent-1', 'child-stale', 'magpie-codex', 'magpie-codex', 'pt-stale', 'completed', '2026-12-14T10:05:00Z', '2026-12-14T10:30:00Z', '2026-12-14T10:30:00Z');
`)
	db.Close()

	t0 := time.Date(2026, 12, 14, 18, 0, 0, 0, time.Local).UnixMilli()
	ts := []int64{t0, t0 + 1000, t0 + 2000}
	// scan cache has parent itself and stale child only with first event.
	scanJSON := `{"files":{
		"C:\\x\\rollout-2026-12-14-parent.jsonl":{"p":"codex","cs":{"model":"parent-model","sessionId":"sess-parent"},"r":[[` + itoa(ts[0]) + `,0,0,10,90,0,5,1,null,null,0,null]]},
		"C:\\x\\rollout-2026-12-14-stale.jsonl":{"p":"codex","cs":{"model":"stale-model","sessionId":"bbbbbbbb-2222-2222-2222-222222222222"},"r":[[` + itoa(ts[0]) + `,0,0,20,80,0,5,1,null,null,0,null]]}
	}}`
	_ = os.WriteFile(filepath.Join(dataDir, "usage-scan-cache-v18.json"), []byte(scanJSON), 0o644)

	// archive: missing session (2 requests, 200+200+300 tokens) and stale session (3 requests total 300+200=500)
	writeArchiveRollout(t, archDir, "rollout-2026-12-14T18-00-00-aaaaaaaa-1111-1111-1111-111111111111.jsonl", "aaaaaaaa-1111-1111-1111-111111111111",
		[]rolloutTokenUsage{
			{InputTokens: 150, CachedInputTokens: 50, OutputTokens: 50, TotalTokens: 200},
			{InputTokens: 150, CachedInputTokens: 50, OutputTokens: 100, TotalTokens: 300},
		}, ts, []string{"arch-model"})
	writeArchiveRollout(t, archDir, "rollout-2026-12-14T18-00-00-bbbbbbbb-2222-2222-2222-222222222222.jsonl.zst", "bbbbbbbb-2222-2222-2222-222222222222",
		[]rolloutTokenUsage{
			{InputTokens: 100, CachedInputTokens: 0, OutputTokens: 0, TotalTokens: 100},
			{InputTokens: 200, CachedInputTokens: 0, OutputTokens: 0, TotalTokens: 200},
			{InputTokens: 200, CachedInputTokens: 0, OutputTokens: 0, TotalTokens: 200},
		}, ts, []string{"fresh-model"})

	store := NewStoreWithPaths(Paths{UserDataDir: dataDir, CodexSessions: liveDir, CodexArchived: archDir})
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.Local)
	dash, err := store.Query(FilterParams{Range: "24h", IncludeUnlinked: true}, now)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if len(dash.Threads) != 1 {
		for i, th := range dash.Threads {
			t.Logf("thread[%d] id=%s unlinked=%v title=%s total=%d", i, th.ThreadID, th.IsUnlinked, th.Title, th.TotalStats.Total)
		}
		t.Fatalf("expected 1 root thread, got %d", len(dash.Threads))
	}
	th := dash.Threads[0]
	if th.SelfStats.Total != 105 {
		t.Fatalf("parent self total = %d, want 105", th.SelfStats.Total)
	}
	byTitle := map[string]SubagentUsage{}
	for _, s := range th.Subagents {
		byTitle[s.Title] = s
	}
	archSub, ok := byTitle["完全在归档的子任务"]
	if !ok || archSub.Stats.Total != 450 {
		t.Fatalf("archived subagent total = %d, want 450 (got %+v)", archSub.Stats.Total, byTitle)
	}
	if len(archSub.Models) != 1 || archSub.Models[0] != "arch-model" {
		t.Fatalf("archived subagent model = %v, want [arch-model]", archSub.Models)
	}
	staleSub, ok := byTitle["扫描落后的子任务"]
	if !ok || staleSub.Stats.Total != 500 {
		t.Fatalf("stale subagent total = %d, want 500 (scan 100 + tail 400)", staleSub.Stats.Total)
	}
	// No double counting: parent(105)+arch(500)+stale(500)=1105
	if th.TotalStats.Total != 1055 {
		t.Fatalf("root total = %d, want 1055", th.TotalStats.Total)
	}
	if dash.Health.ArchiveFiles != 2 || dash.Health.ArchiveUsedFiles < 2 {
		t.Fatalf("unexpected health: %+v", dash.Health)
	}
	if dash.Health.ArchiveNewestMs == 0 {
		t.Fatalf("expected archive newest ms recorded")
	}
	if len(dash.Health.Warnings) == 0 {
		t.Fatalf("expected archive health warning text")
	}

	// Including archive vs excluding archive: archive path must be larger.
	noArch := false
	dashNoArch, err := store.Query(FilterParams{Range: "24h", IncludeUnlinked: true, IncludeArchive: &noArch}, now)
	if err != nil {
		t.Fatalf("query no archive: %v", err)
	}
	if dashNoArch.Summary.Total != 210 {
		t.Fatalf("without archive total = %d, want 210", dashNoArch.Summary.Total)
	}
}

func TestSettingsRoundTripAndDefaults(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "settings.json")
	// Missing config yields empty overrides -> default paths.
	s, err := LoadSettings(cfg)
	if err != nil {
		t.Fatalf("load missing: %v", err)
	}
	if s.UserDataDir != "" || s.CodexArchived != "" {
		t.Fatalf("expected empty settings, got %+v", s)
	}
	want := AppSettings{UserDataDir: filepath.Join(dir, "t3data"), CodexArchived: filepath.Join(dir, "arch"), CodexSessions: filepath.Join(dir, "live")}
	if err := SaveSettings(cfg, want); err != nil {
		t.Fatalf("save: %v", err)
	}
	got, err := LoadSettings(cfg)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got != want {
		t.Fatalf("round trip mismatch: got %+v want %+v", got, want)
	}
	eff := got.EffectivePaths()
	if eff.UserDataDir != want.UserDataDir || eff.CodexArchived != want.CodexArchived || eff.CodexSessions != want.CodexSessions {
		t.Fatalf("effective paths wrong: %+v", eff)
	}
	// Blank overrides fall back to dynamic defaults, never hard-coded Administrator paths.
	def := (AppSettings{}).EffectivePaths()
	if def.UserDataDir == "" || def.CodexArchived == "" {
		t.Fatalf("default paths should be populated for current user: %+v", def)
	}
}

func TestTopmostSettingPersistsAndDefaultsOff(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "settings.json")

	// Fresh config: default is a normal window, never forced on top.
	if (AppSettings{}).TopmostEnabled() {
		t.Fatalf("default topmost should be disabled")
	}
	s, err := LoadSettings(cfg)
	if err != nil {
		t.Fatalf("load missing: %v", err)
	}
	if s.TopmostEnabled() {
		t.Fatalf("missing config should keep topmost off")
	}

	// Turning it off persists across reloads without dropping other settings.
	off := false
	orig := AppSettings{UserDataDir: filepath.Join(dir, "t3data"), AlwaysOnTop: &off}
	if err := SaveSettings(cfg, orig); err != nil {
		t.Fatalf("save off: %v", err)
	}
	got, err := LoadSettings(cfg)
	if err != nil {
		t.Fatalf("reload off: %v", err)
	}
	if got.AlwaysOnTop == nil || *got.AlwaysOnTop {
		t.Fatalf("expected topmost=false after reload, got %+v", got)
	}
	if got.TopmostEnabled() {
		t.Fatalf("TopmostEnabled should be false")
	}
	if got.UserDataDir != orig.UserDataDir {
		t.Fatalf("user data dir lost: %+v", got)
	}

	// Turning it back on round-trips too.
	on := true
	got.AlwaysOnTop = &on
	if err := SaveSettings(cfg, got); err != nil {
		t.Fatalf("save on: %v", err)
	}
	final, _ := LoadSettings(cfg)
	if !final.TopmostEnabled() {
		t.Fatalf("expected topmost=true after reload, got %+v", final)
	}
}

func TestValidatePathsReportsMissingDirs(t *testing.T) {
	dir := t.TempDir()
	v := ValidatePaths(Paths{UserDataDir: filepath.Join(dir, "missing-t3"), CodexArchived: dir})
	if v.OK {
		t.Fatalf("expected validation to fail for missing T3 dir")
	}
	if len(v.Errors) == 0 {
		t.Fatalf("expected error message")
	}
	// Existing data dir with sqlite is accepted (and notes missing cache).
	v2 := ValidatePaths(Paths{UserDataDir: dir})
	if !v2.OK {
		t.Fatalf("existing dir should pass: %+v", v2)
	}
}
