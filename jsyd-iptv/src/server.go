package main

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type epgDayCacheEntry struct {
	day          string
	channels     map[string][]EPGRow
	lastUsedNano atomic.Int64
}

type epgLoadCall struct {
	wg       sync.WaitGroup
	channels map[string][]EPGRow
}

type ServerState struct {
	mu           sync.RWMutex
	outDir       string
	logoDir      string
	epgCacheDays int
	name2id      map[string]string
	normName2ID  map[string]string
	liveMap      map[string]LiveTarget
	epgLRU       map[string]*epgDayCacheEntry

	loadMu     sync.Mutex
	dayLoading map[string]*epgLoadCall
}

func normalizeChannelName(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch r {
		case ' ', '\t', '-', '_', '－', '—', '\u3000':
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func NewServerState(outDir, logoDir string, epgCacheDays int) *ServerState {
	return &ServerState{
		outDir:       outDir,
		logoDir:      logoDir,
		epgCacheDays: epgCacheDays,
		name2id:      make(map[string]string),
		normName2ID:  make(map[string]string),
		liveMap:      make(map[string]LiveTarget),
		epgLRU:       make(map[string]*epgDayCacheEntry),
		dayLoading:   make(map[string]*epgLoadCall),
	}
}

func (s *ServerState) Reload() {
	newName2ID := make(map[string]string)
	newNorm2ID := make(map[string]string)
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
						if norm := normalizeChannelName(nm); norm != "" {
							if _, exists := newNorm2ID[norm]; !exists {
								newNorm2ID[norm] = m[1]
							}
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
	s.normName2ID = newNorm2ID
	s.liveMap = newLiveMap
	s.epgLRU = make(map[string]*epgDayCacheEntry)
	s.mu.Unlock()
}

func (s *ServerState) lookupUID(ch string) string {
	s.mu.RLock()
	uid, ok := s.name2id[ch]
	if !ok || uid == "" {
		if norm := normalizeChannelName(ch); norm != "" {
			uid, ok = s.normName2ID[norm]
		}
	}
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

// loadEPGDay 按需从 epg/day/<day>.json 加载并维护低内存 LRU 缓存（内置单飞合并防并发重复读盘，命中路径零写锁）
func (s *ServerState) loadEPGDay(day string) map[string][]EPGRow {
	if s.epgCacheDays > 0 {
		s.mu.RLock()
		ent, ok := s.epgLRU[day]
		s.mu.RUnlock()
		if ok {
			ent.lastUsedNano.Store(time.Now().UnixNano())
			return ent.channels
		}
	}

	// 单飞合并：同一天冷缓存并发请求共享一次读盘与 JSON 反序列化
	s.loadMu.Lock()
	if call, inflight := s.dayLoading[day]; inflight {
		s.loadMu.Unlock()
		call.wg.Wait()
		return call.channels
	}
	call := &epgLoadCall{}
	call.wg.Add(1)
	s.dayLoading[day] = call
	s.loadMu.Unlock()

	defer func() {
		call.wg.Done()
		s.loadMu.Lock()
		delete(s.dayLoading, day)
		s.loadMu.Unlock()
	}()

	// 二次检查，避免刚释放前一批加载后再次读盘
	if s.epgCacheDays > 0 {
		s.mu.RLock()
		ent, ok := s.epgLRU[day]
		s.mu.RUnlock()
		if ok {
			ent.lastUsedNano.Store(time.Now().UnixNano())
			call.channels = ent.channels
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
	call.channels = j.Channels

	if s.epgCacheDays > 0 {
		nowNano := time.Now().UnixNano()
		s.mu.Lock()
		for len(s.epgLRU) >= s.epgCacheDays {
			var oldestKey string
			var oldestNano int64
			first := true
			for k, v := range s.epgLRU {
				ts := v.lastUsedNano.Load()
				if first || ts < oldestNano {
					oldestKey = k
					oldestNano = ts
					first = false
				}
			}
			if oldestKey == "" {
				break
			}
			delete(s.epgLRU, oldestKey)
		}
		ent := &epgDayCacheEntry{day: day, channels: j.Channels}
		ent.lastUsedNano.Store(nowNano)
		s.epgLRU[day] = ent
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
			s.handleEPGDay(w, r, name[8:])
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
			if st, err := os.Stat(p); err != nil || st.IsDir() {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store, max-age=0")
			w.Header().Set("Access-Control-Allow-Origin", "*")
			http.ServeFile(w, r, p)
			return
		}
	}

	if name == "epg.xml" {
		gzp := filepath.Join(s.outDir, "epg.xml.gz")
		if strings.Contains(strings.ToLower(r.Header.Get("Accept-Encoding")), "gzip") {
			if st, err := os.Stat(gzp); err == nil && !st.IsDir() {
				w.Header().Set("Content-Type", "application/xml; charset=utf-8")
				w.Header().Set("Content-Encoding", "gzip")
				w.Header().Set("Vary", "Accept-Encoding")
				w.Header().Set("Cache-Control", "no-store, max-age=0")
				w.Header().Set("Access-Control-Allow-Origin", "*")
				http.ServeFile(w, r, gzp)
				return
			}
		}
		// 若启用 --epg-gzip 导致磁盘仅存 epg.xml.gz，对不支持 gzip 的客户端自动流式解压兜底
		xmlp := filepath.Join(s.outDir, "epg.xml")
		if _, err := os.Stat(xmlp); os.IsNotExist(err) {
			if f, err2 := os.Open(gzp); err2 == nil {
				defer func() { _ = f.Close() }()
				if gzr, err3 := gzip.NewReader(f); err3 == nil {
					defer func() { _ = gzr.Close() }()
					w.Header().Set("Content-Type", "application/xml; charset=utf-8")
					w.Header().Set("Cache-Control", "no-store, max-age=0")
					w.Header().Set("Access-Control-Allow-Origin", "*")
					if r.Method != http.MethodHead {
						_, _ = io.Copy(w, gzr)
					}
					return
				}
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
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "public, max-age=604800")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	http.ServeFile(w, r, p)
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

func (s *ServerState) handleEPGDay(w http.ResponseWriter, r *http.Request, rel string) {
	if !epgDayRelRe.MatchString(rel) {
		http.Error(w, "Not Found", http.StatusNotFound)
		return
	}
	p := filepath.Join(s.outDir, "epg", "day", rel)
	if st, err := os.Stat(p); err == nil && !st.IsDir() {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store, max-age=0")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		http.ServeFile(w, r, p)
		return
	}
	day := strings.TrimSuffix(rel, ".json")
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
		if re := epgPHPParamRe[k]; re != nil {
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
	target = followOnceCtx(r.Context(), target, 6*time.Second, cacheKey, ttl)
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
