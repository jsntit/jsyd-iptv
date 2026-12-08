# jsyd-iptv (OpenWrt 25.12 APK 分支)

将江苏移动 IPTV 直播源与 8 天节目单 Go 生成器打包为标准 **OpenWrt / ImmortalWrt 25.12 `.apk` 插件**（`jsyd-iptv` + `luci-app-jsyd-iptv` + `luci-i18n-jsyd-iptv-zh-cn`），适配 SG350H（ZWRT）、AN7581（PonWrt）等 `aarch64_cortex-a53` 设备以及 `x86_64` 软路由。

## Web 界面预览与交互演示

![LuCI Web 界面预览](./docs/preview.svg)

- **在线交互演示（支持点击生成、切换预览 M3U / DIYP / JSON / 日志、切换运行模式）**：[在线打开交互演示页](https://htmlpreview.github.io/?https://github.com/jsntit/jsyd-iptv/blob/openwrt/docs/demo.html)
- **离线独立演示文件**：[`docs/demo.html`](./docs/demo.html)（纯内联样式与脚本，下载后本地浏览器双击即可直接打开体验）

## 功能特点

- **默认静态托管模式（`--static`）**：直接输出到 `/www/iptv`，复用路由器自带 `uhttpd` 提供 `http://<路由器IP>/iptv/fongmi.m3u` 等地址，**零常驻内存**，由 `cron` 每日定时自动刷新。
- **支持切换内置 HTTP 服务模式**：按需在页面切换为 `server` 模式（`procd` 守护进程常驻），支持 `/epg.php`、`/diyp.php` 与 `/gitv_live/*.m3u8` DIYP 回看中转。
- **持久化缓存目录**：`data_dir` 默认放在 overlay 上的 `/usr/lib/jsyd-iptv`（避免 `/var` 指向 tmpfs 重启丢失 `cdn.txt` 测速结果与台标缓存）。
- **开箱即用简体中文界面**：LuCI 页面、菜单、按钮与提示默认全中文展示，同时提供标准 `luci-i18n-jsyd-iptv-zh-cn` 语言包。

## 磁盘空间与版本同源说明（安装前必读）

> [!WARNING]
> **1. `--static` 模式磁盘占用提醒**
> 实测 `--static` 模式下 `/www/iptv` 约占用 **37.3 MB**（含 `epg/` 下约 2200+ 个按台按天拆分 JSON 文件、`epg.xml` 约 8.2 MB 及本地台标），且 `--static` 会强制预生成全部按台 EPG（不受 `split_epg` 开关控制）。
> - **overlay 可用空间小于 150 MB 的设备请慎用**，建议将 `out_dir` 指向外挂 U 盘/存储（再软链到 `/www/iptv`），或改用 **内置 HTTP 服务模式（`server`）**（仅生成 8 个按天聚合 JSON，文件数和体积大幅下降）。

> [!IMPORTANT]
> **2. 版本同源提醒（勿混用 `go` 分支的 `v1.0.0` 裸二进制）**
> 本分支（`openwrt`）的 Go 程序新增了 `--data-dir` 参数以配合 OpenWrt overlay 持久化；`go` 分支早期 `v1.0.0` Release 里的裸二进制**不含 `--data-dir`**，与本分支的 `/usr/libexec/jsyd-iptv-run` 脚本不兼容。
> - **OpenWrt 用户请直接下载本分支 Actions Artifact（`jsyd-iptv-openwrt-apk`）或 `openwrt-v*` 标签 Release 里的 `.apk`（或同源附带的 `jsyd-iptv-linux-*` 裸二进制）。**

## 路由器安装方式（OpenWrt / ImmortalWrt 25.12 `apk`）

从本分支 GitHub Actions 的 **Artifact**（`jsyd-iptv-openwrt-apk`）或 `openwrt-v*` **Releases** 下载对应架构的 `.apk` 上传到路由器 `/tmp/` 后执行：

```bash
cd /tmp
apk add --allow-untrusted \
  jsyd-iptv-*_aarch64_cortex-a53.apk \
  luci-app-jsyd-iptv-*.apk \
  luci-i18n-jsyd-iptv-zh-cn-*.apk

/etc/init.d/rpcd reload
/etc/init.d/jsyd-iptv enable
/etc/init.d/jsyd-iptv start
```

安装完成后刷新路由器 LuCI 网页，进入 **服务 → 江苏移动 IPTV**，点击 **「立即生成 / 更新」** 即可。

## 命令行手动生成

```bash
# 手动触发一次生成（自动读取 /etc/config/jsyd-iptv 参数）
/usr/libexec/jsyd-iptv-run once

# 仅测速 CDN
/usr/libexec/jsyd-iptv-run test-cdn
```

## 目录结构

- `jsyd-iptv/`：OpenWrt 后端包（Go 源码、UCI 默认配置、procd/cron 启动脚本、运行封装脚本）
- `luci-app-jsyd-iptv/`：LuCI JS 前端管理页面、`ucode` RPC 后端、ACL 权限及简体中文翻译
- `docs/`：交互演示页（`demo.html`）与界面预览图（`preview.svg`）
- `.github/workflows/build-apk.yml`：使用 ImmortalWrt 25.12.1 官方 SDK 自动编译产出 `.apk` 与同源裸二进制
