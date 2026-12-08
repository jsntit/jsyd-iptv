# jsyd-iptv (Go 分支)

江苏移动 IPTV 直播源自动生成与发布服务（Go 实现），零第三方依赖，支持低内存运行与交叉编译。

## 目录结构

- `main.go` / `config.go` / `collector.go` / `builder.go` / `server.go` / `main_test.go`：核心源码与单元测试
- `go.mod`：Go 模块定义
- `build.ps1`：Windows / Linux 多架构交叉编译脚本
- `dist/`：预编译产物（Linux amd64/arm64 原版与 UPX 压缩版、Windows amd64）

## 常用用法

```bash
# 生成 + 自检 + 启动 HTTP 服务 + 每日 03:30 自动更新
./jsyd-iptv-linux-amd64 --port 12123

# 仅生成一次
./jsyd-iptv-linux-amd64 --once --out ./www

# 纯静态托管模式（适配 uhttpd / Nginx）
./jsyd-iptv-linux-amd64 --once --static --out /www/iptv --base-url http://192.168.1.1/iptv

# 仅启动服务（不重新抓取）
./jsyd-iptv-linux-amd64 --serve-only --port 12123

# 仅测速 CDN 池
./jsyd-iptv-linux-amd64 --test-cdn
```

## 自行编译与测试

```bash
go test ./...
go build -trimpath -ldflags="-s -w" -o jsyd-iptv .
```
