# WiFi 掉速看门狗（4G-wifi）

针对 `4G-wifi`（MSM8916 随身 WiFi 棒，Debian 12 arm64，NetworkManager）的
**驱动级 WiFi 掉速自动恢复**工具。单次 tick、无常驻进程，由 systemd timer
每 60 秒拉起一次。

## 1. 它解决什么问题

板载 WiFi 是 `wcn36xx`（`wlan0`，只支持 2.4G）。运行久了驱动会把**发射速率
卡在最低档**：

| 状态 | `iw dev wlan0 link` | 外网吞吐 |
| --- | --- | --- |
| 正常 | tx 6.0 ~ 13.5 MBit/s，rx 13.5 ~ 45 MBit/s | 约 96 KB/s |
| 退化 | **tx 1.0 MBit/s** | 15 ~ 36 KB/s |

退化时信号并不差（实测 -60 ~ -68 dBm），所以这是驱动退化而不是信号弱。
实测**重连 WiFi 无效，只有整机重启能恢复**；重启后所有服务自愈。

本工具做两件事：

1. **L1 重连**：连续检测到“信号正常但 tx 卡在最低档”时，先尝试
   `nmcli con down/up` 重连（虽然实测无效，但代价小、能排除偶发状态）。
2. **L2 重启**：L1 之后仍然差，且当前驱动在重启白名单内（默认只有
   `wcn36xx`），在满足全部保险条件时执行 `systemctl reboot`。

USB 网卡（RTL8821CU，`rtw88`，5G）掉速**不会**触发整机重启：它的驱动不在
`REBOOT_DRIVERS` 里，L2 会被明确拒绝并记录。

## 2. 实测依据

以下是在 `.99` 上实际测到的行为，直接决定了判定逻辑：

- **健康时 `ping -I wlan0 <网关>` 是 100% 丢包**（双网卡同网段时的系统
  行为），网关 ping 完全不能当健康信号。所以本工具**不做 ping 探测**；
  读到坏值后只 `sleep 2` 再读一次 `iw link`，两次都坏才算一个坏样本。
- **空闲 25 ~ 45 秒后，`tx bitrate` 仍是 9.0 MBit/s**；`rx bitrate` 会掉到
  1.0 MBit/s，因为最后收到的是 beacon。也就是说 **tx 读数在空闲时是稳定的**，
  不会因为没流量而被误判成掉速。
- 真实输出里 `RX:` / `TX:` 是字节计数，`rx bitrate:` / `tx bitrate:` 才是
  速率；解析只认后者。
- `/proc/net/wireless` 在这台设备上是空的，本工具**不使用**它，只读
  `iw dev <IF> link`。
- `ip route show default` 通常有两条（USB 网卡 metric 100 在前、wlan0
  metric 602 在后），第一条就是实际在用的接口。

## 3. 文件与安装位置

仓库内（`deploy/4g-wifi/`）：

| 文件 | 说明 |
| --- | --- |
| `wifi-watchdog.sh` | 主脚本 |
| `wifi-watchdog.service` | oneshot 服务单元 |
| `wifi-watchdog.timer` | 每 60 秒触发 |
| `wifi-watchdog.default` | `/etc/default/wifi-watchdog` 示例配置 |
| `wifi-autopick.sh` | 随附的自动选网脚本（原样提供，本工具不改它的内容） |
| `install.sh` | 安装 / 卸载 |
| `README.md` | 本文件 |

安装到设备：

| 源文件 | 目标 | 权限 |
| --- | --- | --- |
| `wifi-watchdog.sh` | `/usr/local/sbin/wifi-watchdog.sh` | 0755 |
| `wifi-watchdog.service` | `/etc/systemd/system/wifi-watchdog.service` | 0644 |
| `wifi-watchdog.timer` | `/etc/systemd/system/wifi-watchdog.timer` | 0644 |
| `wifi-watchdog.default` | `/etc/default/wifi-watchdog` | 0644 |
| `README.md` | `/usr/local/share/doc/wifi-watchdog/README.md` | 0644 |
| `wifi-autopick.sh` | `/usr/local/sbin/wifi-autopick.sh`（仅 `--with-autopick`） | 0755 |

运行时数据：

| 路径 | 用途 | 是否掉电保留 |
| --- | --- | --- |
| `/run/wifi-watchdog/` | 易失计数与动作级别，每个键一个单行文件 | 否（tmpfs，重启清零） |
| `/var/lib/wifi-watchdog/good-<BSSID>` | 该 BSSID 最近一次好样本的 epoch | 是 |
| `/var/lib/wifi-watchdog/backoff-<BSSID>` | 重启无效后的退避起点 epoch | 是 |
| `/var/lib/wifi-watchdog/backoff-notice-<BSSID>` | 退避日志只记录一次的持久标记 | 是 |
| `/var/lib/wifi-watchdog/pending_verify` | 重启前写入的 `BSSID epoch`，开机后验证 | 是 |
| `/var/lib/wifi-watchdog/reboot-<epoch>` | 每次自动重启一个单行文件 | 是 |
| `/var/log/wifi-watchdog.log` | 事件日志（3000 行滚动） | 是 |
| `/etc/wifi-watchdog.off` | 人工紧急开关，存在即禁止 L2 | 是 |

`<BSSID>` 是去掉冒号、只留十六进制的形式，例如
`14:d8:64:3b:8c:00` → `14d8643b8c00`。

易失状态文件（每个一行）：

```text
/run/wifi-watchdog/IFACE
/run/wifi-watchdog/BSSID
/run/wifi-watchdog/DRIVER
/run/wifi-watchdog/BAD_COUNT
/run/wifi-watchdog/GOOD_COUNT
/run/wifi-watchdog/ACTION_LEVEL
/run/wifi-watchdog/LAST_L1_UPTIME
/run/wifi-watchdog/LAST_L2_UPTIME
/run/wifi-watchdog/LAST_HEARTBEAT_UPTIME
```

## 4. 判定逻辑

### 4.1 选监控对象

**主对象**是承载默认路由的那块无线网卡：

```bash
ip route show default | head -n 1     # 取第一条的 dev
```

- 默认路由不走无线接口（比如走有线）→ 本轮直接退出。
- `iw dev <IF> link` 没有 `Connected to` → 清空状态后退出。连不连得上由
  NetworkManager 和 `wifi-autopick.sh` 负责，本看门狗不管。
- `tx bitrate` 行缺失 → 本轮样本作废（既不算坏也不算好）。

**备用无线网卡**每轮也会各采样一次（遍历 `/sys/class/net/*`，跳过主接口）。
备用网卡只做两件事：

1. 读到好样本 → 写该 BSSID 的基线（这样它将来成为主路径时不会因为
   `no-baseline` 而不动作）；
2. 它的 BSSID 正好是 `pending_verify` 里的 BSSID 且读到好样本 → 归档 pending，
   产生一次 `reboot-verified` 事件（双网卡时重启验证不会被误判超时）。

备用网卡**不计数、不动作、不写易失状态、不写日志**；未连接或没有 `tx bitrate`
行就跳过。它的坏样本不会触发 L1/L2。

### 4.2 采样

从 `iw dev <IF> link` 解析 BSSID、`signal`、`tx bitrate`、`rx bitrate`。
`tx bitrate: 6.0 MBit/s MCS 5` 这种带后缀的行只取前面的数字。

第一次读数为“坏”时：

1. `sleep 2`；
2. 重新读 `iw link`；
3. **两次读数都坏才算一个坏样本**。

不做 ping 探测（原因见“实测依据”）。如果第二次读数变成 good，按好样本处理；
如果第二次是 ignore（例如 tx 1.5），本轮忽略。

### 4.3 好 / 坏样本

| 分类 | 条件 | 含义 |
| --- | --- | --- |
| 坏 | `tx <= 1.0 MBit/s` **且** `signal >= -72 dBm` | 信号不差却卡最低档 = 驱动退化特征 |
| 好 | `tx >= 2.0 MBit/s` | 正常 |
| 忽略 | 其余（含 `tx=1.5`、tx 行缺失、数值异常） | 不计数 |

信号更弱（例如 -80 dBm）时出现低速率是正常的，**不算坏**。

### 4.4 相对基线（防“本来就在弱信号处”误判）

只有**这个 BSSID 此前被观察到过健康**，坏样本才计数：

- 每次好样本把 `epoch` 写到 `/var/lib/wifi-watchdog/good-<BSSID>`；
  同一 BSSID 10 分钟内不重复写，省 eMMC。**主接口和备用无线网卡的好样本
  都会写基线**，所以备用网卡平时没走默认路由也有健康记录。
- 坏样本且当前会话尚未建立（`BAD_COUNT=0` 且 `ACTION_LEVEL=0`）时：
  - 该 BSSID 没有历史好样本；
  - 或最近一次好样本距今超过 `GOOD_RECENT_HOURS`（默认 72 小时）；
  - 或系统时钟无效（无法判断“距今”）；

  以上任一情况都**不计数、不动作**，只在心跳日志里用
  `baseline=none/stale/clock-invalid` 体现。

一旦某个会话已经开始计数（`BAD_COUNT>0` 或已经动作过），后续坏样本不再
重复检查基线，避免计数过程中基线刚好过期导致状态抖动。

### 4.5 重启后验证与退避

L2 真正重启前，把 `BSSID epoch` 写到
`/var/lib/wifi-watchdog/pending_verify`。开机后：

- 本次开机 `WARMUP_MIN + VERIFY_MIN`（默认 3 + 30 = 33 分钟）内，如果
  **同一个 BSSID 出现好样本** → 删除（改名为 `.last`）pending，记
  “重启有效”。好样本可以来自**任意一块无线网卡**：默认路由接口由主采样
  提供，其余网卡由每轮的备用采样提供。双网卡时重启后该 BSSID 可能在备用
  网卡上先恢复，也会被正确验证。
- 超过这个窗口仍没有出现好样本 → 写
  `/var/lib/wifi-watchdog/backoff-<BSSID>`，删除 pending，记
  “重启无效，进入退避 24 小时”。
- 验证窗口内、同一 BSSID 的坏样本只观察（`verify-wait`），不计数、不动作。

验证窗口用**本次开机的单调 uptime**，不用墙钟；无 RTC 也能可靠工作。

退避期内该 BSSID **不做任何动作**（L1、L2 都不做）。第一次遇到时记一条日志，
并在 `/var/lib/wifi-watchdog/backoff-notice-<BSSID>` 留下持久标记；之后（包括
重启后）都静默，直到退避过期、标记一起归档。

退避期间即使出现好样本，也不会提前解除退避（好样本只刷新基线）；退避到期
（`BACKOFF_HOURS`，默认 24 小时）后，退避文件与通知标记一起归档，恢复正常。

这条保证：即使出现误判，**同一个网络在 24 小时内最多被误重启一次**。

### 4.6 状态机

易失状态只放 `/run/wifi-watchdog/`（每个值一个单行文件），重启自然清零。

- **BSSID 或接口变化**（换网 / 漫游）→ 计数、动作级别、冷却全部重置。
- **开机不满 `WARMUP_MIN`（默认 3 分钟）** → 只采样写状态，不计数不动作。
- **连续 `BAD_TICKS`（默认 5）个坏样本**，且当前 0 级 → **L1 重连**。
- **L1 之后累计 `RECHECK_TICKS`（默认 3）个坏样本** → **L2**。
- **好样本**：
  - 未动作时，连续 `GOOD_TICKS`（默认 2）个才把坏计数清零。
  - 动作之后，必须连续 `RECOVER_TICKS`（默认 3）个才算“已恢复”，
    才清空动作级别与坏计数。只出现 1 个好样本不会清零——这是为了防
    “动作后瞬时好转、马上又掉回去”的假恢复。
- **有人在线**：`who` 输出里有任何 `pts/` 行时，**L1 也不做**（只记录一条，
  靠 10 分钟冷却节流）。L2 同样被保险 d 拦住。
- **冷却**：同一级别动作之后 `ACTION_COOLDOWN_MIN`（默认 10 分钟）内不重复。
  冷却用本次开机的单调 `uptime` 计算，不受 NTP 校时跳变影响。
  L1 升级到 L2 不受 L1 冷却限制（否则“5 分钟 L1 + 3 分钟 L2”会被 10 分钟
  冷却压到 15 分钟，阶梯失去意义）。

## 5. 动作阶梯

```text
坏样本 x5（且该 BSSID 有近期健康基线）
   │
   ├─ 有人 pts/ 登录 ──> 只记录，不重连
   │
   └─ L1: nmcli con down/up <连接名>
            │
            ├─ 连续 3 个好样本 ──> 已恢复，清零
            │
            └─ 再累计 3 个坏样本
                     │
                     ├─ 驱动不在 REBOOT_DRIVERS ──> 记录“无可用自动恢复手段”，冷却
                     │
                     └─ 驱动在白名单
                              │
                              ├─ 8 条保险任一不过 ──> 记录被拦原因，冷却
                              └─ 全部通过 ──> 写 pending_verify + sync + systemctl reboot
```

## 6. 自动重启的全部保险条件（L2）

以下条件**必须全部满足**才会执行 `systemctl reboot`：

| # | 条件 | 不满足时的日志原因 |
| --- | --- | --- |
| a | `ALLOW_REBOOT=1`（默认 0） | `allow-reboot-off` |
| b | 系统时钟有效：`date +%Y >= 2024` | `clock-invalid` |
| c | 开机时长 `>= MIN_UPTIME_MIN`（默认 30 分钟） | `uptime-too-short` |
| d | `who` 输出里没有任何 `pts/` 行（无交互式登录） | `interactive-login` |
| e | 距上一次自动重启 `>= REBOOT_COOLDOWN_MIN`（默认 360 分钟） | `reboot-cooldown` |
| f | 最近 24 小时自动重启次数 `< REBOOT_MAX_PER_DAY`（默认 2） | `reboot-daily-limit` |
| g | 不存在紧急开关 `/etc/wifi-watchdog.off` | `emergency-off` |
| h | `DRY_RUN != 1` | `dry-run` |

另外，只有驱动在 `REBOOT_DRIVERS`（默认 `wcn36xx`）里才允许走到 L2；
其他驱动（`rtw88`、`rt2870` 等）L1 后仍差时只记录：

> L2 不可用：驱动 rtw88 不在 REBOOT_DRIVERS（wcn36xx）中；已尝试 L1 重连
> 仍差，无可用自动恢复手段。

任一保险不过：不重启，日志写明是哪一条没过，然后进入冷却。重启前会写清当时
全部指标（接口、BSSID、信号、tx/rx、坏样本数、驱动名、开机时长），把
`pending_verify` 和 `reboot-<epoch>` 落盘，然后 `sync`。

**重启未生效的兜底**：`systemctl reboot` 之后进程理论上已被 systemd 终止。
如果 15 秒后脚本仍在运行，说明重启没有生效，此时：

- 记一条错误日志（“重启未生效”）；
- 把易失的 `ACTION_LEVEL` 与 `BAD_COUNT` 归零，让以后还能重新走 L1→L2 阶梯；
- 归档 `pending_verify`，避免下一轮把它当成真实重启去验证（否则会误入
  33 分钟等待和 24 小时退避）。

跨重启的 6 小时冷却（`reboot-<epoch>` 已落盘）与每日次数保险仍然有效，
所以不会因为这次失败立刻重试。`DRY_RUN=1` 不会走到这里。

> 无 RTC 的板子开机时是 1970。时钟无效时 L1 仍可工作（如果不涉及基线判断），
> 但 L2 一定被 b 拦住；基线也因无法判断“距今”而不计数。

### 时间基准

- **同一开机内的冷却、心跳、验证窗口**：一律用 `/proc/uptime` 的单调秒数，
  NTP 校时跳变不影响。
- **跨重启的记录**（重启历史、基线、退避、pending 里的 epoch）：用墙钟
  epoch。负差值按 0 处理；时钟无效时按“条件不满足”处理（基线不可信、
  退避继续、L2 被 b 拦）。

## 7. 安装

把整个 `deploy/4g-wifi/` 目录放到设备上，然后：

```bash
cd 4g-wifi
sudo bash install.sh
```

安装脚本是幂等的，可以重复执行。它会：

1. 复制脚本、两个单元、默认配置和 README 到目标位置；
2. 目标位置已有同名文件时，先备份为 `<文件>.bak-<时间戳>`，再覆盖；
3. `systemctl daemon-reload`；
4. `systemctl enable --now wifi-watchdog.timer`。

如果还要顺带安装随附的 `wifi-autopick.sh`（只装脚本，不动它自己的
service/timer），用：

```bash
sudo bash install.sh --with-autopick
```

### 首次部署建议

```bash
sudo sed -i 's/^DRY_RUN=0/DRY_RUN=1/' /etc/default/wifi-watchdog
sudo systemctl restart wifi-watchdog.timer   # 让新配置生效
```

观察一段时间（日志里只出现“DRY_RUN：将执行……”，不会真的动作），确认判定
准确后再：

```bash
sudo sed -i 's/^DRY_RUN=1/DRY_RUN=0/' /etc/default/wifi-watchdog
sudo sed -i 's/^ALLOW_REBOOT=0/ALLOW_REBOOT=1/' /etc/default/wifi-watchdog
sudo systemctl restart wifi-watchdog.timer
```

> 重装会按模板覆盖 `/etc/default/wifi-watchdog`，自定义项请从 `.bak-*`
> 恢复。这是为了遵守“安装前先备份再覆盖”的规矩。

## 8. 随附：wifi-autopick.sh（自动选网）

`wifi-autopick.sh` 是随附的自动选网脚本，由设备上已有的
`wifi-autopick.service` + `wifi-autopick.timer` 每 60 秒运行一次。它读取
NetworkManager profile 的 `autoconnect-priority`，在可见的已知 WiFi 中选
优先级最高者。

它修了原脚本的一个双网卡 bug：原版只看“第一块已连接的网卡”，两块网卡同时
在线时，会把另一块网卡上已激活的高优先级 profile 当成“未连接”，然后每 5
分钟把 `wlan0` 重连一次。修复版：

- 把所有已激活的 WiFi 连接放在一起看；
- 最佳网络已经在用、或当前网络不劣于可见最佳时不再切换；
- 增加 `DRY_RUN=1`（只记录将要执行的切换）；
- 增加 NTP 回跳保护：墙钟回跳导致冷却时间变为负数时按 0 处理，避免永久冷却。

安装与回滚：

```bash
# 安装看门狗时顺带安装（只装脚本，不动 autopick 的 service/timer）
sudo bash install.sh --with-autopick

# 目标已存在时先备份为 .bak-<时间戳>
ls -l /usr/local/sbin/wifi-autopick.sh*

# 回滚：把备份装回去
sudo install -m 0755 /usr/local/sbin/wifi-autopick.sh.bak-<时间戳> /usr/local/sbin/wifi-autopick.sh
```

`install.sh --uninstall` **不会**删除或改动 `wifi-autopick.sh` 及其单元。

与看门狗的关系：两者独立。autopick 管“连哪个网”，看门狗管“连着但掉速”。
它们各有 60 秒 timer，可能同时动作；部署后建议观察一次两者同时运行时的日志。

## 9. 查看状态

```bash
sudo /usr/local/sbin/wifi-watchdog.sh status
sudo systemctl status wifi-watchdog.timer --no-pager
sudo journalctl -u wifi-watchdog.service -n 50 --no-pager
sudo tail -f /var/log/wifi-watchdog.log
```

`status` 会打印易失状态、持久状态目录里每个单行文件的内容，以及最近 10 条
日志。

日志格式（一次运行开头取一次时间戳，同一次运行的多条日志时间戳相同）：

```text
2026-12-13 00:00:00 中文说明
```

只在**状态变化、动作、错误、心跳**时写。正常 tick 不写日志，减少 eMMC 写入。
心跳每 `HEARTBEAT_MIN`（默认 60）分钟一条摘要，包含
`baseline=` 和 `backoff=` 状态。

轮转在**每次运行的最前面**：日志超过 3000 行时，只保留最后 1500 行
（先写临时文件再 `mv` 覆盖）。

## 10. 紧急关闭

**只禁止自动重启**（看门狗继续观察、继续记日志、L1 仍会重连）：

```bash
sudo touch /etc/wifi-watchdog.off
```

恢复：

```bash
sudo rm /etc/wifi-watchdog.off
```

**完全停掉看门狗**：

```bash
sudo systemctl disable --now wifi-watchdog.timer
```

**临时观察模式**：

```bash
sudo sed -i 's/^DRY_RUN=0/DRY_RUN=1/' /etc/default/wifi-watchdog
sudo systemctl restart wifi-watchdog.timer
```

注意：`DRY_RUN=1` 时状态机照常推进，L2 只记录一次“将要重启”，随后进入
`ACTION_LEVEL=2`，直到连续 3 个好样本恢复后才重新武装。这样不会每分钟刷日志。

## 11. 卸载

```bash
sudo bash install.sh --uninstall
```

只移除本看门狗自己的文件与单元。所有被移除的文件（含整个
`/var/lib/wifi-watchdog/`）都先改名为 `.bak-<时间戳>` 留存；
`/var/log/wifi-watchdog.log` 保留；人工创建的 `/etc/wifi-watchdog.off` 不动。

## 12. 自测

不需要真实网卡、`iw`、`nmcli`、`ip`，在 Windows 的 Git Bash 上也能跑：

```bash
bash wifi-watchdog.sh --self-test
```

覆盖：

1. 真实 `iw` 输出夹具（tx 9.0 / rx 1.0、带 MCS 后缀、缺 tx 行）；
2. 正常样本不计数、写基线；
3. 弱信号低速率不算坏；
4. 无基线 / 基线超过 72 小时 / 时钟无效时不计数；
5. 连续 5 个坏样本触发 L1；
6. 有 `pts/` 登录时 L1 也不动作；
7. L1 后 3 个坏样本触发 L2，并逐条断言 8 条保险各自不满足时被拦；
8. 动作后 1 个好样本又变坏，坏计数没有被假恢复清零；
9. BSSID 变化重置状态；
10. `tx bitrate` 行缺失时样本被忽略；
11. 退避期内不计数、只记录一次、过期后恢复；
12. 重启后验证成功 / 等待 / 超时进入退避；
13. `rtw88` / `rt2870` 不在白名单时不重启；
14. 备用无线网卡：好样本写基线、坏样本不计数不动作、备用网卡上验证
    pending 成功并产生 `reboot-verified` 事件；
15. `systemctl reboot` 未生效时的归零兜底（动作级别/坏计数归零、pending 归档；
    只测归零逻辑，不真的等 15 秒）。

最后打印通过/失败数量，有失败则退出码非 0。

## 13. 配置项一览

全部通过环境变量覆盖，systemd 用
`EnvironmentFile=-/etc/default/wifi-watchdog` 加载。

| 变量 | 默认 | 说明 |
| --- | --- | --- |
| `ALLOW_REBOOT` | `0` | L2 自动重启总开关 |
| `DRY_RUN` | `0` | 观察模式 |
| `WARMUP_MIN` | `3` | 开机热身分钟数 |
| `BAD_TICKS` | `5` | 触发 L1 的连续坏样本数 |
| `RECHECK_TICKS` | `3` | L1 后升级 L2 的坏样本数 |
| `GOOD_TICKS` | `2` | 未动作时清坏计数所需的连续好样本数 |
| `RECOVER_TICKS` | `3` | 动作后确认恢复所需的连续好样本数 |
| `ACTION_COOLDOWN_MIN` | `10` | 同级别动作冷却分钟数（uptime） |
| `MIN_UPTIME_MIN` | `30` | L2 允许的最小开机时长 |
| `REBOOT_COOLDOWN_MIN` | `360` | 两次自动重启最小间隔（epoch） |
| `REBOOT_MAX_PER_DAY` | `2` | 24 小时内最多自动重启次数 |
| `REBOOT_DRIVERS` | `wcn36xx` | 允许 L2 的驱动白名单（空格分隔） |
| `BAD_TX_MAX` | `1.0` | 坏样本 tx 上限 |
| `GOOD_TX_MIN` | `2.0` | 好样本 tx 下限 |
| `BAD_SIGNAL_MIN` | `-72` | 坏样本信号下限（dBm） |
| `GOOD_RECENT_HOURS` | `72` | 基线有效期（小时） |
| `VERIFY_MIN` | `30` | 重启后验证窗口（分钟，从 WARMUP 结束算起） |
| `BACKOFF_HOURS` | `24` | 重启无效后的退避时长（小时） |
| `HEARTBEAT_MIN` | `60` | 心跳日志间隔 |

`RUN_DIR`、`DATA_DIR`、`LOG_FILE`、`LOG_MAX_LINES`、`LOG_KEEP_LINES`、
`EMERGENCY_OFF` 也可以覆盖，但一般不需要。

## 14. 已知限制

1. 只处理“信号尚可但 tx 卡最低档”这一种退化模式；其他掉速（信号差、干扰、
   上游拥塞）不动作。
2. 2.4G 单频的 tx 速率本身会波动。`sleep 2` 重读能排除瞬态，但不能完全
   排除误判；因此 L2 前面堆了很多保险，并且有重启后验证与 24 小时退避。
3. 重启是整机重启，会中断 SSH / 内网穿透几十秒，依赖系统服务自愈。
4. 无 RTC：时钟无效时 L2 禁用、基线不可信。如果设备长期无法校时，就只剩
   在时钟有效期间工作。
5. 双网卡时只有默认路由接口参与计数和动作；备用无线网卡只做基线与重启
   验证采样，它的掉速不会触发 L1/L2（按设计）。
6. 日志只保留最后约 1500 行，长期历史有限。
7. 卸载保留日志；重装会覆盖 `/etc/default` 并先生成 `.bak-*`。
8. `DRY_RUN` 下 L2 只记录一次，恢复后才重新武装。
9. 定时器是 `OnBootSec=3min` + `OnUnitActiveSec=60s` + `AccuracySec=10s`，
   实际间隔约 60 秒 + 单次执行时间，不会精确到秒。
10. 基线同一 BSSID 最多每 10 分钟写一次，因此“最近好样本时间”精度是
    10 分钟级别，对 72 小时窗口足够。
11. 保险 d 按规格只检查 `pts/`；串口或本地 tty 登录不会阻止 L2 重启。
12. `nmcli -t` 只还原了 `\:`；如果连接名里含反斜杠等其它转义字符，需要
    再补处理（当前设备的连接名不含）。
13. 如果 `systemctl reboot` 已被排队、但 15 秒内进程仍未被终止（例如有其它
    inhibitor），会按“未生效”处理并归档 pending；随后系统仍可能重启，这次
    重启就不会再做有效性验证。

## 15. 真机重点验证清单

- [ ] 退化时 tx 是否稳定显示 1.0（而不是 1.0/2.0 跳动），`BAD_TICKS=5` 是否合适。
- [ ] `signal` 阈值 -72 是否合适（实测 -60 ~ -68，留了余量）。
- [ ] 退化时 `sleep 2` 重读是否仍为 1.0；如果第二次总能回到 2.0 以上，L1/L2 可能永远不触发。
- [ ] `nmcli con down/up` 的耗时，以及 `KillMode=process` 是否真的避免杀子进程。
- [ ] `readlink /sys/class/net/wlan0/device/driver` 的 basename 是否确实是 `wcn36xx`。
- [ ] `who` 在无人值守时是否没有 `pts/`；SSH 登录时是否出现 `pts/N`。
- [ ] timesyncd 校时的时机；`date +%Y` 多久变成 2024+；`WARMUP_MIN=3` 是否足够。
- [ ] 首次开机后是否先出现好样本并写入 `good-<BSSID>`，之后坏样本才开始计数。
- [ ] 双网卡时备用网卡是否每轮写入自己的 `good-<BSSID>`；重启后 pending 的
      BSSID 先在备用网卡上恢复时，是否记“重启有效”而不是超时退避。
- [ ] 备用网卡的坏样本是否完全不计数、不动作、不写日志。
- [ ] `systemctl reboot` 未生效的 15 秒兜底：归零后 6 小时冷却与每日次数是否
      仍然生效（可以在测试机上用 `systemctl mask reboot` 或临时改 `systemctl`
      路径模拟，不要在生产设备上故意制造）。
- [ ] `wifi-watchdog.service` 的 `After=NetworkManager.service` 是否让首次
      tick 时 NM 已经就绪。
- [ ] `install.sh --with-autopick` 是否正确备份已有脚本并保持 0755；
      `--uninstall` 是否完全没碰 autopick。
- [ ] 修复版 `wifi-autopick.sh` 在双网卡同时在线时，是否不再每 5 分钟重连
      `wlan0`。
- [ ] 重启后 33 分钟验证窗口是否符合预期；退避 24 小时是否合理。
- [ ] `/run` 是否 tmpfs，重启后易失状态是否清空。
- [ ] `pending_verify`、`reboot-<epoch>` 是否在重启后保留。
- [ ] L1 升级 L2 不受 L1 冷却限制，是否符合预期。
- [ ] 60 秒 timer 在 460Mi 内存设备上的实际漂移与 CPU 占用。
- [ ] L1 的 `nmcli con down/up` 与现有 `wifi-autopick.sh` 同时跑时是否会互相抢连接
      （两者各有 60 秒 timer，本工具只有 10 分钟冷却，没有跨脚本锁）。

## 16. 设计取舍

- **采样、分类、判定拆成纯函数**：`parse_iw_link` / `classify_sample` 只做
  文本解析与比较；`decide_tick` 只读写状态目录与持久目录、做算术，不调用
  `iw`、`nmcli`、`date`、`who`。系统事实由 `now_epoch` / `current_year` /
  `uptime_seconds` / `interactive_login_present` 注入，主流程调用后填进
  `CTX_*`，自测则直接设 `CTX_*`。这样自测在 Git Bash 上不需要任何真实命令。
- **状态文件不用 `source`**：每个值一个单行文件，读取用 bash 内建 `read`，
  写入用 `printf`，避免每次 tick 大量 fork（设备只有 460Mi 内存）。
- **`nmcli -t` 的冒号转义**：`nmcli -g GENERAL.CONNECTION` 输出里的 `\:` 用
  纯 bash 参数替换还原成 `:`，不依赖 sed 的反斜杠行为（Git Bash 与 Debian 的
  sed 在这点上不一致）。
- **冷却用 uptime、跨重启用 epoch**：NTP 跳变不会让冷却瞬间失效；重启后
  易失冷却自然清零，跨重启的重启频率由持久历史约束。
- **冷却与升级分开**：L1 和 L2 各自有 `LAST_L1_UPTIME` / `LAST_L2_UPTIME`，
  同一级别不重复，升级不被 L1 冷却压制。
- **防假恢复用“累计”而不是“连续”**：动作之后好样本不清坏计数，只有连续
  3 个好样本才整体恢复。代价是“零星好样本 + 累计 3 坏”会升级 L2，但这正是
  防假恢复想要的效果。
- **日志节流**：正常 tick 不写日志，状态只写 tmpfs；重启历史、基线、退避
  单独放 `/var/lib`，避免 `/run` 重启丢失。
- **备用网卡只写持久侧**：备用网卡采样只做“写基线 / 验证 pending”两件事，
  不进入计数状态机、不写 `/run`、不动作。这样双网卡不会出现两套互相干扰的
  计数器，也补上了“备用网卡变成主路径时没有基线”的盲点。
- **重启失败兜底**：`systemctl reboot` 后 15 秒仍存活才归零易失级别；跨重启
  的 `reboot-<epoch>` 和每日次数不受影响，避免失败后立刻重试。
- **系统访问函数可替换**：`read_iw_link`、`route_interface`、
  `driver_of_interface`、`is_wireless_interface`、`SYSFS_NET` 都可注入，
  自测和 /tmp 里的集成模拟不需要真实 `iw`/`ip`。
- **`DRY_RUN` 也推进状态机**：否则观察模式永远看不到 L2。L2 在 DRY_RUN 下
  记录一次后置为已处理，避免每分钟刷日志。
