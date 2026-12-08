# jsyd-iptv (OpenWrt 25.12 APK 分支)

将江苏移动 IPTV 直播源与 8 天节目单 Go 生成器打包为标准 **OpenWrt / ImmortalWrt 25.12 `.apk` 插件**（`jsyd-iptv` + `luci-app-jsyd-iptv` + `luci-i18n-jsyd-iptv-zh-cn`），适配 SG350H（ZWRT）、AN7581（PonWrt）等 `aarch64_cortex-a53` 设备以及 `x86_64` 软路由。

## Web 界面预览与交互演示

![LuCI Web 界面预览](./docs/preview.svg)

- **在线交互演示（支持点击生成、切换预览 M3U / DIYP / JSON / 日志、切换运行模式）**：[在线打开交互演示页](https://htmlpreview.github.io/?https://github.com/jsntit/jsyd-iptv/blob/openwrt/docs/demo.html)
- **离线独立演示文件**：[`docs/demo.html`](./docs/demo.html)（纯内联样式与脚本，下载后本地浏览器双击即可直接打开体验）

## 功能特点

- **默认静态托管模式（`--static`）**：直接输出到 `/www/iptv`，复用路由器自带 `uhttpd` 提供 `http://<路由器IP>/iptv/fongmi.m3u` 等地址，**零常驻内存**，由 `cron` 每日定时自动刷新。
- **支持切换内置 HTTP 服务模式**：按需在页面切换为 `server` 模式（`procd` 守护进程常驻），支持 `/epg.php`、`/diyp.php` 与 `/gitv_live/*.m3u8` DIYP 回看中转。
- **LuCI 页面一键生成并直接展示**：
  - 点击 **「立即生成 / 更新」** 后台调用 Go 程序并实时滚动显示日志；
  - 生成完成后自动刷新概览（频道数、分组、回看、台标、优选 CDN、节目单范围）；
  - 列出所有产物（`fongmi.json`、`fongmi.m3u`、`diyp.txt`、`tvbox.json`、`epg.xml`、`epg.xml.gz`、`.meta.json`），支持**一键复制链接 / 新窗口打开 / 页面内直接预览 M3U 与 TXT 内容**。

## 路由器安装方式（OpenWrt / ImmortalWrt 25.12 `apk`）

从本分支 GitHub Actions 的 **Artifact**（`jsyd-iptv-openwrt-apk`）或 **Releases** 下载 3 个 `.apk` 上传到路由器 `/tmp/` 后执行：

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
- `.github/workflows/build-apk.yml`：使用 ImmortalWrt 25.12.1 官方 SDK 自动编译产出 `.apk`
