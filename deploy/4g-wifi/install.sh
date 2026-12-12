#!/usr/bin/env bash
# =====================================================================
# install.sh —— 安装 / 卸载 WiFi 掉速看门狗
#
#   sudo bash install.sh              安装或升级（幂等）
#   sudo bash install.sh --with-autopick  同时安装随附的 wifi-autopick.sh
#   sudo bash install.sh --uninstall  卸载（只移除本看门狗自己的文件）
#   sudo bash install.sh --help       查看帮助
#
# 规则：
#   - 目标位置已有同名文件时，先备份为 <文件>.bak-<时间戳> 再覆盖。
#   - 卸载不直接删除：所有文件先改名为 .bak-<时间戳> 留存。
#   - 日志 /var/log/wifi-watchdog.log 保留，方便事后排查。
# =====================================================================

set -u

export LC_ALL=C

PROG_NAME="wifi-watchdog"
SRC_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
TS=$(date '+%Y%m%d-%H%M%S')

# 安装目标
SBIN_DIR="/usr/local/sbin"
SCRIPT_DST="$SBIN_DIR/$PROG_NAME.sh"
AUTOPICK_DST="$SBIN_DIR/wifi-autopick.sh"
UNIT_DIR="/etc/systemd/system"
SERVICE_DST="$UNIT_DIR/$PROG_NAME.service"
TIMER_DST="$UNIT_DIR/$PROG_NAME.timer"
DEFAULT_DST="/etc/default/$PROG_NAME"
DOC_DIR="/usr/local/share/doc/$PROG_NAME"
README_DST="$DOC_DIR/README.md"
DATA_DIR="/var/lib/$PROG_NAME"

say() { printf '%s\n' "$*"; }
err() { printf '错误：%s\n' "$*" >&2; }

die() {
  err "$*"
  exit 1
}

require_root() {
  [ "$(id -u)" -eq 0 ] || die "请用 root 运行（sudo bash install.sh）"
}

require_systemd() {
  command -v systemctl >/dev/null 2>&1 || die "找不到 systemctl，本脚本只支持 systemd 系统"
}

# 安装前备份：复制保留原文件，再由 install 覆盖。
backup_if_exists() {
  local f="$1" bak n=1
  [ -e "$f" ] || return 0
  bak="$f.bak-$TS"
  while [ -e "$bak" ]; do
    bak="$f.bak-$TS-$n"
    n=$((n + 1))
  done
  if ! cp -a "$f" "$bak" 2>/dev/null && ! cp "$f" "$bak" 2>/dev/null; then
    die "无法备份 $f"
  fi
  say "已备份：$f -> $bak"
}

# 卸载用：改名保留，不直接删。
backup_and_remove() {
  local f="$1" bak n=1
  [ -e "$f" ] || return 0
  bak="$f.bak-$TS"
  while [ -e "$bak" ]; do
    bak="$f.bak-$TS-$n"
    n=$((n + 1))
  done
  mv "$f" "$bak" || die "无法移动 $f 到 $bak"
  say "已移除并备份：$f -> $bak"
}

check_sources() {
  local f
  for f in "$PROG_NAME.sh" "$PROG_NAME.service" "$PROG_NAME.timer" "$PROG_NAME.default" "README.md"; do
    [ -f "$SRC_DIR/$f" ] || die "缺少源文件：$SRC_DIR/$f"
  done
}

install_all() {
  local with_autopick="${1:-0}"

  require_root
  require_systemd
  check_sources

  if [ "$with_autopick" = "1" ] && [ ! -f "$SRC_DIR/wifi-autopick.sh" ]; then
    die "缺少源文件：$SRC_DIR/wifi-autopick.sh"
  fi

  command -v install >/dev/null 2>&1 || die "找不到 install 命令"

  if ! command -v flock >/dev/null 2>&1; then
    say "提示：系统没有 flock，脚本会退化为 mkdir 锁（功能不受影响）"
  fi
  if ! command -v iw >/dev/null 2>&1; then
    say "提示：找不到 iw，请确认已安装无线工具（Debian: apt install iw）"
  fi
  if ! command -v nmcli >/dev/null 2>&1; then
    say "提示：找不到 nmcli，请确认 NetworkManager 已安装"
  fi

  install -d -m 0755 "$SBIN_DIR" || die "无法创建 $SBIN_DIR"
  install -d -m 0755 "$UNIT_DIR" || die "无法创建 $UNIT_DIR"
  install -d -m 0755 "$(dirname "$DEFAULT_DST")" || die "无法创建 /etc/default"
  install -d -m 0755 "$DOC_DIR" || die "无法创建 $DOC_DIR"

  # 已有文件一律先备份。
  backup_if_exists "$SCRIPT_DST"
  backup_if_exists "$SERVICE_DST"
  backup_if_exists "$TIMER_DST"
  backup_if_exists "$DEFAULT_DST"
  backup_if_exists "$README_DST"

  install -m 0755 "$SRC_DIR/$PROG_NAME.sh" "$SCRIPT_DST" || die "复制脚本失败"
  install -m 0644 "$SRC_DIR/$PROG_NAME.service" "$SERVICE_DST" || die "复制 service 失败"
  install -m 0644 "$SRC_DIR/$PROG_NAME.timer" "$TIMER_DST" || die "复制 timer 失败"
  install -m 0644 "$SRC_DIR/$PROG_NAME.default" "$DEFAULT_DST" || die "复制默认配置失败"
  install -m 0644 "$SRC_DIR/README.md" "$README_DST" || die "复制 README 失败"

  if [ "$with_autopick" = "1" ]; then
    # 只装脚本；autopick 的 service/timer 由设备上原有安装负责，本脚本不碰。
    backup_if_exists "$AUTOPICK_DST"
    install -m 0755 "$SRC_DIR/wifi-autopick.sh" "$AUTOPICK_DST" || die "复制 wifi-autopick.sh 失败"
    say "已安装 wifi-autopick.sh：$AUTOPICK_DST（未改动它的 service/timer）"
  fi

  install -d -m 0755 "$DATA_DIR" || die "无法创建 $DATA_DIR"

  systemctl daemon-reload || die "systemctl daemon-reload 失败"
  systemctl enable --now "$PROG_NAME.timer" || die "启用 $PROG_NAME.timer 失败"

  say ""
  say "安装完成。"
  say "  脚本：$SCRIPT_DST"
  say "  单元：$SERVICE_DST"
  say "  定时：$TIMER_DST"
  say "  配置：$DEFAULT_DST（本次安装已按模板覆盖，旧版本备份见同名 .bak-*）"
  say "  日志：/var/log/$PROG_NAME.log"
  if [ "$with_autopick" = "1" ]; then
    say "  自动选网：$AUTOPICK_DST"
  fi
  say ""
  say "查看运行状态："
  say "  systemctl status $PROG_NAME.timer --no-pager"
  say "  $SCRIPT_DST status"
  say ""
  say "首次部署建议先把 $DEFAULT_DST 里的 DRY_RUN 改为 1 观察一段时间，"
  say "确认判定准确后再改回 0，并按需打开 ALLOW_REBOOT=1。"
}

uninstall_all() {
  require_root
  require_systemd

  # 先停定时器和可能正在跑的服务；不存在时忽略。
  systemctl disable --now "$PROG_NAME.timer" >/dev/null 2>&1 || true
  systemctl stop "$PROG_NAME.service" >/dev/null 2>&1 || true

  backup_and_remove "$SERVICE_DST"
  backup_and_remove "$TIMER_DST"
  backup_and_remove "$SCRIPT_DST"
  backup_and_remove "$DEFAULT_DST"
  backup_and_remove "$README_DST"
  backup_and_remove "$DATA_DIR"

  # 运行时状态在 tmpfs，重启即消失；仍按“先备份”的规矩改名。
  if [ -d "/run/$PROG_NAME" ]; then
    backup_and_remove "/run/$PROG_NAME"
  fi

  systemctl daemon-reload >/dev/null 2>&1 || true
  systemctl reset-failed "$PROG_NAME.service" >/dev/null 2>&1 || true

  say ""
  say "卸载完成。"
  say "  /var/log/$PROG_NAME.log 已保留，如不需要请自行处理。"
  say "  /etc/wifi-watchdog.off 若存在，是人工创建的紧急开关，未改动。"
  say "  $DATA_DIR 已整体改名为 .bak-<时间戳>。"
  say "  $AUTOPICK_DST 及其 service/timer 未改动（如由本脚本安装，请自行回滚）。"
}

usage() {
  cat <<'EOF'
用法：sudo bash install.sh [选项]

选项：
  （无选项）       安装或升级；幂等，可重复执行
  --with-autopick  同时安装随附的 wifi-autopick.sh（不安装/不改动它的单元）
  --uninstall      卸载定时器、服务、脚本与配置（先备份为 .bak-<时间戳>）
  --help           显示本帮助

安装位置：
  脚本   /usr/local/sbin/wifi-watchdog.sh
  单元   /etc/systemd/system/wifi-watchdog.service
  定时   /etc/systemd/system/wifi-watchdog.timer
  配置   /etc/default/wifi-watchdog
  文档   /usr/local/share/doc/wifi-watchdog/README.md
  选网   /usr/local/sbin/wifi-autopick.sh（仅 --with-autopick）
EOF
}

main() {
  case "${1:-}" in
    "") install_all 0 ;;
    --with-autopick) install_all 1 ;;
    --uninstall) uninstall_all ;;
    --help|-h) usage ;;
    *)
      err "未知参数：$1"
      usage >&2
      exit 2
      ;;
  esac
}

main "$@"
