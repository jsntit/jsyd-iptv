# jsyd-iptv (OpenWrt 25.12 APK 分支)

将江苏移动 IPTV 直播源与 8 天节目单 Go 生成器打包为标准 **OpenWrt / ImmortalWrt 25.12 `.apk` 插件**（`jsyd-iptv` + `luci-app-jsyd-iptv` + `luci-i18n-jsyd-iptv-zh-cn`），适配 SG350H（ZWRT）、AN7581（PonWrt）等 `aarch64_cortex-a53` 设备以及 `x86_64` 软路由。

## Web 界面预览与交互演示

![LuCI Web 界面预览](./docs/preview.svg)

- **在线交互演示（支持点击生成、切换预览 M3U / DIYP / JSON / 日志、切换运行模式）**：[在线打开交互演示页](https://htmlpreview.github.io/?https://github.com/jsntit/jsyd-iptv/blob/openwrt/docs/demo.html)
- **离线独立演示文件**：[`docs/demo.html`](./docs/demo.html)（纯内联样式与脚本，下载后本地浏览器双击即可直接打开体验）

## 功能特点

- **默认关闭自动更新 / 服务（`enabled=0`）**：新安装后不会擅自写入 cron 或拉起常驻进程，可先在 LuCI 页面按需点「立即生成 / 更新」验证后再勾选开启自动定时或常驻服务。
- **默认静态精简模式（`--static`）**：直接输出到 `/www/iptv`，复用路由器自带 `uhttpd` 提供 `http://<路由器IP>/iptv/fongmi.m3u` 等地址，**零常驻内存**；未开 `--split-epg` 时仅产出 `epg.xml` / `epg.xml.gz`，跳过 `epg/day/*.json` 进一步减少闪存占用与每日擦写。
- **支持切换内置 HTTP 服务模式**：按需在页面切换为 `server` 模式（`procd` 守护进程常驻 + `GOMEMLIMIT=32MiB` 内存约束 + 默认自动绑定路由器内网 LAN IP 不暴露 WAN 口），支持 `/epg.php`、`/diyp.php` 与 `/gitv_live/*.m3u8` DIYP 回看中转。
- **零外部命令依赖**：LuCI 与封装脚本全程纯 `/proc` 探测进程状态，不再依赖 `pgrep`，兼容各类精简版 OpenWrt / ImmortalWrt 固件。
- **持久化缓存目录**：`data_dir` 默认放在 overlay 上的 `/usr/lib/jsyd-iptv`（避免 `/var` 指向 tmpfs 重启丢失 `cdn.txt` 测速结果与台标缓存）。
- **开箱即用简体中文界面**：LuCI 页面、菜单、按钮与提示默认全中文展示，同时提供标准 `luci-i18n-jsyd-iptv-zh-cn` 语言包，安装后自动清理 LuCI 缓存并重载 `rpcd`。

## 磁盘空间与版本同源说明（安装前必读）

> [!WARNING]
> **1. `--static` 模式磁盘占用与零闪存磨损模式**
> - 默认静态精简模式（关闭 `--split-epg`）跳过 `epg/day/*.json` 与 2200+ 按台拆分 JSON，`/www/iptv` 仅占约 **10 MB**；
> - 若勾选 **`仅保留 gzip 节目单（--epg-gzip）`**，会跳过 8 MB 明文 `epg.xml` 并直接指向 `epg.xml.gz`（FongMi / TVBox / 影视仓 / TiviMate / Kodi 原生支持），总占用可进一步压至约 **2.5 MB**；
> - 若显式开启 `--split-epg` 则增至约 **37 MB**；
> - **禁止将 `out_dir` 设为 `/www` 或系统根目录**（程序与界面均已强制拦截，请使用独立子目录如 `/www/iptv`）；
> - **零 Flash 磨损模式**：将 `out_dir` 设为 `/tmp/iptv`（tmpfs）并启用自动更新后，路由器开机时 `jsyd-iptv` 会自动维护 `/www/iptv -> /tmp/iptv` 软链并在 15 秒后自动补生成一次。

> [!IMPORTANT]
> **2. 版本同源说明**
> `go` 分支与 `openwrt` 分支现已同步为同一套 Go 源码（均完整支持 `--data-dir`、`SIGHUP` 热重载与 `.build.lock` 并发锁），仍建议 OpenWrt 用户优先使用本分支 Actions Artifact（`jsyd-iptv-openwrt-apk`）或 `openwrt-v*` 标签 Release 里的 `.apk`。

## 路由器安装方式（OpenWrt / ImmortalWrt 25.12 `apk`）

从本分支 GitHub Actions 的 **Artifact**（`jsyd-iptv-openwrt-apk`）或 `openwrt-v*` **Releases** 下载对应架构的 `.apk` 上传到路由器 `/tmp/` 后执行：

```bash
cd /tmp
apk add --allow-untrusted \
  jsyd-iptv-*_aarch64_cortex-a53.apk \
  luci-app-jsyd-iptv-*.apk \
  luci-i18n-jsyd-iptv-zh-cn-*.apk

/etc/init.d/jsyd-iptv enable
```

安装完成后会自动重载 `rpcd` 与清理 LuCI 缓存。刷新路由器 LuCI 网页，进入 **服务 → 江苏移动 IPTV**，先点击 **「立即生成 / 更新」** 验证产物；确认无误后再按需勾选 **「启用自动更新 / 服务」** 并保存应用。

## 命令行手动生成

```bash
# 手动触发一次生成（自动读取 /etc/config/jsyd-iptv 参数）
/usr/libexec/jsyd-iptv-run once

# 仅测速 CDN
/usr/libexec/jsyd-iptv-run test-cdn

# 停止当前正在运行的手动生成/测速任务
/usr/libexec/jsyd-iptv-run stop
```

## 目录结构

- `jsyd-iptv/`：OpenWrt 后端包（Go 源码、UCI 默认配置、procd/cron 启动脚本、运行封装脚本）
- `luci-app-jsyd-iptv/`：LuCI JS 前端管理页面、`ucode` RPC 后端、ACL 权限及简体中文翻译
- `docs/`：交互演示页（`demo.html`）与界面预览图（`preview.svg`）
- `.github/workflows/build-apk.yml`：使用 ImmortalWrt 25.12.1 官方 SDK 自动编译产出 `.apk` 与同源裸二进制
