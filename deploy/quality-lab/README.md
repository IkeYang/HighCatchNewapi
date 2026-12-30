# HighCatch V7 独立监测与回放维护手册

适用于已经初始化的 BWH2 测试实例。所有 Linux 命令从仓库根目录运行，服务器命令在核对过主机密钥的 `ssh bwh2` 管理会话中运行。运维对象仅含 `highcatch-v7-*` 和 `hcv7.slice`。不要改动其他实例、Compose、共享代理、数据库或主机网络。

## 打开与检查

在 Linux 终端启动可选的网页转发。

```bash
bash deploy/quality-lab/open.sh
```

在同一台电脑访问 [独立测试后台](http://127.0.0.1:19190/)。如果本机端口冲突，可以运行 `bash deploy/quality-lab/open.sh 29190`，浏览器端口也改为 29190。使用单独保管的实验管理员账号。按 Ctrl+C 关闭网页转发。不要转发读接口，也不要把管理端口绑定到局域网或公网。

从 Linux 快速查看状态。脚本读取 V7 的服务、资源、发布代次和摘要，不转储秘密、原始响应或环境。

```bash
ssh -T -o StrictHostKeyChecking=yes bwh2 'bash -se' < deploy/quality-lab/status.sh
```

正常时隧道、监测、套接字、后台为 active，计时器为 waiting。采集服务是 oneshot，空闲时应为 inactive、Result=success。每隔一两分钟复查 generation、published_ms 和 age_s。切换发布文件的瞬间两个时间可能短暂不同。夜间没有新任务仍会推进发布代次。前端显示的时间默认是北京时间，systemd 主机时间为 UTC。

## 谁负责运行

| 服务 | 身份 | 职责与边界 |
| --- | --- | --- |
| `highcatch-v7-tunnel.service` | hcv7link | OpenSSH 主动连 DMIT 1，严格校验 Ed25519，只有本机 127.0.0.1 的 4186 转发到对方回环 4186。每 15 秒保活，连续 3 次失败退出，35 秒后重试，5 分钟内最多 5 次启动。 |
| `highcatch-v7-monitor.socket` | systemd 持有，权限 0600 归 hcv7lab | 私有 `/run/highcatch-v7/monitor.sock`，只供后台读摘要、费用和单次详情。 |
| `highcatch-v7-monitor.service` | hcv7read | 通过 socket 激活，最多 4 个读取线程槽，异常退出后间隔 30 秒恢复，5 分钟启动最多 5 次。 |
| `highcatch-v7-history.timer` | systemd | 启动后 45 秒开始，每 60 秒触发，精度 3 秒，不需要登录、前端或本地定时任务。 |
| `highcatch-v7-history.service` | hcv7read，主组 hcv7lab | 同一 oneshot 加独占 `flock`。单次网络预算 45 秒，服务上限 54 秒。检测身份变更时在同一预算内重新读取一次。其余失败留待下次计时器。 |
| `highcatch-v7-test.service` | hcv7lab | Go 可执行文件的 `quality-lab` 子命令，嵌入前端。只监听 127.0.0.1 的 19190。退出异常间隔 45 秒恢复，10 分钟内最多 4 次启动。 |

隧道、读取和后台分别持有不同权限。BWH2 的专用密钥只存在于 hcv7link 的私有目录。`ssh_config` 是模板，仓库内的 `dmit1.example.invalid` 必须在首次部署的私有副本中替换为已经核验的 DMIT 1 地址。不要覆盖现有可用的配置。只允许专门授权的受限转发用户访问 DMIT 1 的回环 4186，禁用代理转发、X11、交互 shell 和任意转发。主机密钥不符时停止 V7 连接，独立向管理员核验，不能关闭主机校验。

读取器用系统凭据加载只读令牌，验证已连接套接字对端的 UID 为 hcv7link 后才发送请求。只读范围限于 `GET channels`、`POST batch` 且正文为 `{}`、`GET history`、`GET probes/{id}`、`GET images/{id}` 和 `GET trial`。采集器只需要名单、批量状态和历史。监测每次请求最多 6 秒，名单重读、详情和图像在单个 12 秒读取预算内完成。界面展开后每分钟刷新摘要，收起后停止。看图和看费用时才读取相应数据。图片失效不改历史结论。严禁创建探测任务。

## 目录与保留

| 路径 | 使用方式 |
| --- | --- |
| `/opt/highcatch-v7/releases/<release>/` | root 管理的不可变程序目录，含静态 lab、guard.py、三个读取脚本和校验清单。`current` 指向活动版本，`reader` 指向 `current/reader`。 |
| `/etc/systemd/system/highcatch-v7-*`、`/etc/systemd/system/hcv7.slice` | 独立单元文件，仓库副本在本目录的 `systemd/`。常规版本切换不重新安装这些单元。 |
| `/etc/highcatch-v7/{ssh_config,known_hosts}` | 只供受控 SSH 身份使用的配置和固定主机公钥。 |
| `/etc/highcatch-v7/private/{quality.read,lab.env}` | root 私有，文件 0600。前者由 LoadCredential 挂给两个读取服务，后者只供实验后台。不要复制到源码、终端输出、截图或日志。 |
| `/var/lib/highcatch-v7/hcv7link/` | hcv7link 的 0700 目录，专用身份文件 0600。禁止从开发机复制私钥。 |
| `/var/lib/highcatch-v7/hcv7read/history/replay.sqlite` | 独立 0600 增量数据库。保存原始三元身份、探测编号、有效期和时刻，唯一键为数据流与探测编号。只保留最近 8 天。 |
| `/var/lib/highcatch-v7/published/replay.json` | hcv7read 写，hcv7lab 只读。父目录 0750，文件 0640。一次只发布一个经过脱敏的完整 schema 3 快照。相同目录的 `pressure` 是保护标记。 |
| `/var/lib/highcatch-v7/hcv7lab/` | 后台的 0700 工作目录，含 `quality-lab.sqlite`、`journal/` 和只读使用的旧版 `history.json`。禁止把旧快照写进新版数据库。 |
| `/var/lib/highcatch-v7/hcv7read/` | `guard.json`、`history.lock` 和 `resources.jsonl`。资源记录最多 4 段，每段约 1 MiB。 |
| `/opt/highcatch-v7/backups/` | 仅 root 可读。每次切换前用 SQLite backup API 复制两库并 quick_check，再备份已发布快照。只轮换本脚本写完并标记的备份，至少留最近 4 份及最近 7 天。未标记目录保留。 |

运行日志由 systemd 分单元收集，每分钟限量 10 条，后台 20 条。使用主机已有 journald 容量上限，不对共享日志执行清理或改配置。SQLite 删除过期事件后通常复用空闲页。快照上限 64 MiB 或 20 万条事件，回放最多 7 天，额外 1 天可用于预热。历史按天切片，每页最多 1500 条，满页继续拆分，增量重叠 15 分钟，旧未完成任务另行轮查。休息开始后等在途工作收尾再暂停已覆盖区间的历史读取，早晨从最后水位接续。无增删且身份、文件元数据吻合时，内核复制先前事件段并更新头部，缺失或变更则从索引重建。写临时文件、同步落盘、原子替换，失败保留前次发布，下一次从缓存恢复。

每次更新前检查 `df -h /opt /var/lib`、`df -i /var/lib`、`du -sh /opt/highcatch-v7/{releases,backups} /var/lib/highcatch-v7`。旧版本只在核对 `readlink -f /opt/highcatch-v7/current`、运行进程和上一可用版本后手动归档。保留当前、最近可回退版本及对应代码。禁止删除其他项目和未核实的目录。实验账号、审计及长期旧资料不在自动删除范围内。

## 调参和数据解释

- 选择 R、F、K 后选请求模型，来源有 DMIT v2 真实历史、等份基准估算、旧版五分钟归档和合成演练。旧档自动切换到原始时间和旧模型。自定义区间按所选时区解释，最长 7 天，结束端点不含在内。
- 真实检测按 `channel_id + actual_model + credential_revision` 关联。没有带生效区间的生产绑定时，显示独立监测别名，绝不凭相同编号或名称猜测。换版关闭旧区间，启用新别名及独立状态。旧 Windows 的绑定缺少远端身份，不可当在线绑定。
- 每份有效双测只计一次。指纹只做预警。新版使用真实 valid_until，独立零分有效，缺失、过期和未知不填零。恢复需要足够的通过次数和服务端解除证据。历史缺失解警记录会延长模拟等待，无法据此断言真实告警或切号时长。
- 同一模型的全部活跃线路构成等份估算分母，账号筛选只用于查看。可对照时长和低分时段的目标份额按实际时间积分，跳过休息、缺分和无目标区间。没有真实计划、执行约束、分派或会话证据时，对应字段保持未知。
- 点击摘要卡筛选有效、告警、复核和在测。回放页可跳到指纹异常、下一次双测或暂停恢复，点最大份额变化查看局部一小时。缩放、选账号、换指标和导出均复用浏览器已有结果。全量统计仍覆盖整个冻结窗口。
- 监测表的“回放本轮”关闭监测轮询并打开该模型最近 24 小时的真实窗口。只接受同一当前绑定内的双测任务和名单确认，两次读取都必须核对渠道、实际模型和凭据版本。缺少确认、匹配冲突或快照过旧时不给出位置。等待下一次增量后可以刷新。选“查看全部账号”清除高亮，保留该窗口和未保存参数。
- 冻结窗口约 20 分钟有效。调参防抖并取消旧请求。刷新历史、改数据源或范围后才取新窗口。CSV 用 M 和 L 序号标记本次模型与线路，保留时间戳、北京时间、原始与调整后指标和参数，空白单元格表示未知。序号不可作为跨窗口身份。文件仍包含业务数据，只保存在私有位置。
- 草稿、保存、继承、回退只作用于本机实验库，并校验版本以避免覆盖并发编辑。三组模型必须为 off，禁用所有渠道。`HC_V7_SHORT_QUALITY_POOLS` 和 `HC_V7_QUALITY_MIGRATION_POOLS` 必须为空，`HC_V7_DISABLE_PROBES=true`，`HC_V7_OPERATIONS=false`，`HC_V7_DIRECT_GROUP_KEYS=false`。禁止传入生产连接、`QUALITY_HISTORY_PATH`、`QUALITY_READ_TOKEN` 或生产 Redis。后台不启动网关派发、探测或计划刷新。

## 资源与保护

BWH2 有 8 个逻辑核，内存约 15.7 GiB，数据盘与根目录共享约 314 GiB。初测 CPU 空闲约 94%–97%，可用内存约 11 GiB，磁盘可用约 179 GiB。没有完整高峰基线，按低优先级、小配额运行。所有配额是上限。

| 对象 | CPU 与任务数 | 内存 |
| --- | --- | --- |
| `hcv7.slice` 合计 | 80% 即 0.8 个逻辑核，整机 10%，CPUWeight 和 IOWeight 均为 10，96 个任务 | High 768 MiB，Max 1 GiB，无交换额度 |
| 隧道 / 读取器 | 受总量约束，分别 6 / 14 个任务 | 上限 48 / 224 MiB |
| 增量 / 临时补采 | 各 35%，互斥，8 个任务，空闲 I/O 调度 | High 96 / 128 MiB，Max 160 / 192 MiB |
| 测试后台 | 60%，32 个任务，GOMAXPROCS=2，Nice=14 | Go 软目标 384 MiB，High 448 MiB，Max 576 MiB，SQLite 最多 3 连接 |

采集前运行 `guard.py`。低优先级采样读取 /proc、cgroup 和数据盘。每 5 分钟只读访问一次 SUB 的 `/health` 和 V1 的 `/api/status`。不向业务接口发流量。以下任一条件出现时执行保护。

- 连续两次 CPU 使用率超 70%、5 分钟平均负载超 5.6、I/O 等待超 10%、V7 内存超 690 MiB、可用内存少于 5 GiB 或可用磁盘少于 70 GiB，或连续两次健康采样有非 200、耗时达到 750 ms 或超时。此时拒绝新重回放和补采，持续压力下每 5 次只允许 1 次增量。
- 可用内存少于 4 GiB、磁盘少于 65 GiB、空闲 inode 少于 20 万或 V7 内存超 890 MiB 时立即跳过同步。保护标记由后续正常检查自动解除，禁止手动删除以绕过保护。
- 若系统仍紧张，先停 V7 测试后台。必要时按下面的流程停止全部 V7 组件。核对主服务健康、内存、磁盘、换页和 V7 自身事件后再恢复。

## 运行与停止

以下代码在 BWH2 的管理终端执行。常规更新无需重新加载 systemd 配置。只启动本项目的五个常驻单元，history.service 由 timer 激活，slice 由子单元拉起。

```bash
v7_units=(highcatch-v7-tunnel.service highcatch-v7-monitor.socket highcatch-v7-monitor.service highcatch-v7-test.service highcatch-v7-history.timer)
systemctl is-enabled "${v7_units[@]}"
systemctl enable --now "${v7_units[@]}"
systemctl list-timers highcatch-v7-history.timer
```

同一段中的 `v7_units` 是 Bash 数组。重新开终端时先定义数组。选择需要的操作逐条执行。

```bash
# 只停页面和计算，保留采集
systemctl stop highcatch-v7-test.service
# 恢复页面
systemctl start highcatch-v7-test.service
# 仅在读取器需要更新或恢复时
systemctl restart highcatch-v7-monitor.service
# 仅在确认身份配置正确且需要重连时
systemctl restart highcatch-v7-tunnel.service
# 手动跑一次增量。已有运行任务时 systemd 会合并请求
systemctl start highcatch-v7-history.service
systemctl show highcatch-v7-history.service -p Result -p ExecMainStatus -p ExecMainExitTimestamp
```

停止所有 V7 组件前确认没有正在运行的升级、回退或补采脚本。维护脚本退出时会恢复计时器，须等它们退出再执行停止。紧急时先停止临时补采单元，随后再核对计时器。

```bash
if systemctl is-active --quiet highcatch-v7-backfill.service; then
  systemctl stop highcatch-v7-backfill.service
fi
systemctl stop highcatch-v7-history.timer highcatch-v7-history.service
systemctl stop highcatch-v7-test.service highcatch-v7-monitor.socket highcatch-v7-monitor.service
systemctl stop highcatch-v7-tunnel.service
systemctl is-active highcatch-v7-{history.timer,history.service,test.service,monitor.socket,monitor.service,tunnel.service}
```

最后一条全部 inactive 时返回非零是正常现象。保持开机启用时可按上面的启动命令恢复。若需长期停用，另执行以下命令。全部操作保留数据库和快照。

```bash
systemctl disable highcatch-v7-{history.timer,test.service,monitor.socket,monitor.service,tunnel.service}
```

## 修复断档与补采

普通网络中断后优先让 timer 自动补齐。观察两个周期并对照发布水位与 SQLite。仅在核实存在历史缺口、资源宽裕且没有其他维护工作时，从 Linux 手动运行一次补采。

```bash
ssh -T -o StrictHostKeyChecking=yes bwh2 'bash -se' < deploy/quality-lab/backfill.sh
ssh -T -o StrictHostKeyChecking=yes bwh2 'bash -se' < deploy/quality-lab/status.sh
```

脚本取得升级锁，暂停 V7 计时器，等候现有任务完成。临时 `highcatch-v7-backfill.service` 在同一 slice 内以读取身份运行，沿用同一把采集锁，最多 195 秒。读取 8 天可得记录，保留去重，退出后恢复 timer。若 SSH 异常断开，重连后检查 timer，必要时单独 `systemctl start highcatch-v7-history.timer`。不要在正式采集目录里使用较短的 `--days` 覆盖保留范围，不要把旧版历史写入新库。

## 凭据与账号

- 更换只读凭据时在 BWH2 使用管理员的保密传输渠道，将只含新值的文件送至 `/etc/highcatch-v7/private/quality.read.next`。不要用命令行参数、聊天、明文 shell 历史、网页或日志传值。核对私有目录 0700、常规文件非链接、root 所有且 0600。保留旧值的安全副本直到验证成功。
- 暂停计时器，等增量结束，确认补采未运行。用同一文件系统的 `mv -T` 原子替换 `quality.read`，重启 V7 monitor，在 SSH 管理会话中启动一次 V7 history.service，随后恢复 V7 timer。用状态脚本确认真实连接及发布水位。若失败，核对授权或按相同流程恢复原文件。不要把令牌交给 Go 或前端。
- 更换专用 SSH 身份时只在 BWH2 以 hcv7link 新建独立密钥。管理员在 DMIT 1 为新公钥配置相同的来源地址及目标限制，核对主机指纹。保留旧公钥至新链路验证后再撤销。只重启 V7 隧道，核对 4186 的监听地址、进程 UID 和读取结果。
- `lab.env` 中的会话、加密、租户材料来自独立的安全随机源。不要复用网关配置。替换会话材料会使现有会话失效。加密及租户材料关系到已存数据和身份，须连同 V7 私有库安全备份，不能仅替换配置。网页账号保存在独立密码保管位置。

## 本地构建、上传与回退

在 Linux 的干净开发分支构建。Go、Bun、前端依赖及测试数据库留在开发机。内嵌前端须先构建。下列命令不向服务器发送源码树、依赖、原始迁移包或数据库。

```bash
set -euo pipefail
test -z "$(git status --porcelain)"
REL="v7-$(git rev-parse --short=12 HEAD)"
OUT=$(mktemp -d)
python3 -B -m unittest discover -s scripts -p 'test_v7*.py'
(cd web && bun install --frozen-lockfile && bun run typecheck && \
  bun run test src/features/scheduler src/i18n --maxWorkers=2 && bun run build)
go test -p 2 ./... -count=1
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -p 2 \
  -ldflags "-s -w -X github.com/QuantumNous/new-api/common.Version=v7-lab-$REL" \
  -o "$OUT/lab" .
sha256sum "$OUT/lab"
bash deploy/quality-lab/upload.sh "$REL" "$OUT/lab"
```

变更前先运行状态脚本，记录老版本。确认没有压力、补采或并发升级，活动服务身份正确。上传脚本只接受新目录，若要重用已暂存的版本，核对摘要后直接切换。从 Linux 执行以下命令，REL 必须是已验证的版本名。

```bash
[[ $REL =~ ^[a-z0-9][a-z0-9.-]{0,62}$ ]]
{ printf 'set -- %s\n' "$REL"; cat deploy/quality-lab/switch.sh; } |
  ssh -T -o StrictHostKeyChecking=yes bwh2 'bash -se'
ssh -T -o StrictHostKeyChecking=yes bwh2 'bash -se' < deploy/quality-lab/status.sh
```

切换脚本检查新旧版本校验清单、读取身份权限、Python 语法和资源条件。短暂停 V7 定时器，等待增量结束，备份 V7 两库和快照。切换 `current` 并重启 V7 读取器与后台。核对版本、运行文件及私有套接字，失败时恢复原版本，退出时恢复计时器。手动回退时将 REL 赋为记录的老版本名，重复上面切换和检查两条命令。确定版本支持当前库格式再回退。正常回退不还原数据库，因而保留新采集记录。核对至少两个周期后的水位。

若 SSH 中断或脚本被强制终止，先查看 current、V7 服务及计时器状态，按需恢复计时器。若 current 与进程不一致，先核对清单，再重启 V7 读取器与后台。数据库异常时保留损坏文件的独立副本，将备份恢复至新目录，离线执行 SQLite integrity_check，确认时间与发布代次并单独处理缺口。禁止把备份直接覆盖到活动库。

## 故障判断

| 现象 | 检查与处理 |
| --- | --- |
| 无有效分 | 先看北京时间、数据源连接、最近检测、valid_until 与告警。02:00–09:00 为休息时段。零分、未知和过期应分开。 |
| 监测无法连接 | 查看 V7 隧道的状态和重启次数，使用 `ss -Hlnpt 'sport = :4186'` 核对仅有回环 SSH 监听。身份或指纹不明立即停止 V7 读取，禁止手动发送令牌。 |
| 监测可用但历史停滞 | 比对 timer、Result、发布代次、磁盘余量和 pressure。检查最近的白名单错误码。新凭据应生成新的历史绑定，不能把旧分数改绑到新凭据。 |
| 保护生效或回放拒绝 | 检查系统负载、MemAvailable、数据盘与 `/sys/fs/cgroup/hcv7.slice/memory.events`。先让资源恢复。一次只计算一个窗口，必要时从 24 小时开始。冻结过期后重新载入。 |
| 进入启动限流 | 定位权限、端口、资源或授权问题后，只对故障 V7 单元执行 `systemctl reset-failed highcatch-v7-monitor.service` 等操作，再启动该单元。不得执行无参数的全局重置。 |
| 保存冲突 | 先记录未保存的调整，再刷新版本，核对其他标签保存的策略。不要以旧版本覆盖。 |
| 旧档、实际分派、会话栏空白 | 先核对所选数据源、模型、时间范围和当时的证据。数据缺失不能用当前计划、当前告警或合成数据补成历史事实。 |

只在受信任的管理终端检查本项目状态。以下命令从日志中仅提取计数和固定枚举，不打印上游正文。

```bash
systemctl show highcatch-v7-{tunnel,monitor,history,test}.service \
  -p Id -p ActiveState -p SubState -p Result -p NRestarts -p TasksCurrent -p MemoryCurrent
journalctl -u highcatch-v7-history.service --since '-30 min' -o cat --no-pager |
  grep -Eo 'quality_lab_pressure|sync_timeout|unverified_forward|identity_mismatch|invalid_batch|revision_conflict|snapshot_too_large' |
  sort | uniq -c
```

## 首次初始化的限定条件

本节供新建完全独立的空实验环境时复核，已安装实例不要重做。

1. 检查 x86_64、systemd 与 cgroup v2，确认已有 Python 3、OpenSSH、flock、SQLite 模块及回环 4186 和 19190 均可专用。离线准备三个无交互系统账号、上述私有目录、授权、固定主机公钥和配置。持有密钥的目录只授予 hcv7link。发布目录属 hcv7read:hcv7lab。私有凭据目录属 root。所有文件和目录不得与其他实例共用。
2. 按上传脚本的文件清单准备第一个 root 所有的版本目录，核验校验和，建立相对符号链接 current 和 reader。只放置本目录列出的独立单元。首次注册单元时由管理员核对系统兼容性与已有变更，勿重启共享服务。先核对 V7 隧道和采集，在专用目录按 1、3、7、8 天逐步验证，日常固定 8 天。
3. 在同等隔离的私有环境中，使用 `quality-lab` 子命令和 `HC_V7_LAB_INIT=true` 仅初始化不存在的 `quality-lab.sqlite`。先通过私有回环完成一次管理员设置，然后停掉初始化进程并移除初始化开关。该开关拒绝已有库。只有常规模式可以常驻，禁止正常网关模式。
4. `seed.py` 仅针对已停止、私有、全新的实验库。通过受保护的进程环境传入相同的实验租户材料。`--db` 为绝对路径，`--legacy` 只含脱敏的 lab-controls.json、lab-scheduler.sqlite、history.json，`--replay` 为独立采集的 schema 3 监测快照。先运行无 `--apply` 的只读预检，离线核对 R/F/K、模型与版本条数后再加 `--apply`。事务校验一致性，重复相同输入不变，不同输入拒绝。仅导入旧测试参数和版本信息，生成实验专用身份，渠道固定禁用，所有模型 off。不得导入生产用户、调度或分派记录。
5. 以 0600 权限安放预检过的旧档和实验库。检查服务用户实际读写权限后启用 V7 单元。验证状态、真实只读摘要、历史代次、回放和权限，再检查本机退出后至少两个采集周期。单元自启检查不等于重启实测，严禁用生产主机重启来验证。
