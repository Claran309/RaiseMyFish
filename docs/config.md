# 配置 v2

> 新架构不兼容旧 config key。旧 key 由 `DisallowUnknownFields` 直接拒绝。

示例：`config/fishd.example.toml`

## 1. 环境变量

| 变量 | 说明 |
|---|---|
| `FISH_REFACTOR_DSN` | 新 baseline PostgreSQL DSN；默认 `[db].dsn_env` |
| `FISH_LOG_LEVEL` | 覆盖日志级别 |
| `FISH_LOG_DIR` | 覆盖日志目录 |
| `FISH_LLM_KEY` | LLM key（默认 `[llm].api_key_env`） |
| `FISH_LLM_BASE_URL` | 覆盖兼容接口地址 |
| `FISH_LLM_MODEL` | 覆盖模型 |
| `FISH_GROWTH_MODEL` | 覆盖 `[growth].model`（可选） |
| `FISH_EMBED_KEY` | embedding key（默认 `[memory].embedding_api_key_env`） |
| `FISH_LEGACY_DSN` | 旧库只读导入 DSN（不含凭据日志） |
| `FISH_OPERATOR_TOKEN` | 主人控制面 token |
| `FISH_BILI_COOKIE` / `_FILE` | B站凭据 |
| `FISH_QQ_TOKEN` | OneBot token |

程序不自动读取 `.env`；凭据只从显式环境变量或环境变量指向的文件读取。

## 2. 关键段

```toml
config_version = 2

[db]
dsn_env = "FISH_REFACTOR_DSN"
migrate_on_start = true

[identity]
self_id = "fish"
self_name = "鱼"
owner_ids = ["owner"]

[persona]
dir = "personas/dafeiyu"

[runtime]
attention_tick_ms = 1000
heartbeat_seconds = 15

[attention]
max_per_tick = 8
overload_queue = 128

[worker]
count = 4
queue = 256

[context]
max_prompt_tokens = 12000

[memory]
embedding_enabled = false
embedding_dimension = 1024
top_k = 8
embedding_base_url = "https://api.openai.com/v1"
embedding_model = "text-embedding-3-small"
embedding_api_key_env = "FISH_EMBED_KEY"
embedding_timeout_seconds = 30
embedding_batch_size = 32
embedding_backfill_seconds = 60

[knowledge]
enabled = false
dir = "personas/dafeiyu/knowledge"

[action]
dry_run = true
auto_approve_live = true
auto_approve_comment = false
auto_approve_dm = false

[silence_gate]
enabled = false
shadow_mode = true # 默认 true：完整执行事件折叠、三级门控与 gate_decision_log(shadow_mode=true) 落库，不改变既有 V2 发送行为

[growth]
enabled = false # 默认关闭；开启后启动 V4-M4 两阶段异步成长提取与跨窗口巩固循环
tick_seconds = 60
model = "" # 留空复用 [llm].model；支持指定独立模型名（始终复用 [llm].base_url 防主密钥跨主机外发）
api_key_env = "" # 留空复用 [llm].api_key_env；缺 key 时优雅降级为纯确定性维护（不报错、不外呼）
thinking = "" # 可选 auto/disabled/enabled/omit；留空继承 [llm].structured_thinking（支持的 DeepSeek 兼容接口默认显式关闭 thinking）
timeout_seconds = 60
daily_token_budget = 1000000
hourly_token_budget = 0
daily_budget_share = 0.15 # 硬上限 <= 0.15
max_run_input_tokens = 40000 # 单轮硬上限 <= 40000
max_run_output_tokens = 8000 # 单轮硬上限 <= 8000
phase1_max_tokens = 2048 # Phase 1 默认输出预算（硬上限 <= 8000）
phase2_max_tokens = 4096 # Phase 2 默认单步输出预算（硬上限 <= 8000）
phase2_max_steps = 3 # 硬上限 <= 3
phase1_quiet_seconds = 21600
foreground_queue_threshold = 0 # 前台队列达到阈值时暂停成长 LLM，仅执行确定性维护

[llm]
max_tokens = 300 # 公屏/默认输出预算
private_max_tokens = 1024 # B 站私信与 QQ 私聊输出预算（不削弱公屏边界）
structured_thinking = "auto" # auto/disabled/enabled/omit；auto 仅对支持的 DeepSeek 兼容接口为结构化 JSON 任务显式关闭 thinking

[billing]
currency = "CNY"
# 可选：配置各模型每百万 token 单价以启用面板估算金额；不配置时显示「未配置报价」。
# 供应商实际账单尚无数据源时继续显示「未接入」。
# [[billing.prices]]
# model = "gpt-4o-mini"
# input_per_1m = 1.08
# cached_input_per_1m = 0.54
# output_per_1m = 4.32
```

```toml
[watch]
enabled = true
auto_start = true
vision_enabled = true
audio_enabled = true
room_id = ""
cookie_env = "FISH_BILI_COOKIE"
cookie_file_env = "FISH_BILI_COOKIE_FILE"
quality = "high"
ffmpeg_path = "ffmpeg"
ffprobe_path = "ffprobe"
temp_dir = "tmp"
seconds = 12
frames = 3
interval_seconds = 60
observation_ttl_seconds = 7200
vision_base_url = "https://api.openai.com/v1"
vision_model = "gpt-4o-mini"
vision_api_key_env = "FISH_LLM_KEY"
asr_endpoint = "http://127.0.0.1:9000/v1/audio/transcriptions"

[legacy]
dsn_env = "FISH_LEGACY_DSN"

[tools]
web_search_url = ""
web_search_protocol = "generic" # generic/serper/bing/searxng
web_search_key_env = "FISH_WEB_SEARCH_KEY"
web_search_timeout_seconds = 10
```

`[watch]` 产品默认主动开启；`auto_start=true` 时进程启动即由后台 supervisor
按 `interval_seconds` 观察。缺 room/cookie、ASR 或视觉端点时只把对应能力标为
`degraded/unavailable`，不会让 App 启动失败。`asr_endpoint` 为空时允许视觉-only；
`vision_enabled=false` 时允许音频-only；两者都不可用时文本/私信照常运行。
`observation_ttl_seconds` 控制 Observation 进入普通上下文的最大年龄。
运维面板的「看播」可以独立调整视觉与 ASR，选择保存在数据库中并在重启时恢复。
启动配置仍决定某一路是否可用。运行时关闭会取消该路在途任务，重新开启后使用新采集的观察。
默认 `asr_endpoint` 指向本机 `http://127.0.0.1:9000/v1/audio/transcriptions`；
服务未启动时只会让音频模态进入 unavailable，视觉 Observation 与文本回复继续工作。
启用文本模型和 `watch.vision_enabled` 后，B 站私信和自有作品评论的附图也使用此视觉模型。面板看播开关控制直播采集，暂停看播仍可读取本轮消息附图。每条回复最多读取四张图，获取或识别失败时在上下文标明未读到图。
`tools.web_search_url` 为空时 `web_search` 明确返回“未配置”，不会联网。

工具超时按工具配置：普通只读工具默认 6 秒；`watch_stream` / `transcribe_audio`
使用 `seconds + vision_timeout_seconds + asr_timeout_seconds` 的独立预算，
不再被旧的全局 6 秒常量误杀。

## 3. 异步任务与 embedding

- `embedding_enabled=false` 时不会发起向量请求；记忆仍使用结构化 + 文本/trigram 检索。
- 启用后，`memory.embedding` job 为待办记忆回填向量；失败按 job 退避重试，最终进死信。
- 查询侧向量失败只降级该次语义召回，不阻断回复，也不影响称呼/边界/承诺。
- 词元/凭据只从显式环境变量读取，不写入配置或日志。

## 4. 通道

- `[channels.live]`：room_id、self_id、cookie env、Node 脚本路径、发送脚本路径。
- `[channels.comment]`：self_id、cookie env、轮询间隔、游标文件、API root。
- `[channels.dm]`：self_id、cookie env、轮询间隔、游标文件。
- `[channels.qq]` 配置 OneBot endpoint、token env、webhook addr、self_id。
- 隔离陪测时显式设置 `[channels.qq].test_threads`。省略沿用正常模式，空数组关闭所有动作外发，非空只允许当前账号在列出的 QQ 会话收发，其他通道动作也拒绝。群用 `qq:group:<群号>`，私聊用 `qq:<self_id>:private:<对端号>`，使用完整十进制标识。此开关不授予主人权限，也不替代日报白名单。启动前核对账号、会话、订阅与日报范围，关闭无关采集，先用 dry-run 验证。旧的未确认动作只能核验。

`action.dry_run=true` 时通道仍可采集，但发送使用 dry-run sender，不触达平台。

## 5. 数据库安全

baseline migration 只允许数据库名包含 `_refactor` 或 `_test`。
迁移账本为 `refactor_schema_migrations`，不读取旧 `schema_migrations`。

## Batch R2 对话配置

- `[skills]` 默认关闭。启用时提供 `dir` 和可选的 `allowed` 名称列表。`allow_scripts` 默认关闭，模型只获得正文与附件读取工具。启动时冻结目录，最多使用提示窗口的 2%。
- `[channels.qq].native_vision_enabled` 默认开启。QQ 与主模型启用后，可独立于看播配置传入最多四张图片，每个 HTTP(S) 链接不超过 2048 字节。模型拒绝图片时，本轮退回文本。`trusted_owner_rooms` 填完整群线程名（如 `qq:group:small`），启动时全量替换，空列表撤销授权。可信群只增加主人明确共享的约定，不能读取私聊。
- `[memory].micro_extract_debounce_seconds` 默认 45 秒，可设 30 至 60 秒。启用主模型和影子记忆后，仅从授权私聊的近期本人消息摘录事实。待提取批次仅在进程内保留。`cqr_enabled` 默认开启，仅对含指代或省略的短检索词尝试改写。
- `[policy].tool_whitelist` 为空时，已授权私聊可使用本地写工具。配置非空名单后，需显式列出允许的 `memory_upsert` 和／或 `commitment_upsert`。白名单不能替代私聊授权和审计。
- `web_search` 需要同时设置 `[tools].web_search_url` 和 `web_search_key_env` 指向的非空密钥。能力目录变更需重启。

### 通道身份与运行开关

四个通道表 `[channels.live]`、`[channels.comment]`、`[channels.dm]` 和 `[channels.qq]` 分别支持字符串数组 `owner_ids`。省略时继承 `[identity].owner_ids`，显式配置时完整替换，`[]` 表示本通道无主人。多平台部署建议将全局列表设为空，按通道分别填写 B 站 UID 和 QQ 号。未拆分的旧配置仍会在各通道信任同值账号。修改配置不会自动撤销数据库里已授予的私聊权限。主人通知优先使用启用且有主人 ID 的 DM，其次使用 QQ。

使用主人鉴权执行 `fishctl channel-mode qq` 查询，追加 `off`、`collect_only` 或 `auto_reply` 分别关闭、仅采集或恢复自动回复。也可在「账号与通道」页切换，未配置的通道保持锁定。恢复后只处理新消息，全局暂停继续生效。

主动沉默门控的 Fast 和 Strong 生成均使用 `[llm].temperature`。影子巩固尚未接入真实 Reasoner，同时开启 `[shadow_memory]` 的 `consolidation_enabled` 与 `l2_enabled` 会阻止生产启动。请保持前者关闭。

## 运行记录保留策略

可省略 `[retention]`。按 UTC 时间计算，每天 24 小时，三个字段均须为 1–36500 的整数。零、负数、越界值及未知键会导致配置加载失败。

| 字段 | 默认天数 | 删除条件 |
|---|---:|---|
| `context_snapshot_days` | 30 | 快照创建时间早于截止点 |
| `gate_decision_log_days` | 14 | 门控日志创建时间早于截止点 |
| `delivery_attempt_days` | 30 | 尝试已结束，且尝试与关联终态动作均早于截止点 |

启动及每小时由 `memory.cleanup` 执行，每表每批最多 500 行，每轮最多 20 批。积压部分留待下轮。保留动作与回执，未终态、待核验、缺失关联动作及未结束尝试均跳过。清理后无法从历史记录查看相应快照或尝试详情。
