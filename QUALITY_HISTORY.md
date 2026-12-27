# V7 只读检测历史接入

`scripts/v7_quality_history.py` 在调度后台进程外运行。它读取已产生的检测，把去重事实保存在私有 SQLite 缓存，再原子发布 `history.json`。Go 的 `service/pool_short_evidence.go` 读取这份文件。运营台调参复用冻结的回放数据，模拟与调度均无需向甲发起检测。

**联调状态**　目前已通过本地模拟响应和 Python 到 Go 的跨语言测试。仓库及开发附件未提供甲的正式读取包、通道授权或真实数据。下方具体字段及分页约定需要在机主本机与授权客户端核对。协议未对齐时保留旧快照，禁止将测试数据放入真实历史目录。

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

下表是当前适配器的校验条件。JSON 返回要求 `schema_version` 为整数 2。正式包若使用不同字段，应先用脱敏响应补齐测试并调整适配器，避免把不兼容的结果解释成有效分数。

| 路径 | 预期内容 |
| --- | --- |
| `GET /v2/quality/channels` | 完整的 `channels` 数组，每条明确给出 `channel_id`、`actual_model`、`credential_revision`。 |
| `POST /v2/quality/batch` | 请求体严格为 `{}`。校验 `scores` 的身份及唯一性，与历史按同一探测去重。 |
| `GET /v2/quality/history` | 身份三元组及 RFC3339 UTC 的 `start`、`end`，左闭右开，单次不超过 24 小时。响应使用 `items` 或 `scores` 单一数组。继续页使用 `next_cursor`，原样编码成下一次请求的 `cursor`。 |
| `GET /v2/quality/probes/{id}` | 只读核验时要求返回相同的身份与 `probe_id`、布尔 `has_image`，无图时检查非空的 `missing_image_reason`。 |
| `GET /v2/quality/images/{id}` | 仅对明确有图的探测检查 `image/png`、文件头、块长度、CRC、图像数据及结束块。 |
| `GET /v2/quality/trial` | 核验非负的 `completed`、`total`、`confirmed_cost`、`estimated_cost` 及进度范围。探测费用不写入调度成本或客户结算。 |

- 探测行包含身份三元组、`probe_id`、`observed_at`、`valid_until`、`status` 和 `score`。可带 `available_at`、布尔 `pelican` 和 `fingerprint`。只将 `ok` 且取值精确为 0、0.2、0.8、1 的分数转换为 0、20、80、100 一次。分项矛盾、未知分值和无效期限会留下未知事件，打断连续计数。无法确认身份、探测 ID 或观测时间时整轮拒收。
- 首次按 `--days` 采集，默认 7 天，可选 1 至 8 天，第 8 天用于预热。遵守已授权保留期。增量同步重读最近 15 分钟，轮流复查更早的超时断档。需要重扫保留期内的全部窗口时加 `--backfill`。补采保留源观测时间、可用时间和本地首次读取时间，不为旧检测续期。
- `history.sqlite` 是采集器专用缓存，按远端身份与探测 ID 保证唯一，保存采集水位和时间索引。冲突的同 ID 内容、分页循环、未完成的响应、隧道异常、未授权等均不覆盖旧快照。两次运行不得并发写同一目录。数据库提交后若快照发布中断，下次同步会重建快照。快照最多 64 MiB 或 20 万条映射后事件，超限应按授权缩短保留窗口。
- `synced_ms` 是本次采集的右侧截止时间，不能证明窗口内每轮都有数据。脚本打印本次新增、去重及未映射数量。遇到 `account_mismatch`、`ambiguous_mapping` 或 `conflicting_probe` 时暂停相关策略，核对真实映射及版本，不删除原始缓存强行通过。凭据撤销或授权改变后及时撤销本地文件访问并按保留规则清理。
- 此实现参考 OWASP 的[鉴别](https://cheatsheetseries.owasp.org/cheatsheets/Authentication_Cheat_Sheet.html)、[会话](https://cheatsheetseries.owasp.org/cheatsheets/Session_Management_Cheat_Sheet.html)、[密钥保管](https://cheatsheetseries.owasp.org/cheatsheets/Secrets_Management_Cheat_Sheet.html)和[请求目的地限制](https://cheatsheetseries.owasp.org/cheatsheets/Server_Side_Request_Forgery_Prevention_Cheat_Sheet.html)建议。正式主机认证、令牌有效期与作用域仍待授权后核验。

## 离线复核

下面的测试无需隧道、访问令牌、生产数据库或模型请求。临时目录应位于仓库外。跨语言测试使用安装了 Python 3 的 POSIX 环境。

```bash
python3 -B -m unittest discover -s scripts -p 'test_v7*.py'
go test ./service -run '^TestQualityEvidence' -count=1 -v
```
