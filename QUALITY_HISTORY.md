# V7 只读检测历史接入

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

首次核验通过后，按需在本机现有的定时机制中约每 60 秒执行一次以下命令。令牌由专用进程环境注入。甲每约 5 分钟做一次检测，同步频率不改变检测频率。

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
