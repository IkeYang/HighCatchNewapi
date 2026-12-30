# DMIT 1 只读监测与 V7 历史接入

## 2026-12-30 版实时看板

在「调度工作台 → 智力历史回放与调参」顶部展开 **DMIT 1 · 上游智力监测（只读）**，例如 `/pools/F?tab=quality`。需要后台渠道读取权限。面板显示读取身份获权的全部监测线路。DMIT 编号独立于当前组的账号，切换组不会将两者自动绑定。展开时约每 60 秒读取一次名单和批量结果，收起后停止轮询。看板不读写历史采集器的数据库、绑定文件或 `history.json`，也不设置任何调度开关。

- 页面先列线路数、有效组合数、未解除告警和在测数，待人工复核与异常排在前面。北京时间 09:00 至次日 02:00 常规每 10 分钟检查指纹、每 30 分钟双测。异常组合可能提前补测或约每 5 分钟复测。计划和在测状态均按上游返回展示。夜间保留历史和未解除告警。
- 指纹独立预警，不能据此判定底层模型身份。鹈鹕与指纹各自按检测编号加载详情。图片只读取双测标明存在的 PNG，原图过期不改变历史结论。单次通过也可能仍有告警，解除或转人工复核由上游决定。
- 只有 `status=ok`、分数为有效数字且 `valid_until` 严格晚于当前时刻才计为有效。0 分计入有效组合。`pelican-final-v2` 取鹈鹕的 0 或 1，旧策略保留原分。Key 倍率按独立的有效期和直读值校验，未知不反推。近 24 小时的变动是独立的历史事件。
- 费用仅在打开「今日监测费用」时汇总北京时间今天的固定线路历史，包含已移除线路。每轮优先已核金额，缺少时才采用估算，另加判图折算。显示不完整和进行中的轮数。上游 1 额度暂按 ¥1 估算，实际以核账为准。满 1500 条会拆分时间段，无法证明完整时整次查询失败。首日 `trial` 归档不参与。前端没有付费检测入口。
- [双周期历史回放](QUALITY_REPLAY.md#双周期历史回放)提供 F 组案例。看板快照仅展示最新状态，不能代替一段时间内的独立历史记录。

### 先离线验收

在解压后的读取包目录运行 `python3 -B test_offline.py`。在仓库根目录运行以下命令。临时目录应位于仓库外，脚本使用 Python 3.9+，后台套接字使用 Unix。

```bash
python3 -B scripts/v7_quality_monitor.py --demo
python3 -B -m unittest discover -s scripts -p 'test_v7*.py'
go test ./router -run '^TestMonitor' -count=1
(cd web && bun run test src/features/scheduler/quality/__tests__/monitor.test.tsx)
```

演示命令无网络读取。随包 `sample.json` 的副本位于 `scripts/testdata/dmit_quality_sample.json`，冻结在北京时间 2026-12-30 10:22。应看到 1 条虚构线路、1/1 有效、0 个未解除告警、0 个在测，鹈鹕 10:01、指纹 10:21，倍率由 0.15× 降至 0.12×。演示模式明确标记 `demo=true`、`connected=false`，禁用详情、图和费用。正式模式读取失败不会自动切换到演示或返回旧缓存。

### 在获授权的主机启用

1. 复用已确认的专用 SSH 转发。若 4186 已占用且用途不明，先核对进程，不重复启动、不发送凭据。新机器按包内 README 在交互终端运行 `python3 quality.py init`，仅将公钥交管理员授权。管理员另行安全提供只读凭据，私钥与口令留在本机。确认端口空闲后才用 `python3 quality.py tunnel` 建立专用转发，保留服务器公钥校验。读取进程须与转发处于同一网络命名空间。
2. 在包目录使用已有授权运行 `python3 quality.py check`、`python3 quality.py summary`，按需运行 `python3 quality.py costs`。确认连接成功与质量异常分开报告。不要将站长口令、Cloudflare 网页地址或其他上游密钥用于接口读取。
3. 将 `QUALITY_READ_TOKEN` 仅安全注入独立的 Python 读取进程。不要写入命令、配置仓库、日志或浏览器。以下为该进程的启动命令，路径归专用服务用户所有，和 Go 后台共享同一路径及 UID。容器部署只需将私有目录同时挂给二者。使用现有服务管理器运行即可。

```bash
state="$HOME/.local/state/hc-monitor"
install -d -m 700 "$state"
python3 -B scripts/v7_quality_monitor.py --socket "$state/quality.sock"
```

4. 仅向测试实例的 Go 后台设置 `QUALITY_MONITOR_SOCKET` 为上一步展开后的套接字绝对路径。按仓库方式构建前后端后打开看板。需要离线试用页面时，单独使用 `--demo --socket "$state/quality.sock"` 启动同一脚本，无需隧道或只读凭据。两个模式不能共用已占用的套接字。切换前停止旧进程，若异常退出遗留路径，先核实没有活跃进程再清理。撤销接入时取消该变量并停止读取进程。
5. Go 仅提供 `/api/channel/scheduler/v7/quality/monitor/` 下的 GET `summary`、`probes/:probe`、`images/:probe`、`costs`，复用后台认证和 `ChannelRead`，不转发浏览器请求头或查询参数。Python 通过权限 0600 的本机套接字响应，未新增 TCP 监听。`scripts/dmit_quality.py` 取自随包客户端的只读部分，保留 `summary` 与按日费用口径，限定响应体积、图片格式和请求范围。固定访问 `http://127.0.0.1:4186/v2/quality/`，不跟随跳转。除全量只读 `POST batch` 的空对象正文，其他调用均为 GET。
6. 校验名单与结果中每个 `(channel_id, actual_model, credential_revision)` 恰好对应一次。换版或 409 重新拉取一次，持续冲突停止展示。详情和图片再校验当前编号及身份，过时弹窗关闭并更新名单。未配置、授权被拒、连接异常、版本变化和缺图分开处理。超时或单次查询过大时请检查读取器和隧道，费用也可在包目录按需查询。不要因连接失败发起补测。

## 双周期历史回放

打开 `/pools/F?tab=quality`，也可选 R、K 组。「合成演练」默认展示新版案例，选项名为「指纹预警与鹈鹕加密复测」。该模式无需 SSH 与只读凭据，仍需已有的后台渠道读取权限、有效绑定和获授权模型。真实历史模式与实时看板可分别启用。

### 读取真实历史

1. 先按上文复用已授权的专用转发，在包目录完成离线测试与 `check`、`summary`。在仓库外准备私有目录，复用[已核实的 bindings.json](#首次接入)。映射文件仍为 schema 2，凭据换版要关闭旧区间并登记新版本。新模式只拉取已映射的获授权组合，未映射项只计数。
2. 在仓库根目录执行下列命令。示例先取最近一天，`QUALITY_READ_TOKEN` 仅注入独立读取进程。交互运行也可加 `--prompt-token`。首次拉取已包含所选天数，无需重复补采。

```bash
state="$HOME/.local/state/hc-quality"
python3 -B scripts/v7_quality_history.py --state-dir "$state" --replay --days 1
```

3. 把**测试后台**的 `QUALITY_REPLAY_PATH` 设为该目录下 `replay.json` 的绝对路径。按现有部署方式让测试进程读取该配置。后台仅读取私有文件，绝不需要读接口凭据。不要把新快照设为 `QUALITY_HISTORY_PATH`。不改生产配置、调度开关、线路和路由。测试配置已指定新文件时，读取失败会明确显示不可用，不回退到旧文件或合成数据。取消该变量可恢复原回放来源。
4. 要观察后续状态，可在已有任务管理器中让这条只读命令约每 60 秒执行一次，不并发运行，不改变上游探测频率。选择固定保留天数，默认 7 天，最长 8 天，缩短保留期会清理更早的回放缓存。仅查看既有结果时不需要常驻轮询。后台手动刷新历史才生成新的冻结窗口，拖动参数不会查询上游。
5. 选择实际模型对应的请求模型与账号，核对界面上的同步截止时间、指纹次数和有效双测次数。确认不显示「当前使用旧版历史」。缺少历史计划时查看 h 或手动选择当前基准估算，真实分派和改绑必须有历史证据。未授权、隧道失败和快照过旧都不代表线路异常。

### 新旧数据的边界

- `--replay` 使用单独的 `replay.sqlite` 和 `replay.json`，快照格式为 schema 3。原有 `history.sqlite`、`history.json` 与生产保护路径不读写新数据。正式采集使用 `channels`、`batch` 和 `history`，不取图、不查费用、不创建检测。名单与批量结果冲突时在同一超时预算内刷新一次，仍失败则保留上次快照与原时间戳。
- `history` 的 `detail.scope=fp` 只贡献独立指纹。`both` 和旧双测按历史任务编号去重。按记录的可用时间回放，明确的非 ok 状态不会计分。历史任务没有 status 时仅接受 state 为 done 的已完成判定，还需要合法分数和有效期。新版识别 `pelican-final-v2` 或 `detail.policy=continuous`。单测缺分、无图是正常现象。当前批量结果只记录告警、复核、休息状态的变化和新双测对应的状态确认，不用它补造缺失的历史分。
- 增量读取重叠 15 分钟，复查已知未完成任务。常规 10 分钟、30 分钟间隔和夜间休息不会触发旧 450 秒断档补采。确需补齐上游延迟入库的记录，可在同一条命令上加一次 `--backfill`。常规网络预算 45 秒，手动补采 180 秒，快照上限 64 MiB 或 20 万条事件。不要定时全量补采。若上游历史缺少当时的告警与解警标记，过去的恢复时刻可能无法确认。

### 隔离验收

用本地开发机或独立测试实例运行以下检查，不需要对生产服务做压测。Go 测试需依照仓库版本准备工具链与前端构建产物。验收示例与期望值见 [F 组离线验收例](QUALITY_REPLAY.md#f-组离线验收例)。

```bash
python3 -B -m unittest discover -s scripts -p 'test_v7*.py'
(cd web && bun run typecheck && bun run test src/features/scheduler/quality src/i18n --maxWorkers=2 && bun run build)
go test -p 2 ./service -run 'TestCadenceReplay|TestQualityEvidence|TestShortReplayWindows' -count=1
```

## 旧版 V7 只读检测历史接入

下文记录早期五分钟采样、旧评分和已验证绑定下的原有采集器。它仍供未配置新快照的回放和原保护逻辑使用。新看板独立运行，**无需执行下文的绑定、定时采集或调度配置步骤**。

`scripts/v7_quality_history.py` 在调度后台进程外运行。它读取已产生的检测，把去重事实保存在私有 SQLite 缓存，再原子发布 `history.json`。Go 的 `service/pool_short_evidence.go` 读取这份文件。运营台调参复用冻结的回放数据，模拟与调度均无需向甲发起检测。

**联调状态**　2026-12-28 在获得授权后，使用正式客户端在 DMIT 本机回环接口校验了以下六个端点，并通过独立采集器运行首次补采及两次增量同步。测试库只使用脱敏的虚拟渠道、模型与绑定，不能据此断言已核实生产映射。本机专用 SSH 用户隧道仍需单独验收。

## 首次接入

1. 若已有可用隧道，复用原身份、主机校验与凭据。首次接入时，在仓库外私有目录核对甲提供的读取包及 `known_hosts`，使用 Python 3.9 以上版本、SSH 和 `ssh-keygen`。由机主在本机执行包内的 `python3 quality.py init` 并输入口令。只将完整的 `ssh-ed25519` 公钥行交给甲，等明确授权后再建立隧道。
2. 确认回环端口 4186 未被其他程序占用。使用包内 `python3 quality.py tunnel`，验证主机指纹，异常时停止。采集器只连接同一网络命名空间的 `127.0.0.1:4186`，不经过代理，不跟随重定向，不允许自定义地址。回环端口本身无法鉴别隧道对端，务必在受信环境下运行。不要把此端口映射到公网。
3. 本机依次用授权客户端的 `check`、`channels`、`batch`、`trial` 校验范围和返回结构。仅向读取进程注入 `QUALITY_READ_TOKEN`，也可使用下述隐藏输入。不要把令牌填入参数、配置、Git、浏览器或日志。Go 后台只需快照文件的读权限。
4. 在仓库外创建独立目录，例如 `$HOME/.local/state/hc-quality`，使用运行采集器和后台的专用账号，目录权限 0700，文件权限 0600。每个部署或授权范围使用独立目录。目录中的 `bindings.json` 只包含经双方核验的身份映射。它由负责接入的管理员维护，运营人员无需手动导入历史分数。

以下映射仅用于说明字段。真实值来自甲的授权目录和本地 V7 的绑定、账号记录、渠道、模型映射及凭据版本。

```json
{
  "schema_version": 2,
  "bindings": [
    {
      "pool_id": "F",
      "binding_version": "1",
      "channel_id": 12,
      "account_id": "acct-42",
      "model": "alias",
      "actual_model": "actual",
      "credential_revision": "local-3",
      "remote_channel_id": 891,
      "remote_revision": "remote-2",
      "from_ms": 1754913600000,
      "until_ms": 0
    }
  ]
}
```

- `binding_version` 是本地 `cfg.Binding.Generation` 的正十进制字符串。账号用本地可识别的脱敏标识。甲的渠道和凭据版本分别填入 `remote_channel_id` 与 `remote_revision`。若甲的目录还带有 `account_id`，映射需增加 `remote_account_id` 字符串，且必须完全一致。仅凭账号名称、相同数字、成本倍率、列表顺序无法建立映射。
- `from_ms` 为可证明的绑定开始时间，`until_ms` 为不包含在内的结束时间，0 表示仍有效。旧绑定要保留历史区间。换凭据须关闭旧区间，登记新的本地与远程版本。重复绑定、交叠区间、同一路径的身份冲突会中止同步。移除映射即不再将该映射投影到下一份快照。
- 同一真实检测可绑定多个组或请求模型，按远端渠道、实际模型、远端版本和远端账号去重存储。每组的状态按自己的有效绑定重算。未映射的授权身份仅参与本地补采与缺口统计，不给任何组分配分数。

## 授权后运行

在仓库根目录运行。下列命令要求已验证隧道和映射，`--verify` 会读取各身份最近的一条探测详情及存在的图片，在内存检查 PNG 后丢弃。只有获得图片和费用读取授权时才使用此选项。

```bash
state="$HOME/.local/state/hc-quality"
python3 scripts/v7_quality_history.py --state-dir "$state" --prompt-token --verify
```

首次核验通过后，按需在本机现有的定时机制中约每 60 秒执行一次以下命令。令牌由专用进程环境注入。原版本按约 5 分钟一次设计，当前双周期请参阅上方说明。同步频率不改变检测频率。

```bash
python3 scripts/v7_quality_history.py --state-dir "$state"
```

将后台服务环境的 `QUALITY_HISTORY_PATH` 设为该目录下 `history.json` 的绝对路径。通过后台加载历史，核对探测时间、实际模型、原始分、分项、过期状态和重复计数。在同一窗口再次同步，既有探测不应增加连续次数。缺少历史计划时只能确认检测与保护轨迹。估算基准、合成演练和真实路由日志应区分查看。

`HC_V7_SHORT_QUALITY_POOLS` 和 `HC_V7_QUALITY_MIGRATION_POOLS` 分别控制新会话调权与旧会话迁移，初次验证均留空。单纯接入历史不会授权切流。原有 `scripts/v7_inputs.py` 继续使用自己的 HTTPS 校验及 v1 请求，两个脚本、输出路径、凭据和运行开关相互独立。回退时先撤销相关运行开关并按既有方式重载，确认新计划和亲和行为后停止定时任务。需要继续浏览合法旧历史时可保留只读快照。

## 读取契约和故障处理

正式客户端静态检查确认 `/history` 查询参数白名单仅含 `channel_id`、`actual_model`、`kind`、`limit`、`from`、`to` 和 `credential_revision`，`limit` 范围为 1–1500；不允许 `start`、`end` 或 `cursor`。`/batch` 必须返回 `schema_version: 2`。其他 JSON 端点若返回版本字段，采集器要求其为 2；正式包的 README 没有证明所有端点都带版本字段。下表列出本轮实测格式。

| 路径 | 预期内容 |
| --- | --- |
| `GET /v2/quality/channels` | 正式客户端按每条记录的 `channel_id`、`credential_revision` 和 `actual_models` 数组核对组合；可选 `account_id`。采集器按模型数组展开组合，不能把渠道目录行直接当作单模型行。 |
| `POST /v2/quality/batch` | 请求体严格为 `{}`。正式客户端要求 `schema_version: 2`，核对目录中的每个渠道/模型组合均有且只有一条 `scores` 记录。 |
| `GET /v2/quality/history` | 身份三元组与 RFC3339 UTC 的 `from`、`to`，按 **detail.created** 左闭右开查询，返回按创建时间倒序的 `items`。单次不超过 24 小时，`limit=1500`。无游标，满页时二分时间窗口。发现截断标志、无法细分的满页或身份冲突即拒绝发布。 |
| `GET /v2/quality/probes/{id}` | UUIDv4。核对顶层与 detail 里的身份、任务编号和状态。由 `detail.art.image` 判断图片。未评分且 art.status 为 unknown 时可能缺 image，原因只统计有无，禁止写入上游错误原文。 |
| `GET /v2/quality/images/{id}` | 仅对明确有图的探测检查 `image/png`、文件头、块长度、CRC、图像数据及结束块。 |
| `GET /v2/quality/trial` | `planned - uncompleted` 对照 `scheduled.rounds`。额外任务单列。费用来自 `all.measured`、`all.estimated`、`all.judge`，只验证非负和有限性，绝不混入客户账单。 |

- 历史任务以 `state=done`、非空合法分数、有效期限和分项一致为有效条件。分项为 pass / alert / unknown。0、0.2、0.8、1 仅转换一次。以 observed_at 计相邻检测间隔，以 detail.finished 为最早可使用时刻，单独保留 seen_ms。无观测时间的 skipped 不制造零分。batch 过期后 score 变为 null，不能覆盖旧 probe。首次遇到仅在 batch 存在的有效分数会核对探测详情。
- 首次按 `--days` 采集，默认 7 天，可选 1 至 8 天。增量从上次截止时间往前重叠 15 分钟。采集器在私有 SQLite 的 `jobs` 表记录创建时间，按 `detail.created` 轮流复查旧断档，旧缓存缺少创建时间时用观测时间并向前重叠 15 分钟。queued/running 不拖慢正常进度。超过增量窗口的待完成任务，每个身份每轮最多额外复查一个 5 分钟小窗口，仍未完成或返回空页时，至少间隔 15 分钟再轮转复查，超过保留期后移除。
- 普通采集共用 45 秒预算，手动 `--backfill` 或 `--verify` 共用 180 秒。超时后结束本轮，保留上次成功快照和进度。请勿将手动选项加入每分钟的定时任务。`--backfill` 会重读当前授权范围内的保留窗口。归档绑定还须有明确结束时间且获授权，归档组合不会成为当前可用渠道。实测上游有效期可长于 450 秒，调度仍采用 450 秒相邻间隔和至多 300 秒保护期，禁止为失效结果续期。
- `history.sqlite` 是采集器专用缓存，按远端身份与探测 ID 保证唯一，保存采集水位和时间索引。冲突的同 ID 内容、分页循环、未完成的响应、隧道异常、未授权等均不覆盖旧快照。两次运行不得并发写同一目录。数据库提交后若快照发布中断，下次同步会重建快照。快照最多 64 MiB 或 20 万条映射后事件，超限应按授权缩短保留窗口。
- `synced_ms` 是本次采集的右侧截止时间，不能证明窗口内每轮都有数据。脚本打印本次新增、去重及未映射数量。遇到 `account_mismatch`、`ambiguous_mapping` 或 `conflicting_probe` 时暂停相关策略，核对真实映射及版本，不删除原始缓存强行通过。凭据撤销或授权改变后及时撤销本地文件访问并按保留规则清理。
- 此实现参考 OWASP 的[鉴别](https://cheatsheetseries.owasp.org/cheatsheets/Authentication_Cheat_Sheet.html)、[会话](https://cheatsheetseries.owasp.org/cheatsheets/Session_Management_Cheat_Sheet.html)、[密钥保管](https://cheatsheetseries.owasp.org/cheatsheets/Secrets_Management_Cheat_Sheet.html)和[请求目的地限制](https://cheatsheetseries.owasp.org/cheatsheets/Server_Side_Request_Forgery_Prevention_Cheat_Sheet.html)建议。正式服务器身份已按包内指纹核对，生产端需另行确认令牌有效期及轮换策略。

## 离线复核

下面的测试无需隧道、访问令牌、生产数据库或模型请求。临时目录应位于仓库外。跨语言测试使用安装了 Python 3 的 POSIX 环境。

```bash
python3 -B -m unittest discover -s scripts -p 'test_v7*.py'
go test ./service -run '^TestQualityEvidence' -count=1 -v
```
