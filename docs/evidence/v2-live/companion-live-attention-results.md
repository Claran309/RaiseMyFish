# 第 3 批 · 直播注意力与时效

2026-11-28。本次前后对照采用第二批的原始报告和同一合成时间线。画面梗的两条弹幕换成含共同字面证据的自然正文，提示直接由直播适配器调用的 `event.ClassifyMessage` 生成。[第二批原始报告](companion-live-replay-baseline.md)

## 回放前后对照

| 片段 | 第 2 批实际 | 第 3 批实测 |
|---|---|---|
| 双人交错 | `+1.000s` 只回复甲。乙的原话出现在近期背景。 | `+1.000s` 仍只回复甲一次。动作绑定 `a-question`。乙的发言仍可作背景，甲的触发文本沿用原有投影。 |
| 无人点名的画面梗 | `+11.000s` 沉默。无机会和模型调用。 | `vision-crown` 与 `a-crown`、`b-crown` 的正文同含“歪王冠”。两条弹幕都是正常分类产生的 0.12 显著度，无夹具标签。`+11.000s` 生成一次房间机会，模型收到两条原文和指定视觉摘要，dry-run 同刻确认。动作没有观众目标或回复事件。`+11.500s` 再评估未提交。 |
| 普通接梗排队过时 | `+20.500s` 入队，截止 `+22.500s`，切题后仍于 `+24.500s` 发给乙。 | 同样入队和切题。`+24.500s` 出队进入 `expired`，记录 `deadline_expired_before_context`，该机会的快照、模型调用、动作和投递尝试均为 0。另一条房间主动机会也经真实队列验证了同一检查。 |
| 直接提问重试 | 首次生成失败，`+34.000s` 在原截止时刻重试并确认一次。 | `+32.000s` 首次失败，`+33.000s` 尚未提交。`+35.000s` 超过原截止 1 秒后沿用同一机会重试，发给甲并确认一次。`+36.000s` 复查无重复。 |
| ASR 中断 | `+43.000s` 仍可用当轮视觉答复乙。 | 同样在 `+43.000s` 只回复乙，模型收到“拼图剩最后一块蓝色”，dry-run 确认一次。 |

两轮轨迹及实际系统和用户输入的联合摘要一致。每轮共 6 个机会、5 个快照、6 次模型调用、4 次已确认投递，重复投递为 0。辅助占用 worker 的合成请求计入机会和模型次数。[回放与队列测试](../../../internal/app/companion_live_replay_test.go)

## 本批取舍

- 视觉、弹幕各采用同一 12 秒窗。仓储先按线程、公开可见性和视觉模态过滤，再取最近记录。用视觉摘要、OCR 或实体和两条原文可逐字核对的词片段做证据。目前匹配连续三汉字或至少四位的非汉字词，并过滤常见泛词。采用两位不同观众的原始弹幕，已收口的弹幕不会重新进入候选。
- 房间机会 ID 由线程、观察 ID 与排序后的原始弹幕 ID 生成。仓储保留首次写入的状态、截止和来源，动作账本沿用该稳定标识去重。Worker 读取指定观察后交给现有上下文编译器。`kind` 与 `observation_id` 随 0002 迁移写入，旧记录类型为空时沿用旧语义。
- 出队前后由现有可控时钟与同步点定位。类型为 `live_joke` 或 `live_room` 的直播机会在到达截止时、编译之前收口。面板沿用状态 API 展示过期数量和最近一条的原因。

过期视觉、跨房间视觉或弹幕、单人重复、私密观察、音频来源及缺少同题证据均被定向测试覆盖。生成期间过期、截止前切题、触发文本去重、感知状态提示、真实模型及真实平台行为仍待验证。

## 实际命令与结果

- `go test ./internal/app -run '^TestCompanionLiveReplayBatch3$' -count=1 -v` 通过，输出并比较两轮轨迹。
- `go test -race ./internal/core/attention ./internal/runtime/room ./internal/runtime/worker` 通过。
- `go test -race ./internal/app ./internal/web -run 'TestCompanionLiveReplayBatch3|TestQueuedLiveRoomExpiresAndDoesNotReopen|TestWebPagesAndApprovalFlow|TestTransientLLMFailureRetriesSameOpportunityAndAcksOnce' -count=10` 通过。
- 本机 PostgreSQL 17 的空库 `fish_live_attention_final_test` 上，`go test -p 1 ./internal/adapters/postgres ./internal/app -run 'TestPostgres(LiveRoom|OpportunityRetryAndActionResume|RestartDoesNotResend|EventSceneSelfActionMemory)' -count=1 -v` 全部通过。首轮发现 PostgreSQL 的 `start_at/end_at` 未映射到观察时间，已修复并断言。中途复用夹具库时，已有混合检索测试因其他用例写入的全局称呼条目失败，空库复核通过。
- 初次写回后两轮 `go test ./...` 都在 `TestLoad600UsesRealRoomManagerAndWorkerPool` 失败。修正近期原文兜底和同人合并时丢失直接点名类型的问题。`go test ./internal/core/attention ./internal/app -run 'TestLiveRoomEvidence|TestLiveOpportunityExpiryKinds|TestDirectOpportunitySurvivesMentionWindow|TestLoad600UsesRealRoomManagerAndWorkerPool|TestCompanionLiveReplayBatch3|TestQueuedLiveRoomExpiresAndDoesNotReopen' -count=15` 通过。

- 在实际仓库运行 `go test ./...`，全仓通过。
