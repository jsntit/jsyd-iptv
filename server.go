package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

type epgDayCacheEntry struct {
	day      string
	channels map[string][]EPGRow
	lastUsed time.Time
}

type ServerState struct {
	mu           sync.RWMutex
	outDir       string
	logoDir      string
	epgCacheDays int
	name2id      map[string]string
	liveMap      map[string]LiveTarget
	epgLRU       map[string]*epgDayCacheEntry
}

func NewServerState(outDir, logoDir string, epgCacheDays int) *ServerState {
	return &ServerState{
		outDir:       outDir,
		logoDir:      logoDir,
		epgCacheDays: epgCacheDays,
		name2id:      make(map[string]string),
		liveMap:      make(map[string]LiveTarget),
		epgLRU:       make(map[string]*epgDayCacheEntry),
	}
}

func (s *ServerState) Reload() {
	newName2ID := make(map[string]string)
	newLiveMap := make(map[string]LiveTarget)

	p := filepath.Join(s.outDir, "fongmi.m3u")
	if f, err := os.Open(p); err == nil {
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64*1024), 1024*1024)
		for sc.Scan() {
			ln := sc.Text()
			if strings.HasPrefix(ln, "#EXTINF") {
				m := tvgIDRe.FindStringSubmatch(ln)
				idx := strings.LastIndex(ln, ",")
				if len(m) == 2 && idx >= 0 {
					nm := strings.TrimSpace(ln[idx+1:])
					if nm != "" {
						if _, exists := newName2ID[nm]; !exists {
							newName2ID[nm] = m[1]
						}
					}
				}
			} else if strings.HasPrefix(ln, "http://") {
				m := liveMapURLRe.FindStringSubmatch(ln)
				if len(m) == 4 {
					code := m[3]
					if _, exists := newLiveMap[code]; !exists {
						newLiveMap[code] = LiveTarget{Host: m[1], CP: m[2], Code: code}
					}
				}
			}
		}
		_ = f.Close()
	}

	s.mu.Lock()
	s.name2id = newName2ID
	s.liveMap = newLiveMap
	s.epgLRU = make(map[string]*epgDayCacheEntry)
	s.mu.Unlock()
}

func (s *ServerState) lookupUID(ch string) string {
	s.mu.RLock()
	uid, ok := s.name2id[ch]
	s.mu.RUnlock()
	if ok && uid != "" {
		return uid
	}
	return ch
}

func (s *ServerState) lookupLive(code string) (LiveTarget, bool) {
	s.mu.RLock()
	t, ok := s.liveMap[code]
	s.mu.RUnlock()
	return t, ok
}

// loadEPGDay 按需从 epg/day/<day>.json 加载并维护低内存 LRU 缓存（默认最多缓存 2 天）
func (s *ServerState) loadEPGDay(day string) map[string][]EPGRow {
	if s.epgCacheDays > 0 {
		s.mu.RLock()
		ent, ok := s.epgLRU[day]
		s.mu.RUnlock()
		if ok {
			s.mu.Lock()
			ent.lastUsed = time.Now()
			s.mu.Unlock()
			return ent.channels
		}
	}

	p := filepath.Join(s.outDir, "epg", "day", day+".json")
	b, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	var j struct {
		Channels map[string][]EPGRow `json:"channels"`
	}
	if err := json.Unmarshal(b, &j); err != nil || j.Channels == nil {
		return nil
	}

	if s.epgCacheDays > 0 {
		s.mu.Lock()
		for len(s.epgLRU) >= s.epgCacheDays {
			var oldestKey string
			var oldestTime time.Time
			first := true
			for k, v := range s.epgLRU {
				if first || v.lastUsed.Before(oldestTime) {
					oldestKey = k
					oldestTime = v.lastUsed
					first = false
				}
			}
			if oldestKey == "" {
				break
			}
			delete(s.epgLRU, oldestKey)
		}
		s.epgLRU[day] = &epgDayCacheEntry{day: day, channels: j.Channels, lastUsed: time.Now()}
		s.mu.Unlock()
	}
	return j.Channels
}

func (s *ServerState) lookupEPG(uid, day string) []EPGRow {
	if chs := s.loadEPGDay(day); chs != nil {
		if rows, ok := chs[uid]; ok {
			return rows
		}
		return []EPGRow{}
	}
	// 兜底读按台拆分文件
	p := filepath.Join(s.outDir, "epg", uid, day+".json")
	if b, err := os.ReadFile(p); err == nil {
		var j struct {
			EPGData []EPGRow `json:"epg_data"`
		}
		if json.Unmarshal(b, &j) == nil && j.EPGData != nil {
			return j.EPGData
		}
	}
	return []EPGRow{}
}

func (s *ServerState) resolveLogo(fn string) string {
	for _, d := range []string{filepath.Join(s.outDir, "logo"), s.logoDir} {
		p := filepath.Join(d, fn)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	return ""
}

func (s *ServerState) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	rawPath := r.URL.Path
	name := strings.TrimPrefix(rawPath, "/")

	if strings.HasPrefix(name, "logo/") {
		s.handleLogo(w, r, name[5:])
		return
	}
	if r.Method == http.MethodGet {
		if strings.HasPrefix(name, "epg/day/") {
			s.handleEPGDay(w, name[8:])
			return
		}
		if strings.HasPrefix(name, "epg/") {
			s.handleEPGOne(w, name[4:])
			return
		}
		if name == "diyp.php" || name == "diyp/epg" || name == "epg.php" || name == "diyp/epg.php" {
			s.handleEPGPHP(w, r)
			return
		}
		fullURI := r.RequestURI
		if (strings.HasPrefix(name, "gitv_live/") || strings.HasPrefix(name, "live/") ||
			strings.HasPrefix(name, "lookback/") || strings.Contains(fullURI, "/gitv_live/") ||
			strings.Contains(fullURI, "playseek=")) && !strings.HasPrefix(name, "epg/") {
			s.handleCatchup(w, r, name)
			return
		}
		if name == "status" {
			p := filepath.Join(s.outDir, ".meta.json")
			b, err := os.ReadFile(p)
			if err != nil {
				http.NotFound(w, r)
				return
			}
			sendBytes(w, b, "application/json; charset=utf-8", "no-store, max-age=0", nil)
			return
		}
	}

	if name == "epg.xml" && strings.Contains(strings.ToLower(r.Header.Get("Accept-Encoding")), "gzip") {
		gzp := filepath.Join(s.outDir, "epg.xml.gz")
		if st, err := os.Stat(gzp); err == nil && !st.IsDir() {
			if r.Method == http.MethodHead {
				w.Header().Set("Content-Type", "application/xml; charset=utf-8")
				w.Header().Set("Content-Encoding", "gzip")
				w.Header().Set("Vary", "Accept-Encoding")
				w.Header().Set("Content-Length", fmt.Sprintf("%d", st.Size()))
				w.WriteHeader(http.StatusOK)
				return
			}
			if b, err := os.ReadFile(gzp); err == nil {
				sendBytes(w, b, "application/xml; charset=utf-8", "no-store, max-age=0", map[string]string{
					"Content-Encoding": "gzip",
					"Vary":             "Accept-Encoding",
				})
				return
			}
		}
	}

	if !allowStaticFiles[name] {
		http.NotFound(w, r)
		return
	}
	p := filepath.Join(s.outDir, name)
	st, err := os.Stat(p)
	if err != nil || st.IsDir() {
		http.NotFound(w, r)
		return
	}
	ext := strings.ToLower(filepath.Ext(name))
	if ct, ok := mimeTypes[ext]; ok {
		w.Header().Set("Content-Type", ct)
	}
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Cache-Control", "no-store, max-age=0")
	http.ServeFile(w, r, p)
}

func sendBytes(w http.ResponseWriter, body []byte, ctype, cache string, extra map[string]string) {
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(body)))
	w.Header().Set("Cache-Control", cache)
	w.Header().Set("Access-Control-Allow-Origin", "*")
	for k, v := range extra {
		w.Header().Set(k, v)
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func sendJSON(w http.ResponseWriter, v any) {
	b, err := marshalCompact(v)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	sendBytes(w, b, "application/json; charset=utf-8", "no-store, max-age=0", nil)
}

func (s *ServerState) handleLogo(w http.ResponseWriter, r *http.Request, fn string) {
	if !logoFileRe.MatchString(fn) {
		http.NotFound(w, r)
		return
	}
	p := s.resolveLogo(fn)
	if p == "" {
		http.NotFound(w, r)
		return
	}
	ct := logoExts[strings.ToLower(filepath.Ext(fn))]
	if ct == "" {
		ct = "image/png"
	}
	if r.Method == http.MethodHead {
		if st, err := os.Stat(p); err == nil {
			w.Header().Set("Content-Type", ct)
			w.Header().Set("Content-Length", fmt.Sprintf("%d", st.Size()))
			w.WriteHeader(http.StatusOK)
			return
		}
		http.NotFound(w, r)
		return
	}
	b, err := os.ReadFile(p)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	sendBytes(w, b, ct, "public, max-age=604800", nil)
}

func (s *ServerState) handleEPGOne(w http.ResponseWriter, rel string) {
	if !epgOneRelRe.MatchString(rel) {
		http.Error(w, "Not Found", http.StatusNotFound)
		return
	}
	idx := strings.LastIndex(rel, "/")
	uid := rel[:idx]
	day := strings.TrimSuffix(rel[idx+1:], ".json")
	sendJSON(w, map[string]any{"date": day, "epg_data": s.lookupEPG(uid, day)})
}

func (s *ServerState) handleEPGDay(w http.ResponseWriter, rel string) {
	if !epgDayRelRe.MatchString(rel) {
		http.Error(w, "Not Found", http.StatusNotFound)
		return
	}
	day := strings.TrimSuffix(rel, ".json")
	if chs := s.loadEPGDay(day); chs != nil {
		sendJSON(w, map[string]any{"date": day, "channels": chs})
		return
	}
	sendJSON(w, map[string]any{"date": day, "channels": map[string]any{}})
}

func (s *ServerState) handleEPGPHP(w http.ResponseWriter, r *http.Request) {
	raw := r.URL.RawQuery
	q, _ := url.ParseQuery(raw)

	pick := func(k string) string {
		var cand []string
		for _, v := range q[k] {
			if uv, err := url.QueryUnescape(v); err == nil {
				v = uv
			}
			v = strings.TrimSpace(v)
			if v != "" && !strings.HasPrefix(v, "{") {
				cand = append(cand, v)
			}
		}
		re := regexp.MustCompile(`[?&]` + regexp.QuoteMeta(k) + `=([^&]*)`)
		for _, m := range re.FindAllStringSubmatch(raw, -1) {
			if len(m) == 2 {
				v := m[1]
				if uv, err := url.QueryUnescape(v); err == nil {
					v = uv
				}
				v = strings.TrimSpace(v)
				if v != "" && !strings.HasPrefix(v, "{") {
					cand = append(cand, v)
				}
			}
		}
		if len(cand) == 0 {
			return ""
		}
		return cand[len(cand)-1]
	}

	ch := pick("ch")
	if len([]rune(ch)) > 80 {
		ch = string([]rune(ch)[:80])
	}
	day := pick("date")
	format := strings.ToLower(pick("fmt"))
	if !dateStrRe.MatchString(day) {
		day = time.Now().In(tz8).Format("2006-01-02")
	}

	uid := s.lookupUID(ch)
	data := s.lookupEPG(uid, day)

	if format == "array" || format == "list" {
		type simpleRow struct {
			Start string `json:"start"`
			End   string `json:"end"`
			Title string `json:"title"`
		}
		arr := make([]simpleRow, 0, len(data))
		for _, row := range data {
			arr = append(arr, simpleRow{Start: row.Start, End: row.End, Title: row.Title})
		}
		sendJSON(w, arr)
		return
	}
	sendJSON(w, map[string]any{"key": uid, "date": day, "epg_data": data})
}

func (s *ServerState) handleCatchup(w http.ResponseWriter, r *http.Request, name string) {
	raw := r.RequestURI
	if raw == "" {
		raw = r.URL.RequestURI()
	}
	seek := strings.TrimSpace(r.URL.Query().Get("playseek"))

	var st, et int64
	if m := startTimeRe.FindStringSubmatch(raw); len(m) == 2 {
		st = parseTS(m[1])
	}
	if m := endTimeRe.FindStringSubmatch(raw); len(m) == 2 {
		et = parseTS(m[1])
	}
	if seek == "" && st > 0 {
		// CDN 切片按 10 秒网格对齐（片边界落在 :04/:14/:54）
		off := (4 - st%10 + 10) % 10
		if off > 0 {
			st += off
			if et > 0 {
				et += off
			}
		}
		if et <= st {
			et = st + 3600
		}
		seek = fmt.Sprintf("%s-%s",
			time.Unix(st, 0).In(tz8).Format("20060102150405"),
			time.Unix(et, 0).In(tz8).Format("20060102150405"))
		logf("[DIYP] starttime=%d endtime=%d -> playseek=%s", st, et, seek)
	} else if seek == "" && (strings.Contains(raw, "time=") || strings.Contains(raw, "playseek")) {
		cut := raw
		if len(cut) > 160 {
			cut = cut[:160]
		}
		logf("[DIYP] 未识别的时移参数：%s", cut)
	}

	code := ""
	if m := gitvLiveCodeRe.FindStringSubmatch(raw); len(m) == 2 {
		if _, ok := s.lookupLive(m[1]); ok {
			code = m[1]
		}
	}
	if code == "" {
		parts := strings.Split(name, "/")
		for i := len(parts) - 1; i >= 0; i-- {
			seg := parts[i]
			if u, err := url.PathUnescape(seg); err == nil {
				seg = u
			}
			t := extSplitRe.Split(seg, 2)[0]
			t = timeSuffixRe.ReplaceAllString(t, "")
			if t != "" {
				if _, ok := s.lookupLive(t); ok {
					code = t
					break
				}
			}
		}
	}
	if code == "" {
		http.NotFound(w, r)
		return
	}
	lt, _ := s.lookupLive(code)
	var target, cacheKey string
	ttl := 120 * time.Second
	if seek != "" {
		target = fmt.Sprintf("http://%s/%s/lookback/%s/%s/index.m3u8?playseek=%s", lt.Host, lt.CP, code, code, seek)
		cacheKey = code + "|back|" + seek
		ttl = 60 * time.Second
	} else {
		target = fmt.Sprintf("http://%s/%s/live1/%s/%s/1.m3u8", lt.Host, lt.CP, code, code)
		cacheKey = code + "|live"
	}
	target = followOnce(target, 6*time.Second, cacheKey, ttl)
	shortName := name
	if len(shortName) > 80 {
		shortName = shortName[:80]
	}
	logf("[中转] %s -> %s", shortName, redactURL(target))
	w.Header().Set("Location", target)
	w.Header().Set("Content-Length", "0")
	w.Header().Set("Cache-Control", "no-store, max-age=0")
	w.WriteHeader(http.StatusFound)
}
