# jsyd-iptv (Python 分支)

江苏移动 IPTV 直播源自动生成与发布服务（Python 3 标准库实现，零第三方依赖）。

## 文件说明

- `updater.py`：动态服务版本，内置 HTTP 服务与定时更新
- `updater_static.py`：在 `updater.py` 基础上增加 `--static` 纯静态托管模式（适配 uhttpd / Nginx）

## 常用用法

```bash
# 生成 + 自检 + 开服务 + 每天 03:30 自动更新
python3 updater.py --port 12123

# 纯静态托管模式（适配 uhttpd / Nginx）
python3 updater_static.py --once --static --out /www/iptv --base-url http://192.168.1.1/iptv

# 仅生成一次
python3 updater.py --once --out ./www

# 仅启动服务
python3 updater.py --serve-only --port 12123

# 仅测速 CDN 池
python3 updater.py --test-cdn
```
