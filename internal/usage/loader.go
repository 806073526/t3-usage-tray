package usage

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"
	_ "modernc.org/sqlite"
)

type fileSig struct {
	Size    int64
	ModTime int64
}

type rolloutCacheEntry struct {
	Size       int64
	ModTime    int64
	Offset     int64
	Events     []reqEvent
	Models     []string
	Model      string
	Provider   string
	Cwd        string
	PrevCum    rolloutTokenUsage
	HasPrev    bool
}

type Paths struct {
	UserDataDir      string   `json:"userDataDir"`
	CodexSessions    string   `json:"codexSessions"`
	CodexArchived    string   `json:"codexArchived"`
	OrcaDataDir      string   `json:"orcaDataDir,omitempty"`
	GeminiWebMCPFile string   `json:"geminiWebMcpFile,omitempty"`
	AgyRoots         []string `json:"agyRoots,omitempty"`
}

type snapshot struct {
	loadedAt time.Time
	sigs     map[string]fileSig
	paths    Paths
	health   DataHealth
	// parseCache caches per-file parsed rollout streams keyed by absolute path
	// and file signature, so unchanged files are never re-parsed and growing
	// files only need their new tail read.
	parseCache  map[string]*rolloutCacheEntry
	agyLogCache map[string]*agyLogCacheEntry
	agyDBCache  map[string]*agyDBCacheEntry
	threads     map[string]*rawThread
	// parentThreadID -> []rawSubagent
	childrenByParent map[string][]rawSubagent
	// childThreadID -> parentThreadID
	parentByChild map[string]string
	// parentThreadID -> []side chat threadID
	sideChatsByParent map[string][]string
	// nativeSessionID -> []reqEvent
	eventsByNative map[string][]reqEvent
	// nativeSessionID -> hint label for unlinked sessions
	nativeLabel map[string]string
	// nativeSessionID -> cwd captured from rollout session_meta
	rolloutCwd map[string]string
	// nativeSessionID -> resolved rollout .jsonl file path (live or archived)
	rolloutFiles map[string]string
	// nativeSessionID -> deleted T3 thread title (from statev2 WHERE deleted_at IS NOT NULL)
	deletedT3ByNative map[string]string
	// scanEventsOnly preserves the T3 scan-cache event stream before archive merge,
	// so a query can opt out of archive supplementation without reloading files.
	scanEventsOnly map[string][]reqEvent
	// nativeSessionID -> model recovered from statev2 (payload_json.modelSelection)
	// or archive turn_context, used when the scan cache has no cs.model.
	modelFallback map[string]string
	// nativeSessionID -> timestamps of compaction summary responses recorded in
	// archived rollout files (diagnostic timeline, never folded into totals).
	compactByNative map[string][]int64
	warnings        []string
}

type Store struct {
	userDataDir      string
	codexSessions    string
	codexArchived    string
	orcaDataDir      string
	geminiWebMCPFile string
	agyRoots         []string
	mu               sync.RWMutex
	refreshMu        sync.Mutex
	snap             *snapshot
	parseCache       map[string]*rolloutCacheEntry
	agyLogCache      map[string]*agyLogCacheEntry
	agyDBCache       map[string]*agyDBCacheEntry
}

func DefaultUserDataDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".t3", "userdata")
}

// DefaultCodexSessionsDir returns the Codex rollout directory T3 Code scans.
func DefaultCodexSessionsDir() string {
	if v := strings.TrimSpace(os.Getenv("CODEX_SESSIONS_DIR")); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv("CODEX_HOME")); v != "" {
		return filepath.Join(v, "sessions")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".codex", "sessions")
}

// DefaultCodexArchivedDir returns the Codex archived rollout directory. T3 Code
// moves completed/archived subagent rollouts there, so it has to be read too.
func DefaultCodexArchivedDir() string {
	if v := strings.TrimSpace(os.Getenv("CODEX_ARCHIVED_DIR")); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv("CODEX_HOME")); v != "" {
		return filepath.Join(v, "archived_sessions")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".codex", "archived_sessions")
}

// DefaultConfigFile returns the per-user settings file used by the tray app.
// It lives under the user's roaming app data (or %APPDATA% on Windows) rather
// than inside the repository or the read-only T3 data directory.
func DefaultConfigFile() string {
	if v := strings.TrimSpace(os.Getenv("T3_USAGE_TRAY_CONFIG")); v != "" {
		return v
	}
	dir, err := os.UserConfigDir()
	if err != nil || strings.TrimSpace(dir) == "" {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "T3UsageTray", "settings.json")
}

func DefaultOrcaDataDir() string {
	if v := strings.TrimSpace(os.Getenv("ORCA_DATA_DIR")); v != "" {
		return v
	}
	dir, err := os.UserConfigDir()
	if err != nil || strings.TrimSpace(dir) == "" {
		return ""
	}
	return filepath.Join(dir, "orca")
}

func DefaultAgyRoots(userDataDir, orcaDataDir string) []string {
	var roots []string
	seen := make(map[string]struct{})
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		clean := filepath.Clean(p)
		low := strings.ToLower(clean)
		if _, ok := seen[low]; !ok {
			seen[low] = struct{}{}
			roots = append(roots, clean)
		}
	}
	if strings.TrimSpace(orcaDataDir) != "" {
		add(filepath.Join(orcaDataDir, "agy-sessions"))
	}
	if strings.TrimSpace(userDataDir) != "" {
		add(filepath.Join(userDataDir, "providers", "antigravity"))
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		add(filepath.Join(home, ".gemini", "antigravity"))
		add(filepath.Join(home, ".gemini", "antigravity-cli"))
	}
	return roots
}

func DefaultPaths() Paths {
	userData := DefaultUserDataDir()
	orcaDir := DefaultOrcaDataDir()
	return Paths{
		UserDataDir:      userData,
		CodexSessions:    DefaultCodexSessionsDir(),
		CodexArchived:    DefaultCodexArchivedDir(),
		OrcaDataDir:      orcaDir,
		GeminiWebMCPFile: DefaultGeminiWebMCPFile(),
		AgyRoots:         DefaultAgyRoots(userData, orcaDir),
	}
}

func NewStore(userDataDir string) *Store {
	p := DefaultPaths()
	if strings.TrimSpace(userDataDir) != "" {
		p.UserDataDir = userDataDir
		// A custom data directory is isolated: do not silently pull the
		// current machine's default Codex/Orca/Agy/GeminiWeb data into it.
		p.CodexSessions = ""
		p.CodexArchived = ""
		p.OrcaDataDir = ""
		p.GeminiWebMCPFile = ""
		p.AgyRoots = nil
	}
	return NewStoreWithPaths(p)
}

func NewStoreWithPaths(p Paths) *Store {
	return &Store{
		userDataDir:      strings.TrimSpace(p.UserDataDir),
		codexSessions:    strings.TrimSpace(p.CodexSessions),
		codexArchived:    strings.TrimSpace(p.CodexArchived),
		orcaDataDir:      strings.TrimSpace(p.OrcaDataDir),
		geminiWebMCPFile: strings.TrimSpace(p.GeminiWebMCPFile),
		agyRoots:         append([]string(nil), p.AgyRoots...),
		parseCache:       make(map[string]*rolloutCacheEntry),
		agyLogCache:      make(map[string]*agyLogCacheEntry),
		agyDBCache:       make(map[string]*agyDBCacheEntry),
	}
}

func (s *Store) UserDataDir() string {
	return s.userDataDir
}

func (s *Store) Paths() Paths {
	return Paths{
		UserDataDir:      s.userDataDir,
		CodexSessions:    s.codexSessions,
		CodexArchived:    s.codexArchived,
		OrcaDataDir:      s.orcaDataDir,
		GeminiWebMCPFile: s.geminiWebMCPFile,
		AgyRoots:         append([]string(nil), s.agyRoots...),
	}
}

func (s *Store) effectiveAgyRoots() []string {
	if len(s.agyRoots) > 0 {
		return s.agyRoots
	}
	var roots []string
	if s.orcaDataDir != "" {
		roots = append(roots, filepath.Join(s.orcaDataDir, "agy-sessions"))
	}
	if s.userDataDir != "" {
		roots = append(roots, filepath.Join(s.userDataDir, "providers", "antigravity"))
	}
	return roots
}

// SetPaths updates the directories in place and invalidates the cached
// snapshot so the next Query reloads from the new locations.
func (s *Store) SetPaths(p Paths) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.userDataDir = strings.TrimSpace(p.UserDataDir)
	s.codexSessions = strings.TrimSpace(p.CodexSessions)
	s.codexArchived = strings.TrimSpace(p.CodexArchived)
	s.orcaDataDir = strings.TrimSpace(p.OrcaDataDir)
	s.geminiWebMCPFile = strings.TrimSpace(p.GeminiWebMCPFile)
	s.agyRoots = append([]string(nil), p.AgyRoots...)
	s.snap = nil
}

func (s *Store) Refresh(force bool) error {
	// Serialize refreshes: loadSnapshot mutates the shared parse cache, and
	// GUI startup, the background ticker and bridge requests can race.
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()
	paths := s.watchedPaths()
	sigs := make(map[string]fileSig, len(paths))
	for _, p := range paths {
		if info, err := os.Stat(p); err == nil {
			sigs[p] = fileSig{Size: info.Size(), ModTime: info.ModTime().UnixNano()}
		}
	}

	if !force {
		s.mu.RLock()
		if s.snap != nil && sameSigs(s.snap.sigs, sigs) {
			s.mu.RUnlock()
			return nil
		}
		s.mu.RUnlock()
	}

	snap, err := s.loadSnapshot(sigs)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.snap = snap
	s.parseCache = snap.parseCache
	s.agyLogCache = snap.agyLogCache
	s.agyDBCache = snap.agyDBCache
	s.mu.Unlock()
	return nil
}

func (s *Store) watchedPaths() []string {
	paths := []string{
		filepath.Join(s.userDataDir, "statev2.sqlite"),
		filepath.Join(s.userDataDir, "statev2.sqlite-wal"),
		filepath.Join(s.userDataDir, "usage-scan-cache-v22.json"),
		filepath.Join(s.userDataDir, "usage-scan-cache-v22.json.changes"),
		filepath.Join(s.userDataDir, "usage-scan-cache-v18.json"),
		filepath.Join(s.userDataDir, "usage-antigravity-cache-v1.json"),
	}
	if s.geminiWebMCPFile != "" {
		paths = append(paths, s.geminiWebMCPFile)
	}
	if s.orcaDataDir != "" {
		paths = append(paths,
			filepath.Join(s.orcaDataDir, "agent-session-domain.db"),
			filepath.Join(s.orcaDataDir, "agent-session-domain.db-wal"),
			filepath.Join(s.orcaDataDir, "orchestration.db"),
			filepath.Join(s.orcaDataDir, "orchestration.db-wal"),
			filepath.Join(s.orcaDataDir, "profiles", "local-default", "profile-state.db"),
		)
	}
	agyRoots := s.effectiveAgyRoots()
	paths = append(paths, collectAgyLogFiles(agyRoots)...)
	for _, dbp := range collectAgyConversationDBs(agyRoots) {
		paths = append(paths, dbp, dbp+"-wal")
	}
	// Codex archives completed rollouts into archived_sessions; watch that tree
	// (plus its directory mtime) so a sweep picks them up. The live sessions
	// tree is owned by T3's scan cache and is not walked on every Refresh.
	if s.codexSessions != "" {
		paths = append(paths, codexLiveJsonlFiles(s.codexSessions)...)
	}
	if s.codexArchived != "" {
		if info, err := os.Stat(s.codexArchived); err == nil {
			paths = append(paths, s.codexArchived)
			_ = info
		}
		paths = append(paths, codexRolloutFiles(s.codexArchived)...)
	}
	return paths
}

// codexLiveJsonlFiles lists only actively-written uncompressed rollouts.
// Historical .jsonl.zst archives stay in archived_sessions (or are covered by
// T3's scan cache) and are not swept on every Refresh: there are gigabytes of
// them and decompressing all of them would make each refresh very slow.
func codexLiveJsonlFiles(dir string) []string {
	if dir == "" {
		return nil
	}
	var files []string
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		name := d.Name()
		if strings.HasPrefix(name, "rollout-") && strings.HasSuffix(name, ".jsonl") {
			files = append(files, path)
		}
		return nil
	})
	sort.Strings(files)
	return files
}

// codexRolloutFiles lists rollout files under dir, ordered newest first.
func codexRolloutFiles(dir string) []string {
	if dir == "" {
		return nil
	}
	var files []string
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		name := d.Name()
		if strings.HasPrefix(name, "rollout-") && (strings.HasSuffix(name, ".jsonl") || strings.HasSuffix(name, ".jsonl.zst")) {
			files = append(files, path)
		}
		return nil
	})
	sort.Strings(files)
	return files
}

func sameSigs(a, b map[string]fileSig) bool {
	if len(a) != len(b) {
		return false
	}
	for k, va := range a {
		if vb, ok := b[k]; !ok || va != vb {
			return false
		}
	}
	return true
}

func (s *Store) loadSnapshot(sigs map[string]fileSig) (*snapshot, error) {
	s.mu.RLock()
	prevCache := s.parseCache
	prevAgyLogCache := s.agyLogCache
	prevAgyDBCache := s.agyDBCache
	s.mu.RUnlock()
	if prevCache == nil {
		prevCache = make(map[string]*rolloutCacheEntry)
	}
	if prevAgyLogCache == nil {
		prevAgyLogCache = make(map[string]*agyLogCacheEntry)
	}
	if prevAgyDBCache == nil {
		prevAgyDBCache = make(map[string]*agyDBCacheEntry)
	}
	snap := &snapshot{
		loadedAt:          time.Now(),
		sigs:              sigs,
		paths:             s.Paths(),
		parseCache:        prevCache,
		agyLogCache:       prevAgyLogCache,
		agyDBCache:        prevAgyDBCache,
		threads:           make(map[string]*rawThread),
		childrenByParent:  make(map[string][]rawSubagent),
		parentByChild:     make(map[string]string),
		sideChatsByParent: make(map[string][]string),
		eventsByNative:    make(map[string][]reqEvent),
		scanEventsOnly:    make(map[string][]reqEvent),
		nativeLabel:       make(map[string]string),
		rolloutCwd:        make(map[string]string),
		rolloutFiles:      make(map[string]string),
		deletedT3ByNative: make(map[string]string),
		modelFallback:     make(map[string]string),
		compactByNative:   make(map[string][]int64),
	}
	snap.health.DataDirExists = dirExists(s.userDataDir)
	v22Path := filepath.Join(s.userDataDir, "usage-scan-cache-v22.json")
	v18Path := filepath.Join(s.userDataDir, "usage-scan-cache-v18.json")
	snap.health.ScanCacheExists = fileExists(v22Path) || fileExists(v18Path)
	snap.health.AntigravityExists = fileExists(filepath.Join(s.userDataDir, "usage-antigravity-cache-v1.json"))
	snap.health.ArchiveExists = dirExists(s.codexArchived)

	dbPath := filepath.Join(s.userDataDir, "statev2.sqlite")
	if err := loadSQLite(dbPath, snap); err != nil {
		snap.warnings = append(snap.warnings, fmt.Sprintf("读取 statev2.sqlite 失败: %v", err))
	}

	if fileExists(v22Path) {
		if info, err := os.Stat(v22Path); err == nil {
			snap.health.ScanCacheUpdatedMs = info.ModTime().UnixMilli()
		}
		changesPath := v22Path + ".changes"
		if info, err := os.Stat(changesPath); err == nil && info.ModTime().UnixMilli() > snap.health.ScanCacheUpdatedMs {
			snap.health.ScanCacheUpdatedMs = info.ModTime().UnixMilli()
		}
		if err := loadScanCacheWithChanges(v22Path, changesPath, snap); err != nil && !os.IsNotExist(err) {
			snap.warnings = append(snap.warnings, fmt.Sprintf("读取 usage-scan-cache-v22.json 失败: %v", err))
		}
	} else {
		if info, err := os.Stat(v18Path); err == nil {
			snap.health.ScanCacheUpdatedMs = info.ModTime().UnixMilli()
		}
		if err := loadScanCache(v18Path, snap); err != nil && !os.IsNotExist(err) {
			snap.warnings = append(snap.warnings, fmt.Sprintf("读取 usage-scan-cache-v18.json 失败: %v", err))
		}
	}

	agyCachePath := filepath.Join(s.userDataDir, "usage-antigravity-cache-v1.json")
	var agyRecords []agyRecord
	if cacheRecs, err := loadAntigravityCacheRecords(agyCachePath, snap); err != nil && !os.IsNotExist(err) {
		snap.warnings = append(snap.warnings, fmt.Sprintf("读取 usage-antigravity-cache-v1.json 失败: %v", err))
	} else {
		agyRecords = append(agyRecords, cacheRecs...)
	}

	agyRoots := s.effectiveAgyRoots()
	logMeta := scanAgyLogsIncremental(agyRoots, snap.agyLogCache)
	snap.health.AgyLogFiles = logMeta.LogFiles
	directRecs, dbCount, agyNewestMs, agyWarns := scanAgyConversationDBs(agyRoots, logMeta, snap.agyDBCache)
	snap.health.AgyDirectDBs = dbCount
	snap.health.AgyDirectRecords = len(directRecs)
	if dbCount > 0 {
		snap.health.AntigravityExists = true
	}
	if agyNewestMs > snap.health.LiveNewestMs {
		snap.health.LiveNewestMs = agyNewestMs
	}
	snap.warnings = append(snap.warnings, agyWarns...)
	agyRecords = append(agyRecords, directRecs...)

	for _, rec := range mergeAntigravityRecords(agyRecords) {
		if _, ok := snap.nativeLabel[rec.sessionID]; !ok {
			if t := strings.TrimSpace(logMeta.Titles[rec.sessionID]); t != "" {
				snap.nativeLabel[rec.sessionID] = t
			} else {
				snap.nativeLabel[rec.sessionID] = "Antigravity " + shortID(rec.sessionID)
			}
		}
		snap.eventsByNative[rec.sessionID] = append(snap.eventsByNative[rec.sessionID], reqEvent{
			TimestampMs:   rec.timestampMs,
			Model:         rec.model,
			Provider:      "antigravity",
			UncachedInput: rec.uncachedInput,
			CachedInput:   rec.cachedInput,
			CacheWrite:    rec.cacheWrite,
			Output:        rec.output,
			Reasoning:     rec.reasoning,
		})
	}

	// Copy the pure T3 scan + Antigravity event streams before archive
	// supplementation so a query can disable archives and get the baseline back.
	for nid, evs := range snap.eventsByNative {
		snap.scanEventsOnly[nid] = append([]reqEvent(nil), evs...)
	}
	snap.health.ScanFiles = len(snap.scanEventsOnly)

	// Codex moves rollouts to archived_sessions when a task finishes.  T3's
	// scan cache only walks the live sessions folder, so archived rollouts are
	// read here and merged per native session.
	if err := loadArchivedSessions(snap); err != nil {
		snap.warnings = append(snap.warnings, fmt.Sprintf("读取 Codex 归档会话失败: %v", err))
	}
	// T3's scan cache is only refreshed periodically and can lag live
	// conversations by many minutes.  Merge the current rollout files on top
	// of the same per-session scan/archive baseline, only adding events that
	// are not already present in the scan prefix.
	if err := loadLiveSessions(snap); err != nil {
		snap.warnings = append(snap.warnings, fmt.Sprintf("读取 Codex 活动会话失败: %v", err))
	}

	// Read-only Orca metadata merge: promote Orca Bot/Worker/Agent sessions
	// out of [未关联] and assign Evol / selfWork workspaces cleanly.
	loadOrcaMetadataAndMerge(snap, snap.paths.OrcaDataDir, logMeta)

	// Read-only Gemini Web MCP tool-call estimation JSONL.
	if err := loadGeminiWebMCPUsage(snap.paths.GeminiWebMCPFile, snap); err != nil {
		snap.warnings = append(snap.warnings, fmt.Sprintf("读取 Gemini 网页端工具估算日志失败: %v", err))
	}

	return snap, nil
}

func (s *Store) dataSources() DataSources {
	return DataSources{
		UserDataDir:      s.userDataDir,
		CodexSessions:    s.codexSessions,
		CodexArchived:    s.codexArchived,
		OrcaDataDir:      s.orcaDataDir,
		GeminiWebMCPFile: s.geminiWebMCPFile,
	}
}

func dirExists(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func fileExists(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func openReadOnlySQLite(dbPath string) (*sql.DB, error) {
	if _, err := os.Stat(dbPath); err != nil {
		return nil, err
	}
	if abs, err := filepath.Abs(dbPath); err == nil {
		dbPath = abs
	}
	// Build the file URI by hand: url.URL renders Windows paths as
	// "file://C:/..." (authority "C:"), which modernc.org/sqlite rejects.
	slashPath := filepath.ToSlash(dbPath)
	if !strings.HasPrefix(slashPath, "/") {
		slashPath = "/" + slashPath
	}
	q := url.Values{}
	q.Set("mode", "ro")
	q.Set("_pragma", "busy_timeout(3000)")
	dsn := "file://" + slashPath + "?" + q.Encode()
	return sql.Open("sqlite", dsn)
}

func loadSQLite(dbPath string, snap *snapshot) error {
	db, err := openReadOnlySQLite(dbPath)
	if err != nil {
		return err
	}
	defer db.Close()

	// 1. Load projects
	projects := make(map[string]struct{ title, root string })
	if rows, err := db.Query(`SELECT project_id, title, workspace_root FROM projection_projects`); err == nil {
		defer rows.Close()
		for rows.Next() {
			var id, title, root string
			if err := rows.Scan(&id, &title, &root); err == nil {
				projects[id] = struct{ title, root string }{title: title, root: root}
			}
		}
	}

	// 2. Load threads
	rows, err := db.Query(`
		SELECT thread_id, project_id, title, default_provider, COALESCE(provider_instance_id, ''), created_at, updated_at, COALESCE(payload_json, '')
		FROM orchestration_v2_projection_threads
		WHERE deleted_at IS NULL
	`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var t rawThread
		var provInst string
		var payloadJSON string
		if err := rows.Scan(&t.ThreadID, &t.ProjectID, &t.Title, &t.Provider, &provInst, &t.CreatedAt, &t.UpdatedAt, &payloadJSON); err != nil {
			continue
		}
		parseThreadLineage(payloadJSON, &t)
		if provInst != "" {
			t.Provider = provInst
		}
		if p, ok := projects[t.ProjectID]; ok {
			t.ProjectTitle = p.title
			t.WorkspaceRoot = p.root
		}
		snap.threads[t.ThreadID] = &t
	}

	// 3. Load provider_sessions fallback model per thread
	if sRows, err := db.Query(`
		SELECT COALESCE(thread_id, ''), COALESCE(model, '')
		FROM orchestration_v2_projection_provider_sessions
		WHERE thread_id IS NOT NULL AND model IS NOT NULL AND model != ''
		ORDER BY updated_at DESC
	`); err == nil {
		defer sRows.Close()
		for sRows.Next() {
			var tid, model string
			if err := sRows.Scan(&tid, &model); err == nil {
				if t, ok := snap.threads[tid]; ok && t.FallbackModel == "" {
					t.FallbackModel = model
				}
			}
		}
	}

	// 4. Load provider_threads -> nativeThreadRef.nativeId
	deletedTitles := make(map[string]string)
	if delRows, derr := db.Query(`
		SELECT thread_id, COALESCE(title, '')
		FROM orchestration_v2_projection_threads
		WHERE deleted_at IS NOT NULL
	`); derr == nil {
		defer delRows.Close()
		for delRows.Next() {
			var dtid, dtitle string
			if delRows.Scan(&dtid, &dtitle) == nil && dtid != "" {
				deletedTitles[dtid] = strings.TrimSpace(dtitle)
			}
		}
	}
	nativeSeen := make(map[string]map[string]struct{})
	providerThreadToNative := make(map[string]string)
	if ptRows, err := db.Query(`
		SELECT provider_thread_id, COALESCE(thread_id, ''), payload_json
		FROM orchestration_v2_projection_provider_threads
	`); err == nil {
		defer ptRows.Close()
		for ptRows.Next() {
			var ptID, tid, payloadJSON string
			if err := ptRows.Scan(&ptID, &tid, &payloadJSON); err != nil {
				continue
			}
			nativeID := extractNativeID(payloadJSON)
			if nativeID == "" {
				continue
			}
			providerThreadToNative[ptID] = nativeID
			if tid == "" {
				continue
			}
			if dtitle, isDel := deletedTitles[tid]; isDel {
				snap.deletedT3ByNative[nativeID] = dtitle
			}
			t, ok := snap.threads[tid]
			if !ok {
				continue
			}
			if nativeSeen[tid] == nil {
				nativeSeen[tid] = make(map[string]struct{})
			}
			if _, exists := nativeSeen[tid][nativeID]; !exists {
				nativeSeen[tid][nativeID] = struct{}{}
				t.NativeIDs = append(t.NativeIDs, nativeID)
			}
		}
	}

	// 5. Load subagents parent -> child mapping
	if subRows, err := db.Query(`
		SELECT subagent_id, thread_id, COALESCE(child_thread_id, ''),
		       COALESCE(NULLIF(provider_instance_id, ''), provider),
		       COALESCE(provider_thread_id, ''), status,
		       COALESCE(started_at, ''), COALESCE(completed_at, '')
		FROM orchestration_v2_projection_subagents
		ORDER BY COALESCE(started_at, updated_at) ASC
	`); err == nil {
		defer subRows.Close()
		for subRows.Next() {
			var sub rawSubagent
			if err := subRows.Scan(&sub.SubagentID, &sub.ParentThreadID, &sub.ChildThreadID,
				&sub.Provider, &sub.ProviderThreadID, &sub.Status, &sub.StartedAt, &sub.CompletedAt); err != nil {
				continue
			}
			// If child thread exists, ensure provider_thread_id's nativeId is also attached to child thread
			if sub.ChildThreadID != "" {
				snap.parentByChild[sub.ChildThreadID] = sub.ParentThreadID
				if nativeID := providerThreadToNative[sub.ProviderThreadID]; nativeID != "" {
					if ct, ok := snap.threads[sub.ChildThreadID]; ok {
						if nativeSeen[sub.ChildThreadID] == nil {
							nativeSeen[sub.ChildThreadID] = make(map[string]struct{})
						}
						if _, exists := nativeSeen[sub.ChildThreadID][nativeID]; !exists {
							nativeSeen[sub.ChildThreadID][nativeID] = struct{}{}
							ct.NativeIDs = append(ct.NativeIDs, nativeID)
						}
					}
				}
			}
			snap.childrenByParent[sub.ParentThreadID] = append(snap.childrenByParent[sub.ParentThreadID], sub)
		}
	}

	// 5b. Populate per-native model fallback from statev2 so scans/archives that
	// lack a model field still attribute to the right model.
	for _, t := range snap.threads {
		if t.FallbackModel == "" {
			continue
		}
		for _, nid := range t.NativeIDs {
			if _, ok := snap.modelFallback[nid]; !ok {
				snap.modelFallback[nid] = t.FallbackModel
			}
		}
	}

	// 6. Attach side chats to their owning thread (follow chains, guard cycles)
	for tid, t := range snap.threads {
		if !t.SideChat {
			continue
		}
		owner, ok := sideChatParent(t, snap)
		if !ok {
			continue
		}
		visited := map[string]bool{tid: true}
		for {
			parent := snap.threads[owner]
			if parent == nil || visited[owner] {
				owner = ""
				break
			}
			visited[owner] = true
			if !parent.SideChat {
				break
			}
			next, ok := sideChatParent(parent, snap)
			if !ok {
				owner = ""
				break
			}
			owner = next
		}
		if owner == "" {
			continue
		}
		snap.sideChatsByParent[owner] = append(snap.sideChatsByParent[owner], tid)
		if _, isChild := snap.parentByChild[tid]; !isChild {
			snap.parentByChild[tid] = owner
		}
	}
	for owner := range snap.sideChatsByParent {
		sort.Strings(snap.sideChatsByParent[owner])
	}

	return nil
}

type providerThreadPayload struct {
	NativeThreadRef *struct {
		NativeID string `json:"nativeId"`
	} `json:"nativeThreadRef"`
}

type threadLineagePayload struct {
	ModelSelection *struct {
		Model string `json:"model"`
	} `json:"modelSelection"`
	Lineage *struct {
		SideChat             bool   `json:"sideChat"`
		RelationshipToParent string `json:"relationshipToParent"`
		ParentThreadID       string `json:"parentThreadId"`
		RootThreadID         string `json:"rootThreadId"`
	} `json:"lineage"`
}

func parseThreadLineage(payloadJSON string, t *rawThread) {
	if payloadJSON == "" {
		return
	}
	var p threadLineagePayload
	if err := json.Unmarshal([]byte(payloadJSON), &p); err != nil {
		return
	}
	if p.ModelSelection != nil && strings.TrimSpace(p.ModelSelection.Model) != "" && t.FallbackModel == "" {
		t.FallbackModel = strings.TrimSpace(p.ModelSelection.Model)
	}
	if p.Lineage == nil || !p.Lineage.SideChat {
		return
	}
	t.SideChat = true
	t.ParentThreadID = strings.TrimSpace(p.Lineage.ParentThreadID)
	t.RootThreadID = strings.TrimSpace(p.Lineage.RootThreadID)
}

// sideChatParent returns the thread that owns this side chat, falling back to
// rootThreadId when parentThreadId is missing or not part of the snapshot.
func sideChatParent(t *rawThread, snap *snapshot) (string, bool) {
	if t == nil || !t.SideChat {
		return "", false
	}
	if t.ParentThreadID != "" && t.ParentThreadID != t.ThreadID {
		if _, ok := snap.threads[t.ParentThreadID]; ok {
			return t.ParentThreadID, true
		}
	}
	if t.RootThreadID != "" && t.RootThreadID != t.ThreadID {
		if _, ok := snap.threads[t.RootThreadID]; ok {
			return t.RootThreadID, true
		}
	}
	return "", false
}

func extractNativeID(payloadJSON string) string {
	if payloadJSON == "" {
		return ""
	}
	var p providerThreadPayload
	if err := json.Unmarshal([]byte(payloadJSON), &p); err != nil {
		return ""
	}
	if p.NativeThreadRef != nil {
		return strings.TrimSpace(p.NativeThreadRef.NativeID)
	}
	return ""
}

// --- usage-scan-cache-v18.json ---

type scanCacheDoc struct {
	Files map[string]scanCacheFile `json:"files"`
}

type scanCacheFile struct {
	P  string `json:"p"`
	CS *struct {
		Model         string `json:"model"`
		SessionID     string `json:"sessionId"`
		ModelProvider string `json:"modelProvider"`
	} `json:"cs"`
	R [][]any `json:"r"`
}

var rolloutSessionRe = regexp.MustCompile(`([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})`)

func loadScanCache(path string, snap *snapshot) error {
	return loadScanCacheWithChanges(path, "", snap)
}

func loadScanCacheWithChanges(path, changesPath string, snap *snapshot) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var doc scanCacheDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return err
	}
	if doc.Files == nil {
		doc.Files = make(map[string]scanCacheFile)
	}
	if changesPath != "" {
		if cf, cerr := os.Open(changesPath); cerr == nil {
			defer cf.Close()
			sc := bufio.NewScanner(cf)
			sc.Buffer(make([]byte, 0, 64*1024), 32*1024*1024)
			for sc.Scan() {
				line := bytesTrimSpace(sc.Bytes())
				if len(line) == 0 {
					continue
				}
				var delta scanCacheDoc
				if json.Unmarshal(line, &delta) == nil && len(delta.Files) > 0 {
					for k, v := range delta.Files {
						doc.Files[k] = v
					}
				}
			}
		}
	}
	for filePath, f := range doc.Files {
		if len(f.R) == 0 {
			continue
		}
		sessionID := ""
		model := ""
		if f.CS != nil {
			sessionID = strings.TrimSpace(f.CS.SessionID)
			model = strings.TrimSpace(f.CS.Model)
		}
		if sessionID == "" {
			matches := rolloutSessionRe.FindAllString(filepath.Base(filePath), -1)
			if len(matches) > 0 {
				sessionID = matches[len(matches)-1]
			}
		}
		if sessionID == "" {
			sessionID = filePath
		}
		provider := f.P
		if provider == "" {
			provider = "codex"
		}
		if model == "" {
			if fb := snap.modelFallback[sessionID]; fb != "" {
				model = fb
			} else {
				model = provider + "-unknown"
			}
		}
		if _, ok := snap.nativeLabel[sessionID]; !ok {
			snap.nativeLabel[sessionID] = filepath.Base(filePath)
		}
		for _, row := range f.R {
			if len(row) < 8 {
				continue
			}
			ts := toInt64(row[0])
			uncached := toInt64(row[3])
			cached := toInt64(row[4])
			cacheWrite := toInt64(row[5])
			output := toInt64(row[6])
			reasoning := toInt64(row[7])
			if uncached == 0 && cached == 0 && cacheWrite == 0 && output == 0 {
				continue
			}
			snap.eventsByNative[sessionID] = append(snap.eventsByNative[sessionID], reqEvent{
				TimestampMs:   ts,
				Model:         model,
				Provider:      provider,
				UncachedInput: uncached,
				CachedInput:   cached,
				CacheWrite:    cacheWrite,
				Output:        output,
				Reasoning:     reasoning,
			})
		}
	}
	return nil
}

// --- usage-antigravity-cache-v1.json ---

type agyCacheDoc struct {
	Strings   []string                `json:"strings"`
	Databases map[string]agyCacheItem `json:"databases"`
}

type agyCacheItem struct {
	M [][]int `json:"m"`
	C [][]any `json:"c"`
}

// agyRecord is one decoded Antigravity usage candidate before cross-database
// merging. T3 Code treats candidates that share any identity key as the same
// request and collapses them (per-dimension max), because Antigravity stores
// both generation and step rows plus retry snapshots for a single call.
type agyRecord struct {
	sessionID        string
	timestampMs      int64
	model            string
	modelID          int64
	modelQuality     int
	timestampQuality int
	keys             []string
	uncachedInput    int64
	cachedInput      int64
	cacheWrite       int64
	output           int64
	reasoning        int64
}

func loadAntigravityCache(path string, snap *snapshot) error {
	records, err := loadAntigravityCacheRecords(path, snap)
	if err != nil {
		return err
	}
	for _, rec := range mergeAntigravityRecords(records) {
		snap.eventsByNative[rec.sessionID] = append(snap.eventsByNative[rec.sessionID], reqEvent{
			TimestampMs:   rec.timestampMs,
			Model:         rec.model,
			Provider:      "antigravity",
			UncachedInput: rec.uncachedInput,
			CachedInput:   rec.cachedInput,
			CacheWrite:    rec.cacheWrite,
			Output:        rec.output,
			Reasoning:     rec.reasoning,
		})
	}
	return nil
}

func loadAntigravityCacheRecords(path string, snap *snapshot) ([]agyRecord, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var doc agyCacheDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	stringAt := func(index any) string {
		i := int(toInt64(index))
		if i >= 0 && i < len(doc.Strings) {
			return doc.Strings[i]
		}
		return ""
	}

	dbPaths := make([]string, 0, len(doc.Databases))
	for dbPath := range doc.Databases {
		dbPaths = append(dbPaths, dbPath)
	}
	sort.Strings(dbPaths)

	var records []agyRecord
	for _, dbPath := range dbPaths {
		item := doc.Databases[dbPath]
		if len(item.C) == 0 {
			continue
		}
		convID := strings.TrimSuffix(filepath.Base(dbPath), filepath.Ext(dbPath))
		if convID == "" {
			continue
		}
		if _, ok := snap.nativeLabel[convID]; !ok {
			snap.nativeLabel[convID] = "Antigravity " + shortID(convID)
		}
		slotModel := make(map[int]string, len(item.M))
		for _, pair := range item.M {
			if len(pair) >= 2 && pair[1] >= 0 && pair[1] < len(doc.Strings) {
				slotModel[pair[0]] = doc.Strings[pair[1]]
			}
		}
		for _, row := range item.C {
			if len(row) < 13 {
				continue
			}
			rec := agyRecord{
				sessionID:        convID,
				timestampMs:      toInt64(row[0]),
				model:            stringAt(row[1]),
				modelID:          toInt64(row[9]),
				modelQuality:     int(toInt64(row[10])),
				timestampQuality: int(toInt64(row[11])),
				uncachedInput:    toInt64(row[3]),
				cachedInput:      toInt64(row[4]),
				cacheWrite:       toInt64(row[5]),
				output:           toInt64(row[6]),
				reasoning:        toInt64(row[7]),
			}
			if rec.model == "" {
				rec.model = slotModel[int(rec.modelID)]
			}
			if rec.model == "" {
				if rec.modelID > 0 {
					rec.model = fmt.Sprintf("antigravity-model-%d", rec.modelID)
				} else {
					rec.model = "antigravity-unknown"
				}
			}
			if k, ok := row[12].([]any); ok {
				for _, key := range k {
					if s, ok := key.(string); ok && s != "" {
						rec.keys = append(rec.keys, s)
					}
				}
			}
			if rec.uncachedInput+rec.cachedInput+rec.cacheWrite+rec.output == 0 {
				continue
			}
			records = append(records, rec)
		}
	}
	return records, nil
}

// --- Codex archived/live rollout fallback ---
//
// T3 Code moves completed subagent rollouts from .codex/sessions to
// .codex/archived_sessions and only scans the former, so archived rollouts are
// parsed here.  Both .jsonl and .jsonl.zst are supported natively.

type rolloutEnvelope struct {
	Type      string          `json:"type"`
	Timestamp string          `json:"timestamp"`
	Payload   json.RawMessage `json:"payload"`
}

type rolloutTokenUsage struct {
	InputTokens           int64 `json:"input_tokens"`
	CachedInputTokens     int64 `json:"cached_input_tokens"`
	CacheWriteInputTokens int64 `json:"cache_write_input_tokens"`
	OutputTokens          int64 `json:"output_tokens"`
	ReasoningOutputTokens int64 `json:"reasoning_output_tokens"`
	TotalTokens           int64 `json:"total_tokens"`
}

type rolloutTokenCountPayload struct {
	Type string `json:"type"`
	Info *struct {
		LastTokenUsage  *rolloutTokenUsage `json:"last_token_usage"`
		TotalTokenUsage *rolloutTokenUsage `json:"total_token_usage"`
	} `json:"info"`
}

type rolloutTokenUsageRecordPayload struct {
	Usage *rolloutTokenUsage `json:"usage"`
}

type rolloutTurnContextPayload struct {
	Model string `json:"model"`
}

func parseRolloutTimestamp(raw string) int64 {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t.UnixMilli()
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.UnixMilli()
	}
	return 0
}

func usageDims(u *rolloutTokenUsage) (uncached, cached, cacheWrite, output, reasoning int64) {
	if u == nil {
		return
	}
	uncached = u.InputTokens - u.CachedInputTokens
	if uncached < 0 {
		uncached = 0
	}
	cached = u.CachedInputTokens
	cacheWrite = u.CacheWriteInputTokens
	output = u.OutputTokens
	reasoning = u.ReasoningOutputTokens
	return
}

// parseCodexRolloutFileTimed is parseCodexRolloutFile with per-event model
// attribution.  Rollouts record the active model in turn_context once and
// reuse it for subsequent token_count events, so the model must be captured
// at parse time rather than inferred later from a single session-wide hint.
func parseCodexRolloutFileTimed(path string) (events []reqEvent, models []string, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	var reader io.Reader = f
	if strings.HasSuffix(strings.ToLower(path), ".zst") {
		zr, zerr := zstd.NewReader(f, zstd.WithDecoderConcurrency(2), zstd.WithDecoderLowmem(true), zstd.WithDecoderMaxMemory(1<<32))
		if zerr != nil {
			return nil, nil, zerr
		}
		defer zr.Close()
		reader = zr
	}
	return parseCodexRolloutReader(reader)
}

func parseCodexRolloutReader(reader io.Reader) (events []reqEvent, models []string, err error) {
	modelSeen := make(map[string]struct{})
	var currentModel string
	var provider string
	var prevCum *rolloutTokenUsage
	sc := bufio.NewScanner(reader)
	sc.Buffer(make([]byte, 0, 64*1024), 32*1024*1024)
	for sc.Scan() {
		line := bytesTrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		if !containsAny(line, `"token_count"`, `"turn_context"`, `"model_provider"`, `"thread_settings_applied"`) {
			continue
		}
		var env rolloutEnvelope
		if jerr := json.Unmarshal(line, &env); jerr != nil {
			continue
		}
		switch env.Type {
		case "session_meta":
			var meta struct {
				ModelProvider string `json:"model_provider"`
			}
			if json.Unmarshal(env.Payload, &meta) == nil && meta.ModelProvider != "" {
				provider = meta.ModelProvider
			}
		case "turn_context":
			var tc rolloutTurnContextPayload
			if json.Unmarshal(env.Payload, &tc) == nil && strings.TrimSpace(tc.Model) != "" {
				currentModel = strings.TrimSpace(tc.Model)
				modelSeen[currentModel] = struct{}{}
			}
		case "event_msg":
			var typeProbe struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(env.Payload, &typeProbe) != nil {
				continue
			}
			if typeProbe.Type == "thread_settings_applied" {
				var ts struct {
					Type            string `json:"type"`
					ThreadSettings  *struct {
						Model string `json:"model"`
					} `json:"thread_settings"`
				}
				if json.Unmarshal(env.Payload, &ts) == nil && ts.ThreadSettings != nil && strings.TrimSpace(ts.ThreadSettings.Model) != "" {
					currentModel = strings.TrimSpace(ts.ThreadSettings.Model)
					modelSeen[currentModel] = struct{}{}
				}
				continue
			}
			if typeProbe.Type != "token_count" {
				continue
			}
			var p rolloutTokenCountPayload
			if json.Unmarshal(env.Payload, &p) != nil || p.Info == nil || p.Info.TotalTokenUsage == nil {
				continue
			}
			cum := p.Info.TotalTokenUsage
			if cum.TotalTokens == 0 && cum.InputTokens == 0 && cum.OutputTokens == 0 {
				continue
			}
			ts := parseRolloutTimestamp(env.Timestamp)
			var u *rolloutTokenUsage
			if prevCum == nil {
				u = cum
			} else {
				u = &rolloutTokenUsage{
					InputTokens:           cum.InputTokens - prevCum.InputTokens,
					CachedInputTokens:     cum.CachedInputTokens - prevCum.CachedInputTokens,
					CacheWriteInputTokens: cum.CacheWriteInputTokens - prevCum.CacheWriteInputTokens,
					OutputTokens:          cum.OutputTokens - prevCum.OutputTokens,
					ReasoningOutputTokens: cum.ReasoningOutputTokens - prevCum.ReasoningOutputTokens,
					TotalTokens:           cum.TotalTokens - prevCum.TotalTokens,
				}
			}
			prevCum = cum
			unc, cac, cw, out, rsn := usageDims(u)
			if unc < 0 || cac < 0 || cw < 0 || out < 0 || rsn < 0 {
				continue
			}
			if unc+cac+cw+out == 0 {
				continue
			}
			m := currentModel
			if m == "" {
				m = "codex-unknown"
			}
			if provider == "" {
				provider = "codex"
			}
			events = append(events, reqEvent{
				TimestampMs:   ts,
				Model:         m,
				Provider:      provider,
				UncachedInput: unc,
				CachedInput:   cac,
				CacheWrite:    cw,
				Output:        out,
				Reasoning:     rsn,
			})
		}
	}
	if serr := sc.Err(); serr != nil {
		return events, nil, serr
	}
	for m := range modelSeen {
		models = append(models, m)
	}
	sort.Strings(models)
	return events, models, nil
}

// parseCodexRolloutCached returns parsed events/models for a rollout file,
// reusing the in-memory cache when the file is unchanged or has only grown:
//   - same size and mtime -> cached result
//   - same prefix (size grew, mtime changed) -> parse only the new tail and
//     resume from the last cumulative usage/counter state
//   - smaller or first time -> full parse
func parseCodexRolloutCached(path string, cache map[string]*rolloutCacheEntry) ([]reqEvent, []string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, nil, err
	}
	size, mtime := info.Size(), info.ModTime().UnixNano()
	if e, ok := cache[path]; ok && e != nil {
		if e.Size == size && e.ModTime == mtime {
			return e.Events, e.Models, nil
		}
		if size > e.Size && !strings.HasSuffix(strings.ToLower(path), ".zst") {
			if evs, models, ok := parseRolloutTail(path, e); ok {
				e.Size = size
				e.ModTime = mtime
				return evs, models, nil
			}
		}
	}
	state := &rolloutParseState{modelSeen: make(map[string]struct{})}
	events, models, err := parseCodexRolloutFull(path, state)
	if err != nil {
		return nil, nil, err
	}
	entry := &rolloutCacheEntry{
		Size:    size,
		ModTime: mtime,
		Events:  events,
		Models:  models,
	}
	entry.Model = state.currentModel
	entry.Provider = state.provider
	entry.Cwd = state.cwd
	if state.prevCum != nil {
		entry.PrevCum = *state.prevCum
		entry.HasPrev = true
	}
	if strings.HasSuffix(strings.ToLower(path), ".zst") {
		entry.Offset = -1
	} else {
		entry.Offset = state.offset
	}
	cache[path] = entry
	return events, models, nil
}

// parseCodexRolloutFull parses a complete rollout file and fills the rolling
// state used for later tail parsing.
func parseCodexRolloutFull(path string, state *rolloutParseState) ([]reqEvent, []string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	var reader io.Reader = f
	if strings.HasSuffix(strings.ToLower(path), ".zst") {
		zr, zerr := zstd.NewReader(f, zstd.WithDecoderConcurrency(2), zstd.WithDecoderLowmem(true), zstd.WithDecoderMaxMemory(1<<32))
		if zerr != nil {
			return nil, nil, zerr
		}
		defer zr.Close()
		reader = zr
	}
	events, models, err := state.parseReader(reader)
	if err != nil {
		return nil, nil, err
	}
	if pos, serr := f.Seek(0, io.SeekCurrent); serr == nil {
		state.offset = pos
	}
	return events, models, nil
}

// parseRolloutTail reads only bytes appended since entry.Offset.  It is only
// valid for uncompressed files and when the old prefix is still intact.
func parseRolloutTail(path string, entry *rolloutCacheEntry) ([]reqEvent, []string, bool) {
	if entry.Offset <= 0 || entry.Offset > entry.Size {
		return nil, nil, false
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, false
	}
	defer f.Close()
	if _, err := f.Seek(entry.Offset, io.SeekStart); err != nil {
		return nil, nil, false
	}
	// Resume with the previous cumulative counters and active model so the
	// first delta in the appended tail is computed against the prior total.
	state := &rolloutParseState{
		currentModel: entry.Model,
		provider:     entry.Provider,
		prevCum:      entry.PrevCumPtr(),
		modelSeen:    make(map[string]struct{}),
	}
	for _, m := range entry.Models {
		state.modelSeen[m] = struct{}{}
	}
	tailEvents, models, err := state.parseReader(f)
	if err != nil {
		return nil, nil, false
	}
	entry.Events = append(append([]reqEvent(nil), entry.Events...), tailEvents...)
	if pos, serr := f.Seek(0, io.SeekCurrent); serr == nil {
		entry.Offset = pos
	}
	entry.Models = models
	if state.currentModel != "" {
		entry.Model = state.currentModel
	}
	entry.Provider = state.provider
	if state.prevCum != nil {
		entry.PrevCum = *state.prevCum
		entry.HasPrev = true
	}
	return entry.Events, models, true
}

func (e *rolloutCacheEntry) PrevCumPtr() *rolloutTokenUsage {
	if !e.HasPrev {
		return nil
	}
	c := e.PrevCum
	return &c
}

type rolloutParseState struct {
	currentModel string
	provider     string
	cwd          string
	prevCum      *rolloutTokenUsage
	modelSeen    map[string]struct{}
	offset       int64
}

func (st *rolloutParseState) parseReader(reader io.Reader) ([]reqEvent, []string, error) {
	var events []reqEvent
	sc := bufio.NewScanner(reader)
	sc.Buffer(make([]byte, 0, 64*1024), 32*1024*1024)
	for sc.Scan() {
		line := bytesTrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		if !containsAny(line, `"token_count"`, `"turn_context"`, `"model_provider"`, `"thread_settings_applied"`, `"session_meta"`) {
			continue
		}
		var env rolloutEnvelope
		if jerr := json.Unmarshal(line, &env); jerr != nil {
			continue
		}
		switch env.Type {
		case "session_meta":
			var meta struct {
				ModelProvider string `json:"model_provider"`
				Cwd           string `json:"cwd"`
			}
			if json.Unmarshal(env.Payload, &meta) == nil {
				if meta.ModelProvider != "" {
					st.provider = meta.ModelProvider
				}
				if strings.TrimSpace(meta.Cwd) != "" && st.cwd == "" {
					st.cwd = strings.TrimSpace(meta.Cwd)
				}
			}
		case "turn_context":
			var tc rolloutTurnContextPayload
			if json.Unmarshal(env.Payload, &tc) == nil && strings.TrimSpace(tc.Model) != "" {
				st.currentModel = strings.TrimSpace(tc.Model)
				st.modelSeen[st.currentModel] = struct{}{}
			}
		case "event_msg":
			var typeProbe struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(env.Payload, &typeProbe) != nil {
				continue
			}
			if typeProbe.Type == "thread_settings_applied" {
				var ts struct {
					ThreadSettings *struct {
						Model string `json:"model"`
					} `json:"thread_settings"`
				}
				if json.Unmarshal(env.Payload, &ts) == nil && ts.ThreadSettings != nil && strings.TrimSpace(ts.ThreadSettings.Model) != "" {
					st.currentModel = strings.TrimSpace(ts.ThreadSettings.Model)
					st.modelSeen[st.currentModel] = struct{}{}
				}
				continue
			}
			if typeProbe.Type != "token_count" {
				continue
			}
			var p rolloutTokenCountPayload
			if json.Unmarshal(env.Payload, &p) != nil || p.Info == nil || p.Info.TotalTokenUsage == nil {
				continue
			}
			cum := p.Info.TotalTokenUsage
			if cum.TotalTokens == 0 && cum.InputTokens == 0 && cum.OutputTokens == 0 {
				continue
			}
			ts := parseRolloutTimestamp(env.Timestamp)
			var u *rolloutTokenUsage
			if st.prevCum == nil {
				u = cum
			} else {
				u = &rolloutTokenUsage{
					InputTokens:           cum.InputTokens - st.prevCum.InputTokens,
					CachedInputTokens:     cum.CachedInputTokens - st.prevCum.CachedInputTokens,
					CacheWriteInputTokens: cum.CacheWriteInputTokens - st.prevCum.CacheWriteInputTokens,
					OutputTokens:          cum.OutputTokens - st.prevCum.OutputTokens,
					ReasoningOutputTokens: cum.ReasoningOutputTokens - st.prevCum.ReasoningOutputTokens,
					TotalTokens:           cum.TotalTokens - st.prevCum.TotalTokens,
				}
			}
			st.prevCum = cum
			unc, cac, cw, out, rsn := usageDims(u)
			if unc < 0 || cac < 0 || cw < 0 || out < 0 || rsn < 0 {
				continue
			}
			if unc+cac+cw+out == 0 {
				continue
			}
			m := st.currentModel
			if m == "" {
				m = "codex-unknown"
			}
			if st.provider == "" {
				st.provider = "codex"
			}
			events = append(events, reqEvent{
				TimestampMs:   ts,
				Model:         m,
				Provider:      st.provider,
				UncachedInput: unc,
				CachedInput:   cac,
				CacheWrite:    cw,
				Output:        out,
				Reasoning:     rsn,
			})
		}
	}
	if serr := sc.Err(); serr != nil {
		return events, nil, serr
	}
	models := make([]string, 0, len(st.modelSeen))
	for m := range st.modelSeen {
		models = append(models, m)
	}
	sort.Strings(models)
	return events, models, nil
}

func bytesTrimSpace(b []byte) []byte {
	i, j := 0, len(b)
	for i < j && (b[i] == ' ' || b[i] == '\t' || b[i] == '\r' || b[i] == '\n') {
		i++
	}
	for j > i && (b[j-1] == ' ' || b[j-1] == '\t' || b[j-1] == '\r' || b[j-1] == '\n') {
		j--
	}
	return b[i:j]
}

func containsAny(b []byte, needles ...string) bool {
	s := string(b)
	for _, n := range needles {
		if strings.Contains(s, n) {
			return true
		}
	}
	return false
}

func sessionIDFromRolloutPath(path string) string {
	base := filepath.Base(path)
	m := rolloutSessionRe.FindAllString(base, -1)
	if len(m) > 0 {
		return m[len(m)-1]
	}
	return ""
}

// loadArchivedSessions adds archived (and live, if missing from T3's scan
// cache) Codex rollouts.  For every native session it keeps T3's cached event
// stream when present, and fills gaps from the archived rollout:
//   - session missing from scan cache entirely -> full archived event stream
//   - scan cache is a prefix of the archive (same cumulative total at scan's
//     last event) -> append only the archive events after the scan cutoff
//   - scan cache is otherwise behind (e.g. ended mid-session or was archived
//     before the cache could see it) -> prefer the archive stream and record
//     the replacement in health so the UI can explain it.
func loadArchivedSessions(snap *snapshot) error {
	archFiles := codexRolloutFiles(snap.paths.CodexArchived)
	snap.health.ArchiveFiles = len(archFiles)

	// Authoritative file per native session: archived copy only. Live files are
	// intentionally NOT swept here because T3's scan cache defines which live
	// sessions are "official"; sweeping them would count helper/pre-cache
	// sessions not reflected in T3 itself.
	chosen := make(map[string]string)
	chosenSize := make(map[string]int64)
	for _, f := range archFiles {
		nid := sessionIDFromRolloutPath(f)
		if nid == "" {
			continue
		}
		info, err := os.Stat(f)
		if err != nil {
			continue
		}
		if _, ok := chosen[nid]; !ok || info.Size() > chosenSize[nid] {
			chosen[nid] = f
			chosenSize[nid] = info.Size()
		}
	}
	for nid, f := range chosen {
		if snap.rolloutFiles[nid] == "" {
			snap.rolloutFiles[nid] = f
		}
	}

	scanLastMs := make(map[string]int64)
	scanTotal := make(map[string]int64)
	for nid, events := range snap.scanEventsOnly {
		var tot int64
		for _, ev := range events {
			if ev.TimestampMs > scanLastMs[nid] {
				scanLastMs[nid] = ev.TimestampMs
			}
			if ev.TimestampMs > snap.health.ScanNewestMs {
				snap.health.ScanNewestMs = ev.TimestampMs
			}
			tot += ev.UncachedInput + ev.CachedInput + ev.CacheWrite + ev.Output
		}
		scanTotal[nid] = tot
	}

	ids := make([]string, 0, len(chosen))
	for nid := range chosen {
		ids = append(ids, nid)
	}
	sort.Strings(ids)

	for _, nid := range ids {
		path := chosen[nid]
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		if mt := info.ModTime().UnixMilli(); mt > snap.health.ArchiveNewestMs {
			snap.health.ArchiveNewestMs = mt
		}
		archiveEvents, models, perr := parseCodexRolloutCached(path, snap.parseCache)
		if perr != nil {
			snap.warnings = append(snap.warnings, fmt.Sprintf("解析归档 rollout 失败 %s: %v", filepath.Base(path), perr))
			continue
		}
		if ce := snap.parseCache[path]; ce != nil && ce.Cwd != "" && snap.rolloutCwd[nid] == "" {
			snap.rolloutCwd[nid] = ce.Cwd
		}
		if len(archiveEvents) == 0 {
			continue
		}
		if len(models) > 0 {
			if _, ok := snap.modelFallback[nid]; !ok {
				snap.modelFallback[nid] = models[0]
			}
		}
		archTotal := eventsTotal(archiveEvents)
		scanEvents := snap.scanEventsOnly[nid]
		if len(scanEvents) == 0 {
			// T3 never scanned this archived session (e.g. it completed before
			// the last sweep or was archived mid-run). Use the complete archive.
			snap.eventsByNative[nid] = archiveEvents
			snap.health.ArchiveUsedFiles++
			continue
		}
		if archTotal <= scanTotal[nid] {
			// Scan cache already covers the archive (equal or richer).
			continue
		}
		// Scan is behind the archive. If the scan is a faithful prefix of the
		// archive stream, append only the tail (cheap, preserves scan details).
		cutoff := scanLastMs[nid]
		cutIdx := -1
		for i, ev := range archiveEvents {
			if ev.TimestampMs == cutoff {
				cutIdx = i
				break
			}
		}
		if cutIdx >= 0 && eventsTotal(archiveEvents[:cutIdx+1]) == scanTotal[nid] {
			tail := archiveEvents[cutIdx+1:]
			if len(tail) > 0 {
				merged := append(append([]reqEvent(nil), scanEvents...), tail...)
				snap.eventsByNative[nid] = merged
			}
			snap.health.ArchiveUsedFiles++
			continue
		}
		// Scan did not register the archive's cumulative path (e.g. scan stopped
		// mid-session in a way timestamps cannot align). Trust the complete
		// archive for this native session.
		snap.eventsByNative[nid] = archiveEvents
		snap.health.ArchiveUsedFiles++
		snap.health.StaleCacheRefs++
	}

	if snap.health.ArchiveFiles > 0 {
		snap.health.Warnings = append(snap.health.Warnings, fmt.Sprintf("已扫描 Codex 归档目录：%d 个会话文件，其中 %d 个补全了 T3 扫描缓存未覆盖的数据", snap.health.ArchiveFiles, snap.health.ArchiveUsedFiles))
	}
	if snap.health.StaleCacheRefs > 0 {
		snap.health.Warnings = append(snap.health.Warnings, fmt.Sprintf("%d 个会话的扫描缓存落后于归档文件，已用归档完整数据替代", snap.health.StaleCacheRefs))
	}
	return nil
}

// loadLiveSessions merges the actively written Codex rollout files into the
// snapshot.  T3's scan cache is periodically flushed and can lag by minutes;
// reading the rollout files here keeps totals current.  The live stream is
// authoritative whenever it is richer than the scan/archive baseline, so
// stale or internally incomplete scan rows neither lose nor double count.
func loadLiveSessions(snap *snapshot) error {
	if snap.paths.CodexSessions == "" {
		return nil
	}
	files := codexLiveJsonlFiles(snap.paths.CodexSessions)
	snap.health.LiveFiles = len(files)
	chosen := make(map[string]string)
	chosenSize := make(map[string]int64)
	for _, f := range files {
		nid := sessionIDFromRolloutPath(f)
		if nid == "" {
			continue
		}
		info, err := os.Stat(f)
		if err != nil {
			continue
		}
		if _, ok := chosen[nid]; !ok || info.Size() > chosenSize[nid] {
			chosen[nid] = f
			chosenSize[nid] = info.Size()
		}
	}
	for nid, f := range chosen {
		if snap.rolloutFiles[nid] == "" {
			snap.rolloutFiles[nid] = f
		}
	}
	ids := make([]string, 0, len(chosen))
	for nid := range chosen {
		ids = append(ids, nid)
	}
	sort.Strings(ids)

	for _, nid := range ids {
		path := chosen[nid]
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		if mt := info.ModTime().UnixMilli(); mt > snap.health.LiveNewestMs {
			snap.health.LiveNewestMs = mt
		}
		liveEvents, models, perr := parseCodexRolloutCached(path, snap.parseCache)
		if perr != nil {
			snap.warnings = append(snap.warnings, fmt.Sprintf("解析活动 rollout 失败 %s: %v", filepath.Base(path), perr))
			continue
		}
		if ce := snap.parseCache[path]; ce != nil && ce.Cwd != "" && snap.rolloutCwd[nid] == "" {
			snap.rolloutCwd[nid] = ce.Cwd
		}
		if len(liveEvents) == 0 {
			continue
		}
		if len(models) > 0 {
			if _, ok := snap.modelFallback[nid]; !ok {
				snap.modelFallback[nid] = models[0]
			}
		}
		base := snap.eventsByNative[nid]
		if len(base) == 0 {
			snap.eventsByNative[nid] = liveEvents
			snap.health.LiveUsedFiles++
			continue
		}
		liveTotal := eventsTotal(liveEvents)
		baseTotal := eventsTotal(base)
		if liveTotal <= baseTotal {
			continue
		}
		// The live rollout is the complete, authoritative per-request stream.
		// T3's scan cache can both lag and occasionally miss rows inside a
		// session, so replacing the baseline with the richer live stream keeps
		// the totals exact without double counting.
		snap.eventsByNative[nid] = liveEvents
		snap.health.LiveUsedFiles++
	}
	if snap.health.LiveFiles > 0 && snap.health.LiveUsedFiles > 0 {
		snap.health.Warnings = append(snap.health.Warnings, fmt.Sprintf("已合并 Codex 活动会话：%d 个文件中 %d 个补全/更新了扫描缓存未覆盖的数据", snap.health.LiveFiles, snap.health.LiveUsedFiles))
	}
	return nil
}

// liveTailFromOffset parses only the new suffix of an uncompressed rollout.
// It is exposed for tests and for callers that already have a parsed prefix.

func eventsTotal(events []reqEvent) int64 {
	var t int64
	for _, ev := range events {
		t += ev.UncachedInput + ev.CachedInput + ev.CacheWrite + ev.Output
	}
	return t
}

// mergeAntigravityRecords mimics T3 Code's resolveCandidates: candidates that
// share any identity key are unioned, and each merged group reports the max of
// every token dimension instead of the sum. Output order follows first-seen.
func mergeAntigravityRecords(records []agyRecord) []agyRecord {
	if len(records) == 0 {
		return nil
	}
	parent := make([]int, len(records))
	for i := range parent {
		parent[i] = i
	}
	find := func(i int) int {
		root := i
		for parent[root] != root {
			root = parent[root]
		}
		for parent[i] != root {
			i, parent[i] = parent[i], root
		}
		return root
	}
	union := func(a, b int) int {
		ra, rb := find(a), find(b)
		if ra == rb {
			return ra
		}
		if ra < rb {
			parent[rb] = ra
			return ra
		}
		parent[ra] = rb
		return rb
	}

	identity := make(map[string]int, len(records))
	for i, rec := range records {
		for _, key := range rec.keys {
			if j, ok := identity[key]; ok {
				union(i, j)
				continue
			}
			identity[key] = i
		}
	}

	type bucket struct {
		rec agyRecord
	}
	buckets := make(map[int]*bucket, len(records))
	var order []int
	for i, rec := range records {
		root := find(i)
		b, ok := buckets[root]
		if !ok {
			buckets[root] = &bucket{rec: rec}
			order = append(order, root)
			continue
		}
		merged := &b.rec
		if rec.modelQuality > merged.modelQuality {
			merged.model = rec.model
			merged.modelQuality = rec.modelQuality
		}
		if rec.timestampQuality > merged.timestampQuality ||
			(rec.timestampQuality == merged.timestampQuality && rec.timestampMs < merged.timestampMs) {
			merged.timestampMs = rec.timestampMs
			merged.timestampQuality = rec.timestampQuality
		}
		merged.uncachedInput = maxInt64(merged.uncachedInput, rec.uncachedInput)
		merged.cachedInput = maxInt64(merged.cachedInput, rec.cachedInput)
		merged.cacheWrite = maxInt64(merged.cacheWrite, rec.cacheWrite)
		merged.output = maxInt64(merged.output, rec.output)
		merged.reasoning = maxInt64(merged.reasoning, rec.reasoning)
	}

	out := make([]agyRecord, 0, len(order))
	for _, root := range order {
		b := buckets[root]
		b.rec.keys = nil
		out = append(out, b.rec)
	}
	return out
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func toInt64(v any) int64 {
	switch x := v.(type) {
	case float64:
		return int64(x)
	case int64:
		return x
	case int:
		return int64(x)
	case json.Number:
		n, _ := x.Int64()
		return n
	case string:
		n, _ := strconv.ParseInt(x, 10, 64)
		return n
	default:
		return 0
	}
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// Query aggregates usage data according to FilterParams.
func (s *Store) Query(params FilterParams, now time.Time) (*DashboardData, error) {
	if err := s.Refresh(false); err != nil {
		return nil, err
	}
	s.mu.RLock()
	snap := s.snap
	s.mu.RUnlock()
	if snap == nil {
		return &DashboardData{
			GeneratedAtMs: now.UnixMilli(),
			UserDataDir:   s.userDataDir,
			DataSources:   s.dataSources(),
		}, nil
	}

	sinceMs, untilMs, rangeLabel, err := resolveTimeRange(params, now)
	if err != nil {
		return nil, err
	}
	queryLower := strings.ToLower(strings.TrimSpace(params.Query))

	res := &DashboardData{
		GeneratedAtMs: now.UnixMilli(),
		RangeLabel:    rangeLabel,
		SinceMs:       sinceMs,
		UntilMs:       untilMs,
		UserDataDir:   s.userDataDir,
		DataSources:   s.dataSources(),
		Health:        snap.health,
		Warnings:      append([]string(nil), snap.warnings...),
	}
	// Surface a stale T3 scan cache instead of presenting old totals as fresh.
	// A cache untouched for more than 3 minutes is likely waiting for T3 to
	// finish a scan sweep while new usage keeps arriving in rollout files.
	res.Health.DataUpdatedMs = res.Health.ScanCacheUpdatedMs
	if res.Health.LiveNewestMs > res.Health.DataUpdatedMs {
		res.Health.DataUpdatedMs = res.Health.LiveNewestMs
	}
	if res.Health.ArchiveNewestMs > res.Health.DataUpdatedMs {
		res.Health.DataUpdatedMs = res.Health.ArchiveNewestMs
	}
	// The scan-cache stale warning only applies when live rollouts were not
	// merged; once live data is available the displayed totals are current.
	if res.Health.LiveUsedFiles == 0 && res.Health.ScanCacheUpdatedMs > 0 && now.UnixMilli()-res.Health.ScanCacheUpdatedMs > 3*60*1000 {
		res.Health.ScanCacheStale = true
	}
	var includeArchive = true
	if params.IncludeArchive != nil {
		includeArchive = *params.IncludeArchive
	}
	fullSessionScope := true
	if params.FullSessionScope != nil {
		fullSessionScope = *params.FullSessionScope
	}
	includeGeminiWebMCP := true
	if params.IncludeGeminiWebMCP != nil {
		includeGeminiWebMCP = *params.IncludeGeminiWebMCP
	}
	activeEvents := snap.eventsByNative
	if !includeArchive {
		activeEvents = snap.scanEventsOnly
	}

	// Track which nativeIDs are claimed by any known thread
	claimedNative := make(map[string]struct{})
	for _, t := range snap.threads {
		for _, nid := range t.NativeIDs {
			claimedNative[nid] = struct{}{}
		}
	}

	projectSet := make(map[string]struct{})
	modelAgg := make(map[string]*ModelUsage)
	modelThreadSeen := make(map[string]map[string]struct{})
	modelSideChatSeen := make(map[string]map[string]struct{})
	modelSubSeen := make(map[string]map[string]struct{})
	var trendEvents []reqEvent

	recordModel := func(model, provider, ownerID, kind string, ev reqEvent) {
		trendEvents = append(trendEvents, ev)
		mu, ok := modelAgg[model]
		if !ok {
			mu = &ModelUsage{Model: model, Provider: provider}
			modelAgg[model] = mu
		}
		mu.Stats.Add(ev.UncachedInput, ev.CachedInput, ev.CacheWrite, ev.Output, ev.Reasoning)
		var seen map[string]map[string]struct{}
		switch kind {
		case "sub":
			seen = modelSubSeen
			if seen[model] == nil {
				seen[model] = make(map[string]struct{})
			}
			if _, ok := seen[model][ownerID]; !ok {
				seen[model][ownerID] = struct{}{}
				mu.SubtaskCount++
			}
		case "side":
			seen = modelSideChatSeen
			if seen[model] == nil {
				seen[model] = make(map[string]struct{})
			}
			if _, ok := seen[model][ownerID]; !ok {
				seen[model][ownerID] = struct{}{}
				mu.SideChatCount++
			}
		default:
			seen = modelThreadSeen
			if seen[model] == nil {
				seen[model] = make(map[string]struct{})
			}
			if _, ok := seen[model][ownerID]; !ok {
				seen[model][ownerID] = struct{}{}
				mu.ThreadCount++
			}
		}
	}

	normProjectFilter := normalizeWorkspacePath(params.Project)
	sourceFilter := strings.ToLower(strings.TrimSpace(params.Source))

	// Build root threads (threads that are NOT a child of another thread)
	for tid, t := range snap.threads {
		if _, isChild := snap.parentByChild[tid]; isChild {
			continue
		}
		if t.IsEstimated && !includeGeminiWebMCP {
			continue
		}
		srcKind, srcLabel, canOpen, canPreview, availHint := classifyRawThread(t, snap)
		if sourceFilter != "" && srcKind != sourceFilter {
			continue
		}
		// A side chat whose parent is missing or deleted still needs to surface
		// so its usage is not lost; it is flagged instead of silently dropped.
		orphanSideChat := t.SideChat
		if t.WorkspaceRoot != "" {
			projectSet[t.WorkspaceRoot] = struct{}{}
		}
		if normProjectFilter != "" && !strings.EqualFold(normalizeWorkspacePath(t.WorkspaceRoot), normProjectFilter) {
			continue
		}

		var tree assembledThreadTree
		var fullLifetimePtr *TokenStats
		var windowPtr *TokenStats
		var rootMatched bool

		if queryLower != "" && fullSessionScope {
			tree = assembleThreadTree(tid, t, activeEvents, snap, 0, 0, "")
			if tree.totalStats.Requests == 0 {
				continue
			}
			var matched bool
			matched, rootMatched = applyQueryHighlight(queryLower, t, &tree)
			if !matched {
				continue
			}
			fullCopy := tree.totalStats
			fullLifetimePtr = &fullCopy
			if sinceMs > 0 || untilMs > 0 {
				winTree := assembleThreadTree(tid, t, activeEvents, snap, sinceMs, untilMs, "")
				winCopy := winTree.totalStats
				windowPtr = &winCopy
			}
		} else {
			tree = assembleThreadTree(tid, t, activeEvents, snap, sinceMs, untilMs, params.Model)
			if tree.totalStats.Requests == 0 {
				continue
			}
			if queryLower != "" {
				var matched bool
				matched, rootMatched = applyQueryHighlight(queryLower, t, &tree)
				if !matched {
					continue
				}
			}
		}

		// Record parent self, side chat and subagent events to global model stats after query filter
		for _, ev := range tree.selfEvents {
			recordModel(ev.Model, ev.Provider, t.ThreadID, "self", ev)
		}
		for _, grp := range tree.sideEventGroups {
			for _, ev := range grp.events {
				recordModel(ev.Model, ev.Provider, grp.id, "side", ev)
			}
		}
		for _, grp := range tree.subEventGroups {
			for _, ev := range grp.events {
				recordModel(ev.Model, ev.Provider, grp.id, "sub", ev)
			}
		}

		sort.Slice(tree.sideUsages, func(i, j int) bool {
			return tree.sideUsages[i].Stats.Total > tree.sideUsages[j].Stats.Total
		})
		sort.Slice(tree.subUsages, func(i, j int) bool {
			return tree.subUsages[i].Stats.Total > tree.subUsages[j].Stats.Total
		})

		allModels := make([]string, 0, len(tree.allModelsSet))
		for m := range tree.allModelsSet {
			allModels = append(allModels, m)
		}
		sort.Strings(allModels)

		title := strings.TrimSpace(t.Title)
		if title == "" {
			title = "未命名会话 " + shortID(t.ThreadID)
		}
		if orphanSideChat {
			title = "[侧聊] " + title
		}

		res.Threads = append(res.Threads, ThreadUsage{
			ThreadID:          t.ThreadID,
			Title:             title,
			ProjectID:         t.ProjectID,
			ProjectTitle:      t.ProjectTitle,
			WorkspaceRoot:     t.WorkspaceRoot,
			Provider:          t.Provider,
			CreatedAt:         t.CreatedAt,
			UpdatedAt:         t.UpdatedAt,
			LastActiveMs:      tree.lastActive,
			IsSideChat:        orphanSideChat,
			IsOrca:            t.IsOrca,
			IsEstimated:       t.IsEstimated,
			SourceKind:        srcKind,
			SourceLabel:       srcLabel,
			CanOpen:           canOpen,
			CanPreview:        canPreview,
			AvailabilityHint:  availHint,
			SearchMatched:     rootMatched,
			Models:            allModels,
			SelfModels:        tree.selfModels,
			SelfModelStats:    tree.selfModelStats,
			SelfStats:         tree.selfStats,
			SideChatsStats:    tree.sideTotal,
			SubagentsStats:    tree.subTotal,
			TotalStats:        tree.totalStats,
			FullLifetimeStats: fullLifetimePtr,
			WindowStats:       windowPtr,
			SideChats:         tree.sideUsages,
			Subagents:         tree.subUsages,
		})
		res.Summary.Merge(tree.totalStats)
		if orphanSideChat {
			res.UnlinkedCount++
		} else {
			res.LinkedCount++
		}
		res.SideChatCount += len(tree.sideUsages)
		res.SubagentCount += len(tree.subUsages)
	}

	// Optionally include unlinked sessions (CLI / deleted threads / external sessions)
	if params.IncludeUnlinked && params.Project == "" {
		for nid, events := range activeEvents {
			if _, claimed := claimedNative[nid]; claimed {
				continue
			}
			evSince, evUntil, modelFilter := sinceMs, untilMs, params.Model
			if queryLower != "" && fullSessionScope {
				evSince, evUntil, modelFilter = 0, 0, ""
			}
			var filtered []reqEvent
			var lastMs int64
			var st TokenStats
			var winSt TokenStats
			provider := ""
			for _, ev := range events {
				if ev.TimestampMs < evSince || (evUntil > 0 && ev.TimestampMs > evUntil) {
					continue
				}
				if modelFilter != "" && ev.Model != modelFilter {
					continue
				}
				filtered = append(filtered, ev)
				st.Add(ev.UncachedInput, ev.CachedInput, ev.CacheWrite, ev.Output, ev.Reasoning)
				if ev.TimestampMs > lastMs {
					lastMs = ev.TimestampMs
				}
				if provider == "" {
					provider = ev.Provider
				}
				if ev.TimestampMs >= sinceMs && (untilMs <= 0 || ev.TimestampMs <= untilMs) {
					winSt.Add(ev.UncachedInput, ev.CachedInput, ev.CacheWrite, ev.Output, ev.Reasoning)
				}
			}
			if st.Requests == 0 {
				continue
			}
			models, modelStats := buildModelList(filtered)
			mSet := make(map[string]struct{}, len(models))
			for _, m := range models {
				mSet[m] = struct{}{}
			}
			label := snap.nativeLabel[nid]
			deletedTitle, wasDeletedT3 := snap.deletedT3ByNative[nid]
			_, hasRollout := snap.rolloutFiles[nid]
			srcKind, srcLabel, availHint := classifyUnlinkedNative(provider, wasDeletedT3, hasRollout)
			if sourceFilter != "" && srcKind != sourceFilter {
				continue
			}
			if label == "" {
				if deletedTitle != "" {
					label = deletedTitle
				} else {
					label = "外部/历史会话 " + shortID(nid)
				}
			}
			if queryLower != "" && !matchesQuery(queryLower, label, nid, "", mSet, nil, nil) {
				continue
			}
			for _, ev := range filtered {
				recordModel(ev.Model, ev.Provider, nid, "self", ev)
			}
			var fullPtr, winPtr *TokenStats
			if queryLower != "" && fullSessionScope {
				fc := st
				fullPtr = &fc
				if sinceMs > 0 || untilMs > 0 {
					wc := winSt
					winPtr = &wc
				}
			}
			res.Threads = append(res.Threads, ThreadUsage{
				ThreadID:          nid,
				Title:             "[未关联] " + label,
				Provider:          provider,
				LastActiveMs:      lastMs,
				IsUnlinked:        true,
				SourceKind:        srcKind,
				SourceLabel:       srcLabel,
				CanOpen:           false,
				CanPreview:        hasRollout,
				AvailabilityHint:  availHint,
				SearchMatched:     queryLower != "",
				Models:            models,
				SelfModels:        models,
				SelfModelStats:    modelStats,
				SelfStats:         st,
				TotalStats:        st,
				FullLifetimeStats: fullPtr,
				WindowStats:       winPtr,
			})
			res.Summary.Merge(st)
			res.UnlinkedCount++
		}
	}

	// Sort projects
	for p := range projectSet {
		res.Projects = append(res.Projects, p)
	}
	sort.Strings(res.Projects)

	// Sort models by total desc
	for _, m := range modelAgg {
		res.Models = append(res.Models, *m)
	}
	sort.Slice(res.Models, func(i, j int) bool {
		return res.Models[i].Stats.Total > res.Models[j].Stats.Total
	})

	// Sort threads
	sort.Slice(res.Threads, func(i, j int) bool {
		a, b := res.Threads[i], res.Threads[j]
		switch params.SortBy {
		case "uncached":
			if a.TotalStats.UncachedInput != b.TotalStats.UncachedInput {
				return a.TotalStats.UncachedInput > b.TotalStats.UncachedInput
			}
		case "output":
			if a.TotalStats.Output != b.TotalStats.Output {
				return a.TotalStats.Output > b.TotalStats.Output
			}
		case "recent":
			if a.LastActiveMs != b.LastActiveMs {
				return a.LastActiveMs > b.LastActiveMs
			}
		default:
			if a.TotalStats.Total != b.TotalStats.Total {
				return a.TotalStats.Total > b.TotalStats.Total
			}
		}
		return a.LastActiveMs > b.LastActiveMs
	})

	res.Trend = buildTokenTrend(params, sinceMs, untilMs, now, trendEvents)

	return res, nil
}

type groupedEvents struct {
	id     string
	events []reqEvent
}

type assembledThreadTree struct {
	selfEvents      []reqEvent
	selfModels      []string
	selfModelStats  []ModelUsage
	selfStats       TokenStats
	sideEventGroups []groupedEvents
	sideUsages      []SideChatUsage
	sideTotal       TokenStats
	subEventGroups  []groupedEvents
	subUsages       []SubagentUsage
	subTotal        TokenStats
	totalStats      TokenStats
	allModelsSet    map[string]struct{}
	lastActive      int64
}

func buildModelList(events []reqEvent) ([]string, []ModelUsage) {
	byModel := make(map[string]*ModelUsage)
	for _, ev := range events {
		m, ok := byModel[ev.Model]
		if !ok {
			m = &ModelUsage{Model: ev.Model, Provider: ev.Provider}
			byModel[ev.Model] = m
		}
		m.Stats.Add(ev.UncachedInput, ev.CachedInput, ev.CacheWrite, ev.Output, ev.Reasoning)
	}
	list := make([]ModelUsage, 0, len(byModel))
	for _, m := range byModel {
		list = append(list, *m)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Stats.Total != list[j].Stats.Total {
			return list[i].Stats.Total > list[j].Stats.Total
		}
		return list[i].Model < list[j].Model
	})
	names := make([]string, len(list))
	for i, m := range list {
		names[i] = m.Model
	}
	return names, list
}

func collectEventsWindow(nativeIDs []string, activeEvents map[string][]reqEvent, sinceMs, untilMs int64, modelFilter string) ([]reqEvent, int64) {
	var out []reqEvent
	var lastMs int64
	for _, nid := range nativeIDs {
		for _, ev := range activeEvents[nid] {
			if ev.TimestampMs < sinceMs || (untilMs > 0 && ev.TimestampMs > untilMs) {
				continue
			}
			if modelFilter != "" && ev.Model != modelFilter {
				continue
			}
			out = append(out, ev)
			if ev.TimestampMs > lastMs {
				lastMs = ev.TimestampMs
			}
		}
	}
	return out, lastMs
}

func assembleThreadTree(
	tid string,
	t *rawThread,
	activeEvents map[string][]reqEvent,
	snap *snapshot,
	sinceMs, untilMs int64,
	modelFilter string,
) assembledThreadTree {
	tree := assembledThreadTree{
		allModelsSet: make(map[string]struct{}),
	}

	selfEvents, selfLast := collectEventsWindow(t.NativeIDs, activeEvents, sinceMs, untilMs, modelFilter)
	tree.selfEvents = selfEvents
	for _, ev := range selfEvents {
		tree.selfStats.Add(ev.UncachedInput, ev.CachedInput, ev.CacheWrite, ev.Output, ev.Reasoning)
	}
	tree.selfModels, tree.selfModelStats = buildModelList(selfEvents)
	tree.lastActive = selfLast
	for _, m := range tree.selfModels {
		tree.allModelsSet[m] = struct{}{}
	}

	// Collect side chats owned by this thread.
	sideVisited := map[string]bool{tid: true}
	sideQueue := append([]string(nil), snap.sideChatsByParent[tid]...)
	for len(sideQueue) > 0 {
		sideID := sideQueue[0]
		sideQueue = sideQueue[1:]
		if sideVisited[sideID] {
			continue
		}
		sideVisited[sideID] = true
		st, ok := snap.threads[sideID]
		if !ok {
			continue
		}
		sideQueue = append(sideQueue, snap.sideChatsByParent[sideID]...)

		var sideNativeIDs []string
		sideNativeIDs = append(sideNativeIDs, st.NativeIDs...)
		sideTitle := strings.TrimSpace(st.Title)
		if sideTitle == "" {
			sideTitle = "侧聊 " + shortID(sideID)
		}

		innerVisited := map[string]bool{sideID: true}
		innerQueue := append([]rawSubagent(nil), snap.childrenByParent[sideID]...)
		for len(innerQueue) > 0 {
			sub := innerQueue[0]
			innerQueue = innerQueue[1:]
			if sub.ChildThreadID == "" || innerVisited[sub.ChildThreadID] {
				continue
			}
			innerVisited[sub.ChildThreadID] = true
			innerQueue = append(innerQueue, snap.childrenByParent[sub.ChildThreadID]...)
			if ct := snap.threads[sub.ChildThreadID]; ct != nil {
				if _, ok := sideChatParent(ct, snap); !ok {
					sideNativeIDs = append(sideNativeIDs, ct.NativeIDs...)
				}
			}
		}

		sideEvents, sideLast := collectEventsWindow(sideNativeIDs, activeEvents, sinceMs, untilMs, modelFilter)
		var sst TokenStats
		for _, ev := range sideEvents {
			sst.Add(ev.UncachedInput, ev.CachedInput, ev.CacheWrite, ev.Output, ev.Reasoning)
		}
		if sst.Requests == 0 {
			if modelFilter != "" || tree.selfStats.Requests == 0 {
				continue
			}
		}
		sModels, sModelStats := buildModelList(sideEvents)
		for _, m := range sModels {
			tree.allModelsSet[m] = struct{}{}
		}
		if sideLast > tree.lastActive {
			tree.lastActive = sideLast
		}
		tree.sideTotal.Merge(sst)
		_, _, sideCanOpen, sideCanPreview, sideHint := classifyRawThread(st, snap)
		tree.sideUsages = append(tree.sideUsages, SideChatUsage{
			Kind:             "side_chat",
			ThreadID:         sideID,
			Title:            sideTitle,
			Provider:         st.Provider,
			LastActiveMs:     sideLast,
			CanOpen:          sideCanOpen,
			CanPreview:       sideCanPreview,
			AvailabilityHint: sideHint,
			Models:           sModels,
			ModelStats:       sModelStats,
			Stats:            sst,
		})
		tree.sideEventGroups = append(tree.sideEventGroups, groupedEvents{id: sideID, events: sideEvents})
	}

	// Collect subagents (direct + nested if any, with cycle guard).
	visited := map[string]bool{tid: true}
	subQueue := append([]rawSubagent(nil), snap.childrenByParent[tid]...)
	for len(subQueue) > 0 {
		sub := subQueue[0]
		subQueue = subQueue[1:]
		if sub.ChildThreadID != "" {
			if visited[sub.ChildThreadID] || (snap.threads[sub.ChildThreadID] != nil && snap.threads[sub.ChildThreadID].SideChat) {
				continue
			}
			visited[sub.ChildThreadID] = true
			subQueue = append(subQueue, snap.childrenByParent[sub.ChildThreadID]...)
		}
		var childNativeIDs []string
		childTitle := "子任务 " + shortID(sub.SubagentID)
		if ct, ok := snap.threads[sub.ChildThreadID]; ok {
			if !sideVisited[sub.ChildThreadID] {
				childNativeIDs = ct.NativeIDs
			}
			if strings.TrimSpace(ct.Title) != "" {
				childTitle = ct.Title
			}
		}
		subEvents, subLast := collectEventsWindow(childNativeIDs, activeEvents, sinceMs, untilMs, modelFilter)
		var st TokenStats
		for _, ev := range subEvents {
			st.Add(ev.UncachedInput, ev.CachedInput, ev.CacheWrite, ev.Output, ev.Reasoning)
		}
		if st.Requests == 0 {
			if modelFilter != "" || tree.selfStats.Requests == 0 {
				continue
			}
		}
		subModels, subModelStats := buildModelList(subEvents)
		for _, m := range subModels {
			tree.allModelsSet[m] = struct{}{}
		}
		if subLast > tree.lastActive {
			tree.lastActive = subLast
		}
		tree.subTotal.Merge(st)
		subCanOpen, subCanPreview, subHint := false, false, "无子会话记录"
		if ct, ok := snap.threads[sub.ChildThreadID]; ok && ct != nil {
			_, _, subCanOpen, subCanPreview, subHint = classifyRawThread(ct, snap)
		}
		tree.subUsages = append(tree.subUsages, SubagentUsage{
			Kind:             "subagent",
			SubagentID:       sub.SubagentID,
			ChildThreadID:    sub.ChildThreadID,
			Title:            childTitle,
			Provider:         sub.Provider,
			Status:           sub.Status,
			StartedAt:        sub.StartedAt,
			CompletedAt:      sub.CompletedAt,
			LastActiveMs:     subLast,
			CanOpen:          subCanOpen,
			CanPreview:       subCanPreview,
			AvailabilityHint: subHint,
			Models:           subModels,
			ModelStats:       subModelStats,
			Stats:            st,
		})
		tree.subEventGroups = append(tree.subEventGroups, groupedEvents{id: sub.SubagentID, events: subEvents})
	}

	tree.totalStats.Merge(tree.selfStats)
	tree.totalStats.Merge(tree.sideTotal)
	tree.totalStats.Merge(tree.subTotal)
	return tree
}

func applyQueryHighlight(q string, t *rawThread, tree *assembledThreadTree) (anyMatched bool, rootSelfMatched bool) {
	if strings.Contains(strings.ToLower(t.Title), q) ||
		strings.Contains(strings.ToLower(t.ThreadID), q) ||
		strings.Contains(strings.ToLower(t.WorkspaceRoot), q) ||
		strings.Contains(strings.ToLower(t.SourceLabel), q) {
		rootSelfMatched = true
		anyMatched = true
	}
	for _, m := range tree.selfModels {
		if strings.Contains(strings.ToLower(m), q) {
			rootSelfMatched = true
			anyMatched = true
			break
		}
	}
	for i := range tree.sideUsages {
		s := &tree.sideUsages[i]
		hit := strings.Contains(strings.ToLower(s.Title), q) || strings.Contains(strings.ToLower(s.ThreadID), q)
		if !hit {
			for _, m := range s.Models {
				if strings.Contains(strings.ToLower(m), q) {
					hit = true
					break
				}
			}
		}
		if hit {
			s.SearchMatched = true
			anyMatched = true
		}
	}
	for i := range tree.subUsages {
		s := &tree.subUsages[i]
		hit := strings.Contains(strings.ToLower(s.Title), q) ||
			strings.Contains(strings.ToLower(s.ChildThreadID), q) ||
			strings.Contains(strings.ToLower(s.SubagentID), q)
		if !hit {
			for _, m := range s.Models {
				if strings.Contains(strings.ToLower(m), q) {
					hit = true
					break
				}
			}
		}
		if hit {
			s.SearchMatched = true
			anyMatched = true
		}
	}
	return anyMatched, rootSelfMatched
}

func matchesQuery(q, title, tid, ws string, models map[string]struct{}, subs []SubagentUsage, sides []SideChatUsage) bool {
	if strings.Contains(strings.ToLower(title), q) ||
		strings.Contains(strings.ToLower(tid), q) ||
		strings.Contains(strings.ToLower(ws), q) {
		return true
	}
	for m := range models {
		if strings.Contains(strings.ToLower(m), q) {
			return true
		}
	}
	for _, s := range subs {
		if strings.Contains(strings.ToLower(s.Title), q) ||
			strings.Contains(strings.ToLower(s.ChildThreadID), q) {
			return true
		}
	}
	for _, s := range sides {
		if strings.Contains(strings.ToLower(s.Title), q) ||
			strings.Contains(strings.ToLower(s.ThreadID), q) {
			return true
		}
	}
	return false
}

func resolveTimeRange(params FilterParams, now time.Time) (sinceMs int64, untilMs int64, label string, err error) {
	r := params.Range
	if strings.EqualFold(strings.TrimSpace(r), "custom") {
		return resolveCustomRange(params, now)
	}
	loc := now.Location()
	startOfToday := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	switch strings.ToLower(strings.TrimSpace(r)) {
	case "today":
		return startOfToday.UnixMilli(), now.UnixMilli(), "今天", nil
	case "yesterday":
		yStart := startOfToday.AddDate(0, 0, -1)
		yEnd := startOfToday.Add(-time.Millisecond)
		return yStart.UnixMilli(), yEnd.UnixMilli(), "昨天", nil
	case "7d":
		return now.Add(-7 * 24 * time.Hour).UnixMilli(), now.UnixMilli(), "近 7 天", nil
	case "30d":
		return now.Add(-30 * 24 * time.Hour).UnixMilli(), now.UnixMilli(), "近 30 天", nil
	case "all":
		return 0, 0, "全部", nil
	default:
		return now.Add(-24 * time.Hour).UnixMilli(), now.UnixMilli(), "过去 24 小时", nil
	}
}

// resolveCustomRange honours explicit SinceMs/UntilMs (UTC ms). A zero UntilMs
// means "up to now"; both ends are inclusive.
func resolveCustomRange(params FilterParams, now time.Time) (int64, int64, string, error) {
	since, until := params.SinceMs, params.UntilMs
	if since <= 0 {
		return 0, 0, "", fmt.Errorf("自定义时间范围缺少起始时间")
	}
	if until <= 0 {
		until = now.UnixMilli()
	}
	if until < since {
		return 0, 0, "", fmt.Errorf("自定义时间范围的结束时间早于起始时间")
	}
	loc := now.Location()
	labelEnd := "至今"
	if until < now.UnixMilli() {
		labelEnd = formatRangeTime(until, loc, true)
	}
	label := "自定义 " + formatRangeTime(since, loc, false) + " ~ " + labelEnd
	return since, until, label, nil
}

func formatRangeTime(ms int64, loc *time.Location, endOfDay bool) string {
	t := time.UnixMilli(ms).In(loc)
	if t.Hour() == 0 && t.Minute() == 0 {
		return t.Format("2006-01-02")
	}
	if endOfDay && t.Hour() == 23 && t.Minute() == 59 {
		return t.Format("2006-01-02")
	}
	return t.Format("2006-01-02 15:04")
}
