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

## 运行组件

|组件|用途|
|---|---|
|`hcv7prod.service`|完整私有后台、固定组鉴权、调度、转发、结算，监听 127.0.0.1 的 19207 端口|
|`hcv7edge.service`|独立 TLS 入口，13389 端口，24 并发，16 MiB 请求体，禁止公开后台|
|`highcatch-v7-history.timer`、`hcv7proxy.socket`|已有采集器单次拉取，原子发布 schema 3，详情按需读取|
|`hcv7sync.socket`、对端 `hcv7share.socket`|只传递范围内新增账号的必要配置，独立受限 SSH，与只读监测令牌隔离|
|`hcv7guard.timer`|分钟级资源和健康抽样，过载暂停重型报表，恢复采用低水位|
|`hcv7backup.timer`、`hcv7archive.service`|北京时间 03:12 起随机延迟最多五分钟，备份成功后分批归档|

`intake/` 传输只接受当前获授权的新增记录。一次性固定名单许可用完即撤销，不得把 `fixed.conf` 加入日常服务。不要直接执行凭据传输子程序或打印 socket 内容。排错只查服务状态、名单代次、问题状态和无敏感值的诊断信息。

### 监测断连或批次缺少采购倍率

新建正式网关的专用环境文件启用 `HC_V7_BILLING_FAILOVER=true`。旧实例在升级前单独备份 V7 的 runtime 文件，追加这项设置，仅在 V7 网关重新启动后生效。删除此项或设为 false 可停用备用直读。实验实例、非主节点、未分组、未确认映射和暂停的分组不主动读价。

监测可能继续返回检测结论，却暂时无法提供有效倍率。新批次缺价或原报价到期时，立即通知独立读价任务。快照超过 2 分钟未同步且原倍率剩余不超过 3 分钟时，也可提前读取。后台对仍有合格观测窗口的正常渠道，按相同凭据去重，仅读取上游 `GET /v1/sub2api/billing`。仅使用当前启用的单 Key OpenAI 渠道、HTTPS 443 端口、根路径或 /v1，拒绝重定向与私网地址。每轮最多 24 个不同凭据，单次 5 秒，整轮 20 秒。正常报价约 5 分钟重新核对，失败后至少间隔 90 秒再查。不会创建测试任务、发送模型请求或通过请求处理路径刷新报价。

只有 Key 计费对象中明确的实际倍率才可用。观测时间不能早于请求前 60 秒或晚于本地 30 秒以上。报价上限 10 分钟，上游有更短有效期时取较早者。原倍率缺失或到期后才在计划中标为供应商接口。原倍率恢复后立即优先使用。持续缺价时，同一组、同一映射区间、两端凭据版本与主报价截止时间一致才可复用未过期的上游报价。空批次不延长有效期。直读明确返回 401 或 403 时，该次查询不再使用原备用报价。读取及重新发布有短暂延迟。两种价格都缺失时保持未知，已确认的暂停与复核不解除。智力窗口到期且没有其他可行输入时拒绝派发。此时检查调度就绪数、价格和来源，HTTP 存活检查不能说明可派发。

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

`--cache` 通过三组、两种模型、两个接口和流式开关模拟 24 次交付，核对计费日志与六份统计。缓存命中率只统计同时报送输入量与缓存量的可信样本。明确返回的零计入，缺测不计入。没有可用计数时，已确认的监测账号仍按缓存下界求解，实际命中率保持为空。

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
