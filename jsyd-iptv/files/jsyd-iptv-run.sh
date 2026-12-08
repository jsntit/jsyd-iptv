#!/bin/sh
# SPDX-License-Identifier: MIT
# Wrapper that reads /etc/config/jsyd-iptv and invokes /usr/bin/jsyd-iptv
# 注意：不能用 set -u。/lib/functions.sh 的 config_load/config_get 会裸引用
# 动态变量（IPKG_INSTROOT、CONFIG_LIST_STATE 等），set -u 下必然中断。

. /lib/functions.sh

BIN="/usr/bin/jsyd-iptv"
LOG_FILE="/tmp/jsyd-iptv.log"
PID_FILE="/tmp/jsyd-iptv-gen.pid"

ACTION="${1:-once}"

# 自动迁移 r1 老配置中位于 tmpfs 的 /var/lib/jsyd-iptv 到 overlay 持久目录
if [ "$(uci -q get jsyd-iptv.main.data_dir 2>/dev/null)" = "/var/lib/jsyd-iptv" ]; then
	uci set jsyd-iptv.main.data_dir='/usr/lib/jsyd-iptv'
	uci commit jsyd-iptv
fi

config_load jsyd-iptv
config_get MODE main mode "static"
config_get CITY main city "320600"
config_get OUT_DIR main out_dir "/www/iptv"
config_get DATA_DIR main data_dir "/usr/lib/jsyd-iptv"
config_get BASE_URL main base_url ""
config_get PORT main port "12123"
config_get SCHEDULE main schedule "03:30"
config_get EXTRA main extra "0"
config_get MULTICAST main multicast "0"
config_get SPLIT_EPG main split_epg "0"
config_get EPG_CACHE_DAYS main epg_cache_days "2"

detect_lan_ip() {
	local ip
	ip="$(uci -q get network.lan.ipaddr 2>/dev/null | cut -d'/' -f1)"
	if [ -z "$ip" ]; then
		ip="$(ip -4 addr show br-lan 2>/dev/null | awk '/inet /{print $2; exit}' | cut -d'/' -f1)"
	fi
	[ -n "$ip" ] || ip="192.168.1.1"
	printf '%s' "$ip"
}

compute_base_url() {
	if [ -n "$BASE_URL" ]; then
		printf '%s' "${BASE_URL%/}"
		return
	fi
	local ip
	ip="$(detect_lan_ip)"
	if [ "$MODE" = "static" ]; then
		case "$OUT_DIR" in
			/www)
				printf 'http://%s' "$ip"
				;;
			/www/*)
				printf 'http://%s/%s' "$ip" "${OUT_DIR#/www/}"
				;;
			*)
				printf 'http://%s/iptv' "$ip"
				;;
		esac
	else
		printf 'http://%s:%s' "$ip" "$PORT"
	fi
}

mkdir -p "$OUT_DIR" "$DATA_DIR"
EFF_BASE_URL="$(compute_base_url)"

case "$ACTION" in
	once|test-cdn)
		if [ -f "$PID_FILE" ]; then
			OLD_PID="$(cat "$PID_FILE" 2>/dev/null)"
			if [ -n "$OLD_PID" ] && kill -0 "$OLD_PID" 2>/dev/null; then
				echo "already running (pid=$OLD_PID)" >&2
				exit 10
			fi
		fi
		echo "$$" > "$PID_FILE"
		trap 'rm -f "$PID_FILE"' EXIT INT TERM
		: > "$LOG_FILE"
		{
			echo "=========================================="
			echo "[$(date '+%Y-%m-%d %H:%M:%S')] Action: $ACTION | Mode: $MODE | City: $CITY"
			echo "[$(date '+%Y-%m-%d %H:%M:%S')] Out: $OUT_DIR | BaseURL: $EFF_BASE_URL"
			echo "=========================================="
		} >> "$LOG_FILE"

		if [ "$ACTION" = "test-cdn" ]; then
			"$BIN" --out "$OUT_DIR" --data-dir "$DATA_DIR" --city "$CITY" --test-cdn >> "$LOG_FILE" 2>&1
			RC=$?
		else
			set -- --out "$OUT_DIR" --data-dir "$DATA_DIR" --city "$CITY" --base-url "$EFF_BASE_URL" --once
			[ "$MODE" = "static" ] && set -- "$@" --static
			[ "$EXTRA" = "1" ] && set -- "$@" --extra
			[ "$MULTICAST" = "1" ] && set -- "$@" --multicast
			[ "$SPLIT_EPG" = "1" ] && set -- "$@" --split-epg
			"$BIN" "$@" >> "$LOG_FILE" 2>&1
			RC=$?
		fi
		echo "[$(date '+%Y-%m-%d %H:%M:%S')] Done (exit=$RC)" >> "$LOG_FILE"
		exit "$RC"
		;;
	serve)
		set -- --out "$OUT_DIR" --data-dir "$DATA_DIR" --city "$CITY" --base-url "$EFF_BASE_URL" \
			--port "$PORT" --epg-cache-days "$EPG_CACHE_DAYS"
		[ -n "$SCHEDULE" ] && set -- "$@" --schedule "$SCHEDULE"
		[ "$EXTRA" = "1" ] && set -- "$@" --extra
		[ "$MULTICAST" = "1" ] && set -- "$@" --multicast
		[ "$SPLIT_EPG" = "1" ] && set -- "$@" --split-epg
		exec "$BIN" "$@"
		;;
	print-url)
		printf '%s\n' "$EFF_BASE_URL"
		;;
	*)
		echo "Usage: $0 {once|test-cdn|serve|print-url}" >&2
		exit 2
		;;
esac
