#!/usr/bin/env bash
# =====================================================================
# wifi-watchdog.sh —— WiFi 掉速看门狗（单次 tick，无常驻进程）
#
# 背景：MSM8916 随身 WiFi（wcn36xx，wlan0，2.4G）运行久了驱动会把
# tx 速率卡在 1.0 MBit/s，信号正常（-60 ~ -68 dBm）但吞吐崩塌。
# 重连 WiFi 无效，只有整机重启能恢复。
#
# 本脚本由 wifi-watchdog.timer 每 60 秒拉起一次：
#   采样 -> 判定 -> 必要时 L1 重连 / L2 重启。
#
# 用法：
#   wifi-watchdog.sh              执行一次检查（systemd 调用）
#   wifi-watchdog.sh status       打印当前状态与最近 10 条日志
#   wifi-watchdog.sh --self-test  运行内置自测（不需要真实网卡）
#   wifi-watchdog.sh --help       查看帮助
#
# 原则：万事俱备之前不做险棋。自动重启有一整套保险，宁可不动作，
#       也不误动作。
# =====================================================================

set -u

# 远端是中文 locale，nmcli / free 等输出会被翻译；解析必须固定 C。
export LC_ALL=C
# systemd oneshot 的 PATH 未必含 sbin；保留原 PATH 以免影响本机自测。
PATH="/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:${PATH:-}"
export PATH

# =====================================================================
# 1. 默认配置（可被 /etc/default/wifi-watchdog 覆盖）
# =====================================================================

# 自动重启总开关：0=禁止（默认），1=允许。
ALLOW_REBOOT="${ALLOW_REBOOT:-0}"
# 观察模式：1=只记录“将要执行”的动作，不真的重连/重启。
DRY_RUN="${DRY_RUN:-0}"

# 开机后多少分钟内只采样、不计数（驱动和 NM 尚未稳定）。
WARMUP_MIN="${WARMUP_MIN:-3}"
# 连续多少个坏样本触发 L1 重连（1 tick = 60 秒）。
BAD_TICKS="${BAD_TICKS:-5}"
# L1 之后累计多少个坏样本升级到 L2。
RECHECK_TICKS="${RECHECK_TICKS:-3}"
# 未动作时，连续多少个好样本才把坏计数清零。
GOOD_TICKS="${GOOD_TICKS:-2}"
# 动作之后，必须连续多少个好样本才算“已恢复”（防假恢复）。
RECOVER_TICKS="${RECOVER_TICKS:-3}"
# 同一级别动作的冷却时间（分钟），用本次开机的单调 uptime 计算。
ACTION_COOLDOWN_MIN="${ACTION_COOLDOWN_MIN:-10}"

# 允许 L2 重启的最小开机时长（分钟）。
MIN_UPTIME_MIN="${MIN_UPTIME_MIN:-30}"
# 两次自动重启之间的最小间隔（分钟），跨重启用墙钟 epoch 计算。
REBOOT_COOLDOWN_MIN="${REBOOT_COOLDOWN_MIN:-360}"
# 最近 24 小时内最多自动重启次数。
REBOOT_MAX_PER_DAY="${REBOOT_MAX_PER_DAY:-2}"
# 允许触发 L2 整机重启的驱动白名单（空格分隔）。USB 网卡不在列表里。
REBOOT_DRIVERS="${REBOOT_DRIVERS:-wcn36xx}"

# 坏样本：tx <= 该值，且 signal >= BAD_SIGNAL_MIN。
BAD_TX_MAX="${BAD_TX_MAX:-1.0}"
# 好样本：tx >= 该值。
GOOD_TX_MIN="${GOOD_TX_MIN:-2.0}"
# 信号不差的最低门限（dBm，越接近 0 越好）。
BAD_SIGNAL_MIN="${BAD_SIGNAL_MIN:--72}"

# 相对基线：只有该 BSSID 在最近 GOOD_RECENT_HOURS 小时内出现过好样本，
# 坏样本才计数。防止“开机就在弱信号处、速率本来就低”被误判。
GOOD_RECENT_HOURS="${GOOD_RECENT_HOURS:-72}"

# 重启后验证窗口（分钟，从 WARMUP 结束算起）。
# 窗口内出现好样本 = 重启有效；超时仍未出现 = 重启无效，进入退避。
VERIFY_MIN="${VERIFY_MIN:-30}"
# 重启无效后该 BSSID 的退避时长（小时）。
BACKOFF_HOURS="${BACKOFF_HOURS:-24}"

# 心跳日志间隔（分钟）。
HEARTBEAT_MIN="${HEARTBEAT_MIN:-60}"

# 易失状态（tmpfs，重启自动清空），每个键一个单行文件。
RUN_DIR="${RUN_DIR:-/run/wifi-watchdog}"
# 持久状态（掉电不丢），每个值一个单行文件。
DATA_DIR="${DATA_DIR:-/var/lib/wifi-watchdog}"
# 日志与轮转阈值（超过 3000 行则保留最后 1500 行）。
LOG_FILE="${LOG_FILE:-/var/log/wifi-watchdog.log}"
LOG_MAX_LINES="${LOG_MAX_LINES:-3000}"
LOG_KEEP_LINES="${LOG_KEEP_LINES:-1500}"
# 紧急开关：文件存在时禁止 L2 重启。
EMERGENCY_OFF="${EMERGENCY_OFF:-/etc/wifi-watchdog.off}"
# sysfs 网卡目录（集成测试可覆盖；生产不要改）。
SYSFS_NET="${SYSFS_NET:-/sys/class/net}"

# 本次运行统一的日志时间戳（一次运行开头取一次）。
RUN_TS=""

# =====================================================================
# 2. 通用工具
# =====================================================================

# 把 $1 规整为十进制非负整数，结果放在 _INT。用全局变量避免每个
# 状态值都 fork 一次子 shell（设备只有 460Mi 内存，自测在 Git Bash 上跑）。
_INT=0
to_int() {
  case "${1:-}" in
    ''|*[!0-9]*) _INT=0 ;;
    *) _INT=$1 ;;
  esac
}

log() {
  mkdir -p "$(dirname "$LOG_FILE")" 2>/dev/null || true
  printf '%s %s\n' "${RUN_TS:-$(date '+%F %T')}" "$*" >> "$LOG_FILE" 2>/dev/null || true
}

# 轮转放在一次运行的最前面：超过 3000 行就只留最后 1500 行。
rotate_log() {
  [ -r "$LOG_FILE" ] || return 0
  local lines tmp
  lines=$(wc -l < "$LOG_FILE" 2>/dev/null | tr -d ' ' || true)
  lines=${lines:-0}
  if [ "$lines" -gt "$LOG_MAX_LINES" ]; then
    tmp="$LOG_FILE.tmp.$$"
    if tail -n "$LOG_KEEP_LINES" "$LOG_FILE" > "$tmp" 2>/dev/null; then
      mv -f "$tmp" "$LOG_FILE" 2>/dev/null || rm -f "$tmp" 2>/dev/null || true
    else
      rm -f "$tmp" 2>/dev/null || true
    fi
  fi
}

ensure_dirs() {
  mkdir -p "$RUN_DIR" 2>/dev/null || true
  mkdir -p "$DATA_DIR" 2>/dev/null || true
  mkdir -p "$(dirname "$LOG_FILE")" 2>/dev/null || true
}

# ---- 可注入的系统事实（自测直接设置 CTX_*，不调用这些函数） ----

now_epoch() { date +%s; }
current_year() { date +%Y; }

have_command() { command -v "$1" >/dev/null 2>&1; }

# 读一次 iw link，单独抽出来便于集成测试替换。
read_iw_link() { iw dev "${1:-}" link 2>/dev/null; }

# 只盯无线接口；默认路由走有线时不归本看门狗管。
is_wireless_interface() {
  local ifc="${1:-}"
  [ -n "$ifc" ] || return 1
  [ -d "$SYSFS_NET/$ifc/wireless" ] || [ -e "$SYSFS_NET/$ifc/phy80211" ]
}

uptime_seconds() {
  if [ -r /proc/uptime ]; then
    cut -d' ' -f1 /proc/uptime 2>/dev/null | cut -d. -f1
  else
    echo 0
  fi
}

# 是否存在交互式登录。有 pts/ 时 L1 和 L2 都不动作。
interactive_login_present() {
  who 2>/dev/null | grep -q 'pts/'
}

# 网卡驱动名（sysfs 解析出的目录 basename），例如 wcn36xx / rtw88。
driver_of_interface() {
  local ifc="${1:-}" p
  [ -n "$ifc" ] || return 1
  p=$(readlink -f "$SYSFS_NET/$ifc/device/driver" 2>/dev/null) || return 1
  [ -n "$p" ] || return 1
  basename "$p"
}

# .99 上的惯例：所有 nmcli 调用固定 C locale 并吞掉 stderr。
nm() { LC_ALL=C nmcli "$@" 2>/dev/null; }

# =====================================================================
# 3. 纯函数：解析、分类、判定
#    判定函数只读写状态目录与持久目录，不调用 iw / nmcli / date / who。
# =====================================================================

# 从 `iw dev <IF> link` 的文本解析字段，输出 KEY=VALUE。
# 真实输出里 `RX:` / `TX:` 是字节计数，不会与 `rx bitrate:` / `tx bitrate:` 混淆。
parse_iw_link() {
  awk '
    /^[[:space:]]*Connected to / { bssid = $3 }
    /^[[:space:]]*signal:/      { sig = $2 }
    /^[[:space:]]*tx bitrate:/  { tx = $3; has_tx = 1 }
    /^[[:space:]]*rx bitrate:/  { rx = $3 }
    END {
      printf "BSSID=%s\n", bssid
      printf "SIGNAL=%s\n", sig
      printf "TX=%s\n", tx
      printf "RX=%s\n", rx
      printf "HAS_TX=%d\n", has_tx + 0
      printf "CONNECTED=%d\n", (bssid != "" ? 1 : 0)
    }'
}

# 分类：good / bad / ignore。
# bad    = tx <= BAD_TX_MAX 且 signal >= BAD_SIGNAL_MIN
# good   = tx >= GOOD_TX_MIN
# 其余（含 tx 行缺失、数值异常）忽略。
classify_sample() {
  local tx="${1:-}" sig="${2:-}"
  if [ -z "$tx" ] || [ -z "$sig" ]; then
    echo "ignore"
    return 0
  fi
  awk -v tx="$tx" -v sig="$sig" \
      -v bad_tx="$BAD_TX_MAX" -v good_tx="$GOOD_TX_MIN" -v bad_sig="$BAD_SIGNAL_MIN" '
    BEGIN {
      if (tx !~ /^-?[0-9]+([.][0-9]+)?$/ || sig !~ /^-?[0-9]+([.][0-9]+)?$/) {
        print "ignore"; exit
      }
      tx += 0; sig += 0
      if (tx <= bad_tx && sig >= bad_sig) { print "bad"; exit }
      if (tx >= good_tx)                  { print "good"; exit }
      print "ignore"
    }'
}

# BSSID 转文件名安全串：去掉冒号，只留十六进制。结果放在 _BK。
_BK=""
bssid_key() {
  local b="${1:-}"
  b="${b//:/}"
  b="${b//[!0-9A-Fa-f]/}"
  _BK="$b"
}

pending_file() { printf '%s/pending_verify' "$DATA_DIR"; }

# ---- 易失状态：每个键一个单行文件 ----

ST_IFACE=""
ST_BSSID=""
ST_DRIVER=""
ST_BAD=0
ST_GOOD=0
ST_LEVEL=0
ST_LAST_L1_UP=0
ST_LAST_L2_UP=0
ST_LAST_HB_UP=0

state_read() {
  _SV=""
  if [ -r "$RUN_DIR/$1" ]; then
    IFS= read -r _SV < "$RUN_DIR/$1" || true
  fi
}

state_write() {
  printf '%s\n' "$2" > "$RUN_DIR/$1" 2>/dev/null || true
}

read_state_int() {
  local line=""
  if [ -r "$RUN_DIR/$1" ]; then
    IFS= read -r line < "$RUN_DIR/$1" || true
  fi
  to_int "$line"
}

load_state() {
  state_read IFACE;   ST_IFACE="$_SV"
  state_read BSSID;   ST_BSSID="$_SV"
  state_read DRIVER;  ST_DRIVER="$_SV"
  read_state_int BAD_COUNT;              ST_BAD="$_INT"
  read_state_int GOOD_COUNT;             ST_GOOD="$_INT"
  read_state_int ACTION_LEVEL;           ST_LEVEL="$_INT"
  read_state_int LAST_L1_UPTIME;         ST_LAST_L1_UP="$_INT"
  read_state_int LAST_L2_UPTIME;         ST_LAST_L2_UP="$_INT"
  read_state_int LAST_HEARTBEAT_UPTIME;  ST_LAST_HB_UP="$_INT"
}

save_state() {
  state_write IFACE "$ST_IFACE"
  state_write BSSID "$ST_BSSID"
  state_write DRIVER "$ST_DRIVER"
  state_write BAD_COUNT "$ST_BAD"
  state_write GOOD_COUNT "$ST_GOOD"
  state_write ACTION_LEVEL "$ST_LEVEL"
  state_write LAST_L1_UPTIME "$ST_LAST_L1_UP"
  state_write LAST_L2_UPTIME "$ST_LAST_L2_UP"
  state_write LAST_HEARTBEAT_UPTIME "$ST_LAST_HB_UP"
}

# ---- 持久状态：基线 / 退避 / 重启验证 / 重启历史 ----

PENDING_BSSID=""
PENDING_EPOCH=0
PENDING_EVENT=""
PENDING_ACTIVE=0
# 备用网卡本轮是否验证了 pending（由 run_tick 在 decide 前设置）。
SECONDARY_VERIFIED_BSSID=""

read_pending_file() {
  PENDING_BSSID=""
  PENDING_EPOCH=0
  PENDING_ACTIVE=0
  [ -r "$(pending_file)" ] || return 0
  local a="" b=""
  IFS=' ' read -r a b < "$(pending_file)" || true
  PENDING_BSSID="${a:-}"
  to_int "${b:-0}"
  PENDING_EPOCH=$_INT
  PENDING_ACTIVE=1
}

archive_pending() {
  mv -f "$(pending_file)" "$(pending_file).last" 2>/dev/null || true
  PENDING_ACTIVE=0
}

# 该 BSSID 在最近 GOOD_RECENT_HOURS 内是否出现过好样本。
# 时钟无效时无法判断，一律按“没有基线”处理（安全）。
baseline_recent() {
  local bssid="${1:-}" f epoch age
  [ -n "$bssid" ] || return 1
  [ "${CTX_CLOCK_OK:-0}" = "1" ] || return 1
  bssid_key "$bssid"
  f="$DATA_DIR/good-$_BK"
  [ -r "$f" ] || return 1
  epoch=""
  IFS= read -r epoch < "$f" || true
  to_int "$epoch"
  epoch=$_INT
  [ "$epoch" -gt 0 ] || return 1
  age=$((CTX_NOW - epoch))
  [ "$age" -lt 0 ] && age=0
  [ "$age" -le $((GOOD_RECENT_HOURS * 3600)) ]
}

# 好样本写基线。同一 BSSID 10 分钟内不重复写，省 eMMC。
record_good_baseline() {
  local bssid="${1:-}" f epoch age
  [ -n "$bssid" ] || return 0
  [ "${CTX_CLOCK_OK:-0}" = "1" ] || return 0
  bssid_key "$bssid"
  f="$DATA_DIR/good-$_BK"
  epoch=0
  if [ -r "$f" ]; then
    IFS= read -r epoch < "$f" || true
  fi
  to_int "$epoch"
  epoch=$_INT
  if [ "$epoch" -gt 0 ]; then
    age=$((CTX_NOW - epoch))
    [ "$age" -lt 0 ] && age=0
    [ "$age" -lt 600 ] && return 0
  fi
  printf '%s\n' "$CTX_NOW" > "$f.tmp.$$" 2>/dev/null && mv -f "$f.tmp.$$" "$f" 2>/dev/null
}

# 退避是否仍然有效。epoch 为 0 表示写入时时钟无效：时钟恢复后重新起算。
backoff_active() {
  local bssid="${1:-}" f epoch age
  [ -n "$bssid" ] || return 1
  bssid_key "$bssid"
  f="$DATA_DIR/backoff-$_BK"
  [ -r "$f" ] || return 1
  epoch=""
  IFS= read -r epoch < "$f" || true
  to_int "$epoch"
  epoch=$_INT
  if [ "$epoch" -eq 0 ]; then
    if [ "${CTX_CLOCK_OK:-0}" = "1" ]; then
      printf '%s\n' "$CTX_NOW" > "$f.tmp.$$" 2>/dev/null && mv -f "$f.tmp.$$" "$f" 2>/dev/null
    fi
    return 0
  fi
  [ "${CTX_CLOCK_OK:-0}" = "1" ] || return 0
  age=$((CTX_NOW - epoch))
  [ "$age" -lt 0 ] && age=0
  if [ "$age" -ge $((BACKOFF_HOURS * 3600)) ]; then
    bssid_key "$bssid"
    mv -f "$DATA_DIR/backoff-$_BK" "$DATA_DIR/backoff-$_BK.last" 2>/dev/null || true
    mv -f "$DATA_DIR/backoff-notice-$_BK" "$DATA_DIR/backoff-notice-$_BK.last" 2>/dev/null || true
    return 1
  fi
  return 0
}

baseline_label() {
  local bssid="${1:-}" f epoch age
  if [ "${CTX_CLOCK_OK:-0}" != "1" ]; then
    echo "clock-invalid"
    return 0
  fi
  [ -n "$bssid" ] || { echo "none"; return 0; }
  bssid_key "$bssid"
  f="$DATA_DIR/good-$_BK"
  [ -r "$f" ] || { echo "none"; return 0; }
  epoch=""
  IFS= read -r epoch < "$f" || true
  to_int "$epoch"
  epoch=$_INT
  [ "$epoch" -gt 0 ] || { echo "none"; return 0; }
  age=$((CTX_NOW - epoch))
  [ "$age" -lt 0 ] && age=0
  if [ "$age" -le $((GOOD_RECENT_HOURS * 3600)) ]; then
    echo "recent"
  else
    echo "stale"
  fi
}

backoff_label() {
  local bssid="${1:-}" f epoch age
  [ -n "$bssid" ] || { echo "none"; return 0; }
  bssid_key "$bssid"
  f="$DATA_DIR/backoff-$_BK"
  [ -r "$f" ] || { echo "none"; return 0; }
  epoch=""
  IFS= read -r epoch < "$f" || true
  to_int "$epoch"
  epoch=$_INT
  if [ "$epoch" -eq 0 ] || [ "${CTX_CLOCK_OK:-0}" != "1" ]; then
    echo "active"
    return 0
  fi
  age=$((CTX_NOW - epoch))
  [ "$age" -lt 0 ] && age=0
  if [ "$age" -ge $((BACKOFF_HOURS * 3600)) ]; then
    echo "expired"
  else
    echo "active"
  fi
}

write_backoff() {
  local bssid="${1:-}" f epoch=0
  [ -n "$bssid" ] || return 0
  [ "${CTX_CLOCK_OK:-0}" = "1" ] && epoch="${CTX_NOW:-0}"
  bssid_key "$bssid"
  f="$DATA_DIR/backoff-$_BK"
  printf '%s\n' "$epoch" > "$f.tmp.$$" 2>/dev/null && mv -f "$f.tmp.$$" "$f" 2>/dev/null
}

# 重启历史：每次重启一个单行文件 reboot-<epoch>，内容为 epoch。
reboot_history_last() {
  local f v last=0
  for f in "$DATA_DIR"/reboot-*; do
    [ -f "$f" ] || continue
    case "$f" in *.last) continue ;; esac
    v=""
    IFS= read -r v < "$f" || true
    to_int "${v:-0}"
    v=$_INT
    [ "$v" -gt "$last" ] && last="$v"
  done
  printf '%s\n' "$last"
}

reboot_history_count_24h() {
  local f v lo c=0
  lo=$((CTX_NOW - 86400))
  for f in "$DATA_DIR"/reboot-*; do
    [ -f "$f" ] || continue
    case "$f" in *.last) continue ;; esac
    v=""
    IFS= read -r v < "$f" || true
    to_int "${v:-0}"
    v=$_INT
    if [ "$v" -ge "$lo" ] && [ "$v" -le "$CTX_NOW" ]; then
      c=$((c + 1))
    fi
  done
  printf '%s\n' "$c"
}

# ---- 保险检查 ----

REBOOT_BLOCK_REASON=""

driver_allowed() {
  local d="${1:-}" item
  [ -n "$d" ] || return 1
  for item in $REBOOT_DRIVERS; do
    [ "$item" = "$d" ] && return 0
  done
  return 1
}

# 同一级别动作的冷却，用本次开机的单调 uptime。负差值按 0。
is_cooling() {
  local last delta
  to_int "${1:-0}"
  last=$_INT
  [ "$last" -gt 0 ] || return 1
  delta=$((CTX_UPTIME_SEC - last))
  [ "$delta" -lt 0 ] && delta=0
  [ "$delta" -lt $((ACTION_COOLDOWN_MIN * 60)) ]
}

# 自动重启保险 a ~ g（h=DRY_RUN 在 decide_tick 里作为最后一道）。
check_reboot_guards() {
  local last=0 cnt=0 age

  REBOOT_BLOCK_REASON=""

  # a. 总开关
  if [ "${ALLOW_REBOOT:-0}" != "1" ]; then
    REBOOT_BLOCK_REASON="allow-reboot-off"
    return 1
  fi

  # b. 系统时钟有效（无 RTC，未校时前 date 是 1970）
  to_int "${CTX_YEAR:-0}"
  if [ "$_INT" -lt 2024 ]; then
    REBOOT_BLOCK_REASON="clock-invalid"
    return 1
  fi

  # c. 开机时长足够
  to_int "${CTX_UPTIME_SEC:-0}"
  if [ "$_INT" -lt $((MIN_UPTIME_MIN * 60)) ]; then
    REBOOT_BLOCK_REASON="uptime-too-short"
    return 1
  fi

  # d. 没有交互式登录
  if [ "${CTX_LOGGED_IN:-0}" = "1" ]; then
    REBOOT_BLOCK_REASON="interactive-login"
    return 1
  fi

  # e. 距上一次自动重启足够久。跨重启只能靠墙钟历史。
  last=$(reboot_history_last)
  to_int "$last"
  last=$_INT
  if [ "$last" -gt 0 ]; then
    age=$((CTX_NOW - last))
    [ "$age" -lt 0 ] && age=0
    if [ "$age" -lt $((REBOOT_COOLDOWN_MIN * 60)) ]; then
      REBOOT_BLOCK_REASON="reboot-cooldown"
      return 1
    fi
  fi

  # f. 最近 24 小时次数未超限
  cnt=$(reboot_history_count_24h)
  to_int "$cnt"
  cnt=$_INT
  if [ "$cnt" -ge "$REBOOT_MAX_PER_DAY" ]; then
    REBOOT_BLOCK_REASON="reboot-daily-limit"
    return 1
  fi

  # g. 紧急开关
  if [ -e "$EMERGENCY_OFF" ]; then
    REBOOT_BLOCK_REASON="emergency-off"
    return 1
  fi

  return 0
}

emit_decision() {
  printf '%s\t%s\t%s\t%s\n' "$1" "$2" "$3" "${4:-0}"
}

# 处理上一次 L2 留下的 pending_verify：
#   - 本次开机该 BSSID 出现好样本 -> 重启有效，归档 pending；
#   - 从 WARMUP 结束起超过 VERIFY_MIN 仍无好样本 -> 重启无效，写退避。
# 验证窗口用本次开机的 uptime，不用墙钟（无 RTC 也可靠）。
process_pending_verify() {
  PENDING_EVENT=""

  # 备用网卡本轮已经验证过（BSSID 可能在另一块网卡上）。
  if [ -n "${SECONDARY_VERIFIED_BSSID:-}" ]; then
    PENDING_BSSID="$SECONDARY_VERIFIED_BSSID"
    PENDING_ACTIVE=0
    PENDING_EVENT="reboot-verified"
    return 0
  fi

  read_pending_file
  [ "$PENDING_ACTIVE" = "1" ] || return 0

  if [ "$S_CLASS" = "good" ] && [ "$S_BSSID" = "$PENDING_BSSID" ]; then
    archive_pending
    PENDING_EVENT="reboot-verified"
    return 0
  fi

  if [ "$CTX_UPTIME_SEC" -ge $(( (WARMUP_MIN + VERIFY_MIN) * 60 )) ]; then
    write_backoff "$PENDING_BSSID"
    # 已经记过“重启无效”，用通知标记压掉同一轮多余的退避日志。
    bssid_key "$PENDING_BSSID"
    printf '%s\n' "${CTX_NOW:-0}" > "$DATA_DIR/backoff-notice-$_BK" 2>/dev/null || true
    archive_pending
    PENDING_EVENT="reboot-ineffective"
  fi
}

# 纯判定：读取并写回状态，输出 "动作<TAB>原因<TAB>事件<TAB>动作时坏计数"。
# 约定输入（全局变量）：
#   S_IFACE S_BSSID S_SIGNAL S_TX S_RX S_CLASS S_DRIVER
#   CTX_NOW CTX_YEAR CTX_UPTIME_SEC CTX_LOGGED_IN CTX_CLOCK_OK
decide_tick() {
  local action="none" reason="bad" event="none" bad_now=0 first=0
  local verify_limit=$(( (WARMUP_MIN + VERIFY_MIN) * 60 ))

  load_state

  # 上一次重启的验证优先处理。
  process_pending_verify
  [ -n "$PENDING_EVENT" ] && event="$PENDING_EVENT"

  # BSSID 或接口变化 = 换网/漫游，计数全部重置。
  if [ "$ST_IFACE" != "$S_IFACE" ] || [ "$ST_BSSID" != "$S_BSSID" ]; then
    if [ -z "$ST_IFACE" ] && [ -z "$ST_BSSID" ]; then
      first=1
    fi
    ST_IFACE="$S_IFACE"
    ST_BSSID="$S_BSSID"
    ST_DRIVER="$S_DRIVER"
    ST_BAD=0
    ST_GOOD=0
    ST_LEVEL=0
    ST_LAST_L1_UP=0
    ST_LAST_L2_UP=0
    if [ "$event" = "none" ]; then
      if [ "$first" = "1" ]; then
        event="init"
      else
        event="reset"
      fi
    fi
  fi
  ST_DRIVER="$S_DRIVER"

  # 开机热身：只采样写状态，不计数、不动作。
  if [ "$CTX_UPTIME_SEC" -lt $((WARMUP_MIN * 60)) ]; then
    reason="warmup"
    save_state
    emit_decision "none" "$reason" "$event" 0
    return 0
  fi

  case "$S_CLASS" in
    ignore|skip)
      reason="ignore"
      save_state
      emit_decision "none" "$reason" "$event" 0
      return 0
      ;;

    good)
      # 好样本是“这个 BSSID 健康”的证据，刷新基线。
      record_good_baseline "$S_BSSID"
      ST_GOOD=$((ST_GOOD + 1))
      if [ "$ST_LEVEL" -gt 0 ]; then
        # 动作后必须连续 RECOVER_TICKS 个好样本才算恢复；
        # 只出现一两个好样本时坏计数保持不清零（防假恢复）。
        if [ "$ST_GOOD" -ge "$RECOVER_TICKS" ]; then
          ST_BAD=0
          ST_GOOD=0
          ST_LEVEL=0
          ST_LAST_L1_UP=0
          ST_LAST_L2_UP=0
          [ "$event" = "none" ] && event="recovered"
          reason="recovered"
        else
          reason="good-after-action"
        fi
      else
        if [ "$ST_GOOD" -ge "$GOOD_TICKS" ]; then
          ST_BAD=0
        fi
        reason="good"
      fi
      save_state
      emit_decision "none" "$reason" "$event" 0
      return 0
      ;;

    bad)
      ST_GOOD=0
      ;;

    *)
      reason="unknown-class"
      save_state
      emit_decision "none" "$reason" "$event" 0
      return 0
      ;;
  esac

  # ---- 以下是坏样本 ----

  # 刚重启过、还在验证窗口内：只观察，不计数也不动作。
  if [ "$PENDING_ACTIVE" = "1" ] && [ -n "$PENDING_BSSID" ] && [ "$S_BSSID" = "$PENDING_BSSID" ] \
     && [ "$CTX_UPTIME_SEC" -lt "$verify_limit" ]; then
    reason="verify-wait"
    save_state
    emit_decision "none" "$reason" "$event" 0
    return 0
  fi

  # 退避期内该 BSSID 不做任何动作；用持久标记保证只记录一次。
  if backoff_active "$S_BSSID"; then
    bssid_key "$S_BSSID"
    if [ -e "$DATA_DIR/backoff-notice-$_BK" ]; then
      reason="backoff-silent"
    else
      printf '%s\n' "${CTX_NOW:-0}" > "$DATA_DIR/backoff-notice-$_BK" 2>/dev/null || true
      reason="backoff"
    fi
    save_state
    emit_decision "none" "$reason" "$event" 0
    return 0
  fi

  # 相对基线：会话尚未建立（还没有坏样本、也没动作过）时，
  # 必须证明这个 BSSID 最近健康过，否则不计数。只在心跳里体现。
  if [ "$ST_BAD" -eq 0 ] && [ "$ST_LEVEL" -eq 0 ] && ! baseline_recent "$S_BSSID"; then
    reason="no-baseline"
    save_state
    emit_decision "none" "$reason" "$event" 0
    return 0
  fi

  ST_BAD=$((ST_BAD + 1))
  bad_now=$ST_BAD

  if [ "$ST_LEVEL" -eq 0 ]; then
    if [ "$ST_BAD" -ge "$BAD_TICKS" ]; then
      if is_cooling "$ST_LAST_L1_UP"; then
        reason="cool-down"
      elif [ "${CTX_LOGGED_IN:-0}" = "1" ]; then
        # 有人 SSH 在线时不重连，只记录一次（靠冷却节流）。
        ST_BAD=0
        ST_LAST_L1_UP="$CTX_UPTIME_SEC"
        reason="interactive-login-l1"
      else
        action="l1"
        ST_LEVEL=1
        ST_BAD=0
        ST_LAST_L1_UP="$CTX_UPTIME_SEC"
        if [ "${DRY_RUN:-0}" = "1" ]; then
          reason="dry-run"
        else
          reason="ok"
        fi
      fi
    else
      reason="bad"
    fi

  elif [ "$ST_LEVEL" -eq 1 ]; then
    if [ "$ST_BAD" -ge "$RECHECK_TICKS" ]; then
      if ! driver_allowed "$S_DRIVER"; then
        # 非白名单驱动：只记录“无可用自动恢复手段”，绝不整机重启。
        if is_cooling "$ST_LAST_L2_UP"; then
          reason="cool-down"
        else
          action="blocked"
          reason="driver-not-allowed:${S_DRIVER:-unknown}"
          ST_LAST_L2_UP="$CTX_UPTIME_SEC"
        fi
      elif is_cooling "$ST_LAST_L2_UP"; then
        reason="cool-down"
      elif ! check_reboot_guards; then
        action="blocked"
        reason="$REBOOT_BLOCK_REASON"
        ST_LAST_L2_UP="$CTX_UPTIME_SEC"
      elif [ "${DRY_RUN:-0}" = "1" ]; then
        # h. DRY_RUN：保险通过也不重启，只记录“将要执行”。
        action="l2"
        reason="dry-run"
        ST_LEVEL=2
        ST_LAST_L2_UP="$CTX_UPTIME_SEC"
      else
        action="l2"
        reason="ok"
        ST_LEVEL=2
        ST_LAST_L2_UP="$CTX_UPTIME_SEC"
      fi
    else
      reason="recheck"
    fi

  else
    # DRY_RUN 下 L2 已经记录过，或真实重启正在发生；不再重复动作。
    reason="already-handled"
  fi

  save_state
  emit_decision "$action" "$reason" "$event" "$bad_now"
}

# =====================================================================
# 4. 系统访问：路由、iw、锁
# =====================================================================

# 从默认路由解析出接口（取第一条，即实际在用的接口）。
route_interface() {
  local route
  route=$(ip route show default 2>/dev/null | head -n 1)
  [ -n "$route" ] || return 1
  printf '%s\n' "$route" | sed -n 's/.* dev \([^ ]*\).*/\1/p'
}

# 全局的 link 解析结果。
LINK_BSSID=""
LINK_SIGNAL=""
LINK_TX=""
LINK_RX=""
LINK_HAS_TX=0
LINK_CONNECTED=0

load_link_fields() {
  LINK_BSSID=""; LINK_SIGNAL=""; LINK_TX=""; LINK_RX=""
  LINK_HAS_TX=0; LINK_CONNECTED=0
  local k v
  while IFS='=' read -r k v; do
    case "$k" in
      BSSID)     LINK_BSSID="$v" ;;
      SIGNAL)    LINK_SIGNAL="$v" ;;
      TX)        LINK_TX="$v" ;;
      RX)        LINK_RX="$v" ;;
      HAS_TX)    LINK_HAS_TX="$v" ;;
      CONNECTED) LINK_CONNECTED="$v" ;;
    esac
  done < <(printf '%s\n' "${1:-}" | parse_iw_link)
}

LOCK_MODE=""

# 备用无线网卡每轮只采样一次，做两件事：
#   1. 好样本写基线（这样它将来成为主路径时不会因为 no-baseline 不动作）；
#   2. 如果它的 BSSID 正好是 pending 的，归档 pending 并报告 reboot-verified。
# 不计数、不动作、不写易失状态、不写日志（reboot-verified 由 handle_event 统一记）。
sample_secondary_interfaces() {
  local primary="${1:-}" d ifc
  SECONDARY_VERIFIED_BSSID=""

  for d in "$SYSFS_NET"/*; do
    [ -e "$d" ] || continue
    ifc="${d##*/}"
    [ "$ifc" = "$primary" ] && continue
    is_wireless_interface "$ifc" || continue

    load_link_fields "$(read_iw_link "$ifc" || true)"
    [ "$LINK_CONNECTED" = "1" ] || continue
    [ "$LINK_HAS_TX" = "1" ] || continue
    [ "$(classify_sample "$LINK_TX" "$LINK_SIGNAL")" = "good" ] || continue

    record_good_baseline "$LINK_BSSID"
    if [ -n "${PENDING_BSSID_LOG:-}" ] && [ "$LINK_BSSID" = "$PENDING_BSSID_LOG" ] \
       && [ -r "$(pending_file)" ]; then
      archive_pending
      SECONDARY_VERIFIED_BSSID="$LINK_BSSID"
    fi
  done
}

# 优先 flock；没有 flock 时用 mkdir 原子锁，并清理僵尸锁。
acquire_lock() {
  mkdir -p "$RUN_DIR" 2>/dev/null || return 1

  if command -v flock >/dev/null 2>&1; then
    exec 9>"$RUN_DIR/lock" 2>/dev/null || return 1
    if flock -n 9 2>/dev/null; then
      LOCK_MODE="flock"
      return 0
    fi
    return 1
  fi

  if mkdir "$RUN_DIR/lock.d" 2>/dev/null; then
    printf '%s\n' "$$" > "$RUN_DIR/lock.d/pid" 2>/dev/null || true
    LOCK_MODE="mkdir"
    return 0
  fi

  local old_pid=""
  if [ -r "$RUN_DIR/lock.d/pid" ]; then
    old_pid=$(cat "$RUN_DIR/lock.d/pid" 2>/dev/null || true)
  fi
  if [ -n "$old_pid" ] && ! kill -0 "$old_pid" 2>/dev/null; then
    # 锁持有者已死，把旧锁挪走（不直接删）再抢。
    mv "$RUN_DIR/lock.d" "$RUN_DIR/lock.d.stale.$$" 2>/dev/null || return 1
    if mkdir "$RUN_DIR/lock.d" 2>/dev/null; then
      printf '%s\n' "$$" > "$RUN_DIR/lock.d/pid" 2>/dev/null || true
      LOCK_MODE="mkdir"
      return 0
    fi
  fi
  return 1
}

cleanup_lock() {
  if [ "${LOCK_MODE:-}" = "mkdir" ]; then
    rm -rf "$RUN_DIR/lock.d" 2>/dev/null || true
  fi
}

# 未连接时清空易失状态；原状态挪到 cleared/ 备查。
clear_state_if_present() {
  local old_iface old_bssid k
  state_read IFACE
  old_iface="$_SV"
  state_read BSSID
  old_bssid="$_SV"
  [ -n "$old_iface$old_bssid" ] || return 0
  mkdir -p "$RUN_DIR/cleared" 2>/dev/null || true
  for k in IFACE BSSID DRIVER BAD_COUNT GOOD_COUNT ACTION_LEVEL \
           LAST_L1_UPTIME LAST_L2_UPTIME LAST_HEARTBEAT_UPTIME; do
    [ -f "$RUN_DIR/$k" ] && mv -f "$RUN_DIR/$k" "$RUN_DIR/cleared/$k" 2>/dev/null
  done
  log "未连接：已清空看门狗状态（原 iface=${old_iface:-?} bssid=${old_bssid:-?}）"
}

# =====================================================================
# 5. 动作执行（L1 重连 / L2 重启 / 被拦）
# =====================================================================

handle_event() {
  local event="${1:-}" reason="${2:-}"
  case "$event" in
    init)
      log "开始监控：iface=$S_IFACE bssid=$S_BSSID signal=$S_SIGNAL tx=$S_TX rx=$S_RX driver=${S_DRIVER:-unknown}（$reason）"
      ;;
    reset)
      log "监控目标变化：iface=$S_IFACE bssid=$S_BSSID，计数已重置"
      ;;
    recovered)
      log "已恢复：连续 $RECOVER_TICKS 个好样本，动作级别与坏计数清零（iface=$S_IFACE bssid=$S_BSSID signal=$S_SIGNAL tx=$S_TX rx=$S_RX）"
      ;;
    reboot-verified)
      log "重启有效：BSSID ${PENDING_BSSID_LOG:-?} 在验证窗口内出现好样本，已清除 pending_verify"
      ;;
    reboot-ineffective)
      log "重启无效：BSSID ${PENDING_BSSID_LOG:-?} 在 ${VERIFY_MIN} 分钟内未出现好样本，进入退避 ${BACKOFF_HOURS} 小时"
      ;;
  esac
}

# 非动作的提示日志（只在需要时写一条）。
handle_note() {
  local reason="${1:-}"
  case "$reason" in
    interactive-login-l1)
      log "检测到 pts/ 交互式登录，跳过 L1 重连（有人在线时不动作）。iface=$S_IFACE bssid=$S_BSSID signal=$S_SIGNAL tx=$S_TX rx=$S_RX"
      ;;
    backoff)
      log "BSSID $S_BSSID 处于自动重启退避期，跳过所有动作（不再重复记录）"
      ;;
  esac
}

# systemctl reboot 之后进程理论上已被终止。如果 15 秒后还活着，说明重启
# 没生效：记错误日志，并把易失的动作级别与坏计数归零，让以后还能重新走阶梯。
# 跨重启的 6 小时冷却和每日次数保险仍然有效，不会因此立刻重试。
reset_after_failed_reboot() {
  load_state
  state_write ACTION_LEVEL 0
  state_write BAD_COUNT 0
  # 重启没发生，pending_verify 不能留给下一轮去“验证”。
  archive_pending
  log "错误：systemctl reboot 后 15 秒进程仍在运行，重启未生效；ACTION_LEVEL 与 BAD_COUNT 已归零、pending_verify 已归档（跨重启冷却与次数保险仍有效）"
}

handle_action() {
  local action="${1:-}" reason="${2:-}" bad_now="${3:-0}"
  local metrics con now

  metrics="iface=$S_IFACE bssid=$S_BSSID signal=$S_SIGNAL tx=$S_TX rx=$S_RX driver=${S_DRIVER:-unknown}"

  case "$action" in
    l1)
      # 连接名一律从 nmcli 取；-t 输出里的 \: 需要还原。
      con=$(nm -g GENERAL.CONNECTION device show "$S_IFACE" | head -n 1)
      con="${con//\\\\:/:}"

      if [ "${CTX_LOGGED_IN:-0}" = "1" ]; then
        log "检测到交互式登录，取消 L1 重连。$metrics"
        return 0
      fi

      if [ "$reason" = "dry-run" ]; then
        log "DRY_RUN：将执行 L1 重连（nmcli con down/up ${con:-?}），$metrics bad=$bad_now（未执行）"
        return 0
      fi

      log "L1 重连：conn=${con:-?} $metrics bad=$bad_now"
      if [ -z "$con" ] || [ "$con" = "--" ]; then
        log "错误：取不到连接名，L1 重连无法执行"
        return 1
      fi
      nm con down "$con" >/dev/null 2>&1 || log "错误：nmcli con down $con 失败"
      sleep 2
      nm con up "$con" >/dev/null 2>&1 || log "错误：nmcli con up $con 失败"
      ;;

    l2)
      if [ "$reason" = "dry-run" ]; then
        log "DRY_RUN：将执行 L2 自动重启（systemctl reboot），$metrics bad=$bad_now uptime=${CTX_UPTIME_SEC}s（未执行）"
        return 0
      fi

      log "L2 自动重启：$metrics bad=$bad_now uptime=${CTX_UPTIME_SEC}s；原因：信号正常但 tx 卡在最低档，L1 重连无效，驱动 ${S_DRIVER:-unknown} 在重启白名单内"

      now=$(date +%s)
      mkdir -p "$DATA_DIR" 2>/dev/null || true
      # 重启后验证用：BSSID + 重启时刻。
      printf '%s %s\n' "$S_BSSID" "$now" > "$(pending_file)" 2>/dev/null \
        || log "错误：无法写入 $(pending_file)"
      # 每次重启一个单行文件，供冷却与 24 小时次数保险使用。
      printf '%s\n' "$now" > "$DATA_DIR/reboot-$now" 2>/dev/null \
        || log "错误：无法写入重启历史 $DATA_DIR/reboot-$now"
      sync
      systemctl reboot >/dev/null 2>&1 || log "错误：systemctl reboot 失败"
      sleep 15
      reset_after_failed_reboot
      ;;

    blocked)
      case "$reason" in
        driver-not-allowed:*)
          log "L2 不可用：驱动 ${reason#driver-not-allowed:} 不在 REBOOT_DRIVERS（$REBOOT_DRIVERS）中；已尝试 L1 重连仍差，无可用自动恢复手段。$metrics bad=$bad_now"
          ;;
        *)
          log "L2 重启被拦：$reason。$metrics bad=$bad_now uptime=${CTX_UPTIME_SEC}s"
          ;;
      esac
      ;;
  esac
}

maybe_heartbeat() {
  local event="${1:-}" interval
  load_state
  interval=$((HEARTBEAT_MIN * 60))

  # init 日志本身就是第一条摘要，直接记下心跳基准，避免重复写。
  if [ "$event" = "init" ]; then
    ST_LAST_HB_UP="$CTX_UPTIME_SEC"
    save_state
    return 0
  fi

  if [ "$ST_LAST_HB_UP" -gt 0 ] \
     && [ "$CTX_UPTIME_SEC" -ge "$ST_LAST_HB_UP" ] \
     && [ $((CTX_UPTIME_SEC - ST_LAST_HB_UP)) -lt "$interval" ]; then
    return 0
  fi

  log "心跳：iface=$S_IFACE bssid=$S_BSSID signal=$S_SIGNAL tx=$S_TX rx=$S_RX bad=$ST_BAD good=$ST_GOOD level=$ST_LEVEL driver=${S_DRIVER:-unknown} baseline=$(baseline_label "$S_BSSID") backoff=$(backoff_label "$S_BSSID")"
  ST_LAST_HB_UP="$CTX_UPTIME_SEC"
  save_state
}

# =====================================================================
# 6. 一次 tick
# =====================================================================

run_tick() {
  local iface class driver out action reason event bad_now

  ensure_dirs

  if ! acquire_lock; then
    # 上一轮还没跑完，本轮直接放弃。
    exit 0
  fi
  trap cleanup_lock EXIT

  RUN_TS=$(date '+%F %T')
  rotate_log

  if ! have_command ip; then
    log "错误：找不到 ip 命令"
    exit 1
  fi

  iface=$(route_interface) || exit 0
  [ -n "$iface" ] || exit 0

  # 只盯无线接口；默认路由走有线时不归本看门狗管。
  if ! is_wireless_interface "$iface"; then
    exit 0
  fi

  if ! have_command iw; then
    log "错误：找不到 iw 命令"
    exit 1
  fi

  load_link_fields "$(read_iw_link "$iface" || true)"

  if [ "$LINK_CONNECTED" != "1" ]; then
    # 连不连得上由 NM 和 wifi-autopick 负责，本看门狗只清状态。
    clear_state_if_present
    exit 0
  fi

  # tx bitrate 行缺失：本轮样本作废，不计数。
  if [ "$LINK_HAS_TX" != "1" ]; then
    exit 0
  fi

  class=$(classify_sample "$LINK_TX" "$LINK_SIGNAL")

  # 读数坏时，等 2 秒再读一次；两次都坏才算一个坏样本。
  # 不做 ping 探测：实测健康状态下 ping 网关 100% 丢包，不能当健康信号。
  if [ "$class" = "bad" ]; then
    sleep 2
    load_link_fields "$(read_iw_link "$iface" || true)"

    if [ "$LINK_CONNECTED" != "1" ]; then
      clear_state_if_present
      exit 0
    fi
    if [ "$LINK_HAS_TX" != "1" ]; then
      exit 0
    fi

    class=$(classify_sample "$LINK_TX" "$LINK_SIGNAL")
    if [ "$class" = "ignore" ]; then
      # 第二次读数不再是坏样本，但也不是明确好样本：本轮忽略。
      exit 0
    fi
  fi

  driver=$(driver_of_interface "$iface" 2>/dev/null || true)

  S_IFACE="$iface"
  S_BSSID="$LINK_BSSID"
  S_SIGNAL="$LINK_SIGNAL"
  S_TX="$LINK_TX"
  S_RX="$LINK_RX"
  S_CLASS="$class"
  S_DRIVER="${driver:-}"

  to_int "$(now_epoch)"
  CTX_NOW=$_INT
  to_int "$(current_year)"
  CTX_YEAR=$_INT
  if [ "$CTX_YEAR" -ge 2024 ]; then
    CTX_CLOCK_OK=1
  else
    CTX_CLOCK_OK=0
  fi
  to_int "$(uptime_seconds)"
  CTX_UPTIME_SEC=$_INT
  CTX_LOGGED_IN=0
  if interactive_login_present; then
    CTX_LOGGED_IN=1
  fi

  # decide_tick 在命令替换的子 shell 里运行，先把 pending 的 BSSID 留一份
  # 给父进程写“重启有效/无效”日志用。
  read_pending_file
  PENDING_BSSID_LOG="$PENDING_BSSID"

  # 备用网卡只写基线 / 验证 pending，不参与计数和动作。
  sample_secondary_interfaces "$iface"

  out=$(decide_tick)
  action=""; reason=""; event=""; bad_now=0
  IFS=$'\t' read -r action reason event bad_now <<< "$out"

  handle_event "$event" "$reason"
  handle_note "$reason"
  handle_action "$action" "$reason" "$bad_now"
  maybe_heartbeat "$event"
}

# =====================================================================
# 7. status 与帮助
# =====================================================================

show_status() {
  local k f
  printf '== WiFi 掉速看门狗 ==\n'
  printf '运行时状态：%s\n' "$RUN_DIR"
  for k in IFACE BSSID DRIVER BAD_COUNT GOOD_COUNT ACTION_LEVEL \
           LAST_L1_UPTIME LAST_L2_UPTIME LAST_HEARTBEAT_UPTIME; do
    state_read "$k"
    printf '%s=%s\n' "$k" "$_SV"
  done

  printf '\n持久状态：%s\n' "$DATA_DIR"
  if [ -d "$DATA_DIR" ]; then
    for f in "$DATA_DIR"/*; do
      [ -f "$f" ] || continue
      printf '%s: %s\n' "$(basename "$f")" "$(head -n 1 "$f" 2>/dev/null)"
    done
  else
    printf '（目录不存在）\n'
  fi

  printf '\n== 最近 10 条日志（%s）==\n' "$LOG_FILE"
  if [ -r "$LOG_FILE" ]; then
    tail -n 10 "$LOG_FILE"
  else
    printf '（无日志）\n'
  fi
}

usage() {
  cat <<'EOF'
用法：wifi-watchdog.sh [命令]

命令：
  （无参数）     执行一次检查，由 systemd timer 每 60 秒调用
  status         打印运行时状态、持久状态与最近 10 条日志
  --self-test    运行内置自测（不需要真实网卡）
  --help         显示本帮助

配置：/etc/default/wifi-watchdog（环境变量），详见 README.md。
EOF
}

# =====================================================================
# 8. 自测
#    采样用真实 iw 输出夹具；判定只碰临时状态目录；不依赖 iw/nmcli/ip。
# =====================================================================

ST_PASS=0
ST_FAIL=0
ST_TMPROOT=""
T0=1760000000

check_eq() {
  local name="$1" expect="$2" actual="$3"
  if [ "$expect" = "$actual" ]; then
    ST_PASS=$((ST_PASS + 1))
    printf 'PASS  %s\n' "$name"
  else
    ST_FAIL=$((ST_FAIL + 1))
    printf 'FAIL  %s（期望：%s；实际：%s）\n' "$name" "$expect" "$actual"
  fi
}

state_val() {
  cat "$RUN_DIR/$1" 2>/dev/null || true
}

# 自测中的一次 tick：用 tx/signal 走真实的分类函数。
S_IFACE=""; S_BSSID=""; S_SIGNAL=""; S_TX=""; S_RX=""; S_CLASS=""; S_DRIVER=""
CTX_NOW=0; CTX_YEAR=0; CTX_UPTIME_SEC=0; CTX_LOGGED_IN=0; CTX_CLOCK_OK=0
LAST_ACTION=""; LAST_REASON=""; LAST_EVENT=""; LAST_BAD=0

test_tick() {
  local tx="$1" sig="$2" bssid="$3" drv="$4" now="$5" up="$6" logged="$7" year="$8"
  S_IFACE="wlan0"
  S_BSSID="$bssid"
  S_SIGNAL="$sig"
  S_TX="$tx"
  S_RX="39.0"
  S_CLASS=$(classify_sample "$tx" "$sig")
  S_DRIVER="$drv"
  CTX_NOW="$now"
  CTX_YEAR="$year"
  if [ "$year" -ge 2024 ]; then
    CTX_CLOCK_OK=1
  else
    CTX_CLOCK_OK=0
  fi
  CTX_UPTIME_SEC="$up"
  CTX_LOGGED_IN="$logged"

  local out
  out=$(decide_tick)
  IFS=$'\t' read -r LAST_ACTION LAST_REASON LAST_EVENT LAST_BAD <<< "$out"
}

test_reset_case() {
  rm -rf "$RUN_DIR" "$DATA_DIR" 2>/dev/null || true
  mkdir -p "$RUN_DIR" "$DATA_DIR" 2>/dev/null || true
  rm -f "$EMERGENCY_OFF" 2>/dev/null || true
  DRY_RUN=1
  ALLOW_REBOOT=1
  REBOOT_DRIVERS="wcn36xx"
  REBOOT_MAX_PER_DAY=2
  REBOOT_COOLDOWN_MIN=360
  MIN_UPTIME_MIN=30
  ACTION_COOLDOWN_MIN=10
  GOOD_RECENT_HOURS=72
  VERIFY_MIN=30
  BACKOFF_HOURS=24
}

test_seed_baseline() {
  local bssid="$1" epoch="$2"
  bssid_key "$bssid"
  printf '%s\n' "$epoch" > "$DATA_DIR/good-$_BK"
}

# 直接构造“L1 已完成、BAD_COUNT=2”的状态，用于逐条验证 L2 保险。
test_seed_l1() {
  local bssid="$1" drv="$2" now="$3" up="$4"
  test_reset_case
  test_seed_baseline "$bssid" "$now"
  state_write IFACE "wlan0"
  state_write BSSID "$bssid"
  state_write DRIVER "$drv"
  state_write BAD_COUNT "2"
  state_write GOOD_COUNT "0"
  state_write ACTION_LEVEL "1"
  state_write LAST_L1_UPTIME "$((up - 600))"
  state_write LAST_L2_UPTIME "0"
}

# 跑到 L1 完成（5 个坏样本），状态为 level=1、bad=0。
test_setup_level1() {
  local bssid="$1" drv="$2" t
  test_reset_case
  test_seed_baseline "$bssid" "$T0"
  t=0
  while [ "$t" -lt 5 ]; do
    test_tick "1.0" "-60" "$bssid" "$drv" $((T0 + t * 60)) 3600 0 2025
    t=$((t + 1))
  done
}

self_test() {
  local out fixture has_tx bssid drv f

  ST_TMPROOT=$(mktemp -d 2>/dev/null) || { printf '无法创建临时目录\n'; return 1; }
  trap 'rm -rf "${ST_TMPROOT:-}"' EXIT

  RUN_DIR="$ST_TMPROOT/run"
  DATA_DIR="$ST_TMPROOT/lib"
  LOG_FILE="$ST_TMPROOT/wifi-watchdog.log"
  EMERGENCY_OFF="$ST_TMPROOT/wifi-watchdog.off"
  SYSFS_NET="$ST_TMPROOT/sys"
  mkdir -p "$SYSFS_NET/wlx1/wireless" 2>/dev/null || true

  # 备用网卡夹具：只按接口名返回不同文本。
  TEST_SEC_LINK=""
  read_iw_link() {
    case "${1:-}" in
      wlx1) printf '%s\n' "$TEST_SEC_LINK" ;;
      *) return 1 ;;
    esac
  }

  printf '== WiFi 掉速看门狗自测 ==\n'

  # ---- 1. 真实 iw 输出解析 ----
  fixture='Connected to 14:d8:64:3b:8c:00 (on wlan0)
	SSID: WIFI-TEST1
	freq: 2412
	RX: 153296 bytes (817 packets)
	TX: 4383 bytes (37 packets)
	signal: -58 dBm
	rx bitrate: 1.0 MBit/s
	tx bitrate: 9.0 MBit/s
	bss flags:	short-slot-time / dtim period: 1 / beacon int: 100'
  out=$(printf '%s\n' "$fixture" | parse_iw_link)
  check_eq "1. 真实输出 BSSID" "14:d8:64:3b:8c:00" "$(printf '%s\n' "$out" | sed -n 's/^BSSID=//p')"
  check_eq "1. 真实输出 signal=-58" "-58" "$(printf '%s\n' "$out" | sed -n 's/^SIGNAL=//p')"
  check_eq "1. 真实输出 tx=9.0（rx 掉到 1.0 不影响）" "9.0" "$(printf '%s\n' "$out" | sed -n 's/^TX=//p')"
  check_eq "1. 真实输出 rx=1.0" "1.0" "$(printf '%s\n' "$out" | sed -n 's/^RX=//p')"
  check_eq "1. 真实输出 HAS_TX=1" "1" "$(printf '%s\n' "$out" | sed -n 's/^HAS_TX=//p')"
  check_eq "1. 真实输出 CONNECTED=1" "1" "$(printf '%s\n' "$out" | sed -n 's/^CONNECTED=//p')"
  check_eq "1. 真实输出分类为 good" "good" "$(classify_sample "9.0" "-58")"

  fixture='Connected to 14:d8:64:3b:8c:00 (on wlan0)
	signal: -58 dBm
	rx bitrate: 13.0 MBit/s MCS 1
	tx bitrate: 6.5 MBit/s MCS 0'
  out=$(printf '%s\n' "$fixture" | parse_iw_link)
  check_eq "1. 带 MCS 后缀 tx=6.5" "6.5" "$(printf '%s\n' "$out" | sed -n 's/^TX=//p')"
  check_eq "1. 带 MCS 后缀 rx=13.0" "13.0" "$(printf '%s\n' "$out" | sed -n 's/^RX=//p')"

  fixture='Connected to 14:d8:64:3b:8c:00 (on wlan0)
	signal: -60 dBm
	rx bitrate: 39.0 MBit/s'
  out=$(printf '%s\n' "$fixture" | parse_iw_link)
  has_tx=$(printf '%s\n' "$out" | sed -n 's/^HAS_TX=//p')
  check_eq "1. 缺少 tx 行时 HAS_TX=0" "0" "$has_tx"

  # ---- 2. 正常样本 ----
  test_reset_case
  test_tick "9.0" "-58" "AA:AA:AA:AA:AA:AA" "wcn36xx" "$T0" 3600 0 2025
  check_eq "2. 正常样本 tx=9.0 不动作" "none" "$LAST_ACTION"
  check_eq "2. 正常样本坏计数为 0" "0" "$(state_val BAD_COUNT)"
  check_eq "2. 正常样本写入基线" "$T0" "$(cat "$DATA_DIR/good-AAAAAAAAAAAA" 2>/dev/null)"

  # ---- 3. 弱信号低速率 ----
  test_reset_case
  test_tick "1.0" "-80" "AA:AA:AA:AA:AA:AA" "wcn36xx" "$T0" 3600 0 2025
  check_eq "3. 弱信号 tx=1.0 signal=-80 不动作" "none" "$LAST_ACTION"
  check_eq "3. 弱信号坏计数为 0" "0" "$(state_val BAD_COUNT)"

  # ---- 4. 相对基线 ----
  test_reset_case
  test_tick "1.0" "-60" "AA:AA:AA:AA:AA:AA" "wcn36xx" "$T0" 3600 0 2025
  check_eq "4. 无基线时坏样本不计数" "0" "$(state_val BAD_COUNT)"
  check_eq "4. 无基线原因为 no-baseline" "no-baseline" "$LAST_REASON"

  test_reset_case
  test_seed_baseline "AA:AA:AA:AA:AA:AA" $((T0 - 73 * 3600))
  test_tick "1.0" "-60" "AA:AA:AA:AA:AA:AA" "wcn36xx" "$T0" 3600 0 2025
  check_eq "4. 基线超过 72 小时不计数" "0" "$(state_val BAD_COUNT)"

  test_reset_case
  test_tick "1.0" "-60" "AA:AA:AA:AA:AA:AA" "wcn36xx" "$T0" 3600 0 1970
  check_eq "4. 时钟无效时基线不可信，不计数" "0" "$(state_val BAD_COUNT)"

  # ---- 5. 连续 5 个坏样本触发 L1 ----
  test_reset_case
  test_seed_baseline "AA:AA:AA:AA:AA:AA" "$T0"
  test_tick "1.0" "-60" "AA:AA:AA:AA:AA:AA" "wcn36xx" $((T0 + 0)) 3600 0 2025
  check_eq "5. 第 1 个坏样本不动作" "none" "$LAST_ACTION"
  test_tick "1.0" "-60" "AA:AA:AA:AA:AA:AA" "wcn36xx" $((T0 + 60)) 3600 0 2025
  test_tick "1.0" "-60" "AA:AA:AA:AA:AA:AA" "wcn36xx" $((T0 + 120)) 3600 0 2025
  test_tick "1.0" "-60" "AA:AA:AA:AA:AA:AA" "wcn36xx" $((T0 + 180)) 3600 0 2025
  check_eq "5. 第 4 个坏样本仍不动作" "none" "$LAST_ACTION"
  test_tick "1.0" "-60" "AA:AA:AA:AA:AA:AA" "wcn36xx" $((T0 + 240)) 3600 0 2025
  check_eq "5. 第 5 个坏样本触发 L1（DRY_RUN）" "l1" "$LAST_ACTION"
  check_eq "5. L1 原因为 dry-run" "dry-run" "$LAST_REASON"
  check_eq "5. L1 后动作级别为 1" "1" "$(state_val ACTION_LEVEL)"
  check_eq "5. L1 后坏计数清零" "0" "$(state_val BAD_COUNT)"
  check_eq "5. L1 冷却用 uptime 记录" "3600" "$(state_val LAST_L1_UPTIME)"

  # ---- 6. 登录时 L1 也不动作 ----
  test_reset_case
  test_seed_baseline "AA:AA:AA:AA:AA:AA" "$T0"
  local i
  i=0
  while [ "$i" -lt 4 ]; do
    test_tick "1.0" "-60" "AA:AA:AA:AA:AA:AA" "wcn36xx" $((T0 + i * 60)) 3600 1 2025
    i=$((i + 1))
  done
  test_tick "1.0" "-60" "AA:AA:AA:AA:AA:AA" "wcn36xx" $((T0 + 240)) 3600 1 2025
  check_eq "6. 有 pts 登录时 L1 不执行" "none" "$LAST_ACTION"
  check_eq "6. 登录跳过原因为 interactive-login-l1" "interactive-login-l1" "$LAST_REASON"
  check_eq "6. 登录跳过后坏计数清零" "0" "$(state_val BAD_COUNT)"
  check_eq "6. 登录跳过后动作级别仍为 0" "0" "$(state_val ACTION_LEVEL)"

  # ---- 7. L1 后 3 个坏样本 -> L2，逐条验证保险 ----
  test_seed_l1 "AA:AA:AA:AA:AA:AA" "wcn36xx" "$T0" 3600
  test_tick "1.0" "-60" "AA:AA:AA:AA:AA:AA" "wcn36xx" "$T0" 3600 0 2025
  check_eq "7. 全部保险通过（DRY_RUN）触发 L2" "l2" "$LAST_ACTION"
  check_eq "7. 全部保险通过（DRY_RUN）原因为 dry-run" "dry-run" "$LAST_REASON"
  check_eq "7. L2 后坏计数为 3" "3" "$(state_val BAD_COUNT)"

  # a. ALLOW_REBOOT=0
  test_seed_l1 "AA:AA:AA:AA:AA:AA" "wcn36xx" "$T0" 3600
  ALLOW_REBOOT=0
  test_tick "1.0" "-60" "AA:AA:AA:AA:AA:AA" "wcn36xx" "$T0" 3600 0 2025
  check_eq "7a. ALLOW_REBOOT=0 被拦" "allow-reboot-off" "$LAST_REASON"
  check_eq "7a. 被拦时动作为 blocked" "blocked" "$LAST_ACTION"

  # b. 时钟无效
  test_seed_l1 "AA:AA:AA:AA:AA:AA" "wcn36xx" "$T0" 3600
  test_tick "1.0" "-60" "AA:AA:AA:AA:AA:AA" "wcn36xx" "$T0" 3600 0 1970
  check_eq "7b. 时钟无效被拦" "clock-invalid" "$LAST_REASON"

  # c. 开机时长不足
  test_seed_l1 "AA:AA:AA:AA:AA:AA" "wcn36xx" "$T0" 600
  test_tick "1.0" "-60" "AA:AA:AA:AA:AA:AA" "wcn36xx" "$T0" 600 0 2025
  check_eq "7c. 开机 10 分钟被拦" "uptime-too-short" "$LAST_REASON"

  # d. 有交互式登录
  test_seed_l1 "AA:AA:AA:AA:AA:AA" "wcn36xx" "$T0" 3600
  test_tick "1.0" "-60" "AA:AA:AA:AA:AA:AA" "wcn36xx" "$T0" 3600 1 2025
  check_eq "7d. 有 pts 登录被拦" "interactive-login" "$LAST_REASON"

  # e. 距上次自动重启不足 6 小时
  test_seed_l1 "AA:AA:AA:AA:AA:AA" "wcn36xx" "$T0" 3600
  printf '%s\n' $((T0 - 60)) > "$DATA_DIR/reboot-$((T0 - 60))"
  test_tick "1.0" "-60" "AA:AA:AA:AA:AA:AA" "wcn36xx" "$T0" 3600 0 2025
  check_eq "7e. 重启冷却中（1 分钟前）被拦" "reboot-cooldown" "$LAST_REASON"

  # f. 最近 24 小时已自动重启 2 次
  test_seed_l1 "AA:AA:AA:AA:AA:AA" "wcn36xx" "$T0" 3600
  printf '%s\n' $((T0 - 7 * 3600)) > "$DATA_DIR/reboot-$((T0 - 7 * 3600))"
  printf '%s\n' $((T0 - 8 * 3600)) > "$DATA_DIR/reboot-$((T0 - 8 * 3600))"
  test_tick "1.0" "-60" "AA:AA:AA:AA:AA:AA" "wcn36xx" "$T0" 3600 0 2025
  check_eq "7f. 24 小时内 2 次达到上限被拦" "reboot-daily-limit" "$LAST_REASON"

  # g. 紧急开关
  test_seed_l1 "AA:AA:AA:AA:AA:AA" "wcn36xx" "$T0" 3600
  : > "$EMERGENCY_OFF"
  test_tick "1.0" "-60" "AA:AA:AA:AA:AA:AA" "wcn36xx" "$T0" 3600 0 2025
  check_eq "7g. 紧急开关存在被拦" "emergency-off" "$LAST_REASON"

  # h. DRY_RUN
  test_seed_l1 "AA:AA:AA:AA:AA:AA" "wcn36xx" "$T0" 3600
  DRY_RUN=1
  test_tick "1.0" "-60" "AA:AA:AA:AA:AA:AA" "wcn36xx" "$T0" 3600 0 2025
  check_eq "7h. DRY_RUN=1 不重启" "dry-run" "$LAST_REASON"

  # 全部满足且 DRY_RUN=0：决定层放行真正重启（这里只判定，不执行）。
  test_seed_l1 "AA:AA:AA:AA:AA:AA" "wcn36xx" "$T0" 3600
  DRY_RUN=0
  test_tick "1.0" "-60" "AA:AA:AA:AA:AA:AA" "wcn36xx" "$T0" 3600 0 2025
  check_eq "7i. 全部满足且 DRY_RUN=0 时决定重启" "l2" "$LAST_ACTION"
  check_eq "7i. 放行原因为 ok" "ok" "$LAST_REASON"

  # ---- 8. 动作后 1 个好样本又变坏：坏计数不被假恢复清零 ----
  test_setup_level1 "AA:AA:AA:AA:AA:AA" "wcn36xx"
  test_tick "1.0" "-60" "AA:AA:AA:AA:AA:AA" "wcn36xx" $((T0 + 300)) 3600 0 2025
  test_tick "1.0" "-60" "AA:AA:AA:AA:AA:AA" "wcn36xx" $((T0 + 360)) 3600 0 2025
  check_eq "8. L1 后 2 个坏样本，坏计数为 2" "2" "$(state_val BAD_COUNT)"
  test_tick "9.0" "-58" "AA:AA:AA:AA:AA:AA" "wcn36xx" $((T0 + 420)) 3600 0 2025
  check_eq "8. 1 个好样本没有清零坏计数" "2" "$(state_val BAD_COUNT)"
  check_eq "8. 1 个好样本不算恢复" "1" "$(state_val ACTION_LEVEL)"
  test_tick "1.0" "-60" "AA:AA:AA:AA:AA:AA" "wcn36xx" $((T0 + 480)) 3600 0 2025
  check_eq "8. 再变坏后坏计数累计为 3" "3" "$(state_val BAD_COUNT)"
  check_eq "8. 防假恢复：触发 L2" "l2" "$LAST_ACTION"

  # ---- 9. BSSID 变化重置状态 ----
  test_reset_case
  test_seed_baseline "AA:AA:AA:AA:AA:AA" "$T0"
  test_tick "1.0" "-60" "AA:AA:AA:AA:AA:AA" "wcn36xx" $((T0 + 0)) 3600 0 2025
  test_tick "1.0" "-60" "AA:AA:AA:AA:AA:AA" "wcn36xx" $((T0 + 60)) 3600 0 2025
  test_tick "1.0" "-60" "AA:AA:AA:AA:AA:AA" "wcn36xx" $((T0 + 120)) 3600 0 2025
  test_tick "1.0" "-60" "AA:AA:AA:AA:AA:AA" "wcn36xx" $((T0 + 180)) 3600 0 2025
  check_eq "9. 换网前坏计数为 4" "4" "$(state_val BAD_COUNT)"
  test_tick "9.0" "-58" "BB:BB:BB:BB:BB:BB" "wcn36xx" $((T0 + 240)) 3600 0 2025
  check_eq "9. BSSID 变化后坏计数清零" "0" "$(state_val BAD_COUNT)"
  check_eq "9. BSSID 变化后动作级别清零" "0" "$(state_val ACTION_LEVEL)"
  check_eq "9. BSSID 已更新" "BB:BB:BB:BB:BB:BB" "$(state_val BSSID)"

  # ---- 10. tx 行缺失的样本被忽略 ----
  test_reset_case
  test_seed_baseline "AA:AA:AA:AA:AA:AA" "$T0"
  test_tick "1.0" "-60" "AA:AA:AA:AA:AA:AA" "wcn36xx" $((T0 + 0)) 3600 0 2025
  test_tick "1.0" "-60" "AA:AA:AA:AA:AA:AA" "wcn36xx" $((T0 + 60)) 3600 0 2025
  test_tick "1.0" "-60" "AA:AA:AA:AA:AA:AA" "wcn36xx" $((T0 + 120)) 3600 0 2025
  check_eq "10. tx 行缺失前坏计数为 3" "3" "$(state_val BAD_COUNT)"
  S_IFACE="wlan0"; S_BSSID="AA:AA:AA:AA:AA:AA"; S_SIGNAL="-60"
  S_TX=""; S_RX="39.0"; S_CLASS="skip"; S_DRIVER="wcn36xx"
  CTX_NOW=$((T0 + 180)); CTX_YEAR=2025; CTX_CLOCK_OK=1
  CTX_UPTIME_SEC=3600; CTX_LOGGED_IN=0
  out=$(decide_tick)
  check_eq "10. 缺 tx 的样本被忽略，坏计数不变" "3" "$(state_val BAD_COUNT)"

  # ---- 11. 退避期 ----
  test_reset_case
  test_seed_baseline "AA:AA:AA:AA:AA:AA" "$T0"
  printf '%s\n' "$T0" > "$DATA_DIR/backoff-AAAAAAAAAAAA"
  test_tick "1.0" "-60" "AA:AA:AA:AA:AA:AA" "wcn36xx" $((T0 + 60)) 3600 0 2025
  check_eq "11. 退避期内不计数" "0" "$(state_val BAD_COUNT)"
  check_eq "11. 退避期第一次记录原因为 backoff" "backoff" "$LAST_REASON"
  check_eq "11. 退避通知标记已写" "yes" "$([ -f "$DATA_DIR/backoff-notice-AAAAAAAAAAAA" ] && echo yes || echo no)"
  test_tick "1.0" "-60" "AA:AA:AA:AA:AA:AA" "wcn36xx" $((T0 + 120)) 3600 0 2025
  check_eq "11. 退避期第二次不再记录" "backoff-silent" "$LAST_REASON"

  test_reset_case
  test_seed_baseline "AA:AA:AA:AA:AA:AA" "$T0"
  printf '%s\n' $((T0 - 25 * 3600)) > "$DATA_DIR/backoff-AAAAAAAAAAAA"
  test_tick "1.0" "-60" "AA:AA:AA:AA:AA:AA" "wcn36xx" "$T0" 3600 0 2025
  check_eq "11. 退避过期后恢复计数" "1" "$(state_val BAD_COUNT)"
  check_eq "11. 过期退避文件已归档" "no" "$([ -f "$DATA_DIR/backoff-AAAAAAAAAAAA" ] && echo yes || echo no)"

  # ---- 12. 重启后验证 ----
  test_reset_case
  test_seed_baseline "AA:AA:AA:AA:AA:AA" "$T0"
  printf 'AA:AA:AA:AA:AA:AA %s\n' "$T0" > "$DATA_DIR/pending_verify"
  test_tick "9.0" "-58" "AA:AA:AA:AA:AA:AA" "wcn36xx" $((T0 + 600)) 600 0 2025
  check_eq "12. 验证窗口内好样本 -> 重启有效" "reboot-verified" "$LAST_EVENT"
  check_eq "12. pending_verify 已归档" "no" "$([ -f "$DATA_DIR/pending_verify" ] && echo yes || echo no)"

  test_reset_case
  test_seed_baseline "AA:AA:AA:AA:AA:AA" "$T0"
  printf 'AA:AA:AA:AA:AA:AA %s\n' "$T0" > "$DATA_DIR/pending_verify"
  test_tick "1.0" "-60" "AA:AA:AA:AA:AA:AA" "wcn36xx" $((T0 + 600)) 600 0 2025
  check_eq "12. 验证窗口内坏样本只等待" "verify-wait" "$LAST_REASON"
  check_eq "12. 等待期不计数" "0" "$(state_val BAD_COUNT)"
  check_eq "12. 等待期保留 pending_verify" "yes" "$([ -f "$DATA_DIR/pending_verify" ] && echo yes || echo no)"

  test_reset_case
  test_seed_baseline "AA:AA:AA:AA:AA:AA" "$T0"
  printf 'AA:AA:AA:AA:AA:AA %s\n' "$T0" > "$DATA_DIR/pending_verify"
  test_tick "1.0" "-60" "AA:AA:AA:AA:AA:AA" "wcn36xx" $((T0 + 3600)) 3600 0 2025
  check_eq "12. 验证超时 -> 重启无效" "reboot-ineffective" "$LAST_EVENT"
  check_eq "12. 验证超时写入退避" "yes" "$([ -f "$DATA_DIR/backoff-AAAAAAAAAAAA" ] && echo yes || echo no)"
  check_eq "12. 验证超时归档 pending_verify" "no" "$([ -f "$DATA_DIR/pending_verify" ] && echo yes || echo no)"
  check_eq "12. 验证超时当轮不计数" "0" "$(state_val BAD_COUNT)"

  # ---- 13. 非白名单驱动不重启 ----
  test_seed_l1 "CC:CC:CC:CC:CC:CC" "rtw88" "$T0" 3600
  test_tick "1.0" "-60" "CC:CC:CC:CC:CC:CC" "rtw88" "$T0" 3600 0 2025
  check_eq "13. rtw88 不重启" "blocked" "$LAST_ACTION"
  check_eq "13. rtw88 原因为驱动不在白名单" "driver-not-allowed:rtw88" "$LAST_REASON"

  test_seed_l1 "DD:DD:DD:DD:DD:DD" "rt2870" "$T0" 3600
  test_tick "1.0" "-60" "DD:DD:DD:DD:DD:DD" "rt2870" "$T0" 3600 0 2025
  check_eq "13. rt2870 不重启" "blocked" "$LAST_ACTION"
  check_eq "13. rt2870 原因为驱动不在白名单" "driver-not-allowed:rt2870" "$LAST_REASON"

  # ---- 14. 备用无线网卡：只写基线 / 验证 pending，不计数不动作 ----
  SEC_GOOD='Connected to BB:BB:BB:BB:BB:BB (on wlx1)
    signal: -58 dBm
    rx bitrate: 1.0 MBit/s
    tx bitrate: 9.0 MBit/s'
  SEC_BAD='Connected to BB:BB:BB:BB:BB:BB (on wlx1)
    signal: -58 dBm
    rx bitrate: 1.0 MBit/s
    tx bitrate: 1.0 MBit/s'

  test_reset_case
  rm -f "$LOG_FILE"
  CTX_NOW="$T0"; CTX_YEAR=2025; CTX_CLOCK_OK=1; CTX_UPTIME_SEC=3600; CTX_LOGGED_IN=0
  PENDING_BSSID_LOG=""
  TEST_SEC_LINK="$SEC_GOOD"
  sample_secondary_interfaces "wlan0"
  check_eq "14. 备用网卡好样本写基线" "$T0" "$(cat "$DATA_DIR/good-BBBBBBBBBBBB" 2>/dev/null)"
  check_eq "14. 备用网卡好样本不写易失状态" "no" "$([ -e "$RUN_DIR/BAD_COUNT" ] && echo yes || echo no)"
  check_eq "14. 备用网卡好样本不写日志" "no" "$([ -s "$LOG_FILE" ] && echo yes || echo no)"
  check_eq "14. 备用网卡好样本不产生验证事件" "" "$SECONDARY_VERIFIED_BSSID"

  test_reset_case
  rm -f "$LOG_FILE"
  CTX_NOW="$T0"; CTX_YEAR=2025; CTX_CLOCK_OK=1; CTX_UPTIME_SEC=600; CTX_LOGGED_IN=0
  printf 'BB:BB:BB:BB:BB:BB %s\n' "$T0" > "$DATA_DIR/pending_verify"
  PENDING_BSSID_LOG="BB:BB:BB:BB:BB:BB"
  TEST_SEC_LINK="$SEC_GOOD"
  sample_secondary_interfaces "wlan0"
  check_eq "14. 备用网卡验证 pending 成功" "BB:BB:BB:BB:BB:BB" "$SECONDARY_VERIFIED_BSSID"
  check_eq "14. 备用网卡验证后 pending 已归档" "no" "$([ -f "$DATA_DIR/pending_verify" ] && echo yes || echo no)"
  test_tick "9.0" "-58" "AA:AA:AA:AA:AA:AA" "wcn36xx" "$T0" 600 0 2025
  check_eq "14. 备用网卡验证产生 reboot-verified 事件" "reboot-verified" "$LAST_EVENT"

  test_reset_case
  rm -f "$LOG_FILE"
  CTX_NOW="$T0"; CTX_YEAR=2025; CTX_CLOCK_OK=1; CTX_UPTIME_SEC=600; CTX_LOGGED_IN=0
  printf 'BB:BB:BB:BB:BB:BB %s\n' "$T0" > "$DATA_DIR/pending_verify"
  PENDING_BSSID_LOG="BB:BB:BB:BB:BB:BB"
  TEST_SEC_LINK="$SEC_BAD"
  SECONDARY_VERIFIED_BSSID=""
  sample_secondary_interfaces "wlan0"
  check_eq "14. 备用网卡坏样本不写基线" "no" "$([ -f "$DATA_DIR/good-BBBBBBBBBBBB" ] && echo yes || echo no)"
  check_eq "14. 备用网卡坏样本不写易失状态" "no" "$([ -e "$RUN_DIR/BAD_COUNT" ] && echo yes || echo no)"
  check_eq "14. 备用网卡坏样本不验证 pending" "yes" "$([ -f "$DATA_DIR/pending_verify" ] && echo yes || echo no)"
  check_eq "14. 备用网卡坏样本不产生事件" "" "$SECONDARY_VERIFIED_BSSID"
  check_eq "14. 备用网卡坏样本不写日志" "no" "$([ -s "$LOG_FILE" ] && echo yes || echo no)"

  # ---- 15. systemctl reboot 未生效时的归零兜底 ----
  test_reset_case
  rm -f "$LOG_FILE"
  state_write ACTION_LEVEL "2"
  state_write BAD_COUNT "3"
  printf 'AA:AA:AA:AA:AA:AA %s\n' "$T0" > "$DATA_DIR/pending_verify"
  RUN_TS=""
  reset_after_failed_reboot
  check_eq "15. 重启未生效后动作级别归零" "0" "$(state_val ACTION_LEVEL)"
  check_eq "15. 重启未生效后坏计数归零" "0" "$(state_val BAD_COUNT)"
  check_eq "15. 重启未生效后 pending_verify 已归档" "no" "$([ -f "$DATA_DIR/pending_verify" ] && echo yes || echo no)"
  check_eq "15. 重启未生效写错误日志" "yes" "$(grep -q '重启未生效' "$LOG_FILE" 2>/dev/null && echo yes || echo no)"

  printf '\n自测结果：通过 %d，失败 %d\n' "$ST_PASS" "$ST_FAIL"
  if [ "$ST_FAIL" -eq 0 ]; then
    return 0
  fi
  return 1
}

# =====================================================================
# 9. 入口
# =====================================================================

main() {
  case "${1:-}" in
    --self-test)
      self_test
      ;;
    status)
      show_status
      ;;
    --help|-h)
      usage
      ;;
    "")
      run_tick
      ;;
    *)
      printf '未知参数：%s\n' "$1" >&2
      usage >&2
      exit 2
      ;;
  esac
}

main "$@"
