package usage

// TokenStats holds normalized token counts across all providers.
// Total = UncachedInput + CachedInput + CacheWrite + Output.
// InputTotal = UncachedInput + CachedInput.
type TokenStats struct {
	Total         int64 `json:"total"`
	InputTotal    int64 `json:"inputTotal"`
	UncachedInput int64 `json:"uncachedInput"`
	CachedInput   int64 `json:"cachedInput"`
	CacheWrite    int64 `json:"cacheWrite"`
	Output        int64 `json:"output"`
	Reasoning     int64 `json:"reasoning"`
	Requests      int   `json:"requests"`
}

func (s *TokenStats) Add(uncached, cached, cacheWrite, output, reasoning int64) {
	s.UncachedInput += uncached
	s.CachedInput += cached
	s.CacheWrite += cacheWrite
	s.Output += output
	s.Reasoning += reasoning
	s.InputTotal = s.UncachedInput + s.CachedInput
	s.Total = s.UncachedInput + s.CachedInput + s.CacheWrite + s.Output
	s.Requests++
}

func (s *TokenStats) Merge(other TokenStats) {
	s.UncachedInput += other.UncachedInput
	s.CachedInput += other.CachedInput
	s.CacheWrite += other.CacheWrite
	s.Output += other.Output
	s.Reasoning += other.Reasoning
	s.InputTotal = s.UncachedInput + s.CachedInput
	s.Total = s.UncachedInput + s.CachedInput + s.CacheWrite + s.Output
	s.Requests += other.Requests
}

type ModelUsage struct {
	Model         string     `json:"model"`
	Provider      string     `json:"provider"`
	Stats         TokenStats `json:"stats"`
	ThreadCount   int        `json:"threadCount"`
	SideChatCount int        `json:"sideChatCount"`
	SubtaskCount  int        `json:"subtaskCount"`
}

type SubagentUsage struct {
	Kind             string       `json:"kind"` // "subagent"
	SubagentID       string       `json:"subagentId"`
	ChildThreadID    string       `json:"childThreadId"`
	Title            string       `json:"title"`
	Provider         string       `json:"provider"`
	Status           string       `json:"status"`
	StartedAt        string       `json:"startedAt"`
	CompletedAt      string       `json:"completedAt"`
	LastActiveMs     int64        `json:"lastActiveMs"`
	SearchMatched    bool         `json:"searchMatched,omitempty"`
	CanOpen          bool         `json:"canOpen"`
	CanPreview       bool         `json:"canPreview"`
	AvailabilityHint string       `json:"availabilityHint,omitempty"`
	Models           []string     `json:"models"`
	ModelStats       []ModelUsage `json:"modelStats"`
	Stats            TokenStats   `json:"stats"`
}

// SideChatUsage is a forked side conversation owned by a main thread. It keeps
// its own provider threads / native sessions, so it is aggregated separately
// from subagents while still rolling up into the parent thread's totals.
type SideChatUsage struct {
	Kind             string       `json:"kind"` // "side_chat"
	ThreadID         string       `json:"threadId"`
	Title            string       `json:"title"`
	Provider         string       `json:"provider"`
	Orphan           bool         `json:"orphan,omitempty"`
	LastActiveMs     int64        `json:"lastActiveMs"`
	SearchMatched    bool         `json:"searchMatched,omitempty"`
	CanOpen          bool         `json:"canOpen"`
	CanPreview       bool         `json:"canPreview"`
	AvailabilityHint string       `json:"availabilityHint,omitempty"`
	Models           []string     `json:"models"`
	ModelStats       []ModelUsage `json:"modelStats"`
	Stats            TokenStats   `json:"stats"`
}

type ThreadUsage struct {
	ThreadID          string          `json:"threadId"`
	Title             string          `json:"title"`
	ProjectID         string          `json:"projectId"`
	ProjectTitle      string          `json:"projectTitle"`
	WorkspaceRoot     string          `json:"workspaceRoot"`
	Provider          string          `json:"provider"`
	CreatedAt         string          `json:"createdAt"`
	UpdatedAt         string          `json:"updatedAt"`
	LastActiveMs      int64           `json:"lastActiveMs"`
	IsUnlinked        bool            `json:"isUnlinked,omitempty"`
	IsSideChat        bool            `json:"isSideChat,omitempty"`
	IsOrca            bool            `json:"isOrca,omitempty"`
	IsEstimated       bool            `json:"isEstimated,omitempty"`
	SourceKind        string          `json:"sourceKind,omitempty"`
	SourceLabel       string          `json:"sourceLabel,omitempty"`
	CanOpen           bool            `json:"canOpen"`
	CanPreview        bool            `json:"canPreview"`
	AvailabilityHint  string          `json:"availabilityHint,omitempty"`
	SearchMatched     bool            `json:"searchMatched,omitempty"`
	Models            []string        `json:"models"`
	SelfModels        []string        `json:"selfModels"`
	SelfModelStats    []ModelUsage    `json:"selfModelStats"`
	SelfStats         TokenStats      `json:"selfStats"`
	SideChatsStats    TokenStats      `json:"sideChatsStats"`
	SubagentsStats    TokenStats      `json:"subagentsStats"`
	TotalStats        TokenStats      `json:"totalStats"`
	FullLifetimeStats *TokenStats     `json:"fullLifetimeStats,omitempty"`
	WindowStats       *TokenStats     `json:"windowStats,omitempty"`
	ModelStats        []ModelUsage    `json:"modelStats"`
	SideChats         []SideChatUsage `json:"sideChats"`
	Subagents         []SubagentUsage `json:"subagents"`
}

type FilterParams struct {
	Range               string `json:"range"`                         // 24h, today, yesterday, 7d, 30d, all, custom
	SinceMs             int64  `json:"sinceMs"`                       // custom range start (inclusive), UTC ms
	UntilMs             int64  `json:"untilMs"`                       // custom range end (inclusive), UTC ms; 0 = now
	Project             string `json:"project"`                       // workspaceRoot or ""
	Source              string `json:"source,omitempty"`              // "", "t3", "orca", "codex", "gemini-web", "other"
	Model               string `json:"model"`                         // model name or ""
	Query               string `json:"query"`                         // search title/threadId/model
	SortBy              string `json:"sortBy"`                        // total, uncached, output, recent
	IncludeUnlinked     bool   `json:"includeUnlinked"`               // include sessions not matched in statev2.sqlite / Orca
	IncludeArchive      *bool  `json:"includeArchive,omitempty"`      // nil = default true
	FullSessionScope    *bool  `json:"fullSessionScope,omitempty"`    // nil = default true
	IncludeGeminiWebMCP *bool  `json:"includeGeminiWebMcp,omitempty"` // nil = default true
	Granularity         string `json:"granularity,omitempty"`         // "", "auto", "hour", "day"
}

type TrendBucket struct {
	StartMs      int64      `json:"startMs"`
	EndMs        int64      `json:"endMs"`
	Label        string     `json:"label"`
	TooltipTitle string     `json:"tooltipTitle"`
	Stats        TokenStats `json:"stats"`
}

type TokenTrend struct {
	Granularity   string        `json:"granularity"` // "hour" or "day"
	Truncated     bool          `json:"truncated,omitempty"`
	TruncatedHint string        `json:"truncatedHint,omitempty"`
	Buckets       []TrendBucket `json:"buckets"`
}

type DashboardData struct {
	GeneratedAtMs int64         `json:"generatedAtMs"`
	RangeLabel    string        `json:"rangeLabel"`
	SinceMs       int64         `json:"sinceMs"`
	UntilMs       int64         `json:"untilMs"`
	UserDataDir   string        `json:"userDataDir"`
	Summary       TokenStats    `json:"summary"`
	Trend         *TokenTrend   `json:"trend,omitempty"`
	LinkedCount   int           `json:"linkedCount"`
	SideChatCount int           `json:"sideChatCount"`
	SubagentCount int           `json:"subagentCount"`
	UnlinkedCount int           `json:"unlinkedCount"`
	Projects      []string      `json:"projects"`
	Models        []ModelUsage  `json:"models"`
	Threads       []ThreadUsage `json:"threads"`
	Warnings      []string      `json:"warnings,omitempty"`
	// DataSources lists the resolved directories/files so the UI and tests can
	// confirm where numbers came from without touching any external state.
	DataSources DataSources `json:"dataSources"`
	// Health reports per-source coverage so a stale or missing cache surfaces
	// directly in the UI instead of looking like silently smaller totals.
	Health DataHealth `json:"health"`
}

type DataSources struct {
	UserDataDir      string `json:"userDataDir"`
	CodexSessions    string `json:"codexSessions"`
	CodexArchived    string `json:"codexArchived"`
	OrcaDataDir      string `json:"orcaDataDir,omitempty"`
	GeminiWebMCPFile string `json:"geminiWebMcpFile,omitempty"`
	ConfigFile       string `json:"configFile,omitempty"`
}

type DataHealth struct {
	ScanFiles          int      `json:"scanFiles"`
	ScanNewestMs       int64    `json:"scanNewestMs"`
	ScanCacheUpdatedMs int64    `json:"scanCacheUpdatedMs"`
	ScanCacheStale     bool     `json:"scanCacheStale"`
	DataUpdatedMs      int64    `json:"dataUpdatedMs"`
	LiveFiles          int      `json:"liveFiles"`
	LiveUsedFiles      int      `json:"liveUsedFiles"`
	LiveNewestMs       int64    `json:"liveNewestMs"`
	ArchiveFiles       int      `json:"archiveFiles"`
	ArchiveUsedFiles   int      `json:"archiveUsedFiles"`
	ArchiveNewestMs    int64    `json:"archiveNewestMs"`
	MissingArchiveRefs int      `json:"missingArchiveRefs"`
	StaleCacheRefs     int      `json:"staleCacheRefs"`
	AgyLogFiles        int      `json:"agyLogFiles"`
	AgyDirectDBs       int      `json:"agyDirectDbs"`
	AgyDirectRecords   int      `json:"agyDirectRecords"`
	OrcaSessionsMapped int      `json:"orcaSessionsMapped"`
	GeminiWebMCPEvents int      `json:"geminiWebMcpEvents"`
	GeminiWebMCPExists bool     `json:"geminiWebMcpExists"`
	Warnings           []string `json:"warnings,omitempty"`
	DataDirExists      bool     `json:"dataDirExists"`
	ScanCacheExists    bool     `json:"scanCacheExists"`
	AntigravityExists  bool     `json:"antigravityExists"`
	ArchiveExists      bool     `json:"archiveExists"`
}

// Internal raw structures

type reqEvent struct {
	TimestampMs   int64
	Model         string
	Provider      string
	UncachedInput int64
	CachedInput   int64
	CacheWrite    int64
	Output        int64
	Reasoning     int64
}

type rawThread struct {
	ThreadID      string
	ProjectID     string
	ProjectTitle  string
	WorkspaceRoot string
	Title         string
	Provider      string
	CreatedAt     string
	UpdatedAt     string
	NativeIDs     []string
	FallbackModel string
	IsOrca        bool
	IsEstimated   bool
	SourceLabel   string
	// SideChat lineage (parsed from payload_json)
	SideChat       bool
	ParentThreadID string
	RootThreadID   string
}

type rawSubagent struct {
	SubagentID       string
	ParentThreadID   string
	ChildThreadID    string
	Provider         string
	ProviderThreadID string
	Status           string
	StartedAt        string
	CompletedAt      string
}
