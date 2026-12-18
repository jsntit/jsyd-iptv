#!/bin/sh
# SPDX-License-Identifier: MIT
# Wrapper that reads /etc/config/jsyd-iptv and invokes /usr/bin/jsyd-iptv
# 注意：不能用 set -u。/lib/functions.sh 的 config_load/config_get 会裸引用
# 动态变量（IPKG_INSTROOT、CONFIG_LIST_STATE 等），set -u 下必然中断。

. /lib/functions.sh

BIN="/usr/bin/jsyd-iptv"
LOG_FILE="/tmp/jsyd-iptv.log"
PID_FILE="/tmp/jsyd-iptv-gen.pid"
LOCK_DIR="/tmp/jsyd-iptv-gen.lock"

ACTION="${1:-once}"

config_load jsyd-iptv
config_get MODE main mode "static"
config_get CITY main city "320600"
config_get OUT_DIR main out_dir "/www/iptv"
config_get DATA_DIR main data_dir "/usr/lib/jsyd-iptv"
config_get BASE_URL main base_url ""
config_get BIND main bind ""
config_get PORT main port "12123"
config_get SCHEDULE main schedule "03:30"
config_get EXTRA main extra "0"
config_get MULTICAST main multicast "0"
config_get SPLIT_EPG main split_epg "0"
config_get EPG_GZIP main epg_gzip "0"
config_get EPG_CACHE_DAYS main epg_cache_days "2"

# 规范化尾斜杠
OUT_DIR="${OUT_DIR%/}"
[ -n "$OUT_DIR" ] || OUT_DIR="/www/iptv"
DATA_DIR="${DATA_DIR%/}"
[ -n "$DATA_DIR" ] || DATA_DIR="/usr/lib/jsyd-iptv"

validate_out_dir() {
	case "$1" in
		""|"/"|"/www"|"/etc"|"/usr"|"/var"|"/tmp"|"/bin"|"/sbin"|"/lib"|"/root"|"/dev"|"/proc"|"/sys"|"/overlay"|"/rom")
			echo "ERROR: unsafe out_dir '$1' (must be a dedicated subdirectory like /www/iptv or /tmp/iptv)" >&2
			return 1
			;;
	esac
	return 0
}

detect_lan_ip() {
	local ip
	ip="$(uci -q get network.lan.ipaddr 2>/dev/null | awk '{print $1}' | cut -d'/' -f1)"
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

# 零外部依赖（不依赖 pgrep）检查给定 PID 是否仍为 jsyd-iptv 相关进程
is_jsyd_pid() {
	local p="$1"
	[ -n "$p" ] && [ -r "/proc/$p/cmdline" ] || return 1
	tr '\000' ' ' < "/proc/$p/cmdline" 2>/dev/null | grep -q 'jsyd-iptv'
}

# 零外部依赖向所有运行中的内置 HTTP 守护进程发送 SIGHUP 热重载
notify_daemon_reload() {
	local proc p cmd
	for proc in /proc/[0-9]*; do
		p="${proc#/proc/}"
		[ "$p" = "$$" ] && continue
		[ -r "$proc/cmdline" ] || continue
		cmd="$(tr '\000' ' ' < "$proc/cmdline" 2>/dev/null)"
		case "$cmd" in
			*"/usr/bin/jsyd-iptv "*"--port"*)
				if kill -HUP "$p" 2>/dev/null; then
					echo "[$(date '+%Y-%m-%d %H:%M:%S')] Notified daemon reload via SIGHUP (pid=$p)" >> "$LOG_FILE"
				fi
				;;
		esac
	done
}

# 检查目标 out_dir 的 Go 层 .build.lock 是否处于活跃状态
is_build_lock_active() {
	local lf="${OUT_DIR}/.build.lock"
	[ -f "$lf" ] || return 1
	local bpid
	bpid="$(awk '{print $1}' "$lf" 2>/dev/null)"
	is_jsyd_pid "$bpid"
}

acquire_run_lock() {
	if mkdir "$LOCK_DIR" 2>/dev/null; then
		echo "$$" > "$PID_FILE"
		return 0
	fi
	local old_pid
	old_pid="$(cat "$PID_FILE" 2>/dev/null)"
	if is_jsyd_pid "$old_pid"; then
		echo "already running (pid=$old_pid)" >&2
		return 10
	fi
	# 清理僵尸锁后重试一次
	rm -rf "$LOCK_DIR" "$PID_FILE"
	if mkdir "$LOCK_DIR" 2>/dev/null; then
		echo "$$" > "$PID_FILE"
		return 0
	fi
	echo "already running" >&2
	return 10
}

release_run_lock() {
	rm -rf "$LOCK_DIR" "$PID_FILE"
}

EFF_BASE_URL="$(compute_base_url)"

if [ "$ACTION" = "print-url" ]; then
	printf '%s\n' "$EFF_BASE_URL"
	exit 0
fi

if [ "$ACTION" = "stop" ]; then
	STOPPED=0
	if [ -f "$PID_FILE" ]; then
		OLD_PID="$(cat "$PID_FILE" 2>/dev/null)"
		if is_jsyd_pid "$OLD_PID"; then
			# 同时通知子进程（jsyd-iptv）以触发 context 优雅退出释放 .build.lock
			for proc in /proc/[0-9]*; do
				p="${proc#/proc/}"
				[ -r "$proc/cmdline" ] || continue
				cmd="$(tr '\000' ' ' < "$proc/cmdline" 2>/dev/null)"
				case "$cmd" in
					*"/usr/bin/jsyd-iptv "*"--once"*|*"/usr/bin/jsyd-iptv "*"--test-cdn"*)
						kill -TERM "$p" 2>/dev/null && STOPPED=1
						;;
				esac
			done
			kill -TERM "$OLD_PID" 2>/dev/null && STOPPED=1
		fi
		rm -rf "$LOCK_DIR" "$PID_FILE"
	fi
	exit 0
fi

validate_out_dir "$OUT_DIR" || exit 2
mkdir -p "$OUT_DIR" "$DATA_DIR"

case "$ACTION" in
	once|test-cdn)
		if [ "$ACTION" = "once" ] && is_build_lock_active; then
			echo "already building (active .build.lock)" >&2
			exit 10
		fi
		acquire_run_lock || exit $?
		trap 'release_run_lock' EXIT INT TERM

		: > "$LOG_FILE"
		{
			echo "=========================================="
			echo "[$(date '+%Y-%m-%d %H:%M:%S')] Action: $ACTION | Mode: $MODE | City: $CITY"
			echo "[$(date '+%Y-%m-%d %H:%M:%S')] Out: $OUT_DIR | BaseURL: $EFF_BASE_URL"
			echo "=========================================="
		} >> "$LOG_FILE"

		NICE_CMD=""
		command -v nice >/dev/null 2>&1 && NICE_CMD="nice -n 10"

		if [ "$ACTION" = "test-cdn" ]; then
			GOMEMLIMIT="32MiB" GOGC="40" $NICE_CMD \
				"$BIN" --out "$OUT_DIR" --data-dir "$DATA_DIR" --city "$CITY" --test-cdn >> "$LOG_FILE" 2>&1
			RC=$?
		else
			set -- --out "$OUT_DIR" --data-dir "$DATA_DIR" --city "$CITY" --base-url "$EFF_BASE_URL" --once
			[ "$MODE" = "static" ] && set -- "$@" --static
			[ "$EXTRA" = "1" ] && set -- "$@" --extra
			[ "$MULTICAST" = "1" ] && set -- "$@" --multicast
			[ "$SPLIT_EPG" = "1" ] && set -- "$@" --split-epg
			[ "$EPG_GZIP" = "1" ] && set -- "$@" --epg-gzip
			GOMEMLIMIT="32MiB" GOGC="40" $NICE_CMD "$BIN" "$@" >> "$LOG_FILE" 2>&1
			RC=$?
			if [ "$RC" -eq 0 ] && [ "$MODE" = "server" ]; then
				notify_daemon_reload
			fi
		fi
		echo "[$(date '+%Y-%m-%d %H:%M:%S')] Done (exit=$RC)" >> "$LOG_FILE"
		exit "$RC"
		;;
	serve)
		EFF_BIND="$BIND"
		if [ -z "$EFF_BIND" ] || [ "$EFF_BIND" = "auto" ]; then
			EFF_BIND="$(detect_lan_ip)"
		fi
		set -- --out "$OUT_DIR" --data-dir "$DATA_DIR" --city "$CITY" --base-url "$EFF_BASE_URL" \
			--bind "$EFF_BIND" --port "$PORT" --epg-cache-days "$EPG_CACHE_DAYS"
		[ -n "$SCHEDULE" ] && set -- "$@" --schedule "$SCHEDULE"
		[ "$EXTRA" = "1" ] && set -- "$@" --extra
		[ "$MULTICAST" = "1" ] && set -- "$@" --multicast
		[ "$SPLIT_EPG" = "1" ] && set -- "$@" --split-epg
		[ "$EPG_GZIP" = "1" ] && set -- "$@" --epg-gzip
		exec "$BIN" "$@"
		;;
	*)
		echo "Usage: $0 {once|test-cdn|stop|serve|print-url}" >&2
		exit 2
		;;
esac
