#!/bin/bash
# wifi-autopick.sh —— 按 NM profile 的 autoconnect-priority 自动选择可见的最高优先级 WiFi
# 由 wifi-autopick.timer 每 60 秒触发
# 注：本机 wcn36xx 的 AP 模式不可用（beacon 不广播），兜底方案是手机热点 profile
set -u

LOG=/var/log/wifi-autopick.log
STATE=/var/lib/wifi-autopick
mkdir -p "$STATE"
TS=$(date '+%F %T')
log() { echo "$TS $*" >> "$LOG"; }
nm() { LC_ALL=C nmcli "$@" 2>/dev/null; }
# DRY_RUN=1：只记录将要执行的切换，不真的切换（调试用）
DRY_RUN=${DRY_RUN:-0}

if [ -f "$LOG" ] && [ "$(wc -l < "$LOG")" -gt 3000 ]; then
  tail -1500 "$LOG" > "$LOG.tmp" && mv "$LOG.tmp" "$LOG"
fi

# 开机宽限 3 分钟：只观察
BOOT_UP=$(awk '{print int($1)}' /proc/uptime)
if [ "$BOOT_UP" -lt 180 ]; then
  log "开机 ${BOOT_UP}s，宽限期内只观察"
  exit 0
fi

# 有交互式 SSH 登录会话时不切换
if who 2>/dev/null | grep -q 'pts/'; then
  log "有活跃 SSH 登录会话，跳过切换"
  exit 0
fi

# 当前已激活的 WiFi 连接。多网卡时每块网卡各有自己的 profile，必须一起看：
# 只看"第一块已连接的网卡"会把另一块网卡上已激活的高优先级 profile 当成"未连接"，
# 然后每个冷却周期重连一次
ACTIVE_NAMES=""
CUR_PRI=-9999
while IFS=: read -r name typ dev; do
  [ "$typ" = "802-11-wireless" ] || continue
  [ -n "$dev" ] || continue
  ACTIVE_NAMES="${ACTIVE_NAMES}${name}"$'\n'
  p=$(nm -g connection.autoconnect-priority con show "$name")
  case "$p" in ''|*[!0-9-]*) p=-9999 ;; esac
  [ "$p" -gt "$CUR_PRI" ] && CUR_PRI=$p
done < <(nm -t -f NAME,TYPE,DEVICE con show --active)

# 有已连接的 WiFi 却没解析出任何激活的连接：信息不可靠，本轮不动
if [ -z "$ACTIVE_NAMES" ] && nm -t -f DEVICE,TYPE,STATE dev | grep -q ':wifi:connected$'; then
  log "有已连接的 WiFi 但未解析到激活的连接，跳过本轮"
  exit 0
fi
ACTIVE_LIST=$(printf '%s' "$ACTIVE_NAMES" | tr '\n' ' ')

# 可见 SSID
VISIBLE=$(nm -t -f SSID dev wifi list | sort -u)

# 找可见的最高优先级 profile
BEST_PRI=-9999
BEST_NAME=""
BEST_SSID=""
while IFS=: read -r name prio autocon; do
  [ "$autocon" = "yes" ] || continue
  [ "$prio" = "--" ] && prio=0
  typ=$(nm -g connection.type con show "$name")
  [ "$typ" = "802-11-wireless" ] || continue
  ssid=$(nm -g 802-11-wireless.ssid con show "$name")
  [ -z "$ssid" ] && continue
  printf '%s\n' "$VISIBLE" | grep -Fqx "$ssid" || continue
  if [ "$prio" -gt "$BEST_PRI" ]; then
    BEST_PRI=$prio; BEST_NAME=$name; BEST_SSID=$ssid
  fi
done < <(nm -t -f NAME,AUTOCONNECT-PRIORITY,AUTOCONNECT con show)

if [ -z "$BEST_NAME" ]; then
  FAILS=$(( $(cat "$STATE/no_wifi_count" 2>/dev/null || echo 0) + 1 ))
  echo "$FAILS" > "$STATE/no_wifi_count"
  log "可见范围内没有已知 WiFi（当前=${ACTIVE_LIST:-无}，连续 ${FAILS} 次）"
  exit 0
fi
echo 0 > "$STATE/no_wifi_count"

if printf '%s' "$ACTIVE_NAMES" | grep -Fqx "$BEST_NAME"; then
  log "当前已是最高优先级可见网络：$BEST_NAME ($BEST_SSID, prio=$BEST_PRI)"
  exit 0
fi

if [ -n "$ACTIVE_NAMES" ] && [ "$BEST_PRI" -le "$CUR_PRI" ]; then
  log "当前已有不劣于可见最佳的网络（最高 prio=$CUR_PRI），保持 $BEST_NAME(prio=$BEST_PRI)"
  exit 0
fi

NOW=$(date +%s)
LAST=$(cat "$STATE/last_switch" 2>/dev/null || echo 0)
ELAPSED=$((NOW-LAST))
# 墙钟可能因 NTP 校时回跳，负值按 0 处理，避免永久冷却
[ "$ELAPSED" -lt 0 ] && ELAPSED=0
if [ "$ELAPSED" -lt 300 ]; then
  log "冷却中（${ELAPSED}s < 300s），暂不切换"
  exit 0
fi

log "切换：${ACTIVE_LIST:-无连接} -> $BEST_NAME ($BEST_SSID, prio=$BEST_PRI)"
if [ "$DRY_RUN" = "1" ]; then
  log "DRY_RUN=1，未执行切换"
  exit 0
fi
nm con up "$BEST_NAME" >> "$LOG" 2>&1
echo "$NOW" > "$STATE/last_switch"
