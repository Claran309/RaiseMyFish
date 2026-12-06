# RaiseMyFish 单直播间影子联调方案与本地预演

2026-11-28。联调目标是在独立环境里核对一个直播线程的入站、注意力、模型输入和发送账本。此次预演使用合成弹幕、本机 PostgreSQL 和本地假服务。第三批的时间线是行为基线，生产装配预演另用实际时钟和同步点，下面的毫秒数是单轮实测。[陪伴体验改进计划](../../../plans/companion-experience-refactor.md) · [第三批前后对照](companion-live-attention-results.md)

## 发送路径

- 生产入口先装配启用的通道。 `action.dry_run=true` 时，worker、审批和启动恢复使用的动作分发器接到 `dryrun.Sender`。真实发送分支通过通道路由器调用直播适配器。[生产装配](../../../internal/app/prod.go#L96) · [启动恢复](../../../internal/app/app.go#L209)
- 模拟发送生成 `receipt.evidence=dryrun`、`verified=true` 和 `platform_msg_id=dry-<action.id>`。动作仍会进入 `acked` 并写入 `action_sent`。面板的已确认数和 `fish_actions_acked_total` 会计入这些模拟动作。直播平台回执来自直播适配器核实后的 verdict，携带真实消息 ID 和相应证据。本轮平台回执数为 0，直播间实际可见性待另行验证。[模拟回执](../../../internal/adapters/dryrun/sender.go#L76) · [直播发送与核实](../../../internal/adapters/bilibili/live.go#L201)
- `dry_run` 控制动作投递。直播采集、看播和模型各有自己的启动条件。本轮将采集和发送脚本分别指向本地夹具和标记探针，关闭看播后台循环，使用假视觉源和回环 HTTP 假模型。仓库自带的直播采集和看播脚本接入真实服务前需另行授权。[直播与看播启动](../../../internal/app/app.go#L260) · [直播通道装配](../../../internal/app/prod.go#L306)

## 启动、停止与回退

1. **准备独立实例。** 为每轮新建空的 PostgreSQL 17 数据库，准备 `vector` 和 `pg_trgm` 扩展。后续影子实例将运行角色权限限定在专用库，另用只读角色做对账。DSN 通过 `db.dsn_env` 指定专用变量，启动前核对实际主机、端口和数据库名。使用独立配置、日志、工作目录、回环面板地址和 operator token。关闭自动重启。预演库从空库迁移，账本保留在该库供复核。
2. **仅开一个直播通道。** 以示例配置为底稿，设 `channels.live.enabled=true`，填写单一 `room_id` 和鱼的 `self_id`。评论、私信、QQ 均设 `enabled=false`。将 `action.dry_run` 和 `action.auto_approve_live` 设为 `true`，以便回合走到模拟回执。 `channels.live.script_path` 指向本地假采集脚本，`send_script_path` 指向只写标记后退出的探针。给采集器单独配置合成身份和合成 cookie 变量。检查 `FISH_LLM_BASE_URL`、`FISH_LLM_MODEL`、`FISH_LOG_DIR` 等环境覆盖，避免继承其他实例配置。[配置样例](../../../config/fishd.example.toml) · [环境覆盖](../../../internal/config/config.go#L292)
3. **确认本地服务和线程。** `watch.enabled=false`、`watch.auto_start=false`。本地预演从 app 测试入口注入假视觉摘要，沿用观察入库；ASR 停供用已有回放验证。 `llm.enabled=true` 时只指向回环假服务，也可用 `llm.enabled=false` 做内置假模型冒烟。关闭 embedding，清空搜索 URL 和回退地址。本地脚本与监听端口确认后，独立进程用 `fishd -config <影子配置> migrate` 初始化，再以前台 `fishd -config <影子配置> run` 启动。核对 `/readyz`、采集器 ready 的房间 ID、首条合成弹幕落到 `live:<room_id>`。先用一条点名消息确认 `dryrun` 账本，再继续房间接话和排队用例。真实入站、真实模型、视觉、ASR 分别等授权后再接入。
4. **停止。** 遇到房间或通道错误、发送探针触发、非 `dryrun` 回执、过期机会有投递、点名回复漏记或串 UID，立即结束该轮。使用 `fishctl -config <影子配置> pause "结束单房间影子联调"`，在 `GET /api/status` 核对 `paused=true`，关闭输入夹具。暂停后采集可以继续，已投进 worker 的工作也可能收口。正常结束时在约定时限内查看队列和账本，再对前台进程按 Ctrl+C。出现意外发送迹象时暂停请求发出后立即停进程。确认面板端口关闭、该实例的采集子进程退出，记录停机前未收口的机会或动作。
5. **回退。** 保持影子实例停止，撤销其独立启动项和临时凭据，归档本轮配置、时间线和只读对账结果。保留专用库以追查未收口记录。若要复跑，恢复已核对的影子配置，以 `dry_run=true` 从新的空库启动。App 启动会恢复遗留机会和动作，影子库始终与实际发送实例分开。

## 观测与对账

每轮保留一张时间线，统一使用 UTC，按房间线程和输入 ID 记录采集、机会、快照和动作。面板适合看状态，逐条结果以影子库账本与假模型请求为准。

| 观察项 | 取证与判定 |
|---|---|
| 证据新鲜度 | 从 `/api/status` 的 `watch.recent_observations` 找观察 ID、模态与线程，再用 `perception_observation.end_at`、两个原始弹幕的 `event_log.occurred_at` 对比 `reply_opportunity.created_at`。三份证据须在同一线程，弹幕作者 UID 不同，正文和视觉有可核对的共同词，三份各在当前 12 秒窗内。单记 `received_at - occurred_at`，以辨认采集迟到。 |
| 主动接话的时机 | 用 `reply_opportunity_event`、`observation_id`、`reason` 核对 `live_room` 的触发依据。按同组证据检查全程只有一次机会，且 `addressee_id` 为空。用 `/api/explain?snapshot_id=…&action_id=…` 核对模型上下文的来源，再对照假模型实际请求。记录最后一份证据到机会、机会到模拟确认的两段时延，并按当时画面和弹幕判断是否接在话题上。 |
| 排队过期 | 用 `fish_queue_depth` 和机会状态确认确实入队。 `/api/status` 的 `retry_dead` 用来发现过期，逐条核对 `kind`、`deadline`、`updated_at`、`last_error`。出队时已过期的 `live_room` 或 `live_joke` 应为 `expired`，原因为 `deadline_expired_before_context`。按机会 ID 查快照的 `manifest.opportunity_id`、动作和投递尝试，并按触发标记核对本地模型，四项均应为 0。 |
| 直接回复是否遗漏 | 以夹具列出的每条点名或明确回复为分母。先查 `/api/messages?thread_id=…` 或事件账本确认入站，再从 `reply_opportunity_event` 联到机会和动作，核对原始 ID、目标 UID、重试次数和回执。消息有合并时同时查看 `action.evidence_event_ids` 和 `reply_to_event_id`。逐条标记未入站、已入站未建机会、待处理、失败、确认一次或重复；超过原截止的直接机会按重试和终态继续跟踪。 |

回执抽查使用只读查询。先在 `psql` 用 `\set room 'live:<room_id>'` 设置本轮线程。

```sql
SET TIME ZONE 'UTC';
SELECT a.id, a.opportunity_id, a.addressee_id, a.status, a.acked_at,
       d.number, d.started_at, r.verified, r.evidence, r.platform_msg_id
FROM action a
LEFT JOIN delivery_attempt d ON d.action_id = a.id
LEFT JOIN receipt r ON r.action_id = a.id
WHERE a.thread_id = :'room'
ORDER BY a.created_at, d.number;
```

## 本地预演结果

在 PostgreSQL 17.11 专用空库 `fish_shadow_live_preflight_3_test`，用生产 `app.New` 和 `App.Run` 启动一个直播适配器和一个 worker。合成消息从本地 Node 进程经现有入站协议进入。使用 80 ms tick，等入站落库、假模型收到阻塞请求及实际队列达到指定深度后再放行。SQL 复核确认事件账本仅有 `live:269216497`。

| 片段 | 实测 |
|---|---|
| 房间主动接话 | 两位观众的弹幕和视觉摘要都含“歪王冠”。视觉结束后 240 ms 建立一条房间机会，两条弹幕分别提前 114 ms、113 ms。假模型收到两句原文及视觉摘要，动作无观众目标，建机会后 31 ms 模拟确认。 |
| 旧视觉 | 相同房间里，两条新弹幕提到“热气球”，对应视觉结束于采集时约 20 秒前。未产生机会或投递。 |
| 排队的普通接梗 | 单 worker 被本地假模型请求占用，“彩带落幕了”进入队列。闸门在原截止后 200 ms 释放，机会成为 `expired`，原因 `deadline_expired_before_context`。快照、模型请求、动作、投递均为 0，状态 API 显示过期数量 1。 |
| 排队的点名回复 | 三条点名均模拟确认一次，包括占用 worker 的一条。排在旧接梗之后的两条分别绑定 UID 507、508，各自晚于原截止 142 ms、153 ms。回放另验证了首次临时失败、超过原截止后沿用同一机会重试并确认一次。 |
| 投递与停止 | 4 次回复生成、4 条动作、4 次投递尝试、4 条已验证模拟回执，平台回执 0。生产装配指定的发送脚本触发 0 次。停止 App 后直接调用同一适配器的本地探针做正控，触发恰好 1 次。暂停接口返回成功，随后一条点名仍入站，未建机会。取消运行上下文后 `App.Run` 与 `Close` 正常返回。 |

预演中一次计数断言把启动时的反思调用也计为回复，导致该轮报失败。按实际请求正文区分用途后，在新空库复跑通过。假模型共收到 5 次请求，其中 4 次回复和 1 次启动反思。此次只调整了本地夹具和计数。

### 实际命令

本机 PG 在 `127.0.0.1:5433`，以下为最终通过轮。overlay 及日志保存在本机忽略目录 `tmp/shadow-live-preflight/`。复跑时换一个空库，例如将下列两处库名的 `_3_test` 都改成 `_4_test`。

```powershell
& 'C:/Program Files/PostgreSQL/17/bin/createdb.exe' -w -h 127.0.0.1 -p 5433 -U postgres fish_shadow_live_preflight_3_test
$env:FISH_SHADOW_LOCAL_DSN = 'postgres://postgres@127.0.0.1:5433/fish_shadow_live_preflight_3_test?sslmode=disable'
go test -overlay tmp/shadow-live-preflight/overlay.json ./internal/app -run '^TestShadowLiveDryRunAssembly$' -count=1 -v
go test ./internal/app -run '^(TestCompanionLiveReplayBatch3|TestQueuedLiveRoomExpiresAndDoesNotReopen|TestTransientLLMFailureRetriesSameOpportunityAndAcksOnce)$' -count=1 -v
go test ./...
```

- 生产装配预演通过，`internal/app` 用时 4.057 秒。另用 `psql` 对专用库执行只读对账，动作 4、符合模拟回执签名的记录 4、其他回执 0。
- 三个定向测试通过。第三批回放在同一次测试内比较两轮，覆盖交错观众、房间接话、两类可放弃机会过期、越过截止的直接重试，以及 ASR 无观察时的视觉回复。
- `go test ./...` 通过。隔离 PostgreSQL 的本轮发送证据来自上面的生产装配预演。

### 独立复核

- 2026-11-28，在新空库 `fish_shadow_live_preflight_1795800618349_test` 复跑生产装配 overlay 和相关回放，独立 SQL 对账为 4 条模拟回执、0 条其他回执。发送脚本在预演中零调用，本地正控调用一次。`go test ./...` 通过。
- 另用空库 `fish_shadow_signal_1795800676641_test`、本地 Node 假采集和内置假模型启动独立 Windows `fishd.exe`。就绪后产生 1 条模拟回执，发送探针零调用。向独立控制台投递 Ctrl+C，`fishd` 以 0 退出，采集子进程已退出，面板端口已关闭。假采集脚本有 Ctrl+C 忽略处理，子进程退出由本轮关停路径验证。

真实直播入站、平台确认、真实服务时延和长时间漏答率均未验证。

## 仓库内整机验收

从仓库根目录执行一条命令。每轮在独立临时目录初始化 PostgreSQL、创建空测试库并运行迁移，启动本轮构建的 `fishd`、Node 假采集和回环 HTTP 假模型。

```powershell
go test -tags live_shadow ./cmd/fishd -run '^TestLiveShadowSystem$' -count=2 -v
```

需要 Go 1.25+、Node 和带 `vector`、`pg_trgm` 扩展的 PostgreSQL 17+。测试从 `PATH` 查找 `initdb`、`postgres`、`pg_ctl`，Windows 还检查 PostgreSQL 17 的默认安装目录。其他安装位置可通过 `FISH_SHADOW_PG_BIN` 指定。临时实例只监听回环并使用本轮随机数据库口令。

[整机用例](../../../cmd/fishd/live_shadow_test.go)沿用第三批的按钮、歪王冠和排队接梗片段。所有合成弹幕走真实直播适配器。[合成夹具](../../../cmd/fishd/testdata/live_shadow/scenes.json)里的消息 ID 经映射后贯穿事件、机会、触发快照、动作、尝试和回执。测试等待入站完成场景投影，再放行后续片段。假模型在收到指定请求后占用单 worker，直到排队机会的持久化截止时间已到。

| 片段 | 断言 |
|---|---|
| 普通弹幕与过期画面 | 原始事件均已入账并投影。普通弹幕和两条呼应旧画面的弹幕均无关联机会、动作或回复请求。 |
| 两位观众点名 | 两条入站各自指向鱼，触发快照和模型请求对上各自的原始事件。动作分别以发言者 UID 为目标，投递和模拟确认各一次。 |
| 新鲜同题画面 | 两位观众的原始弹幕与新鲜观察共同触发一次房间接话。动作不绑定观众，快照清单和模型实际输入包含该观察。 |
| 排队接梗 | 面板队列确认机会已排队。出队时记为 `expired`，原因为 `deadline_expired_before_context`，无快照、模型请求、动作或投递。 |
| 发送与关停 | 每轮 4 条 `dryrun` 回执，其中 1 条来自占用 worker 的辅助点名。生产装配所配置的发送探针触发 0 次，同一探针的独立本地正控触发 1 次。Windows 向独立控制台投递 Ctrl+C，假采集忽略该信号。随后核对 `fishd` 以退出码 0 结束、假采集退出、面板端口关闭，并关闭假模型和 PostgreSQL 端口。Unix 关停使用 SIGINT。 |

视觉覆盖从正式感知仓储写入合成观察开始。取流、抽帧和外部视觉或 ASR 属于单独的验收路径。

2026-11-28，Windows、PostgreSQL 17.11、Node 24.14.0。上面的命令连续两轮通过，分别用时 19.23 秒和 18.07 秒。每轮核对 9 条合成入站、5 个机会、4 个快照、4 个动作、4 次投递和 4 条模拟确认。另有 1 次已区分用途的启动反思调用。两轮均验证 Ctrl+C 后 `fishd` 与采集进程退出，面板、假模型和 PostgreSQL 端口关闭。

`go test ./...` 和 `go vet -tags live_shadow ./cmd/fishd` 也已通过。

2026-11-28 独立复核。在主工作区按文档原命令复跑，两轮分别用时 19.02 秒和 18.10 秒，各使用新初始化的本地 PostgreSQL 实例。两轮均为 4 条模拟回执、发送探针零调用，Ctrl+C 后 `fishd` 与采集子进程退出，面板、假模型和临时 PostgreSQL 端口关闭。`go test ./...` 与 `go vet -tags live_shadow ./cmd/fishd` 通过。

## 本地视觉流水线验收

在整机验收的前置依赖外，将 FFmpeg 和 ffprobe 加入 `PATH`。从仓库根目录运行以下命令，同时验收视觉流水线及其下游整机回归。

```powershell
go test -tags live_shadow ./cmd/fishd -run '^(TestLocalWatchVisionPipeline|TestLiveShadowSystem)$' -count=1 -v
```

[视觉流水线用例](../../../cmd/fishd/live_shadow_vision_test.go)生成两秒的红蓝切换视频，在录制入口提供本地文件，使用现有 `FFmpegFramer`、`OpenAIDescriber` 和 `PipelineSource`。由 `App.Run` 启动的后台看播从该流水线取得观察并写入本轮空 PostgreSQL 库。回环假视觉服务检查请求带有两张实际可解码的 Base64 JPEG，按顺序读到红、蓝画面后返回摘要。

假服务在测试放行前暂缓返回，独立连接此时查不到观察。响应后只出现一条 `live:35791` 的视频观察，摘要取自假服务响应，房间 ID 为 `35791`。当前用例分别核对录制边界和看播处理成功时间，见下方的视觉证据时间回归。本用例的输入是本地合成视频与回环 HTTP。

2026-11-28，Windows、PostgreSQL 17.11、FFmpeg/ffprobe `N-128094-g31855b2a70`。组合命令通过，整机回归用时 18.49 秒，视觉用例用时 6.53 秒。收到的两张 JPEG 均为 960×576，颜色顺序正确，后台看播入库 1 条视频观察。`go test ./...` 通过。

### 视觉流水线独立复核

2026-11-28，组合命令独立复跑通过。整机回归用时 18.78 秒，视觉用例用时 6.74 秒。回环视觉服务实际解码两张 960×576 JPEG，顺序为红帧、蓝帧，后台看播在 `live:35791` 写入一条视频观察。`go test ./...` 与 `go vet -tags live_shadow ./cmd/fishd` 通过。

另用临时合成回归探针延迟视觉响应 15 秒。录像完成后已超过 12 秒证据窗，当时的 `Observation.End` 仍在视觉响应后取值。随后两位观众的同题弹幕触发了房间机会。临时探针抓到该缺口，修复见下节。

### 视觉证据时间回归

视觉观察的 `start_at` 和 `end_at` 取录制器调用的起止时间。共享录制和单次视觉调用都沿用这个边界。房间接话继续按 `Observation.End` 应用 12 秒证据窗。看播状态的 `LastVisionAt` 和 `LastSuccessAt` 继续记录摘要处理成功的时间，最近观察的 `End` 与持久化采集结束时间按微秒对齐。

`TestLocalWatchVisionPipeline/fresh` 与 `TestLocalWatchVisionPipeline/delayed_15s` 分别使用独立空库、同一合成视频和回环假视觉服务。快速用例在收到图像后放行摘要。延迟用例从录制返回计时 15 秒后放行，两条同题弹幕均在摘要入库后新送入。修复前，延迟用例实测产生了 1 个房间机会，并且两个用例均查到观察结束时间晚于视觉请求到达。复跑命令沿用本节组合命令。

2026-11-28，本地实测通过。录制夹具即时返回文件时，允许采集起止落在 PostgreSQL 的同一微秒。

| 用例 | 采集结束至看播成功 | 入库 | 房间机会与确认 |
|---|---:|---:|---|
| 快速返回 | 245 ms | 1 条 | 1 个机会，绑定观察和两条弹幕，1 条模拟确认，重复评估为 0 |
| 延迟 15 秒 | 15.092 s | 1 条 | 0 个机会，同题弹幕仍在证据窗内 |

组合命令中的整机回归通过，用时 18.59 秒。视觉快、慢用例分别用时 6.44 秒和 21.36 秒。还有单次视觉调用的采集时间断言随 `go test ./...` 通过。全部使用本地夹具和服务。

2026-11-28 独立复核。组合命令通过，整机回归用时 19.12 秒。快返从采集结束到处理成功为 262 ms，入库 1 条，触发 1 个房间机会并模拟确认一次。慢返为 15.092 秒，入库 1 条，两条同题弹幕均到达，房间机会为 0。`go test ./...`、看播与注意力相关包的 race 检查、带标签的 `go vet` 均通过。
