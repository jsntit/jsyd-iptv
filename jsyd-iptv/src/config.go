package main

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	epgAPI         = "http://lvpepg.uni.jsa.bcs.ottcn.com:8080/cms-lvp-epg"
	userAgent      = "okhttp/3.12.0"
	provinceCode   = "320000"
	defaultCity    = "320600"
	assortAll      = "115"
	assortLocal    = "120"
	epgSpan        = 8
	runAtHour      = 3
	runAtMin       = 30
	cdnTTL         = 24 * time.Hour
	maxTargetCache = 512
	editionStr     = "v7-go"
)

var tz8 = time.FixedZone("CST", 8*3600)

type cityDef struct {
	Code string
	Name string
}

var cities = []cityDef{
	{"320100", "南京"}, {"320200", "无锡"}, {"320300", "徐州"}, {"320400", "常州"},
	{"320500", "苏州"}, {"320600", "南通"}, {"320700", "连云港"}, {"320800", "淮安"},
	{"320900", "盐城"}, {"321000", "扬州"}, {"321100", "镇江"}, {"321200", "泰州"},
	{"321300", "宿迁"},
}

var cityNameMap = func() map[string]string {
	m := make(map[string]string, len(cities))
	for _, c := range cities {
		m[c.Code] = c.Name
	}
	return m
}()

type groupDef struct {
	ID   string
	Name string
	Sort int
}

var defaultGroups = []groupDef{
	{"208", "超高清", 1}, {"116", "央视", 2}, {"120", "本地", 3}, {"121", "卫视", 4},
	{"170", "体育", 5}, {"211", "专业频道", 6}, {"169", "影视", 7}, {"171", "少儿", 8},
	{"172", "生活", 9}, {"122", "广播", 10}, {"173", "购物", 11},
}

var baseGroups = []string{"超高清", "央视", "卫视", "体育", "专业频道", "影视", "少儿", "生活", "广播", "购物"}

var cdnPool = []string{
	"223.110.247.216", "223.110.247.137", "223.110.247.217", "223.110.247.198",
	"223.110.247.164", "223.110.247.165", "223.110.247.133", "223.110.247.140",
	"223.110.247.223", "223.110.247.229", "223.110.247.231", "223.110.247.159",
	"223.110.247.152", "223.110.247.228", "223.110.247.197", "223.110.247.203",
	"223.110.247.131", "223.110.247.194", "223.110.247.162", "223.110.247.204",
	"223.110.247.227", "223.110.247.200", "223.110.247.226", "223.110.247.134",
	"223.110.247.222", "223.110.247.195", "223.110.247.130", "223.110.247.160",
	"223.110.247.151",
}

var cdnPoolSet = func() map[string]bool {
	m := make(map[string]bool, len(cdnPool))
	for _, h := range cdnPool {
		m[h] = true
	}
	return m
}()

type extraDef struct {
	Num  int
	Name string
	Code string
}

var extraTable = []extraDef{
	{439, "耀眼", "XKDHD-4000k-1080P-yy"}, {440, "妻子的浪漫旅行", "XKDHD-4000k-1080P-qzdlmlx26"},
	{446, "热播短剧", "XKDHD-4000k-1080P-rbdj"}, {447, "精品短剧", "XKDHD-4000k-1080P-jpdj"},
	{448, "爆款短剧", "XKDHD-4000k-1080P-bkdj"}, {451, "活力健身", "XKDHD-4000k-1080P-qmjsh"},
	{610, "4K花园", "XKDHDR-50M-50p-Z4k"}, {361, "奶龙", "XKDHD-4000k-1080P-n1"},
	{363, "东方娃娃", "XKDHD-4000k-1080P-dfww"}, {367, "斗罗大陆", "XKDHD-4000k-1080P-dldl"},
	{384, "蓝盔特战队", "XKDHD-4000k-1080P-lktzd"}, {385, "西游记续集", "XKDHD-4000k-1080P-xyjxj"},
	{298, "怀旧经典", "XKDHD-4000k-1080P-hjjd"}, {386, "红楼梦", "XKDHD-4000k-1080P-hlm"},
	{398, "康熙王朝", "XKDHD-4000k-1080P-kxwc"}, {400, "养生堂", "XKDHD-4000k-1080P-yst"},
	{421, "全民健身", "XKDHD-4000k-1080P-qmjs"}, {422, "笑满屏间", "XKDHD-4000k-1080P-xmpj"},
	{431, "蛋仔乐园", "XKDHD-4000k-1080P-dzly"}, {432, "沙盒乐园", "XKDHD-4000k-1080P-shly"},
	{433, "精英战场", "XKDHD-4000k-1080P-jpzc"}, {434, "动画奇遇记", "XKDHD-4000k-1080P-dhqyj"},
	{442, "果果乐园", "XKDHD-4000k-1080P-ggly"}, {443, "游戏视界", "XKDHD-4000k-1080P-yxsj"},
	{450, "我的世界", "XKDHD-4000k-1080P-wdsj"},
}

type privacyRule struct {
	Re   *regexp.Regexp
	Name string
}

var privacyRules = []privacyRule{
	{regexp.MustCompile(`1[3-9]\d{9}`), "手机号"},
	{regexp.MustCompile(`([0-9A-Fa-f]{2}:){5}[0-9A-Fa-f]{2}`), "MAC"},
	{regexp.MustCompile(`00411300\d{10}`), "STBID"},
	{regexp.MustCompile(`OTTUserToken|IASHttpSessionId|accountinfo|UserName=`), "令牌字段"},
}

var (
	dynamicRouteRe = regexp.MustCompile(`(?i)/(?:epg|diyp)\.php|/gitv_live/`)
	redactRe       = regexp.MustCompile(`(?i)(IASHttpSessionId|OTTUserToken|accountinfo|UserName)=[^&]*`)
	liveStreamRe   = regexp.MustCompile(`/(gitv|cntv|jsyd)/(?:[^/]+/)?(?:live|live1)/([^/]+)/1\.m3u8`)
	cctv4kRe       = regexp.MustCompile(`^CCTV-(\d+)4K$`)
	tvgIDRe        = regexp.MustCompile(`tvg-id="([^"]*)"`)
	liveMapURLRe   = regexp.MustCompile(`http://([^/\s]+)/([A-Za-z0-9_-]+)/(?:[^/]+/)?(?:live|live1)/([^/]+)/`)
	logoFileRe     = regexp.MustCompile(`^[0-9a-f]{12}\.(png|jpg|jpeg|gif|webp)$`)
	epgOneRelRe    = regexp.MustCompile(`^[A-Za-z0-9._-]+/[0-9]{4}-[0-9]{2}-[0-9]{2}\.json$`)
	epgDayRelRe    = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}\.json$`)
	dateStrRe      = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)
	startTimeRe    = regexp.MustCompile(`(?i)starttime=([0-9]{9,16})`)
	endTimeRe      = regexp.MustCompile(`(?i)endtime=([0-9]{9,16})`)
	gitvLiveCodeRe = regexp.MustCompile(`/gitv_live/([^/?#]+?)\.m3u8`)
	extSplitRe     = regexp.MustCompile(`\.(?:m3u8|m3u|ts|json)`)
	timeSuffixRe   = regexp.MustCompile(`(?i)(?:starttime|endtime)=.*$`)
	epgPHPParamRe  = map[string]*regexp.Regexp{
		"ch":   regexp.MustCompile(`[?&]ch=([^&]*)`),
		"date": regexp.MustCompile(`[?&]date=([^&]*)`),
		"fmt":  regexp.MustCompile(`[?&]fmt=([^&]*)`),
	}
)

var logoExts = map[string]string{
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".gif":  "image/gif",
	".webp": "image/webp",
}

var mimeTypes = map[string]string{
	".m3u8": "application/vnd.apple.mpegurl; charset=utf-8",
	".m3u":  "audio/x-mpegurl; charset=utf-8",
	".json": "application/json; charset=utf-8",
	".xml":  "application/xml; charset=utf-8",
	".gz":   "application/gzip",
	".txt":  "text/plain; charset=utf-8",
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".webp": "image/webp",
	".gif":  "image/gif",
}

var allowStaticFiles = map[string]bool{
	"fongmi.m3u":  true,
	"fongmi.json": true,
	"tvbox.json":  true,
	"diyp.txt":    true,
	"epg.xml":     true,
	"epg.xml.gz":  true,
	".meta.json":  true,
}

type Channel struct {
	UUID       string
	Name       string
	Num        int
	Idx        int
	CP         string
	Code       string
	Back       int
	Local      int
	LogoRemote string
	LogoFile   string
	Res        string
	Mcast      string
	Group      string
	City       string
	No         int
	IsExtra    bool
}

type Program struct {
	UUID  string
	Title string
	Start int64
	End   int64
	URL   string
	Cat   string
}

type EPGRow struct {
	Start string `json:"start"`
	End   string `json:"end"`
	Title string `json:"title"`
	Cat   string `json:"cat,omitempty"`
	URL   string `json:"url,omitempty"`
}

type LiveTarget struct {
	Host string
	CP   string
	Code string
}

type Config struct {
	Here         string
	Out          string
	LogoDir      string
	CDNMark      string
	Bind         string
	Port         int
	City         string
	BaseURL      string
	Once         bool
	ServeOnly    bool
	Extra        bool
	Multicast    bool
	SplitEPG     bool
	EPGGzip      bool
	Static       bool
	TestCDN      bool
	EPGCacheDays int
	Schedule     string
	Interval     time.Duration
}

func validateOutDir(dir string) error {
	clean := filepath.Clean(strings.TrimSpace(dir))
	if clean == "" || clean == "." || clean == ".." {
		return fmt.Errorf("输出目录不能为空或相对根目录：%q", dir)
	}
	if clean == string(filepath.Separator) || clean == filepath.VolumeName(clean)+string(filepath.Separator) {
		return fmt.Errorf("禁止将输出目录设为系统根目录：%q", clean)
	}
	slashed := filepath.ToSlash(clean)
	switch slashed {
	case "/", "/www", "/etc", "/usr", "/var", "/tmp", "/bin", "/sbin", "/lib", "/root", "/dev", "/proc", "/sys", "/overlay", "/rom":
		return fmt.Errorf("禁止将输出目录设为系统目录 %q（请使用独立子目录，如 /www/iptv 或 /tmp/iptv）", slashed)
	}
	return nil
}

func logf(format string, args ...any) {
	ts := time.Now().In(tz8).Format("15:04:05")
	fmt.Printf("[%s] %s\n", ts, fmt.Sprintf(format, args...))
}

func putFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func redactURL(u string) string {
	return redactRe.ReplaceAllString(u, "$1=***")
}

func parseTS(val string) int64 {
	s := strings.TrimSpace(val)
	if s == "" {
		return 0
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0
		}
	}
	if len(s) == 14 && (strings.HasPrefix(s, "19") || strings.HasPrefix(s, "20")) {
		if t, err := time.ParseInLocation("20060102150405", s, tz8); err == nil {
			return t.Unix()
		}
		return 0
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0
	}
	if v >= 1_000_000_000_000 {
		v /= 1000
	}
	return v
}

func xmlEscape(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 8)
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		case '"':
			b.WriteString("&quot;")
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// localBindIP 优先读取 OpenWrt 的 br-lan 内网 IPv4（避免主路由上 lanIP() 取到 WAN 口地址），
// 非 OpenWrt 环境回退到 lanIP()。
func localBindIP() string {
	for _, ifName := range []string{"br-lan", "lan"} {
		if iface, err := net.InterfaceByName(ifName); err == nil {
			if addrs, err2 := iface.Addrs(); err2 == nil {
				for _, a := range addrs {
					var ip net.IP
					switch v := a.(type) {
					case *net.IPNet:
						ip = v.IP
					case *net.IPAddr:
						ip = v.IP
					}
					if ip != nil {
						if ip4 := ip.To4(); ip4 != nil && !ip4.IsLoopback() {
							return ip4.String()
						}
					}
				}
			}
		}
	}
	return lanIP()
}

func resolveBindHost(bind string) string {
	b := strings.TrimSpace(bind)
	if b == "" || strings.EqualFold(b, "auto") {
		return localBindIP()
	}
	return b
}

func lanIP() string {
	for _, target := range []string{"223.110.247.216:6610", "8.8.8.8:53"} {
		conn, err := net.DialTimeout("udp", target, 2*time.Second)
		if err != nil {
			continue
		}
		addr := conn.LocalAddr().(*net.UDPAddr)
		_ = conn.Close()
		ip := addr.IP.String()
		if ip != "" && !strings.HasPrefix(ip, "127.") {
			return ip
		}
	}
	return "127.0.0.1"
}
