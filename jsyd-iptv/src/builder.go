package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

func liveURL(cdn string, c Channel) string {
	return fmt.Sprintf("http://%s:6610/%s/live1/%s/%s/1.m3u8", cdn, c.CP, c.Code, c.Code)
}

func backTemplateURL(cdn string, c Channel) string {
	return fmt.Sprintf("http://%s:6610/%s/lookback/%s/%s/index.m3u8?playseek=${(b)yyyyMMddHHmmss}-${(e)yyyyMMddHHmmss}",
		cdn, c.CP, c.Code, c.Code)
}

func dataOf(items []Program, cdn string, ch *Channel) []EPGRow {
	sorted := make([]Program, len(items))
	copy(sorted, items)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Start < sorted[j].Start })

	out := make([]EPGRow, 0, len(sorted))
	for _, p := range sorted {
		st := time.Unix(p.Start, 0).In(tz8)
		et := time.Unix(p.End, 0).In(tz8)
		row := EPGRow{
			Start: st.Format("15:04"),
			End:   et.Format("15:04"),
			Title: p.Title,
			Cat:   p.Cat,
		}
		if ch != nil && ch.Back != 0 {
			row.URL = fmt.Sprintf("http://%s:6610/%s/lookback/%s/%s/index.m3u8?playseek=%s-%s",
				cdn, ch.CP, ch.Code, ch.Code, st.Format("20060102150405"), et.Format("20060102150405"))
		}
		out = append(out, row)
	}
	return out
}

func marshalCompact(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

func marshalIndent(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func buildOutputs(out, cdn string, chs []Channel, progs []Program, stamp, base, homeCity string,
	multicast bool, cityCounts map[string]int, splitEPG, staticMode, epgGzip bool) (int, error) {
	if err := os.MkdirAll(out, 0o755); err != nil {
		return 0, err
	}
	base = strings.TrimRight(base, "/")
	// 仅在显式开启 --split-epg 时落盘 2200+ 按台 EPG 小文件（省约 20 MB 闪存）
	// 静态模式下未开 --split-epg 时同步跳过 epg/day/*.json（静态播放器只读 epg.xml / epg.xml.gz，再省约 6 MB 闪存与每日擦写）
	emitSplit := splitEPG
	emitDayJSON := !staticMode || splitEPG
	xmlFileName := "epg.xml"
	if epgGzip {
		xmlFileName = "epg.xml.gz"
	}

	// ---------- fongmi.m3u ----------
	var m3u strings.Builder
	m3u.Grow(len(chs) * 260)
	fmt.Fprintf(&m3u, "#EXTM3U url-tvg=\"%s/%s\" x-tvg-url=\"%s/%s\"\n", base, xmlFileName, base, xmlFileName)
	fmt.Fprintf(&m3u, "# 江苏移动 IPTV｜FongMi / DIYP / TVBox 通用｜%s｜%d 台｜回看 7 天｜节目单 %d 天\n",
		stamp, len(chs), epgSpan)
	for _, c := range chs {
		logo := ""
		if c.LogoFile != "" && base != "" {
			logo = fmt.Sprintf("%s/logo/%s", base, c.LogoFile)
		}
		catch := ""
		if c.Back != 0 {
			catch = fmt.Sprintf(` catchup="default" catchup-days="7" catchup-source="%s"`, backTemplateURL(cdn, c))
		}
		fmt.Fprintf(&m3u, "#EXTINF:-1 tvg-id=\"%s\" tvg-name=\"%s\" tvg-chno=\"%d\" tvg-logo=\"%s\" group-title=\"%s\"%s,%s\n",
			c.UUID, c.Name, c.No, logo, c.Group, catch, c.Name)
		m3u.WriteString(liveURL(cdn, c))
		m3u.WriteByte('\n')
		if multicast && c.Mcast != "" {
			fmt.Fprintf(&m3u, "#EXTINF:-1 tvg-id=\"%s-m\" tvg-name=\"%s\" tvg-chno=\"%d\" tvg-logo=\"%s\" group-title=\"%s·组播\",%s（组播）\n",
				c.UUID, c.Name, c.No, logo, c.Group, c.Name)
			m3u.WriteString(c.Mcast)
			m3u.WriteByte('\n')
		}
	}
	if err := putFile(filepath.Join(out, "fongmi.m3u"), []byte(m3u.String())); err != nil {
		return 0, err
	}

	// ---------- diyp.txt ----------
	var diyp strings.Builder
	diyp.Grow(len(chs) * 90)
	if staticMode {
		fmt.Fprintf(&diyp, "# 江苏移动 IPTV｜DIYP 影音 TXT 源（静态托管模式）｜更新 %s｜%d 台\n", stamp, len(chs))
		fmt.Fprintf(&diyp, "# 静态模式：所有频道直连 CDN（无动态中转路由），节目单静态文件为 %s/%s\n", base, xmlFileName)
		diyp.WriteString("# 如需 DIYP 回看与动态 EPG，请使用服务模式（去掉 --static）\n")
		diyp.WriteString("# 分组：本地·<城市> 即各市本地台；苏州（320500）平台侧不下发本地台，故无「本地·苏州」\n")
		diyp.WriteString("# 若左侧少了某个分组（如超高清/央视），在 DIYP 显示设置里把该分组勾回来即可\n")
	} else {
		fmt.Fprintf(&diyp, "# 江苏移动 IPTV｜DIYP 影音 TXT 源｜更新 %s｜%d 台\n", stamp, len(chs))
		fmt.Fprintf(&diyp, "# DIYP 节目单：设置 → EPG 接口只填 %s/diyp.php（不要带任何参数，DIYP 会自己补 ch/date）\n", base)
		fmt.Fprintf(&diyp, "# 回看：支持回看的台走 %s/gitv_live/ 中转识别，直播照常，点已播节目即可回看\n", base)
		diyp.WriteString("# 分组：本地·<城市> 即各市本地台；苏州（320500）平台侧不下发本地台，故无「本地·苏州」\n")
		diyp.WriteString("# 若左侧少了某个分组（如超高清/央视），在 DIYP 显示设置里把该分组勾回来即可\n")
	}
	var groupOrder []string
	groupSeen := make(map[string]bool)
	for _, c := range chs {
		if !groupSeen[c.Group] {
			groupSeen[c.Group] = true
			groupOrder = append(groupOrder, c.Group)
		}
	}
	for _, g := range groupOrder {
		fmt.Fprintf(&diyp, "%s,#genre#\n", g)
		for _, c := range chs {
			if c.Group != g {
				continue
			}
			u := liveURL(cdn, c)
			if !staticMode && base != "" && c.Back != 0 {
				u = fmt.Sprintf("%s/gitv_live/%s.m3u8", base, c.Code)
			}
			fmt.Fprintf(&diyp, "%s,%s\n", c.Name, u)
		}
	}
	if err := putFile(filepath.Join(out, "diyp.txt"), []byte(diyp.String())); err != nil {
		return 0, err
	}

	// ---------- 节目单 ----------
	now := time.Now().In(tz8)
	day0 := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, tz8)
	keepDays := make([]string, 0, epgSpan)
	keepSet := make(map[string]bool, epgSpan)
	for i := epgSpan - 2; i >= -1; i-- {
		ds := day0.AddDate(0, 0, -i).Format("2006-01-02")
		keepDays = append(keepDays, ds)
		keepSet[ds] = true
	}
	lo := day0.AddDate(0, 0, -(epgSpan - 2)).Unix()
	hi := day0.AddDate(0, 0, 2).Unix()

	byUUID := make(map[string]*Channel, len(chs))
	for i := range chs {
		byUUID[chs[i].UUID] = &chs[i]
	}

	bucket := make(map[string]map[string][]Program, epgSpan)
	kept := 0
	for _, p := range progs {
		if byUUID[p.UUID] == nil || p.End <= lo || p.Start >= hi {
			continue
		}
		ds := time.Unix(p.Start, 0).In(tz8).Format("2006-01-02")
		if !keepSet[ds] {
			continue
		}
		if bucket[ds] == nil {
			bucket[ds] = make(map[string][]Program)
		}
		bucket[ds][p.UUID] = append(bucket[ds][p.UUID], p)
		kept++
	}

	jdir := filepath.Join(out, "epg")
	_ = os.RemoveAll(jdir)
	splitFiles := 0
	if emitDayJSON {
		dayDir := filepath.Join(jdir, "day")
		if err := os.MkdirAll(dayDir, 0o755); err != nil {
			return 0, err
		}
		for ds, bych := range bucket {
			agg := make(map[string][]EPGRow, len(bych))
			for uid, items := range bych {
				rows := dataOf(items, cdn, byUUID[uid])
				agg[uid] = rows
				if emitSplit {
					b, err := marshalCompact(map[string]any{"date": ds, "epg_data": rows})
					if err != nil {
						return 0, err
					}
					if err := putFile(filepath.Join(jdir, uid, ds+".json"), b); err != nil {
						return 0, err
					}
					splitFiles++
				}
			}
			b, err := marshalCompact(map[string]any{"date": ds, "channels": agg})
			if err != nil {
				return 0, err
			}
			if err := putFile(filepath.Join(dayDir, ds+".json"), b); err != nil {
				return 0, err
			}
		}
		if emitSplit {
			logf("[节目单] %d 条 / %d 台 / %d 天 → epg/day %d 个 + 拆分 %d 个", kept, len(chs), len(bucket), len(bucket), splitFiles)
		} else {
			logf("[节目单] %d 条 / %d 台 / %d 天 → epg/day %d 个（低内存按需缓存服务按台接口）", kept, len(chs), len(bucket), len(bucket))
		}
	} else {
		logf("[节目单] %d 条 / %d 台 / %d 天 → 静态精简模式（仅生成 epg.xml / epg.xml.gz，跳过 epg/day JSON 省约 6 MB 闪存）", kept, len(chs), len(bucket))
	}

	// ---------- 流式写出 epg.xml（可选跳过）与 epg.xml.gz（省内存与闪存） ----------
	xmlItems := make([]Program, 0, kept)
	for _, bych := range bucket {
		for _, items := range bych {
			xmlItems = append(xmlItems, items...)
		}
	}
	bucket = nil // 尽早释放中间 map，降低路由器峰值内存
	sort.Slice(xmlItems, func(i, j int) bool {
		if xmlItems[i].UUID != xmlItems[j].UUID {
			return xmlItems[i].UUID < xmlItems[j].UUID
		}
		return xmlItems[i].Start < xmlItems[j].Start
	})

	xmlTmp := filepath.Join(out, "epg.xml.tmp")
	gzTmp := filepath.Join(out, "epg.xml.gz.tmp")
	gf, err := os.Create(gzTmp)
	if err != nil {
		return 0, err
	}
	var xf *os.File
	if !epgGzip {
		xf, err = os.Create(xmlTmp)
		if err != nil {
			_ = gf.Close()
			return 0, err
		}
	}
	gzw, _ := gzip.NewWriterLevel(gf, 6)
	var sink io.Writer = gzw
	if xf != nil {
		sink = io.MultiWriter(xf, gzw)
	}
	bw := bufio.NewWriterSize(sink, 64*1024)

	fmt.Fprintf(bw, "<?xml version=\"1.0\" encoding=\"utf-8\"?>\n<!DOCTYPE tv SYSTEM \"xmltv.dtd\">\n<tv generator-info-name=\"jsydtv-v7\" generator-info-url=\"%s\">\n", xmlEscape(base))
	for _, c := range chs {
		fmt.Fprintf(bw, "<channel id=\"%s\"><display-name lang=\"zh\">%s</display-name></channel>\n",
			xmlEscape(c.UUID), xmlEscape(c.Name))
	}
	for _, p := range xmlItems {
		s0 := time.Unix(p.Start, 0).In(tz8).Format("20060102150405")
		e0 := time.Unix(p.End, 0).In(tz8).Format("20060102150405")
		fmt.Fprintf(bw, "<programme start=\"%s +0800\" stop=\"%s +0800\" channel=\"%s\"><title lang=\"zh\">%s</title></programme>\n",
			s0, e0, xmlEscape(p.UUID), xmlEscape(p.Title))
	}
	_, _ = bw.WriteString("</tv>")

	if err := bw.Flush(); err != nil {
		_ = gzw.Close()
		_ = gf.Close()
		if xf != nil {
			_ = xf.Close()
		}
		return 0, err
	}
	if err := gzw.Close(); err != nil {
		_ = gf.Close()
		if xf != nil {
			_ = xf.Close()
		}
		return 0, err
	}
	_ = gf.Close()
	if xf != nil {
		_ = xf.Close()
		if err := os.Rename(xmlTmp, filepath.Join(out, "epg.xml")); err != nil {
			return 0, err
		}
	}
	if err := os.Rename(gzTmp, filepath.Join(out, "epg.xml.gz")); err != nil {
		return 0, err
	}
	var xmlMB, gzMB float64
	if !epgGzip {
		if st, err := os.Stat(filepath.Join(out, "epg.xml")); err == nil {
			xmlMB = float64(st.Size()) / 1048576.0
		}
	}
	if st, err := os.Stat(filepath.Join(out, "epg.xml.gz")); err == nil {
		gzMB = float64(st.Size()) / 1048576.0
	}
	if epgGzip {
		logf("[节目单] epg.xml.gz %d 条 / %.1fMB（--epg-gzip 跳过明文 epg.xml）", len(xmlItems), gzMB)
	} else {
		logf("[节目单] epg.xml %d 条 / %.1fMB（gz %.1fMB）", len(xmlItems), xmlMB, gzMB)
	}

	// ---------- fongmi.json ----------
	fongmiEPG := base + "/epg.php?ch={name}&date={date}&fmt=fongmi"
	if staticMode {
		fongmiEPG = base + "/" + xmlFileName
	}
	modeTag := ""
	if staticMode {
		modeTag = "｜静态托管"
	}
	fongmiCfg := map[string]any{
		"notice": fmt.Sprintf("江苏移动 IPTV｜%d 台｜%d 组｜回看 7 天｜节目单 %d 天%s", len(chs), len(groupOrder), epgSpan, modeTag),
		"sites":  []any{},
		"lives": []map[string]any{{
			"group":      "江苏移动IPTV",
			"name":       "江苏移动",
			"type":       0,
			"url":        base + "/fongmi.m3u",
			"playerType": 1,
			"ua":         userAgent,
			"epg":        fongmiEPG,
		}},
		"epg": []string{fongmiEPG},
	}
	fb, err := marshalIndent(fongmiCfg)
	if err != nil {
		return 0, err
	}
	if err := putFile(filepath.Join(out, "fongmi.json"), fb); err != nil {
		return 0, err
	}

	// ---------- tvbox.json ----------
	tvboxEPG := base + "/epg.php?ch={name}&date={date}"
	if staticMode {
		tvboxEPG = base + "/" + xmlFileName
	}
	tvboxCfg := map[string]any{
		"sites": []any{},
		"lives": []map[string]any{{
			"name":       "江苏移动IPTV",
			"type":       0,
			"url":        base + "/fongmi.m3u",
			"playerType": 1,
			"ua":         userAgent,
			"epg":        tvboxEPG,
		}},
		"epg": []string{tvboxEPG},
	}
	tb, err := marshalIndent(tvboxCfg)
	if err != nil {
		return 0, err
	}
	if err := putFile(filepath.Join(out, "tvbox.json"), tb); err != nil {
		return 0, err
	}

	// ---------- .meta.json ----------
	withCatchup, withLogo := 0, 0
	for _, c := range chs {
		if c.Back != 0 {
			withCatchup++
		}
		if c.LogoFile != "" {
			withLogo++
		}
	}
	urls := map[string]string{
		"fongmi":     base + "/fongmi.json",
		"m3u":        base + "/fongmi.m3u",
		"epg_xml":    base + "/" + xmlFileName,
		"epg_xml_gz": base + "/epg.xml.gz",
		"epg_json":   base + "/epg/{id}/{date}.json",
		"epg_day":    base + "/epg/day/{date}.json",
		"diyp":       base + "/diyp.txt",
		"tvbox":      base + "/tvbox.json",
	}
	modeStr := "server"
	if staticMode {
		modeStr = "static"
	} else {
		urls["epg_php"] = base + "/epg.php?ch={name}&date={date}"
		urls["diyp_php"] = base + "/diyp.php"
	}
	epgFiles := 0
	if emitDayJSON {
		epgFiles = len(keepDays)
		if emitSplit {
			epgFiles = splitFiles
		}
	}
	meta := map[string]any{
		"edition":      editionStr,
		"mode":         modeStr,
		"updated":      stamp,
		"cdn":          "http://" + cdn + ":6610",
		"channels":     len(chs),
		"groups":       len(groupOrder),
		"with_catchup": withCatchup,
		"with_logo":    withLogo,
		"epg_days":     epgSpan,
		"epg_programs": kept,
		"epg_span":     fmt.Sprintf("%s ~ %s", keepDays[0], keepDays[len(keepDays)-1]),
		"epg_files":    epgFiles,
		"city_counts":  cityCounts,
		"urls":         urls,
	}
	mb, err := marshalIndent(meta)
	if err != nil {
		return 0, err
	}
	if err := putFile(filepath.Join(out, ".meta.json"), mb); err != nil {
		return 0, err
	}
	return kept, nil
}

// ---------- 6. 自检 ----------

func sampleChannels(rnd *rand.Rand, src []Channel, n int) []Channel {
	if len(src) <= n {
		out := make([]Channel, len(src))
		copy(out, src)
		return out
	}
	perm := rnd.Perm(len(src))
	out := make([]Channel, n)
	for i := 0; i < n; i++ {
		out[i] = src[perm[i]]
	}
	return out
}

// probeLiveCDN 在写盘前先抽检候选 CDN 直播连通性，避免失败 CDN 白白擦写 Flash 和重复压缩 epg.xml.gz
func probeLiveCDN(ctx context.Context, chs []Channel, cdn string) (int, int, bool) {
	rnd := rand.New(rand.NewSource(7))
	seen := make(map[string]bool)
	sample := make([]Channel, 0, 24)
	for _, c := range chs {
		if !seen[c.Group] {
			seen[c.Group] = true
			sample = append(sample, c)
		}
	}
	sample = append(sample, sampleChannels(rnd, chs, 10)...)
	if len(sample) > 24 {
		sample = sample[:24]
	}

	var liveOK int32
	var wg sync.WaitGroup
	sem := make(chan struct{}, 12)
	for _, c := range sample {
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(ch Channel) {
			defer wg.Done()
			defer func() { <-sem }()
			if probeURLCtx(ctx, liveURL(cdn, ch), 8*time.Second) {
				atomic.AddInt32(&liveOK, 1)
			}
		}(c)
	}
	wg.Wait()

	minLive := int(float64(len(sample)) * 0.75)
	if minLive < 3 {
		minLive = 3
	}
	if len(sample) < minLive {
		minLive = len(sample)
	}
	ok := ctx.Err() == nil && int(liveOK) >= minLive
	return int(liveOK), len(sample), ok
}

func validateBuild(out string, chs []Channel, cdn, logoDir string, staticMode, splitEPG bool) (bool, map[string]any) {
	return validateBuildCtx(context.Background(), out, chs, cdn, logoDir, staticMode, splitEPG, -1, 0)
}

func validateBuildCtx(ctx context.Context, out string, chs []Channel, cdn, logoDir string, staticMode, splitEPG bool, preLiveOK, preLiveTotal int) (bool, map[string]any) {
	rnd := rand.New(rand.NewSource(7))
	liveOK, sampleLen := preLiveOK, preLiveTotal
	if liveOK < 0 {
		liveOK, sampleLen, _ = probeLiveCDN(ctx, chs, cdn)
	}

	// 台号连续
	nos := make([]int, len(chs))
	for i, c := range chs {
		nos[i] = c.No
	}
	sort.Ints(nos)
	noOK := true
	for i, n := range nos {
		if n != i+1 {
			noOK = false
			break
		}
	}

	// 台标文件
	var logos []Channel
	for _, c := range chs {
		if c.LogoFile != "" {
			logos = append(logos, c)
		}
	}
	logoProbe := sampleChannels(rnd, logos, 10)
	logoOK := 0
	for _, c := range logoProbe {
		if st, err := os.Stat(filepath.Join(logoDir, c.LogoFile)); err == nil && st.Size() > 300 {
			logoOK++
		}
	}

	// 节目单 JSON 校验（静态精简模式仅产出 epg.xml，跳过 epg/day JSON 校验）
	emitDayJSON := !staticMode || splitEPG
	day := time.Now().In(tz8).Format("2006-01-02")
	epgOK := 0
	if emitDayJSON {
		dayChannels := map[string][]EPGRow{}
		if b, err := os.ReadFile(filepath.Join(out, "epg", "day", day+".json")); err == nil {
			var j struct {
				Date     string              `json:"date"`
				Channels map[string][]EPGRow `json:"channels"`
			}
			if json.Unmarshal(b, &j) == nil && j.Date == day && j.Channels != nil {
				dayChannels = j.Channels
			}
		}
		for _, c := range sampleChannels(rnd, chs, 4) {
			if splitEPG {
				if b, err := os.ReadFile(filepath.Join(out, "epg", c.UUID, day+".json")); err == nil {
					var j1 struct {
						Date    string   `json:"date"`
						EPGData []EPGRow `json:"epg_data"`
					}
					if json.Unmarshal(b, &j1) == nil && j1.Date == day && len(j1.EPGData) > 0 && len(dayChannels[c.UUID]) > 0 {
						epgOK++
					}
				}
			} else if len(dayChannels[c.UUID]) > 0 {
				epgOK++
			}
		}
	}

	// XMLTV gz 流式校验（避免一次性解压整份 ~8 MB XML 进内存导致小内存路由 OOM）
	xmlOK := 0
	if f, err := os.Open(filepath.Join(out, "epg.xml.gz")); err == nil {
		if gzr, err2 := gzip.NewReader(f); err2 == nil {
			sc := bufio.NewScanner(gzr)
			sc.Buffer(make([]byte, 32*1024), 512*1024)
			for sc.Scan() {
				if bytes.Contains(sc.Bytes(), []byte("<programme")) {
					xmlOK = 1
					break
				}
			}
			_ = gzr.Close()
		}
		_ = f.Close()
	}

	// 回看抽检（不阻断发布，支持 ctx 取消）
	y := time.Now().In(tz8).AddDate(0, 0, -1).Format("20060102")
	var backCands []Channel
	for _, c := range chs {
		if c.Back != 0 {
			backCands = append(backCands, c)
		}
	}
	backPick := sampleChannels(rnd, backCands, 3)
	backOK := 0
	for _, c := range backPick {
		if ctx.Err() != nil {
			break
		}
		u := fmt.Sprintf("http://%s:6610/%s/lookback/%s/%s/index.m3u8?playseek=%s200000-%s210000",
			cdn, c.CP, c.Code, c.Code, y, y)
		if probeURLCtx(ctx, u, 12*time.Second) {
			backOK++
		}
	}

	// 隐私 + 静态残留流式扫描：
	// 仅扫描播放列表与配置文件（跳过 epg.xml / epg JSON 节目名，防止节目标题里出现 11 位热线电话触发手机号误杀）
	var leaks, dynLeaks []string
	checkFiles := []string{"fongmi.m3u", "fongmi.json", "tvbox.json", "diyp.txt", ".meta.json"}
	scanBuf := make([]byte, 64*1024)
	for _, fn := range checkFiles {
		p := filepath.Join(out, fn)
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(scanBuf, 4*1024*1024)
		privHit := false
		dynHit := false
		for sc.Scan() {
			line := sc.Bytes()
			if !privHit {
				for _, rule := range privacyRules {
					if rule.Re.Match(line) {
						leaks = append(leaks, fmt.Sprintf("%s:%s", fn, rule.Name))
						privHit = true
						break
					}
				}
			}
			if staticMode && !dynHit && dynamicRouteRe.Match(line) {
				dynLeaks = append(dynLeaks, fn)
				dynHit = true
			}
			if privHit && (!staticMode || dynHit) {
				break
			}
		}
		_ = f.Close()
	}

	diypRows := 0
	if f, err := os.Open(filepath.Join(out, "diyp.txt")); err == nil {
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			ln := strings.TrimSpace(sc.Text())
			if ln != "" && !strings.Contains(ln, "#genre#") && strings.Contains(ln, ",") {
				diypRows++
			}
		}
		_ = f.Close()
	}

	noText := "连续"
	if !noOK {
		noText = "断号"
	}
	privText := "clean"
	if len(leaks) > 0 {
		if len(leaks) > 4 {
			privText = strings.Join(leaks[:4], ";")
		} else {
			privText = strings.Join(leaks, ";")
		}
	}
	epgText := fmt.Sprintf("%d/4", epgOK)
	if !emitDayJSON {
		epgText = "xml-only"
	}
	detail := map[string]any{
		"live":    fmt.Sprintf("%d/%d", liveOK, sampleLen),
		"no":      noText,
		"logo":    fmt.Sprintf("%d/%d", logoOK, len(logoProbe)),
		"epg":     epgText,
		"xml":     fmt.Sprintf("%d/1", xmlOK),
		"back":    fmt.Sprintf("%d/%d", backOK, len(backPick)),
		"diyp":    diypRows,
		"privacy": privText,
	}
	extraLog := ""
	if staticMode {
		stText := "clean"
		if len(dynLeaks) > 0 {
			stText = "dyn:" + strings.Join(dynLeaks, ",")
		}
		detail["static"] = stText
		extraLog = "｜静态 " + stText
	}

	minLive := int(float64(sampleLen) * 0.75)
	if minLive < 3 {
		minLive = 3
	}
	if sampleLen < minLive {
		minLive = sampleLen
	}
	epgPass := !emitDayJSON || epgOK >= 1
	ok := ctx.Err() == nil && liveOK >= minLive && noOK && xmlOK >= 1 && epgPass && diypRows >= 100 && len(leaks) == 0 && len(dynLeaks) == 0
	logf("[自检] 直播 %s｜台号 %s｜台标 %s｜节目单JSON %s｜XMLTV %s｜回看 %s｜DIYP %d 条｜隐私 %s%s",
		detail["live"], detail["no"], detail["logo"], detail["epg"], detail["xml"],
		detail["back"], diypRows, detail["privacy"], extraLog)
	return ok, detail
}

// ---------- 7. 原子发布 ----------

func publishBuild(buildDir, out string) error {
	if err := validateOutDir(out); err != nil {
		return err
	}
	entries, err := os.ReadDir(buildDir)
	if err != nil {
		return err
	}
	hasEPGDir := false
	hasEPGXML := false
	for _, ent := range entries {
		fn := ent.Name()
		if fn == "epg.xml" && !ent.IsDir() {
			hasEPGXML = true
		}
		src := filepath.Join(buildDir, fn)
		dst := filepath.Join(out, fn)
		if fn == "epg" && ent.IsDir() {
			hasEPGDir = true
			if err := os.MkdirAll(dst, 0o755); err != nil {
				return err
			}
			// 1. 逐文件原子替换 epg/day/*.json
			srcDay := filepath.Join(src, "day")
			dstDay := filepath.Join(dst, "day")
			if dayEnts, err := os.ReadDir(srcDay); err == nil {
				_ = os.MkdirAll(dstDay, 0o755)
				newDays := make(map[string]bool)
				for _, de := range dayEnts {
					if !de.IsDir() && strings.HasSuffix(de.Name(), ".json") {
						newDays[de.Name()] = true
						if err := os.Rename(filepath.Join(srcDay, de.Name()), filepath.Join(dstDay, de.Name())); err != nil {
							return err
						}
					}
				}
				if oldDays, err := os.ReadDir(dstDay); err == nil {
					for _, oe := range oldDays {
						if !newDays[oe.Name()] {
							_ = os.Remove(filepath.Join(dstDay, oe.Name()))
						}
					}
				}
			}
			// 2. 同步按台子目录（若存在）并清理过期目录
			newDirs := map[string]bool{"day": true}
			if subEnts, err := os.ReadDir(src); err == nil {
				for _, se := range subEnts {
					if se.Name() == "day" || !se.IsDir() {
						continue
					}
					newDirs[se.Name()] = true
					sSub := filepath.Join(src, se.Name())
					dSub := filepath.Join(dst, se.Name())
					_ = os.MkdirAll(dSub, 0o755)
					subFiles := make(map[string]bool)
					if sfEnts, err := os.ReadDir(sSub); err == nil {
						for _, sfe := range sfEnts {
							subFiles[sfe.Name()] = true
							_ = os.Rename(filepath.Join(sSub, sfe.Name()), filepath.Join(dSub, sfe.Name()))
						}
					}
					if oldSub, err := os.ReadDir(dSub); err == nil {
						for _, osf := range oldSub {
							if !subFiles[osf.Name()] {
								_ = os.Remove(filepath.Join(dSub, osf.Name()))
							}
						}
					}
				}
			}
			if dstSubs, err := os.ReadDir(dst); err == nil {
				for _, ds := range dstSubs {
					if !newDirs[ds.Name()] {
						_ = os.RemoveAll(filepath.Join(dst, ds.Name()))
					}
				}
			}
		} else if ent.IsDir() {
			old := dst + ".old"
			_ = os.RemoveAll(old)
			if _, err := os.Stat(dst); err == nil {
				if err := os.Rename(dst, old); err != nil {
					_ = os.RemoveAll(dst)
				}
			}
			if err := os.Rename(src, dst); err != nil {
				return err
			}
			_ = os.RemoveAll(old)
		} else {
			if err := os.Rename(src, dst); err != nil {
				return err
			}
		}
	}
	_ = os.RemoveAll(buildDir)

	// 若本次构建未生成 epg/（例如切换到静态精简模式），自动清理旧残留的 epg/ 释放闪存
	if !hasEPGDir {
		_ = os.RemoveAll(filepath.Join(out, "epg"))
	}
	// 若本次开启 --epg-gzip 未生成明文 epg.xml，自动清理旧残留 epg.xml 立即释放 ~8 MB 闪存
	if !hasEPGXML {
		_ = os.Remove(filepath.Join(out, "epg.xml"))
	}

	// 安全清理：仅清理遗留的 .tmp 临时文件，绝不误删输出目录内可能存在的其他用户/系统文件
	if outEnts, err := os.ReadDir(out); err == nil {
		for _, oe := range outEnts {
			if !oe.IsDir() && strings.HasSuffix(oe.Name(), ".tmp") {
				_ = os.Remove(filepath.Join(out, oe.Name()))
			}
		}
	}
	return nil
}

func isLockStale(lockPath string) bool {
	st, err := os.Stat(lockPath)
	if err != nil {
		return false
	}
	if time.Since(st.ModTime()) > 30*time.Minute {
		return true
	}
	if runtime.GOOS == "linux" {
		if b, err := os.ReadFile(lockPath); err == nil {
			fields := strings.Fields(string(b))
			if len(fields) > 0 {
				if pid, perr := strconv.Atoi(fields[0]); perr == nil && pid > 0 {
					if _, serr := os.Stat(fmt.Sprintf("/proc/%d", pid)); os.IsNotExist(serr) {
						return true
					}
				}
			}
		}
	}
	return false
}

func acquireBuildLock(out string) (func(), error) {
	if err := os.MkdirAll(out, 0o755); err != nil {
		return nil, err
	}
	lockPath := filepath.Join(out, ".build.lock")
	for attempt := 0; attempt < 2; attempt++ {
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil {
			_, _ = fmt.Fprintf(f, "%d %d\n", os.Getpid(), time.Now().Unix())
			_ = f.Close()
			return func() { _ = os.Remove(lockPath) }, nil
		}
		if os.IsExist(err) && isLockStale(lockPath) {
			_ = os.Remove(lockPath)
			continue
		}
		if os.IsExist(err) {
			return nil, errors.New("已有构建任务正在运行，跳过本次更新")
		}
		return nil, err
	}
	return nil, errors.New("已有构建任务正在运行，跳过本次更新")
}

func runOnce(ctx context.Context, cfg Config) (int, int, error) {
	if err := validateOutDir(cfg.Out); err != nil {
		return 0, 0, err
	}
	unlock, err := acquireBuildLock(cfg.Out)
	if err != nil {
		return 0, 0, err
	}
	defer unlock()

	chs, cityCounts, err := collectCtx(ctx, cfg.City, cfg.Extra)
	if err != nil {
		return 0, 0, err
	}
	if len(chs) == 0 {
		return 0, 0, errors.New("一个频道都没拿到，保留上一版")
	}

	logoDir := cfg.LogoDir
	if cfg.Static {
		logoDir = filepath.Join(cfg.Out, "logo")
	}
	localizeLogosCtx(ctx, chs, logoDir)
	if err := ctx.Err(); err != nil {
		return 0, 0, err
	}

	progs, fail := fetchProgramsCtx(ctx, chs)
	if err := ctx.Err(); err != nil {
		return 0, 0, err
	}
	if len(progs) == 0 {
		return 0, 0, errors.New("节目单一条都没拿到，保留上一版")
	}

	hosts := cachedCDN(cfg.CDNMark, cdnTTL)
	if len(hosts) == 0 {
		var samples []Channel
		for _, c := range chs {
			if !c.IsExtra {
				samples = append(samples, c)
				if len(samples) >= 2 {
					break
				}
			}
		}
		if len(samples) == 0 {
			samples = chs[:1]
		}
		for _, s := range samples {
			if err := ctx.Err(); err != nil {
				return 0, 0, err
			}
			if ranked, rerr := rankCDNCtx(ctx, s, cfg.CDNMark); rerr == nil && len(ranked) > 0 {
				hosts = make([]string, len(ranked))
				for i, r := range ranked {
					hosts[i] = r.Host
				}
				break
			} else if rerr != nil {
				logf("      CDN 测速失败(%v)，尝试回退列表", rerr)
			}
		}
		if len(hosts) == 0 {
			hosts = cachedCDN(cfg.CDNMark, 0)
		}
	}

	buildDir := filepath.Join(cfg.Out, ".build")
	_ = os.RemoveAll(buildDir)
	published := false
	defer func() {
		if !published {
			_ = os.RemoveAll(buildDir)
		}
	}()
	stamp := time.Now().In(tz8).Format("2006-01-02 15:04:05")
	modeLabel := "服务模式"
	if cfg.Static {
		modeLabel = "静态模式"
	}

	// 先在内存中抽检选出达标 CDN，再一次性落盘写文件与压缩 epg.xml.gz，避免失败 CDN 白白擦写 Flash
	for _, h := range hosts {
		if err := ctx.Err(); err != nil {
			return 0, 0, err
		}
		curChs := chs
		if cfg.Extra {
			curChs = filterExtraChannelsCtx(ctx, chs, h)
			if err := ctx.Err(); err != nil {
				return 0, 0, err
			}
		}
		liveOK, liveTotal, livePass := probeLiveCDN(ctx, curChs, h)
		if err := ctx.Err(); err != nil {
			return 0, 0, err
		}
		if !livePass {
			logf("[6/6] CDN %s 预检未达标（直播 %d/%d），跳过写盘换下一个", h, liveOK, liveTotal)
			continue
		}

		logf("[6/6] CDN %s 预检通过（%d/%d），开始生成并自检（%s）...", h, liveOK, liveTotal, modeLabel)
		kept, berr := buildOutputs(buildDir, h, curChs, progs, stamp, cfg.BaseURL, cfg.City,
			cfg.Multicast, cityCounts, cfg.SplitEPG, cfg.Static, cfg.EPGGzip)
		if berr != nil {
			return 0, 0, berr
		}
		ok, detail := validateBuildCtx(ctx, buildDir, curChs, h, logoDir, cfg.Static, cfg.SplitEPG, liveOK, liveTotal)
		if err := ctx.Err(); err != nil {
			return 0, 0, err
		}
		if ok {
			metaPath := filepath.Join(buildDir, ".meta.json")
			if mb, err := os.ReadFile(metaPath); err == nil {
				var meta map[string]any
				if json.Unmarshal(mb, &meta) == nil {
					meta["check"] = detail
					meta["status"] = "ok"
					meta["city_counts"] = cityCounts
					meta["epg_failed_channels"] = fail
					if nb, err := marshalIndent(meta); err == nil {
						_ = putFile(metaPath, nb)
					}
				}
			}
			if err := publishBuild(buildDir, cfg.Out); err != nil {
				return 0, 0, err
			}
			published = true
			logf("[完成] 发布 %s｜%d 台｜%d 条节目｜CDN %s", cfg.Out, len(curChs), kept, h)
			return len(curChs), kept, nil
		}
		logf("      CDN %s 未过自检，换下一个", h)
		_ = os.RemoveAll(buildDir)
	}
	return 0, 0, errors.New("所有缓存 CDN 都未过自检，保留上一版")
}
