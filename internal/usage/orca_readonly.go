package usage

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

type orcaBotRecord struct {
	ID                string `json:"id"`
	Name              string `json:"name"`
	Folder            string `json:"folder"`
	FolderWorkspaceID string `json:"folderWorkspaceId"`
	Agent             string `json:"agent"`
	ChatSessionID     string `json:"chatSessionId"`
	ProjectID         string `json:"projectId"`
}

type orcaFolderWorkspace struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	FolderPath string `json:"folderPath"`
}

type orcaAgentSessionJSON struct {
	SessionID        string `json:"sessionId"`
	Provider         string `json:"provider"`
	ConversationName string `json:"conversationName"`
	Location         struct {
		WorkspaceID   string `json:"workspaceId"`
		WorkspaceKind string `json:"workspaceKind"`
	} `json:"location"`
	ProviderConversationTitle struct {
		ProviderSessionID string `json:"providerSessionId"`
		Title             string `json:"title"`
	} `json:"providerConversationTitle"`
	ProviderHandleChain []struct {
		Handle struct {
			Provider  string `json:"provider"`
			Agent     string `json:"agent"`
			NativeID  string `json:"nativeId"`
			ThreadID  string `json:"threadId"`
			SessionID string `json:"sessionId"`
		} `json:"handle"`
	} `json:"providerHandleChain"`
}

type orcaBotGroupRecord struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Folder  string `json:"folder"`
	Members []struct {
		BotID     string `json:"botId"`
		SessionID string `json:"sessionId"`
	} `json:"members"`
}

type orcaSessionInfo struct {
	SessionID     string
	Provider      string
	Title         string
	NativeTitle   string
	WorkspaceID   string
	BotName       string
	FolderName    string
	WorkspaceRoot string
	NativeIDs     []string
}

var (
	evolRoleBotNames = map[string]struct{}{
		"技术组长":  {},
		"技术总监":  {},
		"前端工程师": {},
		"后端工程师": {},
		"产品经理":  {},
		"测试工程师": {},
	}
	evolFolderNames = map[string]string{
		"bot":              "技术组长",
		"bot-2":            "技术总监",
		"bot-3":            "前端工程师",
		"bot-4":            "后端工程师",
		"bot-5":            "产品经理",
		"bot-6":            "测试工程师",
		"group-evol":       "Evol 研发团队",
		"evol-coordinator": "Evol 协调器",
		"evol-coder":       "Evol 研发者",
	}
	selfFolderNames = map[string]string{
		"bot-7": "华仔个人助手",
	}
	structuredPaneSessionRe = regexp.MustCompile(`^structured-agent-session-([A-Za-z0-9-]+):`)
)

func normalizeWorkspacePath(p string) string {
	s := strings.TrimSpace(p)
	if s == "" {
		return ""
	}
	return filepath.Clean(filepath.FromSlash(s))
}

func resolveOrcaWorkspaceRoot(botName, folderName, workspaceID, cwd string) string {
	if _, ok := evolRoleBotNames[botName]; ok || botName == "Evol 研发团队" {
		return normalizeWorkspacePath("E:/evolWork")
	}
	if botName == "华仔个人助手" {
		return normalizeWorkspacePath("E:/selfWork")
	}
	folderLow := strings.ToLower(strings.TrimSpace(folderName))
	if _, ok := evolFolderNames[folderLow]; ok {
		return normalizeWorkspacePath("E:/evolWork")
	}
	if _, ok := selfFolderNames[folderLow]; ok {
		return normalizeWorkspacePath("E:/selfWork")
	}
	if idx := strings.Index(workspaceID, "::"); idx >= 0 {
		rawPath := strings.TrimSpace(workspaceID[idx+2:])
		if rawPath != "" {
			return normalizeWorkspacePath(rawPath)
		}
	}
	if cwd != "" {
		lowCwd := strings.ToLower(filepath.ToSlash(cwd))
		if idx := strings.Index(lowCwd, "/.orca/bots/"); idx >= 0 {
			rest := strings.Trim(lowCwd[idx+len("/.orca/bots/"):], "/")
			seg := strings.Split(rest, "/")[0]
			if _, ok := evolFolderNames[seg]; ok {
				return normalizeWorkspacePath("E:/evolWork")
			}
			if _, ok := selfFolderNames[seg]; ok {
				return normalizeWorkspacePath("E:/selfWork")
			}
		}
		if strings.HasPrefix(lowCwd, "e:/evolwork") {
			return normalizeWorkspacePath("E:/evolWork")
		}
		if strings.HasPrefix(lowCwd, "e:/selfwork") {
			return normalizeWorkspacePath("E:/selfWork")
		}
		return normalizeWorkspacePath(cwd)
	}
	return ""
}

func inferBotNameFromCwd(cwd string, folderByName map[string]string) (botName, folderName string) {
	if cwd == "" {
		return "", ""
	}
	slash := filepath.ToSlash(cwd)
	low := strings.ToLower(slash)
	if idx := strings.Index(low, "/.orca/bots/"); idx >= 0 {
		rest := strings.Trim(slash[idx+len("/.orca/bots/"):], "/")
		seg := strings.Split(rest, "/")[0]
		segLow := strings.ToLower(seg)
		if name, ok := folderByName[segLow]; ok {
			return name, seg
		}
		if name, ok := evolFolderNames[segLow]; ok {
			return name, seg
		}
		if name, ok := selfFolderNames[segLow]; ok {
			return name, seg
		}
		return seg, seg
	}
	return "", ""
}

// loadOrcaMetadataAndMerge reads Orca's local SQLite metadata strictly
// read-only (?mode=ro) and promotes matching Antigravity/Codex/Claude native
// sessions into named, project-attributed Orca threads & parent->worker trees.
func loadOrcaMetadataAndMerge(snap *snapshot, orcaDir string, logMeta agyLogMeta) {
	// Track native IDs already claimed by T3 Code so we never steal them.
	claimedByT3 := make(map[string]struct{})
	for _, t := range snap.threads {
		for _, nid := range t.NativeIDs {
			claimedByT3[nid] = struct{}{}
		}
	}

	botsByID := make(map[string]orcaBotRecord)
	botsByChat := make(map[string]orcaBotRecord)
	botsByFW := make(map[string]orcaBotRecord)
	folderNameToBot := make(map[string]string)
	fwByID := make(map[string]orcaFolderWorkspace)

	if strings.TrimSpace(orcaDir) != "" && dirExists(orcaDir) {
		loadOrcaProfileStateRO(filepath.Join(orcaDir, "profiles", "local-default", "profile-state.db"),
			botsByID, botsByChat, botsByFW, folderNameToBot, fwByID)
	}

	sessions := make(map[string]*orcaSessionInfo)
	nativeToSession := make(map[string]string)

	if strings.TrimSpace(orcaDir) != "" && dirExists(orcaDir) {
		loadOrcaAgentSessionsRO(filepath.Join(orcaDir, "agent-session-domain.db"),
			botsByChat, botsByFW, fwByID, sessions, nativeToSession)
	}

	// Enrich group-member sessions & parent->worker / bot_request links from orchestration.db.
	type orcaChildEdge struct {
		parentSessionID string
		childSessionID  string
		subagentID      string
		title           string
		provider        string
		status          string
		startedAt       string
		completedAt     string
	}
	var childEdges []orcaChildEdge
	if strings.TrimSpace(orcaDir) != "" && dirExists(orcaDir) {
		edges := loadOrcaOrchestrationRO(filepath.Join(orcaDir, "orchestration.db"), botsByID, sessions)
		for _, e := range edges {
			childEdges = append(childEdges, orcaChildEdge{
				parentSessionID: e.parentSessionID,
				childSessionID:  e.childSessionID,
				subagentID:      e.subagentID,
				title:           e.title,
				provider:        e.provider,
				status:          e.status,
				startedAt:       e.startedAt,
				completedAt:     e.completedAt,
			})
		}
	}

	// Build threads for Orca sessions that own at least one unclaimed native session
	// (or are parents of a child Orca session).
	parentRefs := make(map[string]bool)
	for _, e := range childEdges {
		if e.parentSessionID != "" {
			parentRefs[e.parentSessionID] = true
		}
	}

	orcaThreadsBySession := make(map[string]*rawThread)
	for sid, info := range sessions {
		var unclaimed []string
		for _, nid := range info.NativeIDs {
			if _, taken := claimedByT3[nid]; taken {
				continue
			}
			if len(snap.eventsByNative[nid]) > 0 {
				unclaimed = append(unclaimed, nid)
			}
		}
		if len(unclaimed) == 0 && !parentRefs[sid] {
			continue
		}
		if info.BotName == "" {
			for _, nid := range unclaimed {
				c := snap.rolloutCwd[nid]
				if c == "" {
					c = logMeta.Cwds[nid]
				}
				if bn, fn := inferBotNameFromCwd(c, folderNameToBot); bn != "" {
					info.BotName = bn
					if info.FolderName == "" {
						info.FolderName = fn
					}
					break
				}
			}
		}
		title := buildOrcaThreadTitle(info, logMeta)
		prov := info.Provider
		if prov == "" {
			prov = "orca"
		}
		wsRoot := resolveOrcaWorkspaceRoot(info.BotName, info.FolderName, info.WorkspaceID, "")
		if wsRoot == "" {
			for _, nid := range unclaimed {
				if c := snap.rolloutCwd[nid]; c != "" {
					wsRoot = resolveOrcaWorkspaceRoot(info.BotName, info.FolderName, "", c)
					break
				}
				if c := logMeta.Cwds[nid]; c != "" {
					wsRoot = resolveOrcaWorkspaceRoot(info.BotName, info.FolderName, "", c)
					break
				}
			}
		}
		tid := "orca:" + sid
		t := &rawThread{
			ThreadID:      tid,
			ProjectID:     "orca:" + wsRoot,
			ProjectTitle:  filepath.Base(wsRoot),
			WorkspaceRoot: wsRoot,
			Title:         title,
			Provider:      prov,
			NativeIDs:     unclaimed,
			IsOrca:        true,
			SourceLabel:   "Orca",
		}
		snap.threads[tid] = t
		orcaThreadsBySession[sid] = t
		for _, nid := range unclaimed {
			claimedByT3[nid] = struct{}{}
		}
		snap.health.OrcaSessionsMapped++
	}

	// Wire Orca parent->child edges into snap.childrenByParent / snap.parentByChild.
	for _, e := range childEdges {
		parentT := orcaThreadsBySession[e.parentSessionID]
		childT := orcaThreadsBySession[e.childSessionID]
		if parentT == nil || childT == nil || parentT.ThreadID == childT.ThreadID {
			continue
		}
		if _, alreadyChild := snap.parentByChild[childT.ThreadID]; alreadyChild {
			continue
		}
		// Inherit parent workspace if child didn't resolve one.
		if childT.WorkspaceRoot == "" && parentT.WorkspaceRoot != "" {
			childT.WorkspaceRoot = parentT.WorkspaceRoot
		}
		if e.title != "" && strings.HasPrefix(childT.Title, "Orca 会话") {
			childT.Title = e.title
		}
		snap.parentByChild[childT.ThreadID] = parentT.ThreadID
		snap.childrenByParent[parentT.ThreadID] = append(snap.childrenByParent[parentT.ThreadID], rawSubagent{
			SubagentID:    e.subagentID,
			ParentThreadID: parentT.ThreadID,
			ChildThreadID: childT.ThreadID,
			Provider:      e.provider,
			Status:        e.status,
			StartedAt:     e.startedAt,
			CompletedAt:   e.completedAt,
		})
	}

	// Fallback for historical unlinked native sessions (Codex rollouts in
	// .orca/bots/<name> or Antigravity logs with cwd/title) not present in
	// agent-session-domain.db.
	nativeIDs := make([]string, 0, len(snap.eventsByNative))
	for nid := range snap.eventsByNative {
		if _, taken := claimedByT3[nid]; !taken {
			nativeIDs = append(nativeIDs, nid)
		}
	}
	sort.Strings(nativeIDs)
	for _, nid := range nativeIDs {
		cwd := snap.rolloutCwd[nid]
		if cwd == "" {
			cwd = logMeta.Cwds[nid]
		}
		botName, folderName := inferBotNameFromCwd(cwd, folderNameToBot)
		logTitle := strings.TrimSpace(logMeta.Titles[nid])
		wsRoot := resolveOrcaWorkspaceRoot(botName, folderName, "", cwd)
		if botName == "" && logTitle == "" && wsRoot == "" {
			continue
		}
		title := logTitle
		if botName != "" && title != "" {
			title = "[" + botName + "] " + title
		} else if botName != "" {
			title = "[" + botName + "] " + shortID(nid)
		}
		if title == "" {
			title = "Antigravity " + shortID(nid)
		}
		prov := "antigravity"
		if len(snap.eventsByNative[nid]) > 0 && snap.eventsByNative[nid][0].Provider != "" {
			prov = snap.eventsByNative[nid][0].Provider
		}
		tid := "orca-native:" + nid
		snap.threads[tid] = &rawThread{
			ThreadID:      tid,
			ProjectID:     "orca:" + wsRoot,
			ProjectTitle:  filepath.Base(wsRoot),
			WorkspaceRoot: wsRoot,
			Title:         title,
			Provider:      prov,
			NativeIDs:     []string{nid},
			IsOrca:        botName != "" || strings.Contains(strings.ToLower(filepath.ToSlash(cwd)), "/.orca/"),
			SourceLabel:   "Orca",
		}
		if botName != "" || wsRoot != "" {
			snap.health.OrcaSessionsMapped++
		}
	}
}

func buildOrcaThreadTitle(info *orcaSessionInfo, logMeta agyLogMeta) string {
	convName := strings.TrimSpace(info.Title)
	convName = strings.TrimPrefix(convName, "your owner's agent: ")
	convName = strings.TrimSpace(convName)
	nativeTitle := strings.TrimSpace(info.NativeTitle)
	if nativeTitle == "" {
		for _, nid := range info.NativeIDs {
			if t := strings.TrimSpace(logMeta.Titles[nid]); t != "" {
				nativeTitle = t
				break
			}
		}
	}
	isGeneric := convName == "" || strings.EqualFold(convName, "Home")
	title := convName
	if isGeneric {
		if nativeTitle != "" && !strings.HasPrefix(nativeTitle, "Initialize ") {
			title = nativeTitle
		} else if info.BotName != "" {
			title = "主对话"
		} else {
			title = "Orca 会话 " + shortID(info.SessionID)
		}
	}
	if info.BotName != "" {
		if strings.HasPrefix(title, info.BotName+":") {
			title = strings.TrimSpace(strings.TrimPrefix(title, info.BotName+":"))
		}
		if !strings.HasPrefix(title, "["+info.BotName+"]") {
			if title == "" {
				return "[" + info.BotName + "]"
			}
			return "[" + info.BotName + "] " + title
		}
	}
	return title
}

func loadOrcaProfileStateRO(
	dbPath string,
	botsByID map[string]orcaBotRecord,
	botsByChat map[string]orcaBotRecord,
	botsByFW map[string]orcaBotRecord,
	folderNameToBot map[string]string,
	fwByID map[string]orcaFolderWorkspace,
) {
	db, err := openReadOnlySQLite(dbPath)
	if err != nil {
		return
	}
	defer db.Close()

	var botsPayload string
	if db.QueryRow(`SELECT payload FROM profile_state_documents WHERE domain='bots'`).Scan(&botsPayload) == nil && botsPayload != "" {
		var bots []orcaBotRecord
		if json.Unmarshal([]byte(botsPayload), &bots) == nil {
			for _, b := range bots {
				botsByID[b.ID] = b
				if b.ChatSessionID != "" {
					botsByChat[b.ChatSessionID] = b
				}
				if b.FolderWorkspaceID != "" {
					botsByFW[b.FolderWorkspaceID] = b
				}
				if b.Folder != "" && b.Name != "" {
					folderNameToBot[strings.ToLower(b.Folder)] = b.Name
				}
			}
		}
	}

	var fwPayload string
	if db.QueryRow(`SELECT payload FROM profile_state_documents WHERE domain='folderWorkspaces'`).Scan(&fwPayload) == nil && fwPayload != "" {
		var fws []orcaFolderWorkspace
		if json.Unmarshal([]byte(fwPayload), &fws) == nil {
			for _, fw := range fws {
				fwByID[fw.ID] = fw
				if fw.FolderPath != "" && fw.Name != "" {
					folderNameToBot[strings.ToLower(filepath.Base(fw.FolderPath))] = fw.Name
				}
			}
		}
	}
}

func loadOrcaAgentSessionsRO(
	dbPath string,
	botsByChat map[string]orcaBotRecord,
	botsByFW map[string]orcaBotRecord,
	fwByID map[string]orcaFolderWorkspace,
	sessions map[string]*orcaSessionInfo,
	nativeToSession map[string]string,
) {
	db, err := openReadOnlySQLite(dbPath)
	if err != nil {
		return
	}
	defer db.Close()

	rows, err := db.Query(`SELECT session_id, record_json FROM agent_session_records`)
	if err != nil {
		return
	}
	defer rows.Close()

	for rows.Next() {
		var sid, rj string
		if rows.Scan(&sid, &rj) != nil || sid == "" {
			continue
		}
		var rec orcaAgentSessionJSON
		if json.Unmarshal([]byte(rj), &rec) != nil {
			continue
		}
		info := &orcaSessionInfo{
			SessionID:   sid,
			Provider:    strings.TrimSpace(rec.Provider),
			Title:       strings.TrimSpace(rec.ConversationName),
			NativeTitle: strings.TrimSpace(rec.ProviderConversationTitle.Title),
			WorkspaceID: strings.TrimSpace(rec.Location.WorkspaceID),
		}
		if b, ok := botsByChat[sid]; ok {
			info.BotName = b.Name
			info.FolderName = b.Folder
		}
		if strings.HasPrefix(info.WorkspaceID, "folder:") {
			fwID := strings.TrimPrefix(info.WorkspaceID, "folder:")
			if info.BotName == "" {
				if b, ok := botsByFW[fwID]; ok {
					info.BotName = b.Name
					info.FolderName = b.Folder
				}
			}
			if fw, ok := fwByID[fwID]; ok {
				if info.BotName == "" && fw.Name != "" {
					info.BotName = fw.Name
				}
				if info.FolderName == "" && fw.FolderPath != "" {
					info.FolderName = filepath.Base(fw.FolderPath)
				}
			}
		}

		seenNat := make(map[string]struct{})
		addNative := func(nid string) {
			nid = strings.TrimSpace(nid)
			if nid == "" {
				return
			}
			if _, ok := seenNat[nid]; !ok {
				seenNat[nid] = struct{}{}
				info.NativeIDs = append(info.NativeIDs, nid)
				nativeToSession[nid] = sid
			}
		}
		addNative(rec.ProviderConversationTitle.ProviderSessionID)
		for _, item := range rec.ProviderHandleChain {
			addNative(item.Handle.NativeID)
			addNative(item.Handle.ThreadID)
			addNative(item.Handle.SessionID)
		}
		sessions[sid] = info
	}

	// Supplement Codex native thread IDs from journal_items if missing from providerHandleChain.
	if jRows, jerr := db.Query(`SELECT DISTINCT session_id, codex_thread_id FROM journal_items WHERE codex_thread_id IS NOT NULL AND codex_thread_id != ''`); jerr == nil {
		defer jRows.Close()
		for jRows.Next() {
			var sid, tid string
			if jRows.Scan(&sid, &tid) != nil {
				continue
			}
			info, ok := sessions[sid]
			if !ok {
				info = &orcaSessionInfo{SessionID: sid, Provider: "codex"}
				sessions[sid] = info
			}
			dup := false
			for _, existing := range info.NativeIDs {
				if existing == tid {
					dup = true
					break
				}
			}
			if !dup {
				info.NativeIDs = append(info.NativeIDs, tid)
				nativeToSession[tid] = sid
			}
		}
	}
}

type rawOrcaChildEdge struct {
	parentSessionID string
	childSessionID  string
	subagentID      string
	title           string
	provider        string
	status          string
	startedAt       string
	completedAt     string
}

func loadOrcaOrchestrationRO(dbPath string, botsByID map[string]orcaBotRecord, sessions map[string]*orcaSessionInfo) []rawOrcaChildEdge {
	db, err := openReadOnlySQLite(dbPath)
	if err != nil {
		return nil
	}
	defer db.Close()

	// 1. Bot groups -> enrich group member sessions with bot name & group title.
	if gRows, gerr := db.Query(`SELECT record FROM bot_groups`); gerr == nil {
		defer gRows.Close()
		for gRows.Next() {
			var recJSON string
			if gRows.Scan(&recJSON) != nil {
				continue
			}
			var grp orcaBotGroupRecord
			if json.Unmarshal([]byte(recJSON), &grp) != nil {
				continue
			}
			for _, m := range grp.Members {
				if info, ok := sessions[m.SessionID]; ok {
					if b, bok := botsByID[m.BotID]; bok && info.BotName == "" {
						info.BotName = b.Name
						info.FolderName = b.Folder
					}
					if info.Title == "" && grp.Name != "" {
						info.Title = grp.Name
					}
				}
			}
		}
	}

	// 2. Tasks & dispatches -> parent session -> worker session edges.
	type taskMeta struct {
		Title, Status, CreatedAt, CompletedAt string
	}
	taskByID := make(map[string]taskMeta)
	if tRows, terr := db.Query(`SELECT COALESCE(display_name, task_title, ''), COALESCE(status, ''), COALESCE(created_at, ''), COALESCE(completed_at, ''), id FROM tasks`); terr == nil {
		defer tRows.Close()
		for tRows.Next() {
			var title, status, created, completed, id string
			if tRows.Scan(&title, &status, &created, &completed, &id) == nil {
				taskByID[id] = taskMeta{Title: title, Status: status, CreatedAt: created, CompletedAt: completed}
			}
		}
	}

	dispatchSource := make(map[string]string)
	dispatchState := make(map[string]string)
	if fRows, ferr := db.Query(`SELECT dispatch_id, COALESCE(source, ''), COALESCE(state, '') FROM worker_dock_facts`); ferr == nil {
		defer fRows.Close()
		for fRows.Next() {
			var did, src, st string
			if fRows.Scan(&did, &src, &st) == nil && did != "" {
				dispatchSource[did] = src
				dispatchState[did] = st
			}
		}
	}

	dispatchChildSession := make(map[string]string)
	if rRows, rerr := db.Query(`SELECT origin_dispatch_id, COALESCE(pane_key, '') FROM worker_terminal_resources`); rerr == nil {
		defer rRows.Close()
		for rRows.Next() {
			var did, paneKey string
			if rRows.Scan(&did, &paneKey) != nil {
				continue
			}
			if m := structuredPaneSessionRe.FindStringSubmatch(paneKey); len(m) == 2 {
				dispatchChildSession[did] = m[1]
			}
		}
	}

	// Link provenance (dispatch_id -> task_id) if available.
	dispatchTask := make(map[string]string)
	if pRows, perr := db.Query(`SELECT dispatch_id, task_id FROM message_dispatch_provenance`); perr == nil {
		defer pRows.Close()
		for pRows.Next() {
			var did, tid string
			if pRows.Scan(&did, &tid) == nil && did != "" && tid != "" {
				dispatchTask[did] = tid
			}
		}
	}

	var edges []rawOrcaChildEdge
	for did, childSid := range dispatchChildSession {
		parentSid := dispatchSource[did]
		if parentSid == "" || childSid == "" {
			continue
		}
		st := dispatchState[did]
		if st == "" {
			st = "completed"
		}
		var title, started, completed string
		if tm, ok := taskByID[dispatchTask[did]]; ok {
			title = tm.Title
			started = tm.CreatedAt
			completed = tm.CompletedAt
		}
		prov := "antigravity"
		if ci, ok := sessions[childSid]; ok && ci.Provider != "" {
			prov = ci.Provider
			if title == "" {
				title = ci.Title
			}
		}
		edges = append(edges, rawOrcaChildEdge{
			parentSessionID: parentSid,
			childSessionID:  childSid,
			subagentID:      "orca-dispatch:" + did,
			title:           title,
			provider:        prov,
			status:          st,
			startedAt:       started,
			completedAt:     completed,
		})
	}

	// 3. Bot-to-Bot delegation (bot_requests where send_key starts with "<parentSessionID>:orca:" and taken_by is "session:<childSessionID>").
	if brRows, berr := db.Query(`SELECT message_id, COALESCE(to_bot_id, ''), COALESCE(send_key, ''), COALESCE(taken_by, ''), COALESCE(created_at, '') FROM bot_requests`); berr == nil {
		defer brRows.Close()
		for brRows.Next() {
			var msgID, toBotID, sendKey, takenBy, createdAt string
			if brRows.Scan(&msgID, &toBotID, &sendKey, &takenBy, &createdAt) != nil {
				continue
			}
			if !strings.HasPrefix(takenBy, "session:") {
				continue
			}
			childSid := strings.TrimPrefix(takenBy, "session:")
			var parentSid string
			if strings.HasPrefix(sendKey, `["`) {
				var arr []string
				if json.Unmarshal([]byte(sendKey), &arr) == nil && len(arr) > 0 {
					if idx := strings.Index(arr[0], ":orca:"); idx > 0 {
						parentSid = arr[0][:idx]
					}
				}
			}
			if parentSid == "" || childSid == "" {
				continue
			}
			if ci, ok := sessions[childSid]; ok {
				if b, bok := botsByID[toBotID]; bok && ci.BotName == "" {
					ci.BotName = b.Name
					ci.FolderName = b.Folder
				}
			}
			prov := "antigravity"
			title := ""
			if ci, ok := sessions[childSid]; ok {
				if ci.Provider != "" {
					prov = ci.Provider
				}
				title = ci.Title
			}
			edges = append(edges, rawOrcaChildEdge{
				parentSessionID: parentSid,
				childSessionID:  childSid,
				subagentID:      "orca-botreq:" + msgID,
				title:           title,
				provider:        prov,
				status:          "completed",
				startedAt:       createdAt,
			})
		}
	}

	// Ensure deterministic edge ordering.
	sort.Slice(edges, func(i, j int) bool {
		return edges[i].subagentID < edges[j].subagentID
	})
	_ = sql.ErrNoRows
	return edges
}
