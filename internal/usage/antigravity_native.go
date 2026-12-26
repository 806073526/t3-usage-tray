package usage

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type agyLogCacheEntry struct {
	Size        int64
	ModTime     int64
	Offset      int64
	BaseYear    int
	ActiveSess  string
	Titles      map[string]string
	Cwds        map[string]string
	Models      map[string]string
	RespTimes   map[string]int64
	RespSession map[string]string
}

type agyDBCacheEntry struct {
	Size     int64
	ModTime  int64
	WalSize  int64
	WalMod   int64
	Records  []agyRecord
	NewestMs int64
}

type agyLogMeta struct {
	LogFiles    int
	Titles      map[string]string
	Cwds        map[string]string
	Models      map[string]string
	RespTimes   map[string]int64
	RespSession map[string]string
}

var (
	agyLogFileYearRe = regexp.MustCompile(`acp-server-(\d{4})\d{4}_`)
	agyGlogTsRe      = regexp.MustCompile(`^[IWEF](\d{2})(\d{2})\s+(\d{2}):(\d{2}):(\d{2})\.(\d+)`)
	agySessionInfoRe = regexp.MustCompile(`Sending session_info_update for session ([0-9a-fA-F-]{8,}):\s*title="((?:\\.|[^"])*)"`)
	agyLoadSessRe    = regexp.MustCompile(`Loading/Resuming session:\s*([0-9a-fA-F-]{8,})(?:,\s*cwd:\s*(.+))?$`)
	agyCreatedConvRe = regexp.MustCompile(`Created conversation ([0-9a-fA-F-]{8,})`)
	agySwitchModelRe = regexp.MustCompile(`Switching model in session ([0-9a-fA-F-]{8,}) to:\s*([^\(]+)`)
	agyAdvModelRe    = regexp.MustCompile(`Advertising available models to client:\s*current=([^\s,]+)`)
	agyRespIDRe      = regexp.MustCompile(`ResponseID:\s*([A-Za-z0-9_-]+)`)
)

func collectAgyLogFiles(roots []string) []string {
	seen := make(map[string]struct{})
	var out []string
	for _, root := range roots {
		if strings.TrimSpace(root) == "" || !dirExists(root) {
			continue
		}
		_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			name := d.Name()
			if strings.HasPrefix(name, "acp-server-") && strings.HasSuffix(name, ".log") {
				clean := filepath.Clean(path)
				if _, ok := seen[clean]; !ok {
					seen[clean] = struct{}{}
					out = append(out, clean)
				}
			}
			return nil
		})
	}
	sort.Strings(out)
	return out
}

func collectAgyConversationDBs(roots []string) []string {
	seen := make(map[string]struct{})
	var out []string
	for _, root := range roots {
		if strings.TrimSpace(root) == "" || !dirExists(root) {
			continue
		}
		_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			if strings.EqualFold(filepath.Base(filepath.Dir(path)), "conversations") && strings.HasSuffix(strings.ToLower(d.Name()), ".db") {
				clean := filepath.Clean(path)
				if _, ok := seen[clean]; !ok {
					seen[clean] = struct{}{}
					out = append(out, clean)
				}
			}
			return nil
		})
	}
	sort.Strings(out)
	return out
}

func inferAgyLogYear(path string, modTime time.Time) int {
	if m := agyLogFileYearRe.FindStringSubmatch(filepath.Base(path)); len(m) == 2 {
		if y, err := strconv.Atoi(m[1]); err == nil && y >= 2020 && y <= 2100 {
			return y
		}
	}
	if !modTime.IsZero() {
		return modTime.Year()
	}
	return time.Now().Year()
}

func parseAgyGlogTimestampMs(line string, baseYear int) int64 {
	m := agyGlogTsRe.FindStringSubmatch(line)
	if len(m) != 7 {
		return 0
	}
	mon, _ := strconv.Atoi(m[1])
	day, _ := strconv.Atoi(m[2])
	hr, _ := strconv.Atoi(m[3])
	min, _ := strconv.Atoi(m[4])
	sec, _ := strconv.Atoi(m[5])
	fracStr := m[6]
	for len(fracStr) < 3 {
		fracStr += "0"
	}
	ms, _ := strconv.Atoi(fracStr[:3])
	if mon < 1 || mon > 12 || day < 1 || day > 31 {
		return 0
	}
	t := time.Date(baseYear, time.Month(mon), day, hr, min, sec, ms*int(time.Millisecond), time.Local)
	return t.UnixMilli()
}

func scanAgyLogsIncremental(roots []string, cache map[string]*agyLogCacheEntry) agyLogMeta {
	meta := agyLogMeta{
		Titles:      make(map[string]string),
		Cwds:        make(map[string]string),
		Models:      make(map[string]string),
		RespTimes:   make(map[string]int64),
		RespSession: make(map[string]string),
	}
	files := collectAgyLogFiles(roots)
	meta.LogFiles = len(files)

	for _, path := range files {
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		size, mtime := info.Size(), info.ModTime().UnixNano()
		entry, ok := cache[path]
		if !ok || entry == nil || size < entry.Size {
			entry = &agyLogCacheEntry{
				BaseYear:    inferAgyLogYear(path, info.ModTime()),
				Titles:      make(map[string]string),
				Cwds:        make(map[string]string),
				Models:      make(map[string]string),
				RespTimes:   make(map[string]int64),
				RespSession: make(map[string]string),
			}
		}
		if entry.Size != size || entry.ModTime != mtime {
			if err := parseAgyLogTail(path, entry); err == nil {
				entry.Size = size
				entry.ModTime = mtime
				cache[path] = entry
			}
		}

		for sid, t := range entry.Titles {
			if t != "" {
				meta.Titles[sid] = t
			}
		}
		for sid, c := range entry.Cwds {
			if c != "" {
				meta.Cwds[sid] = c
			}
		}
		for sid, m := range entry.Models {
			if m != "" {
				meta.Models[sid] = m
			}
		}
		for rid, ts := range entry.RespTimes {
			if ts > 0 {
				meta.RespTimes[rid] = ts
			}
		}
		for rid, sid := range entry.RespSession {
			if sid != "" {
				meta.RespSession[rid] = sid
			}
		}
	}
	return meta
}

func parseAgyLogTail(path string, entry *agyLogCacheEntry) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if entry.Offset > 0 {
		if _, err := f.Seek(entry.Offset, io.SeekStart); err != nil {
			return err
		}
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 32*1024), 4*1024*1024)
	for sc.Scan() {
		line := sc.Text()
		if m := agyLoadSessRe.FindStringSubmatch(line); len(m) >= 2 {
			sid := strings.TrimSpace(m[1])
			entry.ActiveSess = sid
			if len(m) >= 3 && strings.TrimSpace(m[2]) != "" {
				entry.Cwds[sid] = strings.TrimSpace(m[2])
			}
			continue
		}
		if m := agyCreatedConvRe.FindStringSubmatch(line); len(m) == 2 {
			entry.ActiveSess = strings.TrimSpace(m[1])
			continue
		}
		if m := agySessionInfoRe.FindStringSubmatch(line); len(m) == 3 {
			sid := strings.TrimSpace(m[1])
			title := strings.ReplaceAll(m[2], `\"`, `"`)
			if sid != "" && strings.TrimSpace(title) != "" {
				entry.Titles[sid] = strings.TrimSpace(title)
			}
			continue
		}
		if m := agySwitchModelRe.FindStringSubmatch(line); len(m) == 3 {
			sid := strings.TrimSpace(m[1])
			model := normalizeAgyDisplayModel(m[2])
			if sid != "" && model != "" {
				entry.Models[sid] = model
			}
			continue
		}
		if m := agyAdvModelRe.FindStringSubmatch(line); len(m) == 2 && entry.ActiveSess != "" {
			if _, exists := entry.Models[entry.ActiveSess]; !exists {
				entry.Models[entry.ActiveSess] = strings.TrimSpace(m[1])
			}
			continue
		}
		if m := agyRespIDRe.FindStringSubmatch(line); len(m) == 2 {
			rid := strings.TrimSpace(m[1])
			if ts := parseAgyGlogTimestampMs(line, entry.BaseYear); ts > 0 {
				entry.RespTimes[rid] = ts
			}
			if entry.ActiveSess != "" {
				entry.RespSession[rid] = entry.ActiveSess
			}
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	if pos, err := f.Seek(0, io.SeekCurrent); err == nil {
		entry.Offset = pos
	}
	return nil
}

func normalizeAgyDisplayModel(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	low := strings.ToLower(s)
	replacer := strings.NewReplacer(" (", "-", "(", "-", ")", "", " ", "-")
	if strings.Contains(low, "gemini") || strings.Contains(low, "claude") {
		slug := strings.Trim(replacer.Replace(low), "-")
		for strings.Contains(slug, "--") {
			slug = strings.ReplaceAll(slug, "--", "-")
		}
		return slug
	}
	return s
}

// --- Lightweight protobuf wire reader for Antigravity conversation DBs ---

type pbField struct {
	num      int
	wireType int
	varint   uint64
	bytes    []byte
}

func readProtoFields(buf []byte) []pbField {
	var fields []pbField
	i := 0
	n := len(buf)
	for i < n {
		tag, read := binary.Uvarint(buf[i:])
		if read <= 0 {
			break
		}
		i += read
		num := int(tag >> 3)
		wt := int(tag & 7)
		if num <= 0 {
			break
		}
		switch wt {
		case 0: // varint
			val, r := binary.Uvarint(buf[i:])
			if r <= 0 {
				return fields
			}
			i += r
			fields = append(fields, pbField{num: num, wireType: wt, varint: val})
		case 1: // 64-bit
			if i+8 > n {
				return fields
			}
			i += 8
		case 2: // length-delimited
			ln, r := binary.Uvarint(buf[i:])
			if r <= 0 || int(ln) < 0 || i+r+int(ln) > n {
				return fields
			}
			i += r
			fields = append(fields, pbField{num: num, wireType: wt, bytes: buf[i : i+int(ln)]})
			i += int(ln)
		case 5: // 32-bit
			if i+4 > n {
				return fields
			}
			i += 4
		default:
			return fields
		}
	}
	return fields
}

func decodeProtoTimestampMs(buf []byte) int64 {
	var sec, nanos int64
	for _, f := range readProtoFields(buf) {
		if f.wireType == 0 {
			switch f.num {
			case 1:
				sec = int64(f.varint)
			case 2:
				nanos = int64(f.varint)
			}
		}
	}
	if sec <= 0 {
		return 0
	}
	return sec*1000 + nanos/1_000_000
}

type decodedAgyUsage struct {
	modelID       int64
	uncachedInput int64
	cachedInput   int64
	cacheWrite    int64
	output        int64
	reasoning     int64
	key7          string
	key11         string
	key12         string
}

func decodeAgyUsageSubmsg(buf []byte) decodedAgyUsage {
	var u decodedAgyUsage
	for _, f := range readProtoFields(buf) {
		switch f.num {
		case 1:
			if f.wireType == 0 {
				u.modelID = int64(f.varint)
			}
		case 2:
			if f.wireType == 0 {
				u.uncachedInput = int64(f.varint)
			}
		case 3:
			if f.wireType == 0 {
				u.output = int64(f.varint)
			}
		case 4:
			if f.wireType == 0 {
				u.cacheWrite = int64(f.varint)
			}
		case 5:
			if f.wireType == 0 {
				u.cachedInput = int64(f.varint)
			}
		case 7:
			if f.wireType == 2 && utf8.Valid(f.bytes) {
				u.key7 = string(f.bytes)
			}
		case 9:
			if f.wireType == 0 {
				u.reasoning = int64(f.varint)
			}
		case 11:
			if f.wireType == 2 && utf8.Valid(f.bytes) {
				u.key11 = string(f.bytes)
			}
		case 12:
			if f.wireType == 2 && utf8.Valid(f.bytes) {
				u.key12 = string(f.bytes)
			}
		}
	}
	return u
}

func (u decodedAgyUsage) identityKeys() []string {
	var keys []string
	if u.key11 != "" {
		keys = append(keys, "antigravity:11:"+u.key11)
	}
	if u.key12 != "" {
		keys = append(keys, "antigravity:12:"+u.key12)
	}
	if u.key7 != "" {
		keys = append(keys, "antigravity:7:"+u.key7)
	}
	return keys
}

func (u decodedAgyUsage) hasTokens() bool {
	return u.uncachedInput+u.cachedInput+u.cacheWrite+u.output > 0
}

func scanAgyConversationDBs(roots []string, logMeta agyLogMeta, cache map[string]*agyDBCacheEntry) (records []agyRecord, dbCount int, newestMs int64, warnings []string) {
	dbs := collectAgyConversationDBs(roots)
	dbCount = len(dbs)
	for _, dbPath := range dbs {
		info, err := os.Stat(dbPath)
		if err != nil {
			continue
		}
		size, mtime := info.Size(), info.ModTime().UnixNano()
		var walSize, walMod int64
		if wInfo, werr := os.Stat(dbPath + "-wal"); werr == nil {
			walSize, walMod = wInfo.Size(), wInfo.ModTime().UnixNano()
		}
		if e, ok := cache[dbPath]; ok && e != nil {
			if e.Size == size && e.ModTime == mtime && e.WalSize == walSize && e.WalMod == walMod {
				records = append(records, e.Records...)
				if e.NewestMs > newestMs {
					newestMs = e.NewestMs
				}
				continue
			}
		}
		recs, maxTs, err := parseAgyConversationDB(dbPath, info.ModTime().UnixMilli(), logMeta)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("读取 Antigravity 会话库失败 %s: %v", filepath.Base(dbPath), err))
			continue
		}
		cache[dbPath] = &agyDBCacheEntry{
			Size:     size,
			ModTime:  mtime,
			WalSize:  walSize,
			WalMod:   walMod,
			Records:  recs,
			NewestMs: maxTs,
		}
		records = append(records, recs...)
		if maxTs > newestMs {
			newestMs = maxTs
		}
	}
	return records, dbCount, newestMs, warnings
}

func parseAgyConversationDB(dbPath string, fallbackMs int64, logMeta agyLogMeta) ([]agyRecord, int64, error) {
	db, err := openReadOnlySQLite(dbPath)
	if err != nil {
		return nil, 0, err
	}
	defer db.Close()

	convID := strings.TrimSuffix(filepath.Base(dbPath), filepath.Ext(dbPath))
	if convID == "" {
		return nil, 0, nil
	}

	modelByID := make(map[int64]string)
	var out []agyRecord
	var newestMs int64

	// 1. Parse gen_metadata: carries authoritative model slug (f1.f19) & usage (f1.f4).
	if rows, qerr := db.Query(`SELECT data FROM gen_metadata WHERE data IS NOT NULL`); qerr == nil {
		defer rows.Close()
		for rows.Next() {
			var blob []byte
			if rows.Scan(&blob) != nil || len(blob) == 0 {
				continue
			}
			for _, top := range readProtoFields(blob) {
				if top.num != 1 || top.wireType != 2 {
					continue
				}
				var modelID int64
				var modelSlug string
				var displayModel string
				var usage decodedAgyUsage
				for _, sub := range readProtoFields(top.bytes) {
					switch sub.num {
					case 3:
						if sub.wireType == 0 {
							modelID = int64(sub.varint)
						}
					case 4:
						if sub.wireType == 2 {
							usage = decodeAgyUsageSubmsg(sub.bytes)
						}
					case 19:
						if sub.wireType == 2 && utf8.Valid(sub.bytes) {
							modelSlug = strings.TrimSpace(string(sub.bytes))
						}
					case 21:
						if sub.wireType == 2 && utf8.Valid(sub.bytes) {
							displayModel = normalizeAgyDisplayModel(string(sub.bytes))
						}
					}
				}
				if usage.modelID > 0 && modelID == 0 {
					modelID = usage.modelID
				}
				model := modelSlug
				if model == "" {
					model = displayModel
				}
				if modelID > 0 && model != "" {
					modelByID[modelID] = model
				}
				if !usage.hasTokens() {
					continue
				}
				tsMs := int64(0)
				tsQual := 0
				for _, rid := range []string{usage.key11, usage.key12, usage.key7} {
					if rid != "" {
						if t := logMeta.RespTimes[rid]; t > 0 {
							tsMs = t
							tsQual = 1
							break
						}
					}
				}
				if tsMs == 0 {
					tsMs = fallbackMs
				}
				modelQual := 4
				if model == "" {
					model = logMeta.Models[convID]
					modelQual = 2
				}
				if model == "" {
					if modelID > 0 {
						model = fmt.Sprintf("antigravity-model-%d", modelID)
					} else {
						model = "antigravity-unknown"
					}
					modelQual = 1
				}
				if tsMs > newestMs {
					newestMs = tsMs
				}
				out = append(out, agyRecord{
					sessionID:        convID,
					timestampMs:      tsMs,
					model:            model,
					modelID:          modelID,
					modelQuality:     modelQual,
					timestampQuality: tsQual,
					keys:             usage.identityKeys(),
					uncachedInput:    usage.uncachedInput,
					cachedInput:      usage.cachedInput,
					cacheWrite:       usage.cacheWrite,
					output:           usage.output,
					reasoning:        usage.reasoning,
				})
			}
		}
	}

	// 2. Parse steps: provides exact millisecond timestamps (f7/f8/f1) & step usage (f9).
	if sRows, qerr := db.Query(`SELECT metadata FROM steps WHERE metadata IS NOT NULL`); qerr == nil {
		defer sRows.Close()
		for sRows.Next() {
			var blob []byte
			if sRows.Scan(&blob) != nil || len(blob) == 0 {
				continue
			}
			var startMs, endMs, end2Ms int64
			var modelID int64
			var usage decodedAgyUsage
			for _, f := range readProtoFields(blob) {
				switch f.num {
				case 1:
					if f.wireType == 2 {
						startMs = decodeProtoTimestampMs(f.bytes)
					}
				case 7:
					if f.wireType == 2 {
						endMs = decodeProtoTimestampMs(f.bytes)
					}
				case 8:
					if f.wireType == 2 {
						end2Ms = decodeProtoTimestampMs(f.bytes)
					}
				case 9:
					if f.wireType == 2 {
						usage = decodeAgyUsageSubmsg(f.bytes)
					}
				case 11:
					if f.wireType == 0 {
						modelID = int64(f.varint)
					}
				}
			}
			if !usage.hasTokens() {
				continue
			}
			if usage.modelID > 0 && modelID == 0 {
				modelID = usage.modelID
			}
			tsMs := endMs
			if tsMs <= 0 {
				tsMs = end2Ms
			}
			if tsMs <= 0 {
				tsMs = startMs
			}
			tsQual := 2
			if tsMs <= 0 {
				tsMs = fallbackMs
				tsQual = 0
			}
			model := modelByID[modelID]
			modelQual := 3
			if model == "" {
				model = logMeta.Models[convID]
				modelQual = 2
			}
			if model == "" {
				if modelID > 0 {
					model = fmt.Sprintf("antigravity-model-%d", modelID)
				} else {
					model = "antigravity-unknown"
				}
				modelQual = 1
			}
			if tsMs > newestMs {
				newestMs = tsMs
			}
			out = append(out, agyRecord{
				sessionID:        convID,
				timestampMs:      tsMs,
				model:            model,
				modelID:          modelID,
				modelQuality:     modelQual,
				timestampQuality: tsQual,
				keys:             usage.identityKeys(),
				uncachedInput:    usage.uncachedInput,
				cachedInput:      usage.cachedInput,
				cacheWrite:       usage.cacheWrite,
				output:           usage.output,
				reasoning:        usage.reasoning,
			})
		}
	}

	return out, newestMs, nil
}
