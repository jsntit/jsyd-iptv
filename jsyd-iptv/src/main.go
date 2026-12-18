package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type clockSlot struct {
	Hour int
	Min  int
}

func parseScheduleSlots(spec string) ([]clockSlot, bool, error) {
	s := strings.TrimSpace(spec)
	low := strings.ToLower(s)
	if low == "off" || low == "none" || low == "false" || low == "0" {
		return nil, true, nil
	}
	if s == "" {
		return []clockSlot{{Hour: runAtHour, Min: runAtMin}}, false, nil
	}
	parts := strings.Split(s, ",")
	seen := make(map[int]bool)
	var slots []clockSlot
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		hm := strings.Split(p, ":")
		if len(hm) != 2 {
			return nil, false, fmt.Errorf("无效时间格式 %q（示例：03:30 或 03:30,15:30）", p)
		}
		h, err1 := strconv.Atoi(strings.TrimSpace(hm[0]))
		m, err2 := strconv.Atoi(strings.TrimSpace(hm[1]))
		if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
			return nil, false, fmt.Errorf("无效时间 %q（小时 0-23，分钟 0-59）", p)
		}
		key := h*60 + m
		if !seen[key] {
			seen[key] = true
			slots = append(slots, clockSlot{Hour: h, Min: m})
		}
	}
	if len(slots) == 0 {
		return nil, false, fmt.Errorf("定时参数为空")
	}
	sort.Slice(slots, func(i, j int) bool {
		return slots[i].Hour*60+slots[i].Min < slots[j].Hour*60+slots[j].Min
	})
	return slots, false, nil
}

func nextRunAfter(t time.Time, slots []clockSlot) time.Time {
	t = t.In(tz8)
	for _, s := range slots {
		cand := time.Date(t.Year(), t.Month(), t.Day(), s.Hour, s.Min, 0, 0, tz8)
		if cand.After(t) {
			return cand
		}
	}
	first := slots[0]
	return time.Date(t.Year(), t.Month(), t.Day(), first.Hour, first.Min, 0, 0, tz8).AddDate(0, 0, 1)
}

func formatSlots(slots []clockSlot) string {
	parts := make([]string, len(slots))
	for i, s := range slots {
		parts[i] = fmt.Sprintf("%02d:%02d", s.Hour, s.Min)
	}
	return strings.Join(parts, " / ")
}

func runScheduler(ctx context.Context, cfg Config, state *ServerState) {
	if cfg.Interval > 0 {
		nextT := time.Now().In(tz8).Add(cfg.Interval)
		logf("[定时] 按固定间隔每 %s 更新一次（下次 %s）", cfg.Interval, nextT.Format("01-02 15:04"))
		tickDur := 30 * time.Second
		if cfg.Interval < tickDur {
			tickDur = cfg.Interval
		}
		ticker := time.NewTicker(tickDur)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				now := time.Now().In(tz8)
				if !now.Before(nextT) {
					logf("=== 定时更新（每 %s） ===", cfg.Interval)
					if _, _, err := runOnce(ctx, cfg); err != nil {
						logf("!! 更新失败：%v（旧版继续服务）", err)
					} else {
						state.Reload()
					}
					nextT = time.Now().In(tz8).Add(cfg.Interval)
					logf("[定时] 下次更新 %s", nextT.Format("01-02 15:04"))
				}
			}
		}
	}

	slots, disabled, err := parseScheduleSlots(cfg.Schedule)
	if err != nil {
		logf("!! 定时参数解析失败(%v)，回退默认 03:30", err)
		slots = []clockSlot{{Hour: runAtHour, Min: runAtMin}}
	}
	if disabled {
		logf("[定时] 已关闭内置定时更新（--schedule off）")
		return
	}

	nextT := nextRunAfter(time.Now(), slots)
	logf("[定时] 每天 %s 更新，休眠错过自动补跑（下次 %s）",
		formatSlots(slots), nextT.Format("01-02 15:04"))

	ticker := time.NewTicker(60 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			now := time.Now().In(tz8)
			if !now.Before(nextT) {
				tag := "定时更新"
				if now.Sub(nextT) > 15*time.Minute {
					tag = "定时补跑"
				}
				logf("=== %s ===", tag)
				if _, _, err := runOnce(ctx, cfg); err != nil {
					logf("!! 更新失败：%v（旧版继续服务）", err)
				} else {
					state.Reload()
				}
				nextT = nextRunAfter(time.Now(), slots)
				logf("[定时] 下次更新 %s", nextT.Format("01-02 15:04"))
			}
		}
	}
}

func printBanner(base string, staticMode, serveOnly bool) {
	fmt.Println("")
	fmt.Printf("   FongMi TV 配置地址     %s/fongmi.json\n", base)
	fmt.Printf("   只填直播地址           %s/fongmi.m3u\n", base)
	fmt.Printf("   节目单（XMLTV 8 天）   %s/epg.xml\n", base)
	fmt.Printf("   节目单（按天 JSON）    %s/epg/<频道id>/<日期>.json\n", base)
	fmt.Printf("   TVBox / 影视仓         %s/tvbox.json\n", base)
	fmt.Printf("   DIYP 影音              %s/diyp.txt\n", base)
	if !staticMode {
		fmt.Printf("   DIYP 节目单            %s/diyp.php\n", base)
		fmt.Printf("   DIYP 回看中转          %s/gitv_live/<频道id>.m3u8\n", base)
	}
	if serveOnly {
		fmt.Printf("   状态                   %s/status\n", base)
	} else {
		fmt.Printf("   状态 / 进度            %s/status\n", base)
	}
	fmt.Println("")
}

func exeDir() string {
	if exe, err := os.Executable(); err == nil {
		if realExe, err2 := filepath.EvalSymlinks(exe); err2 == nil {
			exe = realExe
		}
		return filepath.Dir(exe)
	}
	wd, _ := os.Getwd()
	return wd
}

func main() {
	here := exeDir()
	var cfg Config
	cfg.Here = here

	flag.StringVar(&cfg.Out, "out", filepath.Join(here, "www"), "输出目录")
	flag.StringVar(&cfg.Bind, "bind", "auto", "HTTP 监听地址（默认 auto 自动绑定内网 LAN IP，不监听 WAN；全接口可设为 0.0.0.0）")
	flag.IntVar(&cfg.Port, "port", 12123, "HTTP 监听端口")
	flag.StringVar(&cfg.City, "city", defaultCity, "本地组归属地市码（默认南通 320600）")
	flag.StringVar(&cfg.BaseURL, "base-url", "", "对外访问前缀（如 http://192.168.1.1/iptv）")
	flag.BoolVar(&cfg.Once, "once", false, "仅生成一次后退出")
	flag.BoolVar(&cfg.ServeOnly, "serve-only", false, "仅启动 HTTP 服务，不重新抓取")
	flag.BoolVar(&cfg.Extra, "extra", false, "纳入 25 个额外轮播频道（实测可播才保留）")
	flag.BoolVar(&cfg.Multicast, "multicast", false, "额外写入组播线路")
	flag.BoolVar(&cfg.SplitEPG, "split-epg", false, "额外落盘 epg/<id>/<日期>.json")
	flag.BoolVar(&cfg.EPGGzip, "epg-gzip", false, "仅生成 epg.xml.gz 并将播放列表 EPG 指向 .xml.gz（省约 8 MB 闪存，FongMi/TVBox/TiviMate 原生支持）")
	flag.BoolVar(&cfg.Static, "static", false, "静态托管模式（适配 uhttpd/Nginx）：替换动态路由并落盘台标（按台 EPG 需另开 --split-epg）")
	flag.BoolVar(&cfg.TestCDN, "test-cdn", false, "仅测速 CDN 池并打印")
	flag.IntVar(&cfg.EPGCacheDays, "epg-cache-days", 2, "服务端 EPG 内存 LRU 缓存天数（0=纯读盘，2=低内存默认，8=全量缓存）")
	flag.StringVar(&cfg.Schedule, "schedule", "03:30", "每日定时更新时间（如 04:00、03:30,15:30，填 off 关闭内置定时）")
	flag.DurationVar(&cfg.Interval, "interval", 0, "按固定间隔更新（如 6h、12h；设置后优先于 --schedule）")
	var dataDir string
	flag.StringVar(&dataDir, "data-dir", "", "数据目录（存放 cdn.txt 与非静态模式的 logo/，默认可执行文件所在目录）")
	flag.Parse()

	if cfg.Interval == 0 {
		if _, _, err := parseScheduleSlots(cfg.Schedule); err != nil {
			logf("!! 参数错误 --schedule=%q：%v", cfg.Schedule, err)
			os.Exit(2)
		}
	}

	absOut, err := filepath.Abs(cfg.Out)
	if err == nil {
		cfg.Out = absOut
	}
	cfg.Out = filepath.Clean(cfg.Out)
	if err := validateOutDir(cfg.Out); err != nil {
		logf("!! 参数错误 --out=%q：%v", cfg.Out, err)
		os.Exit(2)
	}
	baseData := here
	if strings.TrimSpace(dataDir) != "" {
		if absData, derr := filepath.Abs(strings.TrimSpace(dataDir)); derr == nil {
			baseData = absData
		} else {
			baseData = strings.TrimSpace(dataDir)
		}
		_ = os.MkdirAll(baseData, 0o755)
	}
	cfg.LogoDir = filepath.Join(baseData, "logo")
	cfg.CDNMark = filepath.Join(baseData, "cdn.txt")

	if err := os.MkdirAll(cfg.Out, 0o755); err != nil {
		logf("!! 创建输出目录失败：%v", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if cfg.TestCDN {
		chs, _, err := collectCtx(ctx, cfg.City, false)
		if err != nil || len(chs) == 0 {
			logf("!! 拉取频道失败：%v", err)
			os.Exit(1)
		}
		if _, err := rankCDNCtx(ctx, chs[0], cfg.CDNMark); err != nil {
			logf("!! CDN 测速失败：%v", err)
			os.Exit(1)
		}
		return
	}

	if cfg.BaseURL == "" {
		cfg.BaseURL = strings.TrimSpace(os.Getenv("BASE_URL"))
	}
	if cfg.BaseURL == "" {
		ip := lanIP()
		if cfg.Port == 80 {
			cfg.BaseURL = fmt.Sprintf("http://%s", ip)
		} else {
			cfg.BaseURL = fmt.Sprintf("http://%s:%d", ip, cfg.Port)
		}
		if cfg.Static {
			logf("[提示] --static 未指定 --base-url，当前使用 %s（uhttpd 托管建议传 --base-url http://<IP>/iptv）", cfg.BaseURL)
		}
	}
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")

	if cfg.Once {
		if _, _, err := runOnce(ctx, cfg); err != nil {
			logf("!! 执行失败：%v", err)
			os.Exit(1)
		}
		return
	}

	state := NewServerState(cfg.Out, cfg.LogoDir, cfg.EPGCacheDays)
	state.Reload()

	bindHost := resolveBindHost(cfg.Bind)
	addr := net.JoinHostPort(bindHost, strconv.Itoa(cfg.Port))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		logf("!! 监听 %s 失败：%v", addr, err)
		os.Exit(3)
	}
	logf("[服务] HTTP 监听 http://%s", addr)

	srv := &http.Server{
		Handler:           state,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	watchReloadSignal(ctx, func() {
		logf("[重载] 收到 SIGHUP，刷新频道映射与 EPG 缓存")
		state.Reload()
	})

	if !cfg.ServeOnly {
		go func() {
			if _, _, err := runOnce(ctx, cfg); err != nil {
				logf("!! 首次生成失败：%v", err)
			}
			state.Reload()
			go runScheduler(ctx, cfg, state)
		}()
	}

	printBanner(cfg.BaseURL, cfg.Static, cfg.ServeOnly)

	go func() {
		<-ctx.Done()
		fmt.Println("\n正在停止...")
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()

	if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
		logf("!! HTTP 服务异常退出：%v", err)
		os.Exit(1)
	}
}
