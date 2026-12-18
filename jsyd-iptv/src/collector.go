package main

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var sharedTransport = &http.Transport{
	DialContext: (&net.Dialer{
		Timeout:   8 * time.Second,
		KeepAlive: 30 * time.Second,
	}).DialContext,
	MaxIdleConns:        64,
	MaxIdleConnsPerHost: 24,
	IdleConnTimeout:     60 * time.Second,
}

var sharedHTTPClient = &http.Client{
	Transport: sharedTransport,
}

var noRedirectClient = &http.Client{
	Transport: sharedTransport,
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

func httpGet(rawURL string, timeout time.Duration, retries int) ([]byte, error) {
	return httpGetCtx(context.Background(), rawURL, timeout, retries)
}

func httpGetCtx(parent context.Context, rawURL string, timeout time.Duration, retries int) ([]byte, error) {
	var lastErr error
	for i := 0; i <= retries; i++ {
		if err := parent.Err(); err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(parent, timeout)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			cancel()
			return nil, err
		}
		req.Header.Set("User-Agent", userAgent)
		resp, err := sharedHTTPClient.Do(req)
		if err != nil {
			cancel()
			if parent.Err() != nil {
				return nil, parent.Err()
			}
			lastErr = err
			if i < retries {
				select {
				case <-parent.Done():
					return nil, parent.Err()
				case <-time.After(500 * time.Millisecond):
				}
			}
			continue
		}
		body, rerr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		cancel()
		if rerr != nil {
			if parent.Err() != nil {
				return nil, parent.Err()
			}
			lastErr = rerr
			if i < retries {
				select {
				case <-parent.Done():
					return nil, parent.Err()
				case <-time.After(500 * time.Millisecond):
				}
			}
			continue
		}
		if resp.StatusCode >= 400 {
			lastErr = fmt.Errorf("HTTP %d", resp.StatusCode)
			if i < retries {
				select {
				case <-parent.Done():
					return nil, parent.Err()
				case <-time.After(500 * time.Millisecond):
				}
			}
			continue
		}
		return body, nil
	}
	return nil, lastErr
}

type targetCacheEntry struct {
	expires time.Time
	target  string
}

var (
	targetCacheMu sync.Mutex
	targetCache   = make(map[string]targetCacheEntry)
	followFunc    = followOnceImpl
)

func followOnce(rawURL string, timeout time.Duration, cacheKey string, ttl time.Duration) string {
	return followOnceCtx(context.Background(), rawURL, timeout, cacheKey, ttl)
}

func followOnceCtx(ctx context.Context, rawURL string, timeout time.Duration, cacheKey string, ttl time.Duration) string {
	if ctx == nil {
		ctx = context.Background()
	}
	return followFunc(ctx, rawURL, timeout, cacheKey, ttl)
}

func followOnceImpl(parent context.Context, rawURL string, timeout time.Duration, cacheKey string, ttl time.Duration) string {
	key := cacheKey
	if key == "" {
		key = rawURL
	}
	now := time.Now()
	targetCacheMu.Lock()
	if hit, ok := targetCache[key]; ok && hit.expires.After(now) {
		targetCacheMu.Unlock()
		return hit.target
	}
	targetCacheMu.Unlock()

	final := rawURL
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	if req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil); err == nil {
		req.Header.Set("User-Agent", userAgent)
		if resp, err := noRedirectClient.Do(req); err == nil {
			if resp.StatusCode == 301 || resp.StatusCode == 302 || resp.StatusCode == 303 ||
				resp.StatusCode == 307 || resp.StatusCode == 308 {
				if loc := resp.Header.Get("Location"); loc != "" {
					if baseU, err1 := url.Parse(rawURL); err1 == nil {
						if locU, err2 := url.Parse(loc); err2 == nil {
							final = baseU.ResolveReference(locU).String()
						}
					}
				}
			}
			_, _ = io.CopyN(io.Discard, resp.Body, 64)
			_ = resp.Body.Close()
		}
	}

	if final != rawURL && ttl > 0 {
		now = time.Now()
		targetCacheMu.Lock()
		if len(targetCache) >= maxTargetCache {
			for k, v := range targetCache {
				if !v.expires.After(now) {
					delete(targetCache, k)
				}
			}
			for len(targetCache) >= maxTargetCache {
				var oldestKey string
				var oldestTime time.Time
				first := true
				for k, v := range targetCache {
					if first || v.expires.Before(oldestTime) {
						oldestKey = k
						oldestTime = v.expires
						first = false
					}
				}
				if oldestKey == "" {
					break
				}
				delete(targetCache, oldestKey)
			}
		}
		targetCache[key] = targetCacheEntry{expires: now.Add(ttl), target: final}
		targetCacheMu.Unlock()
	}
	return final
}

func ability(district string, level int) string {
	var raw string
	if level == 0 {
		raw = fmt.Sprintf(`{"deviceGroupIds":["1697"],"districtCode":"%s"}`, district)
	} else {
		raw = fmt.Sprintf(`{"districtCode":"%s"}`, district)
	}
	return url.QueryEscape(raw)
}

// ---------- 1. 频道采集 ----------

type apiPoster struct {
	PosterType int    `json:"posterType"`
	PosterURL  string `json:"posterUrl"`
}

type apiResolution struct {
	Name         string      `json:"name"`
	URL          string      `json:"url"`
	MulticastURL string      `json:"multicastUrl"`
	Poster       []apiPoster `json:"poster"`
}

type flexInt int

func (fi *flexInt) UnmarshalJSON(b []byte) error {
	s := strings.Trim(strings.TrimSpace(string(b)), `"`)
	if s == "" || s == "null" {
		*fi = 0
		return nil
	}
	if v, err := strconv.Atoi(s); err == nil {
		*fi = flexInt(v)
	} else {
		*fi = 0
	}
	return nil
}

type apiChannel struct {
	UUID              string          `json:"uuid"`
	Name              string          `json:"name"`
	Num               flexInt         `json:"num"`
	DefaultResolution string          `json:"defaultResolution"`
	IsShowBack        flexInt         `json:"isShowBack"`
	IsLocal           flexInt         `json:"isLocal"`
	Resolution        []apiResolution `json:"resolution"`
}

type apiChannelListResp struct {
	ResultCode    string `json:"resultCode"`
	ResultMessage string `json:"resultMessage"`
	Content       struct {
		Channels []apiChannel `json:"channels"`
	} `json:"content"`
}

type apiAssortResp struct {
	Content struct {
		AssortList []struct {
			AssortID   json.RawMessage `json:"assortId"`
			AssortName string          `json:"assortName"`
			SortNum    flexInt         `json:"sortNum"`
		} `json:"assortList"`
	} `json:"content"`
}

func parseStream(res *apiResolution) (string, string) {
	if res == nil || res.URL == "" {
		return "", ""
	}
	m := liveStreamRe.FindStringSubmatch(res.URL)
	if len(m) != 3 {
		return "", ""
	}
	return m[1], m[2]
}

func pickResolution(ch apiChannel) *apiResolution {
	for i := range ch.Resolution {
		if ch.Resolution[i].Name == ch.DefaultResolution && ch.Resolution[i].URL != "" {
			return &ch.Resolution[i]
		}
	}
	for i := range ch.Resolution {
		if ch.Resolution[i].URL != "" {
			return &ch.Resolution[i]
		}
	}
	if len(ch.Resolution) > 0 {
		return &ch.Resolution[0]
	}
	return nil
}

func pickPoster(res *apiResolution) string {
	if res == nil {
		return ""
	}
	for _, want := range []int{103, 100, -1} {
		for _, p := range res.Poster {
			if (want == -1 || p.PosterType == want) && p.PosterURL != "" {
				return p.PosterURL
			}
		}
	}
	return ""
}

func channelList(ctx context.Context, ab, assort string) ([]Channel, error) {
	u := fmt.Sprintf("%s/lvps/channelList?assortId=%s&serviceChannelId=&isShowNewProgram=true&abilityString=%s&t=%d",
		epgAPI, assort, ab, time.Now().UnixMilli())
	b, err := httpGetCtx(ctx, u, 20*time.Second, 1)
	if err != nil {
		return nil, err
	}
	var resp apiChannelListResp
	if err := json.Unmarshal(b, &resp); err != nil {
		return nil, err
	}
	if resp.ResultCode != "" && resp.ResultCode != "000" {
		return nil, fmt.Errorf("channelList(%s) %s", assort, resp.ResultMessage)
	}
	out := make([]Channel, 0, len(resp.Content.Channels))
	for i, c := range resp.Content.Channels {
		res := pickResolution(c)
		cp, code := parseStream(res)
		if cp == "" {
			continue
		}
		resName, mcast := "", ""
		if res != nil {
			resName = res.Name
			mcast = res.MulticastURL
		}
		out = append(out, Channel{
			UUID:       c.UUID,
			Name:       strings.TrimSpace(c.Name),
			Num:        int(c.Num),
			Idx:        i,
			CP:         cp,
			Code:       code,
			Back:       int(c.IsShowBack),
			Local:      int(c.IsLocal),
			LogoRemote: pickPoster(res),
			Res:        resName,
			Mcast:      mcast,
		})
	}
	return out, nil
}

func fetchGroups(ctx context.Context, ab string) []groupDef {
	u := fmt.Sprintf("%s/lvps/getOpenNewAssortment?serviceChannelId=&abilityString=%s", epgAPI, ab)
	b, err := httpGetCtx(ctx, u, 20*time.Second, 1)
	if err != nil {
		logf("      分组接口失败(%v)，用内置表", err)
		return defaultGroups
	}
	var resp apiAssortResp
	if err := json.Unmarshal(b, &resp); err != nil {
		logf("      分组接口解析失败(%v)，用内置表", err)
		return defaultGroups
	}
	gs := make([]groupDef, 0, len(resp.Content.AssortList))
	for _, x := range resp.Content.AssortList {
		id := strings.Trim(strings.TrimSpace(string(x.AssortID)), `"`)
		if id == "" || x.AssortName == "全部" || x.AssortName == "收藏" || x.AssortName == "最新" {
			continue
		}
		if _, err := strconv.Atoi(id); err != nil {
			continue
		}
		sn := int(x.SortNum)
		if sn == 0 {
			sn = 99
		}
		gs = append(gs, groupDef{ID: id, Name: x.AssortName, Sort: sn})
	}
	if len(gs) == 0 {
		return defaultGroups
	}
	sort.Slice(gs, func(i, j int) bool { return gs[i].Sort < gs[j].Sort })
	return gs
}

func cityGroup(code, home string) string {
	if name, ok := cityNameMap[code]; ok && name != "" {
		return "本地·" + name
	}
	if hn, ok := cityNameMap[home]; ok && hn != "" {
		return "本地·" + hn
	}
	return "本地·本地"
}

func extraChannels(seen map[string]bool) []Channel {
	out := make([]Channel, 0, len(extraTable))
	for _, e := range extraTable {
		if seen[e.Code] {
			continue
		}
		seen[e.Code] = true
		out = append(out, Channel{
			UUID:    e.Code,
			Name:    e.Name,
			Num:     e.Num,
			Idx:     len(out),
			CP:      "gitv",
			Code:    e.Code,
			Back:    1,
			Res:     "轮播",
			Group:   "轮播点播",
			IsExtra: true,
		})
	}
	return out
}

func collectCtx(ctx context.Context, homeCity string, extra bool) ([]Channel, map[string]int, error) {
	ab := ability(provinceCode, 0)
	logf("[1/6] 拉全省频道表 ...")
	base, err := channelList(ctx, ab, assortAll)
	if err != nil {
		return nil, nil, err
	}
	logf("      频道 %d 台", len(base))

	gs := fetchGroups(ctx, ab)
	gnames := make([]string, 0, len(gs))
	for _, g := range gs {
		gnames = append(gnames, g.Name)
	}
	logf("      官方分组 %d 个：%s", len(gs), strings.Join(gnames, "、"))

	// 并发拉取各官方分组（按原分组顺序合并，保证结果确定性）
	groupResults := make([][]Channel, len(gs))
	{
		var wg sync.WaitGroup
		sem := make(chan struct{}, 6)
		for idx, g := range gs {
			if g.Name == "本地" {
				continue
			}
			wg.Add(1)
			sem <- struct{}{}
			go func(i int, gd groupDef) {
				defer wg.Done()
				defer func() { <-sem }()
				sub, err := channelList(ctx, ab, gd.ID)
				if err != nil {
					logf("      分组 %s(%s) 失败: %v", gd.Name, gd.ID, err)
					return
				}
				groupResults[i] = sub
			}(idx, g)
		}
		wg.Wait()
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	member := make(map[string][]string)
	for idx, g := range gs {
		for _, c := range groupResults[idx] {
			member[c.UUID] = append(member[c.UUID], g.Name)
		}
	}

	logf("[2/6] 拉 13 市“本地”清单 ...")
	cityLists := make(map[string][]Channel, len(cities))
	{
		var (
			mu  sync.Mutex
			wg  sync.WaitGroup
			sem = make(chan struct{}, 6)
		)
		for _, ct := range cities {
			wg.Add(1)
			sem <- struct{}{}
			go func(c cityDef) {
				defer wg.Done()
				defer func() { <-sem }()
				for lvl := 0; lvl <= 1; lvl++ {
					lst, err := channelList(ctx, ability(c.Code, lvl), assortLocal)
					if err == nil {
						mu.Lock()
						cityLists[c.Code] = lst
						mu.Unlock()
						return
					}
					if ctx.Err() != nil {
						return
					}
					if lvl == 1 {
						logf("      %s(%s) 失败: %v", c.Name, c.Code, err)
					}
				}
			}(ct)
		}
		wg.Wait()
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}

	// 计算 13 市共有（省级台）
	common := make(map[string]bool)
	firstCity := true
	for _, lst := range cityLists {
		cur := make(map[string]bool, len(lst))
		for _, c := range lst {
			cur[c.UUID] = true
		}
		if firstCity {
			common = cur
			firstCity = false
		} else {
			for k := range common {
				if !cur[k] {
					delete(common, k)
				}
			}
		}
	}
	logf("      13 市共有（省级台）%d 台", len(common))

	cityOf := make(map[string]string)
	cityRank := make(map[string]int)
	cityCounts := make(map[string]int, len(cities))
	summaryParts := make([]string, 0, len(cities))
	for _, ct := range cities {
		lst := cityLists[ct.Code]
		n := 0
		for i, c := range lst {
			if common[c.UUID] || cityOf[c.UUID] != "" {
				continue
			}
			cityOf[c.UUID] = ct.Code
			cityRank[c.UUID] = i
			n++
		}
		cityCounts[ct.Name] = n
		summaryParts = append(summaryParts, fmt.Sprintf("%s%d", ct.Name, n))
	}
	logf("      13 市本地台：%s", strings.Join(summaryParts, "、"))

	chs := make([]Channel, 0, len(base)+len(extraTable))
	seen := make(map[string]bool, len(base)+len(extraTable))
	for _, c := range base {
		if seen[c.UUID] {
			continue
		}
		seen[c.UUID] = true
		if cc, ok := cityOf[c.UUID]; ok {
			c.Group = cityGroup(cc, homeCity)
			c.City = cc
			if rk, ok2 := cityRank[c.UUID]; ok2 {
				c.Num = rk
			}
		} else {
			mgs := member[c.UUID]
			for _, bg := range baseGroups {
				found := false
				for _, mg := range mgs {
					if mg == bg {
						found = true
						break
					}
				}
				if found {
					c.Group = bg
					break
				}
			}
			if c.Group == "" {
				if c.Local != 0 {
					c.Group = cityGroup(homeCity, homeCity)
				} else {
					c.Group = "其他"
				}
			}
		}
		chs = append(chs, c)
	}

	if extra {
		chs = append(chs, extraChannels(seen)...)
		logf("      --extra 追加后 %d 台", len(chs))
	}

	// 补归类 + 剔除重复旧源 cctv-1 + 台名规范化
	filtered := make([]Channel, 0, len(chs))
	for _, c := range chs {
		if c.UUID == "cctv-1" {
			continue
		}
		if c.Group == "其他" {
			switch {
			case strings.HasPrefix(c.UUID, "GITV-JS-") || strings.HasPrefix(c.UUID, "GITV-GG-") ||
				strings.HasPrefix(c.UUID, "COSHD-") || strings.HasPrefix(c.UUID, "HD-4000k-") ||
				strings.HasPrefix(c.UUID, "XKDHD-"):
				c.Group = "轮播"
			case strings.Contains(c.Name, "体育") || strings.Contains(c.Name, "高尔夫") || strings.Contains(c.Name, "网球"):
				c.Group = "体育"
			case strings.HasPrefix(c.Name, "江苏"):
				c.Group = "卫视"
			}
		}
		c.Name = cctv4kRe.ReplaceAllString(c.Name, "CCTV-$1 4K")
		filtered = append(filtered, c)
	}
	chs = filtered

	// 重名加城市后缀
	dup := make(map[string]int, len(chs))
	for _, c := range chs {
		dup[c.Name]++
	}
	for i := range chs {
		if dup[chs[i].Name] > 1 && chs[i].City != "" {
			cn := cityNameMap[chs[i].City]
			if cn == "" {
				cn = chs[i].City
			}
			chs[i].Name = fmt.Sprintf("%s（%s）", chs[i].Name, cn)
		}
	}

	// 排序 + 连续台号
	prio := make([]string, 0, 32)
	prio = append(prio, "超高清", "央视", cityGroup(homeCity, homeCity))
	for _, ct := range cities {
		if ct.Code != homeCity {
			prio = append(prio, "本地·"+ct.Name)
		}
	}
	prio = append(prio, "卫视", "体育", "专业频道", "影视", "少儿", "生活", "广播", "购物", "轮播", "轮播点播", "其他")
	prioIdx := make(map[string]int, len(prio))
	for i, g := range prio {
		prioIdx[g] = i
	}
	sort.Slice(chs, func(i, j int) bool {
		gi, ok1 := prioIdx[chs[i].Group]
		if !ok1 {
			gi = len(prio)
		}
		gj, ok2 := prioIdx[chs[j].Group]
		if !ok2 {
			gj = len(prio)
		}
		if gi != gj {
			return gi < gj
		}
		if chs[i].Num != chs[j].Num {
			return chs[i].Num < chs[j].Num
		}
		return chs[i].Name < chs[j].Name
	})

	backCnt, logoCnt := 0, 0
	for i := range chs {
		chs[i].No = i + 1
		if chs[i].Back != 0 {
			backCnt++
		}
		if chs[i].LogoRemote != "" {
			logoCnt++
		}
	}
	logf("      最终 %d 台｜可回看 %d｜有台标 %d", len(chs), backCnt, logoCnt)
	return chs, cityCounts, nil
}

// ---------- 2. 节目单采集 ----------

type apiProgramResp struct {
	Content []struct {
		Programs []struct {
			ProgramName   string  `json:"programName"`
			StartTime     flexInt `json:"startTime"`
			EndTime       flexInt `json:"endTime"`
			TvsouItemType string  `json:"tvsouItemType"`
			Resolution    []struct {
				BackPlayURL string `json:"backPlayUrl"`
			} `json:"resolution"`
		} `json:"programs"`
	} `json:"content"`
}

func fetchProgramsCtx(ctx context.Context, chs []Channel) ([]Program, int) {
	now := time.Now().In(tz8)
	s0 := now.AddDate(0, 0, -(epgSpan - 2)).Format("20060102")
	e0 := now.AddDate(0, 0, 1).Format("20060102")

	type job struct{ ch Channel }
	jobs := make(chan job, len(chs))
	for _, c := range chs {
		jobs <- job{ch: c}
	}
	close(jobs)

	var (
		mu   sync.Mutex
		out  []Program
		fail int32
		done int32
		wg   sync.WaitGroup
	)
	workers := 10
	wg.Add(workers)
	for w := 0; w < workers; w++ {
		go func() {
			defer wg.Done()
			for j := range jobs {
				if ctx.Err() != nil {
					return
				}
				dist := j.ch.City
				if dist == "" {
					dist = provinceCode
				}
				ab := ability(dist, 0)
				u := fmt.Sprintf("%s/lvps/getAllProgramlist?startDate=%s&endDate=%s&pos=fullplayer&allDay=true&uuid=%s&channelType=&relatedId=&copyrightTip=&serviceChannelId=&abilityString=%s&t=%d",
					epgAPI, s0, e0, url.QueryEscape(j.ch.UUID), ab, time.Now().UnixMilli())
				b, err := httpGetCtx(ctx, u, 25*time.Second, 1)
				if err != nil {
					atomic.AddInt32(&fail, 1)
				} else {
					var resp apiProgramResp
					if err := json.Unmarshal(b, &resp); err != nil {
						atomic.AddInt32(&fail, 1)
					} else {
						var local []Program
						for _, day := range resp.Content {
							for _, p := range day.Programs {
								if p.StartTime == 0 || p.EndTime == 0 {
									continue
								}
								backURL := ""
								for _, r2 := range p.Resolution {
									if r2.BackPlayURL != "" {
										backURL = r2.BackPlayURL
										break
									}
								}
								title := strings.TrimSpace(p.ProgramName)
								if title == "" {
									title = "节目"
								}
								local = append(local, Program{
									UUID:  j.ch.UUID,
									Title: title,
									Start: int64(p.StartTime),
									End:   int64(p.EndTime),
									URL:   backURL,
									Cat:   p.TvsouItemType,
								})
							}
						}
						if len(local) > 0 {
							mu.Lock()
							out = append(out, local...)
							mu.Unlock()
						}
					}
				}
				n := atomic.AddInt32(&done, 1)
				if n%60 == 0 {
					logf("      %d/%d", n, len(chs))
				}
			}
		}()
	}
	wg.Wait()
	logf("[3/6] 节目单 %d 条（%d 台失败）", len(out), fail)
	return out, int(fail)
}

// ---------- 3. 台标本地化 ----------

func localizeLogosCtx(ctx context.Context, chs []Channel, logoDir string) int {
	_ = os.MkdirAll(logoDir, 0o755)
	jobs := make(chan int, len(chs))
	for i := range chs {
		jobs <- i
	}
	close(jobs)

	var (
		okCnt int32
		wg    sync.WaitGroup
	)
	workers := 16
	wg.Add(workers)
	for w := 0; w < workers; w++ {
		go func() {
			defer wg.Done()
			for idx := range jobs {
				if ctx.Err() != nil {
					return
				}
				u := chs[idx].LogoRemote
				if u == "" {
					continue
				}
				ext := ".png"
				if parsed, err := url.Parse(u); err == nil {
					e := strings.ToLower(path.Ext(parsed.Path))
					if _, ok := logoExts[e]; ok {
						ext = e
					}
				}
				sum := md5.Sum([]byte(u))
				fn := hex.EncodeToString(sum[:])[:12] + ext
				p := filepath.Join(logoDir, fn)
				need := true
				if st, err := os.Stat(p); err == nil && st.Size() > 300 {
					need = false
				}
				if need {
					data, err := httpGetCtx(ctx, u, 12*time.Second, 1)
					if err != nil || len(data) < 300 {
						continue
					}
					if err := putFile(p, data); err != nil {
						continue
					}
				}
				chs[idx].LogoFile = fn
				atomic.AddInt32(&okCnt, 1)
			}
		}()
	}
	wg.Wait()

	keep := make(map[string]bool, len(chs))
	for _, c := range chs {
		if c.LogoFile != "" {
			keep[c.LogoFile] = true
		}
	}
	if entries, err := os.ReadDir(logoDir); err == nil {
		for _, ent := range entries {
			fn := ent.Name()
			if keep[fn] || strings.HasSuffix(fn, ".tmp") || ent.IsDir() {
				continue
			}
			_ = os.Remove(filepath.Join(logoDir, fn))
		}
	}
	logf("[4/6] 台标本地化 %d/%d（目录 %s）", okCnt, len(chs), logoDir)
	return int(okCnt)
}

// ---------- 4. CDN 测速与探测 ----------

var probeURLFunc = probeURLImpl

func probeURL(rawURL string, timeout time.Duration) bool {
	return probeURLCtx(context.Background(), rawURL, timeout)
}

func probeURLCtx(ctx context.Context, rawURL string, timeout time.Duration) bool {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return false
	}
	return probeURLFunc(ctx, rawURL, timeout)
}

func probeURLImpl(ctx context.Context, rawURL string, timeout time.Duration) bool {
	b, err := httpGetCtx(ctx, rawURL, timeout, 0)
	if err != nil {
		return false
	}
	head := b
	if len(head) > 200 {
		head = head[:200]
	}
	return bytes.Contains(head, []byte("#EXTM3U"))
}

type cdnResult struct {
	Host string
	MS   int
}

func probeHostCtx(ctx context.Context, host, cp, code string, timeout time.Duration) (cdnResult, bool) {
	paths := []string{
		fmt.Sprintf("/%s/live1/%s/%s/1.m3u8", cp, code, code),
		fmt.Sprintf("/gitv/live1/%s/%s/1.m3u8", code, code),
	}
	for _, p := range paths {
		if ctx.Err() != nil {
			return cdnResult{}, false
		}
		t0 := time.Now()
		b, err := httpGetCtx(ctx, fmt.Sprintf("http://%s:6610%s", host, p), timeout, 0)
		if err != nil {
			continue
		}
		head := b
		if len(head) > 200 {
			head = head[:200]
		}
		if bytes.Contains(head, []byte("#EXTM3U")) {
			return cdnResult{Host: host, MS: int(time.Since(t0).Milliseconds())}, true
		}
	}
	return cdnResult{}, false
}

type cdnCacheFile struct {
	TS    int64    `json:"ts"`
	Hosts []string `json:"hosts"`
}

func rankCDN(sample Channel, cdnMark string) ([]cdnResult, error) {
	return rankCDNCtx(context.Background(), sample, cdnMark)
}

func rankCDNCtx(ctx context.Context, sample Channel, cdnMark string) ([]cdnResult, error) {
	logf("[5/6] CDN 池测速（%d 个主机）...", len(cdnPool))
	jobs := make(chan string, len(cdnPool))
	for _, h := range cdnPool {
		jobs <- h
	}
	close(jobs)

	var (
		mu  sync.Mutex
		got []cdnResult
		wg  sync.WaitGroup
	)
	workers := 20
	wg.Add(workers)
	for w := 0; w < workers; w++ {
		go func() {
			defer wg.Done()
			for h := range jobs {
				if ctx.Err() != nil {
					return
				}
				if r, ok := probeHostCtx(ctx, h, sample.CP, sample.Code, 3*time.Second); ok {
					mu.Lock()
					got = append(got, r)
					mu.Unlock()
				}
			}
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	sort.Slice(got, func(i, j int) bool { return got[i].MS < got[j].MS })
	if len(got) == 0 {
		return nil, errors.New("CDN 池全部不通（检查是否在江苏移动宽带下）")
	}
	logf("      可用 %d 个，最快 %s（%dms）", len(got), got[0].Host, got[0].MS)

	hosts := make([]string, len(got))
	for i, r := range got {
		hosts[i] = r.Host
	}
	if b, err := json.Marshal(cdnCacheFile{TS: time.Now().Unix(), Hosts: hosts}); err == nil {
		_ = putFile(cdnMark, b)
	}
	return got, nil
}

func cachedCDN(cdnMark string, maxAge time.Duration) []string {
	if b, err := os.ReadFile(cdnMark); err == nil {
		var j cdnCacheFile
		if json.Unmarshal(b, &j) == nil {
			if maxAge > 0 && time.Since(time.Unix(j.TS, 0)) > maxAge {
				return nil
			}
			var hs []string
			for _, h := range j.Hosts {
				if cdnPoolSet[h] {
					hs = append(hs, h)
				}
			}
			if len(hs) > 0 {
				return hs
			}
		}
	}
	if maxAge > 0 {
		return nil
	}
	cp := make([]string, len(cdnPool))
	copy(cp, cdnPool)
	return cp
}

func filterExtraChannelsCtx(ctx context.Context, chs []Channel, cdn string) []Channel {
	var extraIdx []int
	for i, c := range chs {
		if c.IsExtra {
			extraIdx = append(extraIdx, i)
		}
	}
	if len(extraIdx) == 0 {
		return chs
	}

	okFlags := make([]bool, len(extraIdx))
	jobs := make(chan int, len(extraIdx))
	for i := range extraIdx {
		jobs <- i
	}
	close(jobs)

	var wg sync.WaitGroup
	workers := 12
	wg.Add(workers)
	for w := 0; w < workers; w++ {
		go func() {
			defer wg.Done()
			for pos := range jobs {
				if ctx.Err() != nil {
					return
				}
				c := chs[extraIdx[pos]]
				u := fmt.Sprintf("http://%s:6610/%s/live1/%s/%s/1.m3u8", cdn, c.CP, c.Code, c.Code)
				okFlags[pos] = probeURLCtx(ctx, u, 5*time.Second)
			}
		}()
	}
	wg.Wait()

	goodExtra := make(map[string]bool)
	for pos, ok := range okFlags {
		if ok {
			goodExtra[chs[extraIdx[pos]].UUID] = true
		}
	}

	out := make([]Channel, 0, len(chs))
	for _, c := range chs {
		if c.IsExtra && !goodExtra[c.UUID] {
			continue
		}
		out = append(out, c)
	}
	for i := range out {
		out[i].No = i + 1
	}
	if dropped := len(extraIdx) - len(goodExtra); dropped > 0 {
		logf("      --extra 实测剔除不可播轮播台 %d 个（保留 %d/%d）", dropped, len(goodExtra), len(extraIdx))
	}
	return out
}
