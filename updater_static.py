#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
江苏移动 IPTV 直播源 · 自动生成 + 发布服务（v7-static / 2026-12-07）

一条命令：先抓平台接口 → 生成四个客户端能吃的源 → 台标落到本地 → 开 HTTP 服务 + 每天自动更新；
也支持 --static 模式，将全部动态接口替换为静态文件路径，供 uhttpd / Nginx 等纯静态服务器托管。

产物（www/ 下，普通模式台标在 logo/，--static 模式台标同步在 <out>/logo/）：
  fongmi.m3u          直播源：官方 FongMi / DIYP / TVBox 通用，台号 1..N 连续、本地台标、7 天回看
  fongmi.json         FongMi TV 配置（直播 + 8 天节目单）
  epg.xml / .gz       XMLTV 节目单（今天-6 ~ 明天，共 8 天）
  epg/day/<日期>.json  按天聚合 JSON（Python 服务模式下内存索引同时提供 /epg/<id>/<日期>.json 与 /epg.php）
  epg/<id>/<日期>.json 按台按天 JSON（--static 或 --split-epg 时落盘，供静态服务器直接托管）
  diyp.txt            DIYP 影音 TXT 源
  tvbox.json          TVBox / 影视仓 配置
  .meta.json          本次生成信息（频道数 / 分组 / 13 市台数 / 自检结果）

用法：
  python3 updater_static.py --port 12123             生成 + 自检 + 开服务 + 每天 03:30 更新
  python3 updater_static.py --once --out ./www       只生成一次（动态路由模式）
  python3 updater_static.py --once --static --out /www/iptv --base-url http://192.168.1.1/iptv
                                                     纯静态托管模式（适配 uhttpd / Nginx）
  python3 updater_static.py --serve-only             只开服务（不重新生成，秒起）
  python3 updater_static.py --city 320100            改“本地”组归属（默认南通 320600）
  python3 updater_static.py --extra                  把 245 台表里的 25 个轮播频道一起纳入（实测可播才保留）
  python3 updater_static.py --multicast              额外写组播线路（默认关，需内网 IGMP）
  python3 updater_static.py --split-epg              额外落盘 epg/<id>/<日期>.json（--static 下自动开启）
  python3 updater_static.py --test-cdn               只测 CDN 池并打印

安全：先写 .build → 抽样真打自检 → 全过才原子替换；任何一步失败保留上一版。
      产物里不含手机号 / MAC / STBID / 令牌字段；--static 产物额外校验不含动态路由残留。
"""

import argparse
import concurrent.futures
import gzip
import hashlib
import http.server
import json
import os
import random
import re
import shutil
import socket
import sys
import threading
import time
import urllib.parse
import urllib.request
from datetime import datetime, timedelta, timezone
from xml.sax.saxutils import escape

HERE = os.path.dirname(os.path.abspath(__file__))
EPG_API = "http://lvpepg.uni.jsa.bcs.ottcn.com:8080/cms-lvp-epg"
TZ8 = timezone(timedelta(hours=8))
UA = {"User-Agent": "okhttp/3.12.0"}

PROVINCE = "320000"          # 全省视图
HOME_CITY = "320600"         # 默认“本地”组：南通
ASSORT_ALL = "115"           # 全部（278 台，已含 13 市本地台）
ASSORT_LOCAL = "120"         # 各地市“本地”
EPG_SPAN = 8                 # 今天-6 ~ 明天

CITIES = [("320100", "南京"), ("320200", "无锡"), ("320300", "徐州"), ("320400", "常州"),
          ("320500", "苏州"), ("320600", "南通"), ("320700", "连云港"), ("320800", "淮安"),
          ("320900", "盐城"), ("321000", "扬州"), ("321100", "镇江"), ("321200", "泰州"),
          ("321300", "宿迁")]

# 官方分组（getOpenNewAssortment 实测）
GROUP_IDS = [("208", "超高清"), ("116", "央视"), ("120", "本地"), ("121", "卫视"),
             ("170", "体育"), ("211", "专业频道"), ("169", "影视"), ("171", "少儿"),
             ("172", "生活"), ("122", "广播"), ("173", "购物")]
# 省级台可能同时属于「本地」组，这个顺序里不含「本地」，避免江苏卫视被塞进本地组
BASE_GROUPS = ["超高清", "央视", "卫视", "体育", "专业频道", "影视", "少儿", "生活", "广播", "购物"]

# CDN 池（抓包 + 实测 29 个 223.110.247.*:6610 全部可用，26~79ms）
CDN_POOL = ["223.110.247.216", "223.110.247.137", "223.110.247.217", "223.110.247.198",
            "223.110.247.164", "223.110.247.165", "223.110.247.133", "223.110.247.140",
            "223.110.247.223", "223.110.247.229", "223.110.247.231", "223.110.247.159",
            "223.110.247.152", "223.110.247.228", "223.110.247.197", "223.110.247.203",
            "223.110.247.131", "223.110.247.194", "223.110.247.162", "223.110.247.204",
            "223.110.247.227", "223.110.247.200", "223.110.247.226", "223.110.247.134",
            "223.110.247.222", "223.110.247.195", "223.110.247.130", "223.110.247.160",
            "223.110.247.151"]

RUN_AT = (3, 30)
CDN_TTL = 86400              # CDN 测速缓存有效期（秒）
CDN_MARK = os.path.join(HERE, "cdn.txt")
LOGO_DIR = os.path.join(HERE, "logo")
MAX_TARGET_CACHE = 512       # 302 重定向缓存上限，防止长期运行内存增长

PRIVACY = [(r"1[3-9]\d{9}", "手机号"),
           (r"([0-9A-Fa-f]{2}:){5}[0-9A-Fa-f]{2}", "MAC"),
           (r"00411300\d{10}", "STBID"),
           (r"OTTUserToken|IASHttpSessionId|accountinfo|UserName=", "令牌字段")]

DYNAMIC_ROUTE_RE = re.compile(r"/(?:epg|diyp)\.php|/gitv_live/", re.I)

LOGO_EXT = {".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg",
            ".gif": "image/gif", ".webp": "image/webp"}


def log(*a):
    print(time.strftime("[%H:%M:%S]"), *a, flush=True)


# ---------- HTTP ----------

def http_get(url, timeout=20, retries=1):
    last = None
    for _ in range(retries + 1):
        try:
            req = urllib.request.Request(url, headers=UA)
            with urllib.request.urlopen(req, timeout=timeout) as r:
                return r.read()
        except Exception as e:          # noqa: BLE001
            last = e
            time.sleep(0.5)
    raise last


def get_text(url, timeout=20):
    return http_get(url, timeout).decode("utf-8", "ignore")


class _NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *a, **k):
        return None


_NOREDIR = urllib.request.build_opener(_NoRedirect)

# code -> 上一次解析出的最终地址（CDN 会 302 补 IASHttpSessionId，缓存短时间少跳一次）
_TARGET_CACHE = {}
_CACHE_LOCK = threading.Lock()


def _redact_url(url):
    """日志脱敏，隐藏会话/令牌参数"""
    return re.sub(r"(IASHttpSessionId|OTTUserToken|accountinfo|UserName)=[^&]*", r"\1=***", url, flags=re.I)


def follow_once(url, timeout=6, cache_key=None, ttl=120):
    """把 CDN 的那一层 302 先走完，直接给出最终地址；
    这样客户端只需跟一次跳转，落到 CDN 绝对地址上，分片地址不会回到本机。"""
    key = cache_key or url
    now = time.time()
    with _CACHE_LOCK:
        hit = _TARGET_CACHE.get(key)
        if hit and hit[0] > now:
            return hit[1]
    final = url
    try:
        try:
            with _NOREDIR.open(urllib.request.Request(url, headers=UA), timeout=timeout) as r:
                r.read(64)
        except urllib.error.HTTPError as e:
            if e.code in (301, 302, 303, 307, 308):
                loc = e.headers.get("Location")
                if loc:
                    final = urllib.parse.urljoin(url, loc)
    except Exception:                 # noqa: BLE001
        final = url
    if final != url and ttl > 0:
        now = time.time()
        with _CACHE_LOCK:
            if len(_TARGET_CACHE) >= MAX_TARGET_CACHE:
                expired = [k for k, v in _TARGET_CACHE.items() if v[0] <= now]
                for k in expired:
                    _TARGET_CACHE.pop(k, None)
                while len(_TARGET_CACHE) >= MAX_TARGET_CACHE:
                    oldest = min(_TARGET_CACHE.items(), key=lambda kv: kv[1][0])[0]
                    _TARGET_CACHE.pop(oldest, None)
            _TARGET_CACHE[key] = (now + ttl, final)
    return final


def ability(district=PROVINCE, level=0):
    """level 0：带设备分组（抓包原样，最全）；level 1：只带地市码（换市时兜底）"""
    d = {"deviceGroupIds": ["1697"], "districtCode": district} if level == 0 else {"districtCode": district}
    return urllib.parse.quote(json.dumps(d, ensure_ascii=False, separators=(",", ":")), safe="")


# ---------- 1. 频道 ----------

LIVE_RE = re.compile(r"/(gitv|cntv|jsyd)/(?:[^/]+/)?(?:live|live1)/([^/]+)/1\.m3u8")


def parse_stream(res):
    m = LIVE_RE.search((res or {}).get("url") or "")
    return (m.group(1), m.group(2)) if m else (None, None)


def pick_resolution(ch):
    rs = ch.get("resolution") or []
    for r in rs:
        if r.get("name") == ch.get("defaultResolution") and r.get("url"):
            return r
    for r in rs:
        if r.get("url"):
            return r
    return rs[0] if rs else None


def poster(res):
    """台标：posterType 103 优先，其次 100，最后任意"""
    ps = (res or {}).get("poster") or []
    for t in (103, 100, None):
        for p in ps:
            if (t is None or p.get("posterType") == t) and p.get("posterUrl"):
                return p["posterUrl"]
    return ""


def channel_list(ab, assort):
    u = "%s/lvps/channelList?assortId=%s&serviceChannelId=&isShowNewProgram=true&abilityString=%s&t=%d" % (
        EPG_API, assort, ab, int(time.time() * 1000))
    j = json.loads(get_text(u))
    if j.get("resultCode") not in ("000", None):
        raise RuntimeError("channelList(%s) %s" % (assort, j.get("resultMessage")))
    out = []
    for i, c in enumerate((j.get("content") or {}).get("channels") or []):
        res = pick_resolution(c)
        cp, code = parse_stream(res)
        if not cp:
            continue
        out.append({"uuid": c.get("uuid") or "", "name": (c.get("name") or "").strip(),
                    "num": int(str(c.get("num") or 0).isdigit() and c.get("num") or 0),
                    "idx": i, "cp": cp, "code": code,
                    "back": int(c.get("isShowBack") or 0),
                    "local": int(c.get("isLocal") or 0),
                    "logo_remote": poster(res), "logo": "", "res": (res or {}).get("name") or "",
                    "mcast": (res or {}).get("multicastUrl") or "",
                    "group": "", "city": "", "no": 0})
    return out


def groups(ab):
    u = "%s/lvps/getOpenNewAssortment?serviceChannelId=&abilityString=%s" % (EPG_API, ab)
    try:
        j = json.loads(get_text(u))
        lst = (j.get("content") or {}).get("assortList") or []
        gs = [(str(x["assortId"]), x.get("assortName") or "", int(x.get("sortNum") or 99))
              for x in lst if str(x.get("assortId", "")).isdigit()
              and x.get("assortName") not in ("全部", "收藏", "最新")]
        if gs:
            return sorted(gs, key=lambda v: v[2])
    except Exception as e:              # noqa: BLE001
        log("      分组接口失败(%s)，用内置表" % e)
    return [(g, n, i + 1) for i, (g, n) in enumerate(GROUP_IDS)]


def city_group(code, home):
    name = dict(CITIES).get(code)
    if not name:
        return "本地·" + dict(CITIES).get(home, "本地")
    return "本地·" + name


def collect(home_city=HOME_CITY, extra=False):
    ab = ability(PROVINCE)
    log("[1/6] 拉全省频道表 ...")
    base = channel_list(ab, ASSORT_ALL)
    log("      频道 %d 台" % len(base))

    gs = groups(ab)
    log("      官方分组 %d 个：%s" % (len(gs), "、".join(n for _g, n, _s in gs)))
    member = {}
    for gid, gname, _s in gs:
        if gname in ("本地",):
            continue                      # 本地台按地市归属，不按这个组
        try:
            sub = channel_list(ab, gid)
        except Exception as e:             # noqa: BLE001
            log("      分组 %s(%s) 失败: %s" % (gname, gid, e))
            continue
        for c in sub:
            member.setdefault(c["uuid"], []).append(gname)

    log("[2/6] 拉 13 市“本地”清单 ...")
    city_lists = {}
    for code, cname in CITIES:
        for lvl in (0, 1):
            try:
                city_lists[code] = channel_list(ability(code, lvl), ASSORT_LOCAL)
                break
            except Exception as e:          # noqa: BLE001
                if lvl == 1:
                    log("      %s(%s) 失败: %s" % (cname, code, e))
    common = set.intersection(*[{c["uuid"] for c in v} for v in city_lists.values()]) if city_lists else set()
    log("      13 市共有（省级台）%d 台" % len(common))

    city_of, city_rank, city_counts = {}, {}, {}
    for code, cname in CITIES:
        lst = city_lists.get(code) or []
        n = 0
        for i, c in enumerate(lst):
            if c["uuid"] in common or c["uuid"] in city_of:
                continue
            city_of[c["uuid"]] = code
            city_rank[c["uuid"]] = i
            n += 1
        city_counts[cname] = n
    log("      13 市本地台：%s" % "、".join("%s%d" % (k, v) for k, v in city_counts.items()))

    chs, seen = [], set()
    for c in base:
        if c["uuid"] in seen:
            continue
        seen.add(c["uuid"])
        if c["uuid"] in city_of:
            c["group"] = city_group(city_of[c["uuid"]], home_city)
            c["city"] = city_of[c["uuid"]]
            c["num"] = city_rank.get(c["uuid"], c["num"])
        else:
            for g in BASE_GROUPS:
                if g in member.get(c["uuid"], []):
                    c["group"] = g
                    break
            if not c["group"]:
                c["group"] = ("本地·" + dict(CITIES).get(home_city, "本地")) if c["local"] else "其他"
        chs.append(c)

    if extra:
        chs.extend(extra_channels(seen, home_city))
        log("      --extra 追加后 %d 台" % len(chs))

    # 官方分组没覆盖的台：按 uuid / 名称补归类，避免全堆进“其他”
    for c in chs:
        if c["group"] != "其他":
            continue
        u, nm = c["uuid"], c["name"]
        if u.startswith(("GITV-JS-", "GITV-GG-", "COSHD-", "HD-4000k-", "XKDHD-")):
            c["group"] = "轮播"
        elif "体育" in nm or "高尔夫" in nm or "网球" in nm:
            c["group"] = "体育"
        elif nm.startswith("江苏"):
            c["group"] = "卫视"

    # 剔除唯一一条旧源：uuid=cctv-1（“央视I套”，num=1000），与 CCTV-1 重复
    chs = [c for c in chs if c["uuid"] != "cctv-1"]

    # 台名规范化：CCTV-164K → CCTV-16 4K
    for c in chs:
        c["name"] = re.sub(r"^CCTV-(\d+)4K$", r"CCTV-\1 4K", c["name"])

    # 重名去重（DIYP 按名合并，同名会串台）
    dup = {}
    for c in chs:
        dup.setdefault(c["name"], 0)
        dup[c["name"]] += 1
    for c in chs:
        if dup.get(c["name"], 0) > 1 and c["city"]:
            c["name"] = "%s（%s）" % (c["name"], dict(CITIES).get(c["city"], c["city"]))

    # 排序 + 全局连续台号
    prio = ["超高清", "央视", "本地·" + dict(CITIES).get(home_city, "本地")] \
        + ["本地·" + n for c2, n in CITIES if c2 != home_city]
    prio += ["卫视", "体育", "专业频道", "影视", "少儿", "生活", "广播", "购物", "轮播", "轮播点播", "其他"]

    def skey(c):
        gi = prio.index(c["group"]) if c["group"] in prio else len(prio)
        return (gi, c["num"], c["name"])
    chs.sort(key=skey)
    for i, c in enumerate(chs, 1):
        c["no"] = i
    log("      最终 %d 台｜可回看 %d｜有台标 %d"
        % (len(chs), sum(1 for c in chs if c["back"]), sum(1 for c in chs if c["logo_remote"])))
    return chs, dict(city_counts)


EXTRA_TABLE = [
    ("439", "耀眼", "XKDHD-4000k-1080P-yy"), ("440", "妻子的浪漫旅行", "XKDHD-4000k-1080P-qzdlmlx26"),
    ("446", "热播短剧", "XKDHD-4000k-1080P-rbdj"), ("447", "精品短剧", "XKDHD-4000k-1080P-jpdj"),
    ("448", "爆款短剧", "XKDHD-4000k-1080P-bkdj"), ("451", "活力健身", "XKDHD-4000k-1080P-qmjsh"),
    ("610", "4K花园", "XKDHDR-50M-50p-Z4k"), ("361", "奶龙", "XKDHD-4000k-1080P-n1"),
    ("363", "东方娃娃", "XKDHD-4000k-1080P-dfww"), ("367", "斗罗大陆", "XKDHD-4000k-1080P-dldl"),
    ("384", "蓝盔特战队", "XKDHD-4000k-1080P-lktzd"), ("385", "西游记续集", "XKDHD-4000k-1080P-xyjxj"),
    ("298", "怀旧经典", "XKDHD-4000k-1080P-hjjd"), ("386", "红楼梦", "XKDHD-4000k-1080P-hlm"),
    ("398", "康熙王朝", "XKDHD-4000k-1080P-kxwc"), ("400", "养生堂", "XKDHD-4000k-1080P-yst"),
    ("421", "全民健身", "XKDHD-4000k-1080P-qmjs"), ("422", "笑满屏间", "XKDHD-4000k-1080P-xmpj"),
    ("431", "蛋仔乐园", "XKDHD-4000k-1080P-dzly"), ("432", "沙盒乐园", "XKDHD-4000k-1080P-shly"),
    ("433", "精英战场", "XKDHD-4000k-1080P-jpzc"), ("434", "动画奇遇记", "XKDHD-4000k-1080P-dhqyj"),
    ("442", "果果乐园", "XKDHD-4000k-1080P-ggly"), ("443", "游戏视界", "XKDHD-4000k-1080P-yxsj"),
    ("450", "我的世界", "XKDHD-4000k-1080P-wdsj"),
]


def extra_channels(seen, home_city):
    """245 台表里多出来的 25 个轮播频道（抓包里带台标/回看）。实测能播才进源，播不了自检会剔掉。"""
    out = []
    for num, name, code in EXTRA_TABLE:
        if code in seen:
            continue
        seen.add(code)
        out.append({"uuid": code, "name": name, "num": int(num), "idx": len(out),
                    "cp": "gitv", "code": code, "back": 1, "local": 0,
                    "logo_remote": "", "logo": "", "res": "轮播", "mcast": "",
                    "group": "轮播点播", "city": "", "no": 0, "is_extra": True})
    return out


# ---------- 2. 节目单 ----------

def programs(chs):
    d = datetime.now(TZ8)
    s0 = (d - timedelta(days=EPG_SPAN - 2)).strftime("%Y%m%d")
    e0 = (d + timedelta(days=1)).strftime("%Y%m%d")

    def one(ch):
        ab = ability(ch["city"] or PROVINCE, 0)
        u = ("%s/lvps/getAllProgramlist?startDate=%s&endDate=%s&pos=fullplayer&allDay=true"
             "&uuid=%s&channelType=&relatedId=&copyrightTip=&serviceChannelId=&abilityString=%s&t=%d"
             % (EPG_API, s0, e0, ch["uuid"], ab, int(time.time() * 1000)))
        try:
            j = json.loads(get_text(u, 25))
        except Exception as e:            # noqa: BLE001
            return [], str(e)
        r = []
        for day in j.get("content") or []:
            for p in day.get("programs") or []:
                if not (p.get("startTime") and p.get("endTime")):
                    continue
                back = ""
                for r2 in (p.get("resolution") or []):
                    if r2.get("backPlayUrl"):
                        back = r2["backPlayUrl"]
                        break
                r.append({"uuid": ch["uuid"], "title": (p.get("programName") or "").strip() or "节目",
                          "start": int(p["startTime"]), "end": int(p["endTime"]),
                          "url": back, "cat": p.get("tvsouItemType") or ""})
        return r, ""

    out, fail, done = [], 0, [0]
    with concurrent.futures.ThreadPoolExecutor(max_workers=10) as ex:
        futs = [ex.submit(one, c) for c in chs]
        for f in concurrent.futures.as_completed(futs):
            r, err = f.result()
            out.extend(r)
            if err:
                fail += 1
            done[0] += 1
            if done[0] % 60 == 0:
                log("      %d/%d" % (done[0], len(chs)))
    log("[3/6] 节目单 %d 条（%d 台失败）" % (len(out), fail))
    return out, fail


# ---------- 3. 台标 ----------

def localize(chs, logo_dir=LOGO_DIR):
    os.makedirs(logo_dir, exist_ok=True)

    def one(ch):
        u = ch.get("logo_remote") or ""
        if not u:
            return False
        ext = os.path.splitext(urllib.parse.urlparse(u).path)[1].lower()
        if ext not in LOGO_EXT:
            ext = ".png"
        fn = hashlib.md5(u.encode("utf-8")).hexdigest()[:12] + ext
        p = os.path.join(logo_dir, fn)
        if not (os.path.exists(p) and os.path.getsize(p) > 300):
            try:
                data = http_get(u, 12, 1)
                if len(data) < 300:
                    return False
                tmp = p + ".tmp"
                with open(tmp, "wb") as f:
                    f.write(data)
                os.replace(tmp, p)
            except Exception:             # noqa: BLE001
                return False
        ch["logo_file"] = fn
        return True

    with concurrent.futures.ThreadPoolExecutor(max_workers=16) as ex:
        ok = sum(1 for r in ex.map(one, chs) if r)
    # 清掉不再引用的旧台标
    keep = {c.get("logo_file") for c in chs if c.get("logo_file")}
    for fn in os.listdir(logo_dir):
        if fn in keep or fn.endswith(".tmp"):
            continue
        try:
            os.remove(os.path.join(logo_dir, fn))
        except OSError:
            pass
    log("[4/6] 台标本地化 %d/%d（目录 %s）" % (ok, len(chs), logo_dir))
    return ok


# ---------- 4. CDN ----------

def probe_host(host, cp, code, timeout=3):
    for path in ("/%s/live1/%s/%s/1.m3u8" % (cp, code, code), "/gitv/live1/%s/%s/1.m3u8" % (code, code)):
        try:
            t0 = time.time()
            b = http_get("http://%s:6610%s" % (host, path), timeout, 0)
            ms = int((time.time() - t0) * 1000)
            if b"#EXTM3U" in b[:200]:
                return host, ms
        except Exception:                 # noqa: BLE001
            continue
    return None


def rank_cdn(sample_ch):
    """真实测一遍池子，按耗时排序；缓存文件记录上次可用列表"""
    cp, code = sample_ch["cp"], sample_ch["code"]
    log("[5/6] CDN 池测速（%d 个主机）..." % len(CDN_POOL))
    got = []
    with concurrent.futures.ThreadPoolExecutor(max_workers=20) as ex:
        for r in ex.map(lambda h: probe_host(h, cp, code), CDN_POOL):
            if r:
                got.append(r)
    got.sort(key=lambda x: x[1])
    if not got:
        raise RuntimeError("CDN 池全部不通（检查是否在江苏移动宽带下）")
    log("      可用 %d 个，最快 %s（%dms）" % (len(got), got[0][0], got[0][1]))
    try:
        put(CDN_MARK, json.dumps({"ts": int(time.time()), "hosts": [h for h, _m in got]}, ensure_ascii=False))
    except OSError:
        pass
    return got


def cached_cdn(max_age=None):
    """读取缓存的 CDN 列表；指定 max_age 且已过期或不存在时返回空列表以触发重新测速"""
    try:
        with open(CDN_MARK, encoding="utf-8") as f:
            j = json.loads(f.read())
        if max_age is not None and (time.time() - float(j.get("ts") or 0)) > max_age:
            return []
        hs = [h for h in j.get("hosts") or [] if h in CDN_POOL]
        if hs:
            return hs
    except Exception:                     # noqa: BLE001
        pass
    return [] if max_age is not None else list(CDN_POOL)


# ---------- 5. 生成 ----------

def put(path, text):
    tmp = path + ".tmp"
    with open(tmp, "w", encoding="utf-8", newline="\n") as f:
        f.write(text)
    os.replace(tmp, path)


def build(out, cdn, chs, progs, stamp, base, home_city, multicast=False, city_counts=None,
          split_epg=False, static=False):
    os.makedirs(out, exist_ok=True)
    base = (base or "").rstrip("/")
    # --static 模式下静态服务器无内存索引，自动落盘按台 JSON 文件
    emit_split_epg = bool(split_epg or static)

    def live(c):
        return "http://%s:6610/%s/live1/%s/%s/1.m3u8" % (cdn, c["cp"], c["code"], c["code"])

    def back(c):
        # 节目级时间由客户端按节目单起止填入（秒级精确，等价于节目级回看地址）
        return ("http://%s:6610/%s/lookback/%s/%s/index.m3u8"
                "?playseek=${(b)yyyyMMddHHmmss}-${(e)yyyyMMddHHmmss}" % (cdn, c["cp"], c["code"], c["code"]))

    # ---------- fongmi.m3u ----------
    # 首行双写 url-tvg / x-tvg-url，并指向明文 epg.xml（部分客户端不认 gz 或只认 url-tvg）
    lines = ['#EXTM3U url-tvg="%s/epg.xml" x-tvg-url="%s/epg.xml"' % (base, base),
             '# 江苏移动 IPTV｜FongMi / DIYP / TVBox 通用｜%s｜%d 台｜回看 7 天｜节目单 %d 天'
             % (stamp, len(chs), EPG_SPAN)]
    for c in chs:
        logo = "%s/logo/%s" % (base, c["logo_file"]) if c.get("logo_file") and base else ""
        catch = (' catchup="default" catchup-days="7" catchup-source="%s"' % back(c)) if c["back"] else ""
        lines.append('#EXTINF:-1 tvg-id="%s" tvg-name="%s" tvg-chno="%d" tvg-logo="%s" group-title="%s"%s,%s'
                     % (c["uuid"], c["name"], c["no"], logo, c["group"], catch, c["name"]))
        lines.append(live(c))
        if multicast and c.get("mcast"):
            lines.append('#EXTINF:-1 tvg-id="%s-m" tvg-name="%s" tvg-chno="%d" tvg-logo="%s" group-title="%s·组播",%s（组播）'
                         % (c["uuid"], c["name"], c["no"], logo, c["group"], c["name"]))
            lines.append(c["mcast"])
    put(os.path.join(out, "fongmi.m3u"), "\n".join(lines) + "\n")

    # ---------- diyp.txt ----------
    # 动态服务模式：支持回看的台写成 /gitv_live/<频道id>.m3u8，由 Python 服务端 302 换算 playseek；
    # 静态托管模式（--static）：uhttpd/Nginx 无动态中转，所有台直连 CDN live1，保证播放可用。
    def durl(c):
        if static or not base or not c["back"]:
            return live(c)
        return "%s/gitv_live/%s.m3u8" % (base, c["code"])

    if static:
        d = ["# 江苏移动 IPTV｜DIYP 影音 TXT 源（静态托管模式）｜更新 %s｜%d 台" % (stamp, len(chs)),
             "# 静态模式：所有频道直连 CDN（无动态中转路由），节目单静态文件为 %s/epg.xml" % base,
             "# 如需 DIYP 回看与动态 EPG，请使用 Python 服务模式（去掉 --static）",
             "# 分组：本地·<城市> 即各市本地台；苏州（320500）平台侧不下发本地台，故无「本地·苏州」",
             "# 若左侧少了某个分组（如超高清/央视），在 DIYP 显示设置里把该分组勾回来即可",
             "# 如要把自己所在市的组排在最前：python3 updater_static.py --city 320600（默认南通）"]
    else:
        d = ["# 江苏移动 IPTV｜DIYP 影音 TXT 源｜更新 %s｜%d 台" % (stamp, len(chs)),
             "# DIYP 节目单：设置 → EPG 接口只填 %s/diyp.php（不要带任何参数，DIYP 会自己补 ch/date）" % base,
             "# 回看：支持回看的台走 %s/gitv_live/ 中转识别，直播照常，点已播节目即可回看" % base,
             "# 分组：本地·<城市> 即各市本地台；苏州（320500）平台侧不下发本地台，故无「本地·苏州」",
             "# 若左侧少了某个分组（如超高清/央视），那不是源缺台，是 DIYP 自身把它们隐藏了：",
             "#   显示设置里把该分组勾回来即可（对应 XLIVE.xml 里的 HIDE_<分组名> = true）",
             "# 如要把自己所在市的组排在最前：python3 updater_static.py --city 320600（默认南通）"]
    for g in dict.fromkeys([c["group"] for c in chs]):
        d.append("%s,#genre#" % g)
        for c in chs:
            if c["group"] == g:
                d.append("%s,%s" % (c["name"], durl(c)))
    put(os.path.join(out, "diyp.txt"), "\n".join(d) + "\n")

    # ---------- 节目单 ----------
    day0 = datetime.now(TZ8).replace(hour=0, minute=0, second=0, microsecond=0)
    keep_days = [(day0 - timedelta(days=i)).strftime("%Y-%m-%d") for i in range(EPG_SPAN - 2, -2, -1)]
    keep_set = set(keep_days)
    lo = int((day0 - timedelta(days=EPG_SPAN - 2)).timestamp())
    hi = int((day0 + timedelta(days=2)).timestamp())

    by_uuid = {c["uuid"]: c for c in chs}
    bucket, kept = {}, 0
    for p in progs:
        if p["uuid"] not in by_uuid or p["end"] <= lo or p["start"] >= hi:
            continue
        ds = datetime.fromtimestamp(p["start"], TZ8).strftime("%Y-%m-%d")
        if ds not in keep_set:
            continue
        bucket.setdefault(ds, {}).setdefault(p["uuid"], []).append(p)
        kept += 1

    jdir = os.path.join(out, "epg")
    shutil.rmtree(jdir, ignore_errors=True)
    day_dir = os.path.join(jdir, "day")
    os.makedirs(day_dir, exist_ok=True)
    files = 0
    for ds, bych in bucket.items():
        agg = {}
        for uid, items in bych.items():
            data = data_of(items, cdn, by_uuid.get(uid))
            agg[uid] = data
            if emit_split_epg:
                d1 = os.path.join(jdir, uid)
                os.makedirs(d1, exist_ok=True)
                put(os.path.join(d1, ds + ".json"),
                    json.dumps({"date": ds, "epg_data": data}, ensure_ascii=False, separators=(",", ":")))
                files += 1
        put(os.path.join(day_dir, ds + ".json"),
            json.dumps({"date": ds, "channels": agg}, ensure_ascii=False, separators=(",", ":")))
    if emit_split_epg:
        log("[节目单] %d 条 / %d 台 / %d 天 → epg/day %d 个 + 拆分 %d 个"
            % (kept, len(chs), len(bucket), len(bucket), files))
    else:
        log("[节目单] %d 条 / %d 台 / %d 天 → epg/day %d 个（内存索引服务按台接口）"
            % (kept, len(chs), len(bucket), len(bucket)))

    # ---------- epg.xml ----------
    xml = ['<?xml version="1.0" encoding="utf-8"?>',
           '<!DOCTYPE tv SYSTEM "xmltv.dtd">',
           '<tv generator-info-name="jsydtv-v7" generator-info-url="%s">' % base]
    for c in chs:
        xml.append('<channel id="%s"><display-name lang="zh">%s</display-name></channel>'
                   % (escape(c["uuid"]), escape(c["name"])))
    xml_items = []
    for bych in bucket.values():
        for items in bych.values():
            xml_items.extend(items)
    xml_items.sort(key=lambda x: (x["uuid"], x["start"]))
    for p in xml_items:
        s0 = datetime.fromtimestamp(p["start"], TZ8)
        e0 = datetime.fromtimestamp(p["end"], TZ8)
        xml.append('<programme start="%s +0800" stop="%s +0800" channel="%s"><title lang="zh">%s</title></programme>'
                   % (s0.strftime("%Y%m%d%H%M%S"), e0.strftime("%Y%m%d%H%M%S"), escape(p["uuid"]), escape(p["title"])))
    n = len(xml_items)
    xml.append("</tv>")
    xt = "\n".join(xml)
    put(os.path.join(out, "epg.xml"), xt)
    tmp = os.path.join(out, "epg.xml.gz.tmp")
    with gzip.open(tmp, "wb", compresslevel=6) as f:
        f.write(xt.encode("utf-8"))
    os.replace(tmp, os.path.join(out, "epg.xml.gz"))
    log("[节目单] epg.xml %d 条 / %.1fMB（gz %.1fMB）"
        % (n, len(xt) / 1048576.0, os.path.getsize(os.path.join(out, "epg.xml.gz")) / 1048576.0))

    # ---------- fongmi.json ----------
    fongmi_epg = (base + "/epg.xml") if static else (base + "/epg.php?ch={name}&date={date}&fmt=fongmi")
    cfg = {
        "notice": "江苏移动 IPTV｜%d 台｜%d 组｜回看 7 天｜节目单 %d 天%s"
                  % (len(chs), len(dict.fromkeys(c["group"] for c in chs)), EPG_SPAN,
                     "｜静态托管" if static else ""),
        "sites": [],
        "lives": [{"group": "江苏移动IPTV", "name": "江苏移动", "type": 0,
                   "url": base + "/fongmi.m3u", "playerType": 1,
                   "ua": UA["User-Agent"],
                   "epg": fongmi_epg}],
        "epg": [fongmi_epg],
    }
    put(os.path.join(out, "fongmi.json"), json.dumps(cfg, ensure_ascii=False, indent=2))

    # ---------- tvbox.json ----------
    tvbox_epg = (base + "/epg.xml") if static else (base + "/epg.php?ch={name}&date={date}")
    tb = {"sites": [], "lives": [{"name": "江苏移动IPTV", "type": 0, "url": base + "/fongmi.m3u",
                                  "playerType": 1, "ua": UA["User-Agent"],
                                  "epg": tvbox_epg}],
          "epg": [tvbox_epg]}
    put(os.path.join(out, "tvbox.json"), json.dumps(tb, ensure_ascii=False, indent=2))

    # ---------- .meta.json ----------
    urls = {"fongmi": base + "/fongmi.json", "m3u": base + "/fongmi.m3u",
            "epg_xml": base + "/epg.xml", "epg_xml_gz": base + "/epg.xml.gz",
            "epg_json": base + "/epg/{id}/{date}.json", "epg_day": base + "/epg/day/{date}.json",
            "diyp": base + "/diyp.txt", "tvbox": base + "/tvbox.json"}
    if not static:
        urls["epg_php"] = base + "/epg.php?ch={name}&date={date}"
        urls["diyp_php"] = base + "/diyp.php"
    meta = {
        "edition": "v7-static", "mode": "static" if static else "server",
        "updated": stamp, "cdn": "http://%s:6610" % cdn,
        "channels": len(chs),
        "groups": len(set(c["group"] for c in chs)),
        "with_catchup": sum(1 for c in chs if c["back"]),
        "with_logo": sum(1 for c in chs if c.get("logo_file")),
        "epg_days": EPG_SPAN, "epg_programs": kept,
        "epg_span": "%s ~ %s" % (keep_days[0], keep_days[-1]),
        "epg_files": files if emit_split_epg else len(bucket),
        "city_counts": city_counts,
        "urls": urls,
    }
    put(os.path.join(out, ".meta.json"), json.dumps(meta, ensure_ascii=False, indent=2))
    return kept


def data_of(items, cdn, ch):
    """一台一天的节目；ch 有回看就带上可直接播的 program-level url"""
    out = []
    for p in sorted(items, key=lambda x: x["start"]):
        row = {"start": datetime.fromtimestamp(p["start"], TZ8).strftime("%H:%M"),
               "end": datetime.fromtimestamp(p["end"], TZ8).strftime("%H:%M"),
               "title": p["title"]}
        if p.get("cat"):
            row["cat"] = p["cat"]
        if ch and ch.get("back"):
            s0 = datetime.fromtimestamp(p["start"], TZ8).strftime("%Y%m%d%H%M%S")
            e0 = datetime.fromtimestamp(p["end"], TZ8).strftime("%Y%m%d%H%M%S")
            row["url"] = ("http://%s:6610/%s/lookback/%s/%s/index.m3u8?playseek=%s-%s"
                          % (cdn, ch["cp"], ch["code"], ch["code"], s0, e0))
        out.append(row)
    return out


# ---------- 6. 自检 ----------

def probe(url, timeout=8):
    try:
        b = http_get(url, timeout, 0)
        return b"#EXTM3U" in b[:200]
    except Exception:                     # noqa: BLE001
        return False


def validate(out, chs, cdn, logo_dir=LOGO_DIR, static=False):
    rnd = random.Random(7)
    sample, seen = [], {}
    for c in chs:
        g = c["group"]
        if seen.get(g, 0) < 1:
            seen[g] = 1
            sample.append(c)
    sample += rnd.sample(chs, min(10, len(chs)))
    sample = sample[:24]

    def one(c):
        return probe("http://%s:6610/%s/live1/%s/%s/1.m3u8" % (cdn, c["cp"], c["code"], c["code"]))
    with concurrent.futures.ThreadPoolExecutor(max_workers=12) as ex:
        live_ok = sum(1 for r in ex.map(one, sample) if r)

    # 台号连续
    nos = sorted(c["no"] for c in chs)
    no_ok = nos == list(range(1, len(chs) + 1))

    # 台标文件
    logos = [c for c in chs if c.get("logo_file")]
    logo_probe = rnd.sample(logos, min(10, len(logos))) if logos else []
    logo_ok = 0
    for c in logo_probe:
        try:
            logo_ok += 1 if os.path.getsize(os.path.join(logo_dir, c["logo_file"])) > 300 else 0
        except OSError:
            pass

    # 节目单（校验按天聚合 JSON；--static 时同时抽检按台 JSON）
    day = datetime.now(TZ8).strftime("%Y-%m-%d")
    epg_ok = 0
    day_ch = {}
    try:
        with open(os.path.join(out, "epg", "day", day + ".json"), encoding="utf-8") as f:
            j = json.loads(f.read())
        if j.get("date") == day and isinstance(j.get("channels"), dict):
            day_ch = j["channels"]
    except Exception:                     # noqa: BLE001
        day_ch = {}
    for c in (rnd.sample(chs, min(4, len(chs))) if chs else []):
        if static:
            p = os.path.join(out, "epg", c["uuid"], day + ".json")
            try:
                with open(p, encoding="utf-8") as f:
                    j1 = json.loads(f.read())
                if j1.get("date") == day and j1.get("epg_data") and day_ch.get(c["uuid"]):
                    epg_ok += 1
            except Exception:             # noqa: BLE001
                pass
        elif day_ch.get(c["uuid"]):
            epg_ok += 1

    xml_ok = 0
    try:
        with gzip.open(os.path.join(out, "epg.xml.gz"), "rb") as f:
            xml_ok = 1 if b"<programme" in f.read() else 0
    except Exception:                     # noqa: BLE001
        xml_ok = 0

    # 回看（有回看的台抽 3 个，昨天 20:00-21:00；不阻断发布，失败只记 warning）
    y = (datetime.now(TZ8) - timedelta(days=1)).strftime("%Y%m%d")
    cands = [c for c in chs if c["back"]]
    pick = rnd.sample(cands, min(3, len(cands))) if cands else []
    back_ok = 0
    for c in pick:
        u = ("http://%s:6610/%s/lookback/%s/%s/index.m3u8?playseek=%s200000-%s210000"
             % (cdn, c["cp"], c["code"], c["code"], y, y))
        if probe(u, 12):
            back_ok += 1

    # 隐私 + --static 动态路由残留扫描
    leaks = []
    dyn_leaks = []
    static_check_files = {"fongmi.m3u", "fongmi.json", "tvbox.json", "diyp.txt", ".meta.json"}
    for root, _d, fs in os.walk(out):
        for fn in fs:
            if not fn.lower().endswith((".m3u", ".json", ".xml", ".txt")):
                continue
            p = os.path.join(root, fn)
            try:
                with open(p, encoding="utf-8", errors="ignore") as f:
                    t = f.read()
            except OSError:
                continue
            for pat, nm in PRIVACY:
                if re.search(pat, t):
                    leaks.append("%s:%s" % (fn, nm))
                    break
            if static and fn in static_check_files and DYNAMIC_ROUTE_RE.search(t):
                dyn_leaks.append(fn)

    diyp_rows = 0
    try:
        with open(os.path.join(out, "diyp.txt"), encoding="utf-8") as f:
            for ln in f:
                if ln.strip() and "#genre#" not in ln and "," in ln:
                    diyp_rows += 1
    except OSError:
        pass

    detail = {"live": "%d/%d" % (live_ok, len(sample)), "no": "连续" if no_ok else "断号",
              "logo": "%d/%d" % (logo_ok, min(10, len(logos))), "epg": "%d/4" % epg_ok,
              "xml": "%d/1" % xml_ok, "back": "%d/%d" % (back_ok, len(pick)),
              "diyp": diyp_rows, "privacy": "clean" if not leaks else ";".join(leaks[:4])}
    if static:
        detail["static"] = "clean" if not dyn_leaks else "dyn:%s" % ",".join(dyn_leaks)
    ok = (live_ok >= max(3, int(len(sample) * 0.75)) and no_ok and xml_ok >= 1
          and epg_ok >= 1 and diyp_rows >= 100 and not leaks and not dyn_leaks)
    extra_log = ("｜静态 %s" % detail["static"]) if static else ""
    log("[自检] 直播 %s｜台号 %s｜台标 %s｜节目单JSON %s｜XMLTV %s｜回看 %s｜DIYP %d 条｜隐私 %s%s"
        % (detail["live"], detail["no"], detail["logo"], detail["epg"], detail["xml"],
           detail["back"], diyp_rows, detail["privacy"], extra_log))
    return ok, detail


# ---------- 7. 发布 ----------

def publish(build_dir, out):
    for fn in os.listdir(build_dir):
        src = os.path.join(build_dir, fn)
        dst = os.path.join(out, fn)
        if fn == "epg" and os.path.isdir(src):
            os.makedirs(dst, exist_ok=True)
            # 1. 逐文件原子替换 epg/day/*.json（避免 rmtree 窗口期和 Windows 文件占用冲突）
            src_day = os.path.join(src, "day")
            dst_day = os.path.join(dst, "day")
            if os.path.isdir(src_day):
                os.makedirs(dst_day, exist_ok=True)
                new_days = set()
                for dfn in os.listdir(src_day):
                    if dfn.endswith(".json"):
                        new_days.add(dfn)
                        os.replace(os.path.join(src_day, dfn), os.path.join(dst_day, dfn))
                for dfn in os.listdir(dst_day):
                    if dfn not in new_days:
                        try:
                            os.remove(os.path.join(dst_day, dfn))
                        except OSError:
                            pass
            # 2. 若开启 --split-epg / --static，同步按台子目录；否则清理历史遗留按台子目录
            new_dirs = {"day"}
            for sub in os.listdir(src):
                if sub == "day":
                    continue
                s_sub = os.path.join(src, sub)
                d_sub = os.path.join(dst, sub)
                if os.path.isdir(s_sub):
                    new_dirs.add(sub)
                    os.makedirs(d_sub, exist_ok=True)
                    sub_files = set()
                    for sfn in os.listdir(s_sub):
                        sub_files.add(sfn)
                        os.replace(os.path.join(s_sub, sfn), os.path.join(d_sub, sfn))
                    for sfn in os.listdir(d_sub):
                        if sfn not in sub_files:
                            try:
                                os.remove(os.path.join(d_sub, sfn))
                            except OSError:
                                pass
            for sub in os.listdir(dst):
                if sub not in new_dirs:
                    shutil.rmtree(os.path.join(dst, sub), ignore_errors=True)
        elif os.path.isdir(src):
            old = dst + ".old"
            shutil.rmtree(old, ignore_errors=True)
            if os.path.exists(dst):
                try:
                    os.replace(dst, old)
                except OSError:
                    shutil.rmtree(dst, ignore_errors=True)
            shutil.move(src, dst)
            shutil.rmtree(old, ignore_errors=True)
        else:
            os.replace(src, dst)
    shutil.rmtree(build_dir, ignore_errors=True)
    keep = {"fongmi.m3u", "fongmi.json", "tvbox.json", "diyp.txt", "epg.xml", "epg.xml.gz", ".meta.json"}
    for fn in os.listdir(out):
        p = os.path.join(out, fn)
        if os.path.isfile(p) and fn not in keep:
            try:
                os.remove(p)
            except OSError:
                pass


def filter_extra_channels(chs, cdn):
    """实测 --extra 轮播频道，仅保留当前 CDN 可播的频道并重排连续台号"""
    extras = [c for c in chs if c.get("is_extra")]
    if not extras:
        return chs

    def ok_one(c):
        return probe("http://%s:6610/%s/live1/%s/%s/1.m3u8" % (cdn, c["cp"], c["code"], c["code"]), 5)

    with concurrent.futures.ThreadPoolExecutor(max_workers=12) as ex:
        results = list(ex.map(ok_one, extras))
    good_extra = {c["uuid"] for c, ok in zip(extras, results) if ok}
    out = []
    for c in chs:
        if c.get("is_extra") and c["uuid"] not in good_extra:
            continue
        out.append(dict(c))
    for i, c in enumerate(out, 1):
        c["no"] = i
    dropped = len(extras) - len(good_extra)
    if dropped:
        log("      --extra 实测剔除不可播轮播台 %d 个（保留 %d/%d）" % (dropped, len(good_extra), len(extras)))
    return out


def run_once(out, home_city=HOME_CITY, base="", extra=False, multicast=False, split_epg=False, static=False):
    chs, city_counts = collect(home_city, extra)
    if not chs:
        raise RuntimeError("一个频道都没拿到，保留上一版")
    # --static 模式下将台标直接落盘到 <out>/logo/，确保 uhttpd / Nginx 可直接托管 <base>/logo/*
    logo_dir = os.path.join(out, "logo") if static else LOGO_DIR
    localize(chs, logo_dir=logo_dir)
    progs, fail = programs(chs)
    if not progs:
        raise RuntimeError("节目单一条都没拿到，保留上一版")

    # CDN 缓存不存在或超 24 小时时自动测速选最优节点
    hosts = cached_cdn(CDN_TTL)
    if not hosts:
        samples = [c for c in chs if not c.get("is_extra")][:2] or chs[:1]
        for s in samples:
            try:
                hosts = [h for h, _m in rank_cdn(s)]
                break
            except Exception as e:        # noqa: BLE001
                log("      CDN 测速失败(%s)，尝试回退列表" % e)
        if not hosts:
            hosts = cached_cdn()

    build_dir = os.path.join(out, ".build")
    shutil.rmtree(build_dir, ignore_errors=True)
    stamp = datetime.now(TZ8).strftime("%Y-%m-%d %H:%M:%S")

    for h in hosts:
        log("[6/6] 用 CDN %s 生成并自检（%s）..." % (h, "静态模式" if static else "服务模式"))
        cur_chs = filter_extra_channels(chs, h) if extra else chs
        kept = build(build_dir, h, cur_chs, progs, stamp, base, home_city, multicast, city_counts,
                     split_epg=split_epg, static=static)
        ok, detail = validate(build_dir, cur_chs, h, logo_dir=logo_dir, static=static)
        if ok:
            meta_p = os.path.join(build_dir, ".meta.json")
            with open(meta_p, encoding="utf-8") as f:
                meta = json.loads(f.read())
            meta["check"] = detail
            meta["status"] = "ok"
            meta["city_counts"] = city_counts
            meta["epg_failed_channels"] = fail
            put(meta_p, json.dumps(meta, ensure_ascii=False, indent=2))
            publish(build_dir, out)
            log("[完成] 发布 %s｜%d 台｜%d 条节目｜CDN %s" % (out, len(cur_chs), kept, h))
            return True, len(cur_chs), kept
        log("      CDN %s 未过自检，换下一个" % h)
        shutil.rmtree(build_dir, ignore_errors=True)
    raise RuntimeError("所有缓存 CDN 都未过自检，保留上一版")


# ---------- 8. 服务 ----------

ALLOW = {"fongmi.m3u", "fongmi.json", "tvbox.json", "diyp.txt", "epg.xml", "epg.xml.gz", ".meta.json"}
TYPES = {".m3u8": "application/vnd.apple.mpegurl; charset=utf-8",
         ".m3u": "audio/x-mpegurl; charset=utf-8",
         ".json": "application/json; charset=utf-8",
         ".xml": "application/xml; charset=utf-8",
         ".gz": "application/gzip",
         ".png": "image/png", ".jpg": "image/jpeg", ".webp": "image/webp", ".gif": "image/gif"}
_STATE_LOCK = threading.RLock()
NAME2ID = {}
LIVE_MAP = {}
EPG_CACHE = {}               # date -> {uuid -> [program, ...]}


def load_name2id(out):
    global NAME2ID
    new_map = {}
    p = os.path.join(out, "fongmi.m3u")
    if os.path.isfile(p):
        with open(p, encoding="utf-8", errors="ignore") as f:
            for ln in f:
                if not ln.startswith("#EXTINF"):
                    continue
                m = re.search(r'tvg-id="([^"]*)"', ln)
                nm = ln.rstrip("\n").rsplit(",", 1)[-1].strip()
                if m and nm and nm not in new_map:
                    new_map[nm] = m.group(1)
    with _STATE_LOCK:
        NAME2ID = new_map
    return len(new_map)


def load_live_map(out):
    """从 fongmi.m3u 里恢复 code -> (cdn, cp, code)，供 /live/、/lookback/ 中转使用"""
    global LIVE_MAP
    new_map = {}
    p = os.path.join(out, "fongmi.m3u")
    if os.path.isfile(p):
        with open(p, encoding="utf-8", errors="ignore") as f:
            for ln in f:
                m = re.search(r"http://([^/\s]+)/([A-Za-z0-9_-]+)/(?:[^/]+/)?(?:live|live1)/([^/]+)/", ln)
                if not m:
                    continue
                host, cp, code = m.group(1), m.group(2), m.group(3)
                if code not in new_map:
                    new_map[code] = (host, cp, code)
    with _STATE_LOCK:
        LIVE_MAP = new_map
    return len(new_map)


def load_epg_cache(out):
    """从 epg/day/*.json 加载 8 天聚合节目单到内存，避免按台查询频繁读盘"""
    global EPG_CACHE
    new_cache = {}
    day_dir = os.path.join(out, "epg", "day")
    if os.path.isdir(day_dir):
        for fn in os.listdir(day_dir):
            if not re.match(r"^[0-9]{4}-[0-9]{2}-[0-9]{2}\.json$", fn):
                continue
            p = os.path.join(day_dir, fn)
            try:
                with open(p, encoding="utf-8") as f:
                    j = json.loads(f.read())
                chs = j.get("channels")
                if isinstance(chs, dict):
                    new_cache[fn[:-5]] = chs
            except Exception:             # noqa: BLE001
                continue
    with _STATE_LOCK:
        EPG_CACHE = new_cache
    return len(new_cache)


def reload_state(out):
    load_name2id(out)
    load_live_map(out)
    load_epg_cache(out)


def _parse_ts(val):
    """兼容 10 位秒级、13 位毫秒级时间戳以及 14 位 YYYYMMDDHHMMSS 格式"""
    s = str(val or "").strip()
    if not s.isdigit():
        return 0
    if len(s) == 14 and s.startswith(("19", "20")):
        try:
            return int(datetime.strptime(s, "%Y%m%d%H%M%S").replace(tzinfo=TZ8).timestamp())
        except ValueError:
            return 0
    v = int(s)
    if v >= 10 ** 12:
        v //= 1000
    return v


class Handler(http.server.SimpleHTTPRequestHandler):
    def copyfile(self, source, outputfile):
        # 播放器切台会主动掐断连接，这不是错误，别往日志里刷栈
        try:
            super().copyfile(source, outputfile)
        except (ConnectionResetError, BrokenPipeError):
            pass

    def guess_type(self, path):
        ext = os.path.splitext(str(path))[1].lower()
        return TYPES.get(ext) or super().guess_type(path)

    def _send(self, body, ctype, cache="no-store, max-age=0", extra_headers=None):
        if isinstance(body, (dict, list)):
            body = json.dumps(body, ensure_ascii=False, separators=(",", ":")).encode("utf-8")
        self.send_response(200)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(body)))
        self.send_header("Cache-Control", cache)
        self.send_header("Access-Control-Allow-Origin", "*")
        if extra_headers:
            for k, v in extra_headers.items():
                self.send_header(k, v)
        self.end_headers()
        self.wfile.write(body)

    def _can_gzip_epg_xml(self):
        ae = (self.headers.get("Accept-Encoding") or "").lower()
        return "gzip" in ae and os.path.isfile(os.path.join(self.directory, "epg.xml.gz"))

    def _resolve_logo(self, fn):
        for d in (os.path.join(self.directory, "logo"), LOGO_DIR):
            p = os.path.join(d, fn)
            if os.path.isfile(p):
                return p
        return ""

    def catchup(self, name):
        """DIYP 的回看改写已逆向确认：
        判定支持回看的条件是地址含 /gitv_live/ 等特征，随后按 /gitv_live/ 分支生成
        <地址>starttime=<起>&endtime=<止>&srchost=www.suma.com&isSuma=1
        所以这里把 starttime/endtime 换算成江苏移动的 playseek，再 302 到真正的回看地址。
        其余壳（FongMi 自己拼好的 playseek、旧版 /live//lookback/ 形态）继续兜住。"""
        raw = self.path
        qs = raw.split("?", 1)[1] if "?" in raw else ""
        q = urllib.parse.parse_qs(qs)
        seek = (q.get("playseek") or [""])[0].strip()

        st = et = 0
        m = re.search(r"starttime=([0-9]{9,16})", raw, re.I)
        if m:
            st = _parse_ts(m.group(1))
        m = re.search(r"endtime=([0-9]{9,16})", raw, re.I)
        if m:
            et = _parse_ts(m.group(1))
        if not seek and st:
            # CDN 切片按 10 秒网格对齐（片边界落在 :04/:14/:54 这类整点后 4 秒），
            # 直接给节目起点会让它从「上一片的片头」开始播 —— 最多多播 9.99 秒上一条的尾巴，
            # 用户感知就是「点了节目还要等 10 秒才开始」。把起点推到下一个片边界才是从本节目开头播。
            off = (4 - st % 10) % 10
            if off:
                st += off
                et = et + off if et else 0
            if not et or et <= st:
                et = st + 3600
            seek = "%s-%s" % (datetime.fromtimestamp(st, TZ8).strftime("%Y%m%d%H%M%S"),
                              datetime.fromtimestamp(et, TZ8).strftime("%Y%m%d%H%M%S"))
            log("[DIYP] starttime=%d endtime=%d -> playseek=%s" % (st, et, seek))
        elif not seek and ("time=" in raw or "playseek" in raw):
            log("[DIYP] 未识别的时移参数：%s" % raw[:160])

        live_map = LIVE_MAP
        code = ""
        m = re.search(r"/gitv_live/([^/?#]+?)\.m3u8", raw)
        if m and m.group(1) in live_map:
            code = m.group(1)
        if not code:
            for s in reversed([urllib.parse.unquote(x) for x in name.split("/")]):
                t = re.split(r"\.(?:m3u8|m3u|ts|json)", s)[0]
                t = re.sub(r"(?:starttime|endtime)=.*$", "", t, flags=re.I)
                if t and t in live_map:
                    code = t
                    break
        if not code:
            return self.send_error(404, "Not Found")
        cdn, cp, _ = live_map[code]
        if seek:
            target = ("http://%s/%s/lookback/%s/%s/index.m3u8?playseek=%s"
                      % (cdn, cp, code, code, seek))
        else:
            target = "http://%s/%s/live1/%s/%s/1.m3u8" % (cdn, cp, code, code)
        target = follow_once(target,
                             cache_key=(code + "|live") if not seek else (code + "|back|" + seek),
                             ttl=120 if not seek else 60)
        log("[中转] %s -> %s" % (name[:80], _redact_url(target)))
        self.send_response(302)
        self.send_header("Location", target)
        self.send_header("Content-Length", "0")
        self.send_header("Cache-Control", "no-store, max-age=0")
        self.end_headers()

    def do_GET(self):
        name = urllib.parse.unquote(self.path.split("?")[0]).lstrip("/")
        if name.startswith("logo/"):
            return self.logo(name[5:])
        if name.startswith("epg/day/"):
            return self.epg_day(name[8:])
        if name.startswith("epg/"):
            return self.epg_one(name[4:])
        if name in ("diyp.php", "diyp/epg", "epg.php", "diyp/epg.php"):
            return self.epg_php()
        if (name.startswith(("gitv_live/", "live/", "lookback/"))
                or "/gitv_live/" in self.path or "playseek=" in self.path) and not name.startswith("epg/"):
            return self.catchup(name)
        if name == "status":
            p = os.path.join(self.directory, ".meta.json")
            if not os.path.isfile(p):
                return self.send_error(404)
            with open(p, "rb") as f:
                return self._send(f.read(), "application/json; charset=utf-8")
        if name == "epg.xml" and self._can_gzip_epg_xml():
            p = os.path.join(self.directory, "epg.xml.gz")
            with open(p, "rb") as f:
                return self._send(f.read(), "application/xml; charset=utf-8",
                                  extra_headers={"Content-Encoding": "gzip", "Vary": "Accept-Encoding"})
        if name not in ALLOW:
            return self.send_error(404, "Not Found")
        return super().do_GET()

    def logo(self, fn):
        if not re.match(r"^[0-9a-f]{12}\.(png|jpg|jpeg|gif|webp)$", fn):
            return self.send_error(404)
        p = self._resolve_logo(fn)
        if not p:
            return self.send_error(404)
        with open(p, "rb") as f:
            self._send(f.read(), LOGO_EXT.get(os.path.splitext(fn)[1].lower(), "image/png"),
                       "public, max-age=604800")

    def _lookup_epg(self, uid, day):
        epg_cache = EPG_CACHE
        if day in epg_cache:
            return epg_cache[day].get(uid) or []
        p = os.path.join(self.directory, "epg", uid, day + ".json")
        if os.path.isfile(p):
            try:
                with open(p, encoding="utf-8") as f:
                    return json.loads(f.read()).get("epg_data") or []
            except Exception:             # noqa: BLE001
                return []
        return []

    def epg_one(self, rel):
        if not re.match(r"^[A-Za-z0-9._-]+/[0-9]{4}-[0-9]{2}-[0-9]{2}\.json$", rel):
            return self.send_error(404)
        uid, fn = rel.rsplit("/", 1)
        day = fn[:-5]
        return self._send({"date": day, "epg_data": self._lookup_epg(uid, day)},
                          "application/json; charset=utf-8")

    def epg_day(self, rel):
        if not re.match(r"^[0-9]{4}-[0-9]{2}-[0-9]{2}\.json$", rel):
            return self.send_error(404)
        day = rel[:-5]
        epg_cache = EPG_CACHE
        if day in epg_cache:
            return self._send({"date": day, "channels": epg_cache[day]},
                              "application/json; charset=utf-8")
        p = os.path.join(self.directory, "epg", "day", rel)
        if os.path.isfile(p):
            with open(p, "rb") as f:
                return self._send(f.read(), "application/json; charset=utf-8")
        return self._send({"date": day, "channels": {}}, "application/json; charset=utf-8")

    def epg_php(self, array=False):
        raw = urllib.parse.urlparse(self.path).query
        q = urllib.parse.parse_qs(raw)

        # DIYP 会把整个模板再拼一遍（?ch={name}&date={date}?ch=真实名&date=真实日），
        # 第二个 ? 后的参数会粘在上一个参数值里，所以既查 parse_qs，也扫原始串，取最后一个有效值
        def pick(k):
            cand = []
            for v in (q.get(k) or []) + re.findall(r"[?&]" + k + r"=([^&]*)", raw):
                v = urllib.parse.unquote(v or "").strip()
                if v and not v.startswith("{"):
                    cand.append(v)
            return cand[-1] if cand else ""

        ch = pick("ch")[:80]
        day = pick("date")
        fmt = pick("fmt").lower()
        if not re.match(r"^[0-9]{4}-[0-9]{2}-[0-9]{2}$", day):
            day = datetime.now(TZ8).strftime("%Y-%m-%d")
        uid = NAME2ID.get(ch) or ch
        data = self._lookup_epg(uid, day)
        # 实测：TVBox 与 DIYP 都吃对象 {"key","date","epg_data"}，只有显式 fmt=array 才给纯数组
        if array or fmt in ("array", "list"):
            return self._send([{"start": r.get("start", ""), "end": r.get("end", ""),
                                "title": r.get("title", "")} for r in data],
                              "application/json; charset=utf-8")
        return self._send({"key": uid, "date": day, "epg_data": data},
                          "application/json; charset=utf-8")

    def do_HEAD(self):
        name = urllib.parse.unquote(self.path.split("?")[0]).lstrip("/")
        if name.startswith("logo/"):
            fn = name[5:]
            p = self._resolve_logo(fn)
            if not (re.match(r"^[0-9a-f]{12}\.(png|jpg|jpeg|gif|webp)$", fn) and p):
                return self.send_error(404)
            self.send_response(200)
            self.send_header("Content-Type", LOGO_EXT.get(os.path.splitext(fn)[1].lower(), "image/png"))
            self.send_header("Content-Length", str(os.path.getsize(p)))
            self.end_headers()
            return
        if name == "epg.xml" and self._can_gzip_epg_xml():
            p = os.path.join(self.directory, "epg.xml.gz")
            self.send_response(200)
            self.send_header("Content-Type", "application/xml; charset=utf-8")
            self.send_header("Content-Encoding", "gzip")
            self.send_header("Vary", "Accept-Encoding")
            self.send_header("Content-Length", str(os.path.getsize(p)))
            self.end_headers()
            return
        if name not in ALLOW:
            return self.send_error(404)
        return super().do_HEAD()

    def list_directory(self, path):
        self.send_error(404)
        return None

    def log_message(self, *a):
        pass


class Server(http.server.ThreadingHTTPServer):
    daemon_threads = True
    allow_reuse_address = True


def lan_ip():
    for target in ("223.110.247.216", "8.8.8.8"):
        try:
            s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
            s.connect((target, 6610 if target.startswith("223") else 53))
            ip = s.getsockname()[0]
            s.close()
            if not ip.startswith("127."):
                return ip
        except Exception:                 # noqa: BLE001
            continue
    return "127.0.0.1"


def serve(out, port, base, static=False):
    os.makedirs(out, exist_ok=True)
    reload_state(out)
    try:
        srv = Server(("0.0.0.0", port), lambda *a, **kw: Handler(*a, directory=out, **kw))
    except OSError as e:
        log("!! 端口 %d 绑定失败：%s" % (port, e))
        print("     —— 端口被别的程序占用，或需要 root（80 以下）。"
              "换端口：PORT=8888 sh autostart.sh install", flush=True)
        sys.exit(3)
    print("")
    print("   FongMi TV 配置地址     %s/fongmi.json" % base)
    print("   只填直播地址           %s/fongmi.m3u" % base)
    print("   节目单（XMLTV 8 天）   %s/epg.xml" % base)
    print("   节目单（按天 JSON）    %s/epg/<频道id>/<日期>.json" % base)
    print("   TVBox / 影视仓         %s/tvbox.json" % base)
    print("   DIYP 影音              %s/diyp.txt" % base)
    if not static:
        print("   DIYP 节目单            %s/diyp.php" % base)
        print("   DIYP 回看中转          %s/gitv_live/<频道id>.m3u8" % base)
    print("   状态                   %s/status" % base)
    print("")
    srv.serve_forever()


def scheduler(out, base, home_city, extra, multicast, split_epg=False, static=False):
    def next_run_after(t):
        cand = t.replace(hour=RUN_AT[0], minute=RUN_AT[1], second=0, microsecond=0)
        if cand <= t:
            cand += timedelta(days=1)
        return cand

    next_t = next_run_after(datetime.now(TZ8))
    log("[定时] 每天 %02d:%02d 更新，休眠错过自动补跑（下次 %s）"
        % (RUN_AT[0], RUN_AT[1], next_t.strftime("%m-%d %H:%M")))

    while True:
        now = datetime.now(TZ8)
        if now >= next_t:
            tag = "定时补跑" if (now - next_t) > timedelta(minutes=15) else "定时更新"
            log("=== %s ===" % tag)
            try:
                run_once(out, home_city, base, extra, multicast, split_epg=split_epg, static=static)
                reload_state(out)
            except Exception as e:        # noqa: BLE001
                log("!! 更新失败：%s（旧版继续服务）" % e)
            next_t = next_run_after(datetime.now(TZ8))
            log("[定时] 下次更新 %s" % next_t.strftime("%m-%d %H:%M"))
        time.sleep(180)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--out", default=os.path.join(HERE, "www"))
    ap.add_argument("--port", type=int, default=12123)
    ap.add_argument("--city", default=HOME_CITY)
    ap.add_argument("--base-url", default="")
    ap.add_argument("--once", action="store_true")
    ap.add_argument("--serve-only", action="store_true")
    ap.add_argument("--extra", action="store_true")
    ap.add_argument("--multicast", action="store_true")
    ap.add_argument("--split-epg", action="store_true")
    ap.add_argument("--static", action="store_true",
                    help="静态托管模式（适配 uhttpd/Nginx）：替换动态路由为静态文件并落盘台标与按台 EPG")
    ap.add_argument("--test-cdn", action="store_true")
    a = ap.parse_args()

    out = os.path.abspath(a.out)
    os.makedirs(out, exist_ok=True)

    if a.test_cdn:
        chs, _ = collect(a.city)
        rank_cdn(chs[0])
        return

    base = a.base_url or os.environ.get("BASE_URL", "")
    if not base:
        ip = lan_ip()
        base = "http://%s" % ip if a.port == 80 else "http://%s:%d" % (ip, a.port)
        if a.static:
            log("[提示] --static 未指定 --base-url，当前使用 %s（uhttpd 托管建议传 --base-url http://<IP>/iptv）" % base)

    if a.once:
        run_once(out, a.city, base, a.extra, a.multicast, split_epg=a.split_epg, static=a.static)
        return

    if a.serve_only:
        serve(out, a.port, base, static=a.static)
        return

    # 先绑端口（早暴露冲突），先加载旧版映射实现重启无缝衔接，再后台更新
    os.makedirs(out, exist_ok=True)
    reload_state(out)
    try:
        srv = Server(("0.0.0.0", a.port), lambda *x, **kw: Handler(*x, directory=out, **kw))
    except OSError as e:
        log("!! 端口 %d 绑定失败：%s" % (a.port, e))
        print("     —— 换端口：PORT=8888 sh autostart.sh install", flush=True)
        sys.exit(3)

    def boot():
        try:
            run_once(out, a.city, base, a.extra, a.multicast, split_epg=a.split_epg, static=a.static)
        except Exception as e:            # noqa: BLE001
            log("!! 首次生成失败：%s" % e)
        reload_state(out)
        threading.Thread(target=scheduler, args=(out, base, a.city, a.extra, a.multicast, a.split_epg, a.static),
                         daemon=True).start()

    threading.Thread(target=boot, daemon=True).start()
    print("")
    print("   FongMi TV 配置地址     %s/fongmi.json" % base)
    print("   只填直播地址           %s/fongmi.m3u" % base)
    print("   节目单（XMLTV 8 天）   %s/epg.xml" % base)
    print("   TVBox / 影视仓         %s/tvbox.json" % base)
    print("   DIYP 影音              %s/diyp.txt" % base)
    if not a.static:
        print("   DIYP 节目单            %s/diyp.php" % base)
        print("   DIYP 回看中转          %s/gitv_live/<频道id>.m3u8" % base)
    print("   状态 / 进度            %s/status ＋ tail -f update.log" % base)
    print("")
    srv.serve_forever()


if __name__ == "__main__":
    try:
        main()
    except KeyboardInterrupt:
        print("\n已停止")
