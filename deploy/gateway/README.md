# 独立 HighCatch V7 网关

这套部署使用独立的 New API 进程、SQLite WAL、服务账号与 HTTPS 证书。下列命令以已建好的独立实例为前提。其他站点的代理、数据、账号和证书均不在操作范围内。

## 日常管理

在登记过服务器主机指纹的管理机上，从仓库根目录执行。打开后访问脚本打印的回环地址，以正常管理员身份登录。管理连接退出不影响 HTTPS 转发、采集、备份和调度。

```sh
bash deploy/gateway/manage.sh open
bash deploy/gateway/manage.sh status
python3 -IB deploy/gateway/business.py status
bash deploy/gateway/manage.sh close
```

- 直连受阻时可用 `bash deploy/gateway/manage.sh open --clash`。本地端口冲突时，打开和查询时设置相同的 `HC_V7_ADMIN_PORT`。
- 管理机 `~/.config/highcatch-v7` 权限 0700。`admin.json` 为独立管理账号，`business.json` 为 R、F、K 三把普通固定组 Key，文件均为 0600。仅在本人可信设备上用本地编辑器打开。禁止将文件或展示内容的终端输出用于验收截图。
- 只有 `highcatch-v7-ca.pem` 需要交给接入客户端作为额外信任锚。签发私钥留在管理机。客户端必须验证 IP 和证书链。HTTPS 只接受标准 Bearer，允许 `GET /v1/models`、`POST /v1/chat/completions`、`POST /v1/responses`。模型列表不产生推理账本记录。
- 单独停用、启用、轮换时，用 `business.py disable R`、`business.py enable R` 或 `business.py rotate R`，可替换为 F 或 K。操作员必须持有当前组的交付文件。轮换立即使原凭据失效，需自行更新下游。SSH 回执中断后，先对原组重试同一轮换，再检查 `owner_file_matches`。不要删除未完成轮换的 pending 文件。脚本仅适用于这套独立 SQLite 实例。
- `issue.py`、`authorize.py`、`seed.py`、`bootstrap.sh` 只在初始授权和空库初始化时使用。日常升级无需重新初始化或复制任何生产站点的数据。

## 分组和调度

|工作台|固定分组|外部组号|允许的模型|
|---|---|---|---|
|R 极速先锋组|rapid|42|gpt-6.2-sol、gpt-6.3-astra|
|F 旗舰主力组|flagship|58|同上|
|K 官方高缓存组|official_k|92|同上|

正式进程同时开启 `HC_V7_DIRECT_GROUP_KEYS`、`HC_V7_OPERATIONS` 和 `HC_V7_REQUIRE_ACTIVE`。短周期保护和同组智力迁移名单分别由 `HC_V7_SHORT_QUALITY_POOLS`、`HC_V7_QUALITY_MIGRATION_POOLS` 指定。`HC_V7_DISABLE_PROBES` 禁止网关另发主动探测。实验进程继续使用自己的受限入口。

1. 在调度工作台选择分组和模型，检查账号、基址来源、凭据版本、数据有效期、告警和计划。新账号先留在管理员号池。只有手动选择组并明确确认，才建立业务能力和当天起生效的映射。
2. 监测名单两次完整缺失、相隔至少 45 秒才显示移除提示。可稍后处理、保留，或二次确认删除指定 V7 渠道。缺单个模型或采集失败都不等于删除。凭据变化时先核对新映射。旧版结论不能跨凭据继承。
3. 策略预览和冻结回放不发布配置。应用时按组或按模型写入同一个版本。长期方案先求解，H 仅组合一次，再按约束投影。状态为 `target_shortfall` 时检查缺口和零份额原因。早期缓存下界不代表实测命中率。
4. 检查私有 `/api/status` 的 `v7_readiness`。`leader`、`ledger`、`published` 描述调度主进程、账本和发布状态。`armed` 统计已开启的模型范围，`routable` 统计当前可选的计划，`protected` 统计实际叠加短周期证据的计划。夜间分数过期后只留有效窗口和必要的保护，不把过期成绩当作实时满分。
5. 用响应头的服务端请求编号核对调度回放中的 PlanID、Mode、Decision、实际账号和每次尝试。再核对消费和最终扣款。没有派发记录时只能验收目标计划和模型目录。不能将隔离上游的响应、影子计算或回放目标当作业务流量。

### 已分组账号的调整

打开「调度工作台 → 待分组号池」，关闭「仅看需关注」即可找到已分组账号。核对监测编号和 V7 渠道编号后，点击「调整分组」。弹窗预选当前分组。保留原有勾选可以增加分组，取消原组并勾选新组可以转组。例如从 R、F 改成 F、K 时，R 标记为移除，F 保留，K 添加。确认后点「应用分组」。点「取消」不会写入。至少保留一个分组，选项与原来相同时不能提交。

- 保留组沿用原绑定和历史。退出时结束旧映射并撤销该组能力。新增组只开放已确认的请求模型和实际模型，使用该组原有的模型权限、算法及约束，从生效时刻开始接收新证据。退出后再加入会新建一个时间段，旧段仍可回放。加入分组不保证立即获得流量。
- 主站全组缓存只沿用同一 V7 渠道和凭据版本的有效核验结果。原组的组内缓存不会转入新组。单独共享智力的账号保留独立的核价、用量和凭据归属。目标组已有同凭据渠道时会标明其 V7 编号并禁止重复加入。
- 监测名单、凭据或配置发生变化时，刷新后重新核对。若当前账号仍被暂停、正在逐步恢复，或目标调整会令正式计划不可用，请先处理提示原因。涉及草稿、固定分配或人工排空时先在原分组复核。此处不能绕过这些保护，也不会删除账号、重新获取凭据或更改主站分组。

接口沿用管理员号池的 `PUT /api/channel/scheduler/v7/accounts`。已分组账号使用 `action=reassign`，传入该行的监测编号、渠道编号和最新摘要，`pools` 为调整后的完整集合，另需明确确认和幂等键。首次分配仍使用 `assign`。服务端重新校验版本、名单和模型许可，预先计算受影响的计划，单事务提交分组、能力、映射、计划和审计。失败时刷新账号检查，重试同一份提交可沿用原幂等键。审计类型 `intake-reassign` 记录原分组、新分组和受影响的模型。

回退单次分组选择时，再次打开「调整分组」并选择原组。重加的组从新时刻开始计分。核对「分组账号」和「账号映射管理」的有效区间，再看正式计划与派发记录。隔离验收使用下方 `--intake` 用例，覆盖跨组、重启、保留、删除与历史。

## 运行组件

|组件|用途|
|---|---|
|`hcv7prod.service`|完整私有后台、固定组鉴权、调度、转发、结算，监听 127.0.0.1 的 19207 端口|
|`hcv7edge.service`|独立 TLS 入口，13389 端口，24 并发，16 MiB 请求体，禁止公开后台|
|`highcatch-v7-history.timer`、`hcv7proxy.socket`|已有采集器单次拉取，原子发布 schema 3，详情按需读取|
|`hcv7sync.socket`、对端 `hcv7share.socket`|只传递范围内新增账号的必要配置，独立受限 SSH，与只读监测令牌隔离|
|`hcv7cache.socket`、`hcv7cache@.service`|固定范围的主站缓存聚合，只接受本机 V7 账号的固定指令|
|`hcv7guard.timer`|分钟级资源和健康抽样，过载暂停重型报表，恢复采用低水位|
|`hcv7backup.timer`、`hcv7archive.service`|北京时间 03:12 起随机延迟最多五分钟，备份成功后分批归档|

`intake/` 传输只接受当前获授权的新增记录。一次性固定名单许可用完即撤销，不得把 `fixed.conf` 加入日常服务。不要直接执行凭据传输子程序或打印 socket 内容。排错只查服务状态、名单代次、问题状态和无敏感值的诊断信息。

### 上游异常与交付边界

固定组正式网关在 Chat 和 Responses 两条路径上区分供应商故障、请求拒绝和已开始交付后的中断。首包前会检查 HTTP 错误、200 内嵌错误、空结果和流式失败事件。可安全重放时，按现有会话、同组、模型、健康、智力、价格和次数限制重试。上游账号鉴权失败不会被当成本地业务 Key 失效。输入校验、内容策略、不可迁移的私有状态或不能重复执行的工具操作不靠切换账号绕过。

Chat 暂存开头的空角色和首批内容，首个有效内容后最多等待 200 毫秒，完成或达到 64 帧、256 KiB 门槛时提前处理。Responses 沿用现有首段缓冲。交付前失败不按成功交付结算，正常限长输出、拒答和工具调用按协议处理。已出字后不拼接另一账号的回答，保留已交付部分的正常计量，返回通用 `upstream_stream_interrupted` 或 `response.failed`，不补成功结束标记。候选全部不可用时返回网关错误。核验时同时检查客户端内容和结束事件、实际派发记录、账号、计划与结算，HTTP 200 本身不足以证明成功。

### 拉取主站缓存

在任一分组的「分组账号」或「成本与智力」页面使用「主站缓存」。三组共用一次拉取，默认每 5 分钟自动执行。可选 1 到 10 分钟或仅手动，修改后点保存。需要即时更新时点「立即拉取主站缓存」。相邻两次拉取至少相隔 60 秒。保存「仅手动」会停止后续自动拉取，已取得的快照按原有效期失效。切换页面、查看账号、预览方案或收到业务请求均不触发主站读取。

- 查看「主站缓存 · 全组 1 小时」列的命中率、参与计算的模型数、请求数和采用情况，点账号看输入、命中 token、快照时刻、有效期与计划来源。「计划已采用」表示该值进入该账号的计划输入，账号仍须满足可用性、智力和成本等约束。实际派发量请看 V7 记录。
- 每次按主站数据库时钟截整秒，统计从 60 分钟前（含）到快照时刻（不含）的所有有效输入。按已核验账号跨所有分组和模型合并，包括 R、F、K 以外的用量。缓存率等于缓存读取量除以未命中输入量、缓存读取量和缓存创建量之和。先合计 token 再相除。例如两个模型命中 80/100 和 900/900，账号缓存率为 980/1000，即 98%。排除无有效输入、缺少读取计数、模型缺失、负数以及明确标记模型不匹配的记录。零命中有效。
- 只向原授权清单内、账号和凭据版本仍匹配的 V7 分组提供汇总。主站仅变更组别时保留全站汇总。本组对照只计当前主站分组内、加入分组后的用量，无有效样本显示横线。对照值不参与分配。核验数与有用量的关系数均按账号与分组计，一个账号可以在多个组出现，不能据此累加全站请求数。仅凭监测名单、同号、同名或模型相同都不会自动匹配。
- 调度优先采用手动设置，其次采用已核验的主站全组缓存值，缺失或过期时采用 V7 自身有效观测，再按已有冷启动和约束逻辑处理。主站汇总不会进入 V7 实发、成功率、账单、收益或用量统计。调度回放的 `cache_source`、`sub_cache_pct`、`sub_cache_scope` 和 `sub_group_cache_pct` 从当时的计划导出，旧版缺失列留空。`sub_hourly_model` 是早期分模型值，`sub_hourly_account_average` 是历史组内值，`sub_account_all_groups_60m` 是当前账号全组、全模型的值。旧快照不参与新计划，保留拉取设置和历史计划。
- 拉取只由主节点后台执行，资源不足时跳过。失败不延长旧快照的效期。自原汇总时刻 15 分钟后停止采用。成功得到空批次或凭据不符时立即撤销对应参考。检查最近成功时间、有效期和计划更新状态，拉取排队成功并不表示计划已发布。
- 专用管理接口为 `/api/channel/scheduler/v7/sub-cache` 的 GET、PUT 及 `/sub-cache/run` 的 POST，后者也在同一调度前缀下。要求渠道敏感操作权限、正常认证和同源校验。写操作校验幂等键及基准版本，操作留审计记录。普通固定分组业务 Key 无权操作。

主站读取器只接收一条固定指令。它不接受调用方传入的 SQL、地址、账号或时间窗。BWH2 原有主站 PostgreSQL 16 在只读事务中按已有账号和时间索引做汇总，语句上限 1200 毫秒、锁等待上限 150 毫秒，事务以回滚结束。只返回核验后的计数和时间给 V7。该主机适配器独立于 V7 的三库通用存储。网关本身没有 Docker 权限，不设置旧的主站导入目录。不要将私有策略文件、原始响应或私有备份加入交付资料。

**从组内版升级时要同时切换读取器与网关。** 先把本版的 `switch.sh` 与网关放入同一新版本目录。将下述读取器文件及清单放在其 `cache/` 目录，保持 root 所有、目录权限 0700。策略只从本机既有读取器复制。记录旧网关与旧读取器各自的版本号。核对无在途请求、无积压账本、读取器冷却已结束，且服务单元一致。使用同一个新脚本执行配套发布及必要时的回退。

```sh
switch="/opt/hcv7prod/releases/$tag/switch.sh"
bash "$switch" "$tag" current "$tag"
# 仅在回退时执行，旧网关和旧读取器的版本号可能不同
bash "$switch" "$old_gateway" current "$old_reader"
```

配套发布只重启 `hcv7prod.service`，不会重载单元或重复安装 socket。自动模式校验 schema 3 快照，另需核对新计划与主站同一时间窗口的输入。旧版配置保存在独立记录里，切回旧版后请核对两个版本之间是否改过采集间隔。配置更新以较高的版本为准，同版本优先使用新版记录。

首次安装时将 `cache/` 的 reader.py、origin.py、usage.sql、install.sh 及三个单元配置以 root 身份置于已校验版本目录的 `cache/`，目录权限 0700。对上述文件生成 `cache.sum`。在同级 `ops/` 备好与现网一致的运维工具、更新的 backup.py 及 `ops.sum`。确认原有服务状态、V7 无在途请求和可回退版本后，在 BWH2 执行以下命令。安装脚本会先备份并验证 V7 本身。后续普通网关升级沿用该独立读取器，无需重复生成授权清单。

```sh
bash "/opt/hcv7prod/releases/$tag/cache/install.sh" "$tag"
systemctl is-active hcv7cache.socket
# 核验只读聚合，等待至少 30 秒再切换
bash /etc/hcv7prod/switch.sh "$tag"
```

先单独验证本机 V7 用户能取得一次聚合，留出读取器的冷却时间再切换网关。安装过程不重载主站或 V1。若需回退首次安装，先用 `switch.sh` 切回此前 V7 版本，再执行 `bash "/opt/hcv7prod/releases/$tag/cache/install.sh" "$tag" detach`。该命令核对版本与配置后仅停用本次读取器、撤下缓存配置并恢复原 V7 运维工具。保留数据库中的历史计划和设置。私有备份中的 `cache` 保存读取器版本，`cache-config/` 保存该版本的本地策略和单元配置。仅在原主机受限区域内恢复。

### 监测断连或批次缺少采购倍率

新建正式网关的专用环境文件启用 `HC_V7_BILLING_FAILOVER=true`。旧实例在升级前单独备份 V7 的 runtime 文件，追加这项设置，仅在 V7 网关重新启动后生效。删除此项或设为 false 可停用备用直读。实验实例、非主节点、未分组、未确认映射和暂停的分组不主动读价。

监测可能继续返回检测结论，却暂时无法提供有效倍率。新批次缺价或原报价到期时，立即通知独立读价任务。快照超过 2 分钟未同步且原倍率剩余不超过 3 分钟时，也可提前读取。后台对仍有合格观测窗口的正常渠道，按相同凭据去重，仅读取上游 `GET /v1/sub2api/billing`。仅使用当前启用的单 Key OpenAI 渠道、HTTPS 443 端口、根路径或 /v1，拒绝重定向与私网地址。每轮最多 24 个不同凭据，单次 5 秒，整轮 20 秒。正常报价约 5 分钟重新核对，失败后至少间隔 90 秒再查。不会创建测试任务、发送模型请求或通过请求处理路径刷新报价。

只有 Key 计费对象中明确的实际倍率才可用。观测时间不能早于请求前 60 秒或晚于本地 30 秒以上。报价上限 10 分钟，上游有更短有效期时取较早者。原倍率缺失或到期后才在计划中标为供应商接口。原倍率恢复后立即优先使用。持续缺价时，同一组、同一映射区间、两端凭据版本与主报价截止时间一致才可复用未过期的上游报价。空批次不延长有效期。直读明确返回 401 或 403 时，该次查询不再使用原备用报价。读取及重新发布有短暂延迟。两种价格都缺失时保持未知，已确认的暂停与复核不解除。智力窗口到期且没有其他可行输入时拒绝派发。此时检查调度就绪数、价格和来源，HTTP 存活检查不能说明可派发。

计划开始计算时会固定取数时刻。若计算期间后台刚好收到新的有效报价，早于接收时刻的计划只能采用当时已经收到且仍有效的上一笔报价。从收到新报价开始使用新值。每个绑定在内存中最多保留一笔前值，不延长有效期，不跨凭据或映射借价，新值到期后也不会退回前值。服务重启时需要重新核价。第一笔报价到达前可短暂显示待核价。

### 同一监测线路下的不同 Key

在分组账号页打开「账号映射管理」，按实际模型选择监测线路和绑定范围。只有两端凭据相同才选「同一 Key · 智力和倍率」。明确确认两把独立 Key 共用智力证据时，选「仅共享智力 · 独立核价」。保存前核对组、两端编号、实际模型和范围。不会自动识别不同 Key 为同一账号。变更范围或解除绑定均建立时间边界，保留之前的历史。

仅共享智力时，目标渠道从生效时间开始接收指纹、鹈鹕、告警和复核状态。既有未解除告警立即保留，等待新双测后才会有新分数。各组仍按自己的参数计算 H 和分配。监测线路的报价、报价有效期和倍率变动不进入目标渠道。网关保留本渠道人工覆盖，按本渠道自己的有效数据及后台直读核价。使用直读时须启用已有的 `HC_V7_BILLING_FAILOVER`。无有效价格时按原缺价逻辑处理。主站缓存按各自账号取值，派发、用量和计费分别记录。

映射写入接口要求现有敏感管理权限。仅共享智力的编辑须显式提交 `quality_only: true` 和 `confirm: true`，并校验两端版本、当前模型、成员及目录时效。不能通过此类关联自动确认其他账号、代领凭据或将独立 Key 列为监测账号的删除对象。只读目录仍返回真实的监测版本，另用 `quality_only` 区分。存储时将此版本单独写入 `quality_only_revision`，留空同凭据的 `remote_revision`，回退旧网关会停止使用这条共享证据。回退前优先通过新后台解除共享关联，核对剩余可路由账号，并保留 V7 一致备份。旧版不支持编辑此类关系。

复测时在独立测试库运行 `go test -count=1 -v ./service -run 'TestPoolSourceMatrix/[^/]+/shared_quality'`。覆盖范围包括不同倍率、失效、切换版本、仅共享关联无凭据归属权及持久化。下方网关联调另核验批次冲突、确认、重启及解除后的历史。

## 本地构建和隔离验证

在干净的开发分支提交上执行，使用项目锁文件和 Go 模块版本。`offline_relay.py` 仅启动临时回环监听、专用测试用户和模拟上游。需要 Requests、argon2-cffi、cryptography，`--sdk` 另需支持 Responses API 的 OpenAI Python SDK。

```sh
set -eu
umask 077
tag=$(git rev-parse --short=12 HEAD)
out=$(mktemp -d)
(cd web && bun install --frozen-lockfile && bun run build)
GOMAXPROCS=6 go build -buildvcs=false -ldflags "-s -w -X github.com/QuantumNous/new-api/common.Version=v7-$tag" -o "$out/highcatch" .
GOMAXPROCS=4 go build -buildvcs=false -trimpath -ldflags="-s -w" -o "$out/edge" ./cmd/hcv7edge
(cd "$out" && sha256sum highcatch > SHA256SUMS && sha256sum edge > edge.sum)
go test -c -o "$out/hcv7edge.test" ./cmd/hcv7edge
python3 -B deploy/gateway/offline_relay.py "$out/highcatch" --edge-test "$out/hcv7edge.test"
for mode in sdk intake concurrent handoff migration expiry cache; do
  python3 -B deploy/gateway/offline_relay.py "$out/highcatch" --edge-test "$out/hcv7edge.test" "--$mode"
done
```

`--cache` 通过三组、两种模型、两个接口和流式开关模拟 24 次交付，核对计费日志与六份统计。缓存命中率只统计同时报送输入量与缓存量的可信样本。明确返回的零计入，缺测不计入。在这个未配置主站读取器的隔离用例中，没有可用计数时，已确认的监测账号仍按缓存下界求解，实际命中率保持为空。

运行 `(cd deploy/gateway/cache && python3 -B -m unittest -v test_reader)` 可验证授权范围和聚合校验。可选设置 `HC_V7_CACHE_TEST_PG` 指向单独的本地测试集群 Unix socket，并安装 psycopg 3 以运行 SQL 夹具。测试在独立随机库中执行，结束后删除该随机库。严禁传入生产库连接。

在 `--expiry` 中，六份回环计划的双测有效期落在同一秒。测试不再更新文件，并发请求须等待后台按实际有效期发布新计划。每笔都核对组、模型、新计划编号、实际派发和最终账本。正式服务不延长旧输入的有效期。临近截止时，固定分组入口最多等待至该整秒截止后的第 2 秒，未获得有效计划时拒绝请求。

`--handoff` 和 `--migration` 在监测时段验证连续异常触发的暂停。休息期不累计连续检测次数，改用明确待复核和解除状态验证暂停、迁移与恢复限制。日间和夜间结果分别保留，不能用其中一种替代另一种。

对真实但完全隔离的测试库注入 `TEST_MYSQL_DSN` 和 `TEST_POSTGRES_DSN` 后运行 `go test -count=1 -v ./service -run 'TestPoolSourceMatrix|TestGatewayDispatchAttemptResults'`，确认三种数据库均执行且无跳过。不可使用线上库。

## 升级和回退

仅对本实例使用有权限的管理连接。先核实主机、专属进程和剩余空间。将程序和校验清单上传到新的 `/opt/hcv7prod/releases/<tag>/`，用 `sha256sum -c` 复核，授予服务账号执行程序所需的只读和执行权限。切换前确认新版本支持当前数据格式、当前已选模型、凭据和服务单元。记录旧的 `current`、`edge`、`ops`、`reader`、`intake` 目标。运维组件可单独校验和切换。

- 后台和网关使用 `bash /etc/hcv7prod/switch.sh <tag>`。监听器使用 `bash /etc/hcv7prod/switch-edge.sh <tag>`。两者分别获取发布锁、备份并复核校验和，只重启各自的 V7 单元。探活失败会尝试恢复前一个链接。手动回退使用同一命令和已核验的旧标签，分别核对两个组件。
- 备份目录为 `/opt/hcv7prod/backups`。使用 `python3 -IB /opt/hcv7prod/ops/backup.py verify <备份目录名>`。保留五份发布备份和七份每日备份。备份包含敏感资料，只能在受控服务器目录内使用。校验通过后仍应在隔离目录验证恢复和数据完整性。
- 程序回退保留当前业务库。旧库快照不能直接覆盖在线库，会丢失备份以来的额度和派发记录。确需灾难恢复时，先单独停接 V7 请求，等未结算请求结束，保留故障现场，确认恢复点和增量账本，再恢复同一时点的数据库、日志队列和匹配的设置。不得混用其他快照的 WAL 或 SHM 文件。
- 证书续期使用新的私有临时目录。执行 `bash deploy/gateway/cert.sh <新目录绝对路径> <专用IPv4> <原签发目录绝对路径>`。仅更新该实例的服务端证书和对应私钥。重启 `hcv7edge.service` 前备份旧证书对。用原 CA 复核服务端证书和 IP，测试模型目录。签发密钥不得上传。

## SQLite 并发与会话终止

正式固定网关使用多连接 SQLite，WAL 允许只读快照与写入并行。设置 `HC_V7_REQUIRE_ACTIVE=true` 且 `SQLITE_MAX_OPEN_CONNS` 大于 1 时，未显式指定 `_txlock` 的 SQLite 连接默认使用 `BEGIN IMMEDIATE`。这让写事务在读取可变状态之前取得写入权，避免计划发布与后台退出重叠时，旧快照升级写入失败。调度控制快照以只读事务加载。保留原有 3500 毫秒锁等待上限，超时按失败处理，不能重放计费或撤销事务。

按 ASVS V7.4.1 要求，退出必须在服务端终止会话。运行 `go test -race -count=1 ./model -run 'TestSQLiteConnectionPolicy|TestRevokeUserSessionByRefreshHashRequiresSecret|TestRotateUserSessionRefreshRaceAndReuse'` 可核对撤销期间调度写入、失效、刷新凭据校验和只读并发。保持原有权限、来源校验、Cookie 和过期规则。上游不可用或数据库写入失败时仍需核对操作结果。

## 变更依据

沿用 New API 管理登录、权限和令牌生命周期。号池复用项目的表格、对话框、确认弹窗和已有表单。策略编辑复用已有调参组件并增加可拖动曲线、对照预览和原子版本提交。业务请求先检查服务端分组和模型范围，每次派发再次核对授权和可用计划。固定组不会切换到原生无约束路由。

参考 [OWASP ASVS 5.0.0](https://github.com/OWASP/ASVS/releases/tag/v5.0.0) 的 V7.4.1、V8.2.1–V8.2.3、V8.3.1–V8.3.2、V14.2.6、V16.2.5、V16.5.1–V16.5.3，以及 [Authentication](https://cheatsheetseries.owasp.org/cheatsheets/Authentication_Cheat_Sheet.html)、[Session Management](https://cheatsheetseries.owasp.org/cheatsheets/Session_Management_Cheat_Sheet.html)、[Password Storage](https://cheatsheetseries.owasp.org/cheatsheets/Password_Storage_Cheat_Sheet.html)、[CSRF Prevention](https://cheatsheetseries.owasp.org/cheatsheets/Cross-Site_Request_Forgery_Prevention_Cheat_Sheet.html) 和 [Secrets Management](https://cheatsheetseries.owasp.org/cheatsheets/Secrets_Management_Cheat_Sheet.html)。验证范围包括普通固定组授权、模型限制、停用与轮换、日志脱敏、计划失效和私有续传。未做整站 ASVS 认证。
