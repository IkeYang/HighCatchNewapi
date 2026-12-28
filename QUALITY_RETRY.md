# V7 会话与故障回归说明

上游存储配额故障为合成复现。测试使用隔离的 SQLite 与本机模拟上游。没有生产请求体、脱敏原始错误信封、当时的部署版本或账单，不能据此判断某一次历史失败是否必然能够切号。

## 从请求到终态

| 场景 | 代码路径及判定依据 |
| --- | --- |
| 新对话 | `middleware/distributor.go` 的 `Distribute` 完成组、模型和请求检查。`service/channel_select.go` 的 `SelectChannelForRequest` 先处理 pin，随后进入 `service/channel_scheduler_relay.go` 的 `selectScheduledRequestChannel`。只有符合初次放置条件的请求才进入 `service/pool_dispatch.go` 的 `initialChoice` 与 `Book.Reserve`。`BeforePoolDispatch` 在实际发送之前复核并提交预留。 |
| 旧会话 | `service/channel_affinity.go` 的 `GetPreferredChannelByAffinity` 和 `service/response_state_owner.go` 核对旧绑定与生产者。`service/quality_migration.go` 只在新用户文本轮次重新检查严重暂停。未通过检查则继续原有的亲和选路逻辑。 |
| 工具续轮和私有上下文 | `service/pool_identity.go` 的 `PreparePoolRequest`、`schedulerBodyRoutingPolicy` 和 `PrepareConversationRecovery` 分开判定归属与可重放性。工具输出、加密上下文、私有资源、托管动作和无法确认的新用户轮次不触发质量切换。进行中的 SSE 和 WebSocket 保留原路径。 |
| 原路故障 | `controller/relay.go` 的 `Relay` 在 `FinishScheduledAttempt` 中释放租约并记录单次尝试。`DecideRelayRetry` 与 `decideCacheRetry` 复用 `service/storage_retry.go`，经过剩余次数、时间、取消、已提交、pin、显式严格策略与副作用检查后，排除故障路并重新筛选。一次请求沿用原有预扣、结算与退款逻辑。 |

排查日志时同时看 `input_replayable`、`input_replay_reason`、`ownership_reason`、`session_mode_source`、`binding_state`。展示层的 `strict_session` 可把最终可重试标志改成 false，单看这个标志无法判断输入是否可安全重放。

## 存储故障边界

- 上游 HTTP 解析入口为 `service/error.go` 的 `RelayErrorHandler`。`pkg/perf_metrics/storage_failure.go` 在映射状态码之前检查原始 400 和结构化错误。要求 code 精确为 `invalid_request`，message 忽略大小写、折叠空白后整句为 `disk cache quota exceeded`，type 必须为 `invalid_request`、`invalid_request_error`、`upstream_error` 或 `server_error`，且无指向参数。白名单外字段、重复键、冲突诊断和事件流均不获得该标记。
- 保留协议错误码和状态。`pkg/perf_metrics/outcome.go` 归为上游技术失败，`service/request_policy.go` 的诊断类别为 `upstream_storage_quota`。只有通过安全判断才产生 `storage_quota_failover` 决策。此故障不复打原号。原有短暂不可用故障仍按旧预算处理。
- 普通可移植输入保持完整。私有历史仅允许通过已启用的 Responses 恢复链处理，要求本次尝试已经失败且没有输出，租户、生产者凭据、完整检查点和工具依赖均可验证。`pkg/conversation_recovery/store.go` 的 `ReconstructAfterFailure` 使用同一轮预算。无法证明可重放则停止，不自动舍弃历史。手动改写 HTTP 状态、已开始的流、显式禁止和缺少健康备选也不会凭此故障强行切换。
- 技术故障修复独立于质量数据和迁移开关。单独回退故障修复需回退对应代码版本，无需修改组策略或迁移开关。

## 质量迁移和绑定

- 默认不迁移。仅在组已启用短时策略、实际处于 active 且在 `HC_V7_QUALITY_MIGRATION_POOLS` 中单独列出组 ID 后才会评估。切换范围为有已读软绑定的普通文本 POST。要求渠道内存缓存已开启、请求体在内存中、当前用户输入可确认且无私有归属、工具链和 pin。关闭上述迁移开关并重启对应进程可以停止后续质量迁移，不会把已迁走的用户迁回。
- `service/pool_short_move.go` 根据同一组、请求模型、实际模型、凭据版本、计划和证据有效期选择候选。仅在原路仍处于 stop、备选满足质量及成本检查、成功取得合规的容量租约且二次检查仍通过时记录 eligible。证据处于保持期、已经重开、缺少健康备选或无法取得租约时保留原亲和。该路径不消耗新会话欠额。
- `RecordChannelAffinity` 只在终态成功后尝试改绑。实际胜者与预计目标一致，且原绑定版本仍匹配时才记录 rebound。`FinishPoolRequest` 将两类时间写入同一条终态记录。缺少改绑证据应显示未知。
- 普通绑定保留原整数缓存格式作为旧值读取来源。新版将 owner 与 revision 放到 `new-api:channel_affinity_state:v2:{hash}` 单个 hash-tagged 键中，Lua 原子比较与更新只触及这一键。旧 owner 和 v1 revision 分开读取后迁移，不把跨 slot 键放进 `MGET` 或脚本。读写之间切换缓存后端、版本不符或脚本执行失败均不覆盖现有绑定。Redis 需要读旧键权限及 `EVALSHA` / `EVAL`、`HGET`、`HSET`、`PEXPIRE` 权限。`REDIS_CLUSTER=true` 使用 `REDIS_CONN_STRING` 中的地址作为 Cluster 种子，Redis Cluster 仅支持 DB 0。所有可能写亲和的实例完成升级前，不能依赖新键阻止旧实例覆盖旧整数键；混合版本保护仍不完整。Windows 上使用独立的 Redis 8.12.2 三主三从实例验证了真实槽表、原子竞争写入、ABA、脚本权限拒绝、客户端关闭与手动切主后的重连。Redis 7+ 槽位地址的附加元数据由 common/redis_cluster.go 处理。集群客户端还需要 CLUSTER SLOTS、HGETALL、EXISTS、PTTL、GET 和相应脚本权限。高负载切主后的首轮并发测试出现请求错误，空载复测五轮通过，尚不能确认故障期间持续可用。

## 隔离验证

```sh
go test ./service -run 'TestStorageQuota|TestAffinityRevision|TestQualityUserTurn|TestQualityMigration' -count=1
go test ./controller -run 'TestConversationRecoveryHTTP/storage' -count=1
go test ./pkg/conversation_recovery -run TestRecoveryTrusted -count=1
```

HTTP 测试由 `controller/conversation_recovery_e2e_test.go` 启动本机模拟服务。普通文本及可验证的加密历史各执行一次故障恢复，断言原路 A 仅收到一次故障请求，备用 B 完整交付，下一用户轮次仍由 B 承接。核对同一请求的一条原路错误记录、一条 B 消费记录及钱包差额。另将所有备用路由暂停，确认本轮只访问故障路一次，选路失败后保留原绑定。恢复成本更低的 B 后，下一轮仍由 A 承接。服务测试覆盖普通与缓存两条决策路径、伪装错误、不可重放边界、暂停撤销、未交付不改绑，以及内存和 Redis 模拟环境的并发旧版本保护。实际采购成本和真实成功率仍待授权环境验证。
