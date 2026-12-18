package main

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseTSAndRedact(t *testing.T) {
	want := time.Date(2026, 12, 7, 20, 0, 0, 0, tz8).Unix()
	if got := parseTS("20261207200000"); got != want {
		t.Fatalf("14-digit parseTS = %d, want %d", got, want)
	}
	if got := parseTS("1796644800"); got != want {
		t.Fatalf("10-digit parseTS = %d, want %d", got, want)
	}
	if got := parseTS("1796644800999"); got != want {
		t.Fatalf("13-digit parseTS = %d, want %d", got, want)
	}
	if got := parseTS("bad"); got != 0 {
		t.Fatalf("invalid parseTS = %d, want 0", got)
	}

	red := redactURL("http://1.2.3.4/a.m3u8?IASHttpSessionId=SECRET123&OTTUserToken=TOK&x=1")
	if strings.Contains(red, "SECRET123") || strings.Contains(red, "TOK") || !strings.Contains(red, "x=1") {
		t.Fatalf("redactURL unexpected: %s", red)
	}
}

func TestScheduleParsing(t *testing.T) {
	slots, disabled, err := parseScheduleSlots("15:30,03:30")
	if err != nil || disabled || len(slots) != 2 || slots[0].Hour != 3 || slots[1].Hour != 15 {
		t.Fatalf("unexpected slots: %+v disabled=%v err=%v", slots, disabled, err)
	}
	base := time.Date(2026, 12, 7, 10, 0, 0, 0, tz8)
	next1 := nextRunAfter(base, slots)
	if next1.Format("2006-01-02 15:04") != "2026-12-07 15:30" {
		t.Fatalf("next1 = %s", next1.Format("2006-01-02 15:04"))
	}
	next2 := nextRunAfter(time.Date(2026, 12, 7, 16, 0, 0, 0, tz8), slots)
	if next2.Format("2006-01-02 15:04") != "2026-12-08 03:30" {
		t.Fatalf("next2 = %s", next2.Format("2006-01-02 15:04"))
	}
	_, disabled, err = parseScheduleSlots("off")
	if err != nil || !disabled {
		t.Fatalf("expected off to disable scheduler")
	}
	if _, _, err := parseScheduleSlots("25:99"); err == nil {
		t.Fatalf("expected error for invalid time")
	}
}

func TestResolveBindHost(t *testing.T) {
	if got := resolveBindHost("0.0.0.0"); got != "0.0.0.0" {
		t.Fatalf("explicit 0.0.0.0 got %q", got)
	}
	if got := resolveBindHost("192.168.1.1"); got != "192.168.1.1" {
		t.Fatalf("explicit LAN IP got %q", got)
	}
	autoIP := resolveBindHost("auto")
	if autoIP == "" || autoIP == "0.0.0.0" {
		t.Fatalf("auto bind should resolve to concrete local IP, got %q", autoIP)
	}
	if emptyIP := resolveBindHost(""); emptyIP != autoIP {
		t.Fatalf("empty bind %q != auto bind %q", emptyIP, autoIP)
	}
}

func TestValidateOutDir(t *testing.T) {
	for _, bad := range []string{"", ".", "/", "/www", "/etc", "/tmp", "/usr"} {
		if err := validateOutDir(bad); err == nil {
			t.Fatalf("expected validateOutDir(%q) to fail", bad)
		}
	}
	for _, good := range []string{"/www/iptv", "/tmp/iptv", "/mnt/sda1/iptv"} {
		if err := validateOutDir(good); err != nil {
			t.Fatalf("expected validateOutDir(%q) to pass, got %v", good, err)
		}
	}
}

func TestBuildLock(t *testing.T) {
	dir := t.TempDir()
	unlock, err := acquireBuildLock(dir)
	if err != nil {
		t.Fatalf("first acquireBuildLock failed: %v", err)
	}
	if _, err := acquireBuildLock(dir); err == nil {
		t.Fatalf("expected second concurrent acquireBuildLock to fail")
	}
	unlock()
	unlock2, err := acquireBuildLock(dir)
	if err != nil {
		t.Fatalf("re-acquire after unlock failed: %v", err)
	}
	unlock2()

	// 验证超期残留锁可自动清理
	lockPath := filepath.Join(dir, ".build.lock")
	if err := os.WriteFile(lockPath, []byte("999999 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-2 * time.Hour)
	_ = os.Chtimes(lockPath, oldTime, oldTime)
	unlock3, err := acquireBuildLock(dir)
	if err != nil {
		t.Fatalf("expected stale lock to be reclaimed: %v", err)
	}
	unlock3()
}

func TestBuildValidatePublishAndHTTP(t *testing.T) {
	tmp := t.TempDir()
	now := time.Now().In(tz8)
	today := now.Format("2006-01-02")
	t0 := time.Date(now.Year(), now.Month(), now.Day(), 10, 0, 0, 0, tz8).Unix()

	chs := make([]Channel, 0, 104)
	progs := make([]Program, 0, 104)
	for i := 1; i <= 104; i++ {
		uid := "u-ch" + string(rune('0'+i/100)) + string(rune('0'+(i/10)%10)) + string(rune('0'+i%10))
		name := "CCTV-" + string(rune('0'+i/100)) + string(rune('0'+(i/10)%10)) + string(rune('0'+i%10))
		code := "code" + string(rune('0'+i/100)) + string(rune('0'+(i/10)%10)) + string(rune('0'+i%10))
		back := 0
		if i%2 == 1 {
			back = 1
		}
		grp := "卫视"
		if i <= 20 {
			grp = "央视"
		}
		chs = append(chs, Channel{
			UUID: uid, Name: name, Num: i, Idx: i - 1, CP: "gitv", Code: code,
			Back: back, LogoFile: "aabbccddeeff.png", Group: grp, No: i,
		})
		progs = append(progs, Program{
			UUID: uid, Title: "新闻联播 热线13800138000", Start: t0, End: t0 + 1800, Cat: "新闻",
		})
	}

	// ---- 1. --static 模式测试 ----
	outStatic := filepath.Join(tmp, "iptv")
	buildStatic := filepath.Join(outStatic, ".build")
	logoStatic := filepath.Join(outStatic, "logo")
	if err := os.MkdirAll(logoStatic, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(logoStatic, "aabbccddeeff.png"), make([]byte, 512), 0o644); err != nil {
		t.Fatal(err)
	}

	baseStatic := "http://192.168.1.1/iptv"
	kept, err := buildOutputs(buildStatic, "223.110.247.216", chs, progs, "2026-12-07 16:50:00",
		baseStatic, defaultCity, false, map[string]int{"南通": 1}, false, true, false)
	if err != nil || kept != 104 {
		t.Fatalf("buildOutputs static err=%v kept=%d", err, kept)
	}

	origProbe := probeURLFunc
	probeURLFunc = func(ctx context.Context, rawURL string, timeout time.Duration) bool { return true }
	defer func() { probeURLFunc = origProbe }()

	// 即使节目标题里包含 11 位热线电话（13800138000），也不应误杀隐私校验
	ok, detail := validateBuild(buildStatic, chs, "223.110.247.216", logoStatic, true, false)
	if !ok || detail["static"] != "clean" || detail["privacy"] != "clean" {
		t.Fatalf("validateBuild static failed: ok=%v detail=%v", ok, detail)
	}

	// 验证 --static 默认不写按台拆分 JSON 也不写 epg/day/*.json（极致省闪存），显式 splitEPG=true 才落盘
	if _, err := os.Stat(filepath.Join(buildStatic, "epg", chs[0].UUID, today+".json")); !os.IsNotExist(err) {
		t.Fatalf("static mode without splitEPG should not write per-channel epg json")
	}
	if _, err := os.Stat(filepath.Join(buildStatic, "epg", "day", today+".json")); !os.IsNotExist(err) {
		t.Fatalf("static mode without splitEPG should not write epg/day json")
	}
	if detail["epg"] != "xml-only" {
		t.Fatalf("expected xml-only epg detail in static lean mode, got %v", detail["epg"])
	}
	diypB, _ := os.ReadFile(filepath.Join(buildStatic, "diyp.txt"))
	if strings.Contains(string(diypB), "/gitv_live/") || strings.Contains(string(diypB), "/diyp.php") {
		t.Fatalf("static diyp.txt leaked dynamic route")
	}

	// 验证 --static + --split-epg 正常产出按台 JSON 与 epg/day JSON
	buildSplit := filepath.Join(tmp, "build_split")
	if _, err := buildOutputs(buildSplit, "223.110.247.216", chs, progs, "2026-12-07 16:50:00",
		baseStatic, defaultCity, false, map[string]int{"南通": 1}, true, true, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(buildSplit, "epg", chs[0].UUID, today+".json")); err != nil {
		t.Fatalf("expected split epg json when splitEPG=true: %v", err)
	}
	if ok2, d2 := validateBuild(buildSplit, chs, "223.110.247.216", logoStatic, true, true); !ok2 {
		t.Fatalf("validateBuild split failed: %v", d2)
	}

	// 验证 --static + --epg-gzip 仅产出 epg.xml.gz，不写明文 epg.xml，且 M3U/JSON 指向 epg.xml.gz
	buildGz := filepath.Join(tmp, "build_gz")
	if _, err := buildOutputs(buildGz, "223.110.247.216", chs, progs, "2026-12-07 16:50:00",
		baseStatic, defaultCity, false, map[string]int{"南通": 1}, false, true, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(buildGz, "epg.xml")); !os.IsNotExist(err) {
		t.Fatalf("epgGzip mode should not write uncompressed epg.xml")
	}
	if _, err := os.Stat(filepath.Join(buildGz, "epg.xml.gz")); err != nil {
		t.Fatalf("epgGzip mode missing epg.xml.gz: %v", err)
	}
	m3uGz, _ := os.ReadFile(filepath.Join(buildGz, "fongmi.m3u"))
	if !strings.Contains(string(m3uGz), "url-tvg=\""+baseStatic+"/epg.xml.gz\"") {
		t.Fatalf("epgGzip m3u did not point to epg.xml.gz")
	}
	if okGz, dGz := validateBuild(buildGz, chs, "223.110.247.216", logoStatic, true, false); !okGz {
		t.Fatalf("validateBuild epgGzip failed: %v", dGz)
	}

	// 写入旧残留 epg/day 和无关用户文件，验证 publishBuild 清理旧 epg/、保留 logo/ 且不误删无关用户文件
	_ = os.MkdirAll(filepath.Join(outStatic, "epg", "day"), 0o755)
	_ = os.WriteFile(filepath.Join(outStatic, "epg", "day", "2020-01-01.json"), []byte("{}"), 0o644)
	_ = os.WriteFile(filepath.Join(outStatic, "keep-user.html"), []byte("ok"), 0o644)
	_ = os.WriteFile(filepath.Join(outStatic, "stale.tmp"), []byte("tmp"), 0o644)
	if err := publishBuild(buildStatic, outStatic); err != nil {
		t.Fatalf("publishBuild err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(outStatic, "epg", "day", "2020-01-01.json")); !os.IsNotExist(err) {
		t.Fatalf("stale day file not cleaned")
	}
	if _, err := os.Stat(filepath.Join(outStatic, "stale.tmp")); !os.IsNotExist(err) {
		t.Fatalf("stale .tmp file not cleaned")
	}
	if _, err := os.Stat(filepath.Join(outStatic, "keep-user.html")); err != nil {
		t.Fatalf("unrelated user file was unexpectedly deleted")
	}
	if _, err := os.Stat(filepath.Join(outStatic, "logo", "aabbccddeeff.png")); err != nil {
		t.Fatalf("logo dir not preserved")
	}

	// ---- 2. 动态服务模式 + HTTP 接口集成测试 ----
	outSrv := filepath.Join(tmp, "www")
	buildSrv := filepath.Join(outSrv, ".build")
	if _, err := buildOutputs(buildSrv, "223.110.247.216", chs, progs, "2026-12-07 16:50:00",
		"http://127.0.0.1:12123", defaultCity, false, map[string]int{"南通": 1}, false, false, false); err != nil {
		t.Fatal(err)
	}
	if err := publishBuild(buildSrv, outSrv); err != nil {
		t.Fatal(err)
	}

	// 非 --static 模式不落盘按台子目录
	if _, err := os.Stat(filepath.Join(outSrv, "epg", chs[0].UUID)); !os.IsNotExist(err) {
		t.Fatalf("server mode should not emit per-channel epg dirs by default")
	}

	origFollow := followFunc
	followFunc = func(ctx context.Context, rawURL string, timeout time.Duration, cacheKey string, ttl time.Duration) string {
		return rawURL
	}
	defer func() { followFunc = origFollow }()

	state := NewServerState(outSrv, logoStatic, 2)
	state.Reload()
	ts := httptest.NewServer(state)
	defer ts.Close()

	// fongmi.m3u Content-Type 应为 audio/x-mpegurl
	resp, err := http.Get(ts.URL + "/fongmi.m3u")
	if err != nil {
		t.Fatal(err)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "audio/x-mpegurl; charset=utf-8" {
		t.Fatalf("m3u Content-Type = %q", ct)
	}
	_ = resp.Body.Close()

	// /epg/<uid>/<today>.json 从低内存 LRU 读取
	resp, err = http.Get(ts.URL + "/epg/" + chs[0].UUID + "/" + today + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var epgOne struct {
		Date    string   `json:"date"`
		EPGData []EPGRow `json:"epg_data"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&epgOne)
	_ = resp.Body.Close()
	if epgOne.Date != today || len(epgOne.EPGData) != 1 || !strings.Contains(epgOne.EPGData[0].Title, "新闻联播") {
		t.Fatalf("unexpected epgOne: %+v", epgOne)
	}

	// /diyp.php 双参数拼接兼容 + 模糊频道名归一化（CCTV001 匹配 CCTV-001）
	resp, err = http.Get(ts.URL + "/diyp.php?ch={name}&date={date}?ch=cctv001&date=" + today)
	if err != nil {
		t.Fatal(err)
	}
	var diypResp struct {
		Key     string   `json:"key"`
		EPGData []EPGRow `json:"epg_data"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&diypResp)
	_ = resp.Body.Close()
	if diypResp.Key != chs[0].UUID || len(diypResp.EPGData) != 1 {
		t.Fatalf("unexpected diypResp (normalized name): %+v", diypResp)
	}

	// 验证仅存 epg.xml.gz 时，无 Accept-Encoding: gzip 的 /epg.xml 请求自动流式解压返回
	_ = os.Remove(filepath.Join(outSrv, "epg.xml"))
	plainReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/epg.xml", nil)
	plainClient := &http.Client{Transport: &http.Transport{DisableCompression: true}}
	plainResp, err := plainClient.Do(plainReq)
	if err != nil {
		t.Fatal(err)
	}
	plainBody, _ := io.ReadAll(plainResp.Body)
	_ = plainResp.Body.Close()
	if plainResp.StatusCode != http.StatusOK || !strings.Contains(string(plainBody), "新闻联播") {
		t.Fatalf("expected on-the-fly gunzip fallback for /epg.xml, status=%d", plainResp.StatusCode)
	}

	// /epg.xml 自动 gzip
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/epg.xml", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rawClient := &http.Client{Transport: &http.Transport{DisableCompression: true}}
	resp, err = rawClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected gzip Content-Encoding, got %q", resp.Header.Get("Content-Encoding"))
	}
	gzr, err := gzip.NewReader(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	xmlBytes, _ := io.ReadAll(gzr)
	_ = gzr.Close()
	_ = resp.Body.Close()
	if !strings.Contains(string(xmlBytes), "新闻联播") {
		t.Fatalf("decompressed epg.xml missing programme")
	}

	// /gitv_live/ 302 回看 10 秒网格对齐
	noRedir := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err = noRedir.Get(ts.URL + "/gitv_live/" + chs[0].Code + ".m3u8?starttime=20261207200000&endtime=20261207210000")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("expected 302, got %d", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); !strings.Contains(loc, "playseek=20261207200004-20261207210004") {
		t.Fatalf("unexpected 302 Location: %s", loc)
	}
	_ = resp.Body.Close()

	// /logo/ 回退读取（且通过 ServeFile 自动带 Last-Modified）
	resp, err = http.Get(ts.URL + "/logo/aabbccddeeff.png")
	if err != nil || resp.StatusCode != http.StatusOK || resp.Header.Get("Last-Modified") == "" {
		t.Fatalf("logo request failed: err=%v status=%v lm=%q", err, resp, resp.Header.Get("Last-Modified"))
	}
	_ = resp.Body.Close()

	// /epg/day/<today>.json 直接由磁盘流式返回
	resp, err = http.Get(ts.URL + "/epg/day/" + today + ".json")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("epg/day request failed: err=%v status=%v", err, resp)
	}
	_ = resp.Body.Close()
}
