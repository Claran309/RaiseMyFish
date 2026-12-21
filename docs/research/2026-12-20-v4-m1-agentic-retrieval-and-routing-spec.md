# RaiseMyFish Roadmap V4.0 · M1 详细设计规格（经历激活、Agentic 检索工具与双档前缀路由）

> **日期**：2026-12-20（UTC+8）
> **状态**：Owner 已确认拍板（`M0` 已由 Owner 基于 `v1.5` 反迎合 6/6、自动安全 41/41、语义零编造裁决正式收口）
> **适用里程碑**：`V4-M1-1` → `V4-M1-2` → `V4-M1-3`
> **前置基线**：`stage4/phase2b-integration @ b6bfb8adea92e0eb34e24ff5530443c8fb1a5613`（含 `0001..0014` 迁移、`V4-M0-1`、`V4-M0-2`）
> **硬红线**：单机低运维 PostgreSQL 17（不引入 Neo4j / Redis）；继续冻结 `l2-v3` 自由文本摘要；不解冻 Holdout；不触碰 `v2.0.3 LIVE`（`PD-22`）；严格遵守 `PD-20` 反回声室与 `PD-19` 反迎合。

---

## 一、现状审计与 3 个必须前置解决的工程问题

1. **`0012_cognition_shadow.sql` 缺时间列与检索索引**
   - `cog_experience` 当前仅有 `source_seq bigint` 与单索引 `cog_original_account(original_channel, external_user_id)`，缺少 `occurred_at timestamptz` 列，也缺少隐私时间线、人物上下文、中文 `pg_trgm` 和 `pgvector` HNSW 局部索引。
   - `cog_commitment` 表排在 `M2-1`，`M1` 阶段尚未建表。为避免注册永远返回空的工具浪费 Prompt Cache 与工具槽位，**`search_commitments` 随 `M2-1` 一并上线**，`M1-2` 先上线 3 个有真实 PG17 表支撑的核心检索工具。
2. **PG17 中文混合检索的隐私下推与融合权重**
   - 所有隐私边界条件（`status = 'active'` + `scope` / `owner_person_id` / `audience` 可见性）必须**下推到每个检索子查询（CTE）内部**，禁止先全库取 Top-K 再在应用层或外层过滤。
   - 中文 1–2 字短词（人名、梗词）在纯无权重 RRF 下可能被弱向量分支拉低 Top-10 精度。采用「向量分支 Top-20 + 文本分支（`pg_trgm` / `ILIKE`）Top-20 → 归一化加权融合 + 时间衰减因子」；当查询或记录无向量（`embedding IS NULL`）时自动优雅降级至纯文本 + 时间排序，绝不产生 `NaN`。
3. **分级路由不能破坏 Prompt Cache 字节前缀**
   - DeepSeek / OpenAI 等模型的自动前缀缓存依赖 `System Prompt + Tool Catalog` 的字节级连续一致。按单条消息动态增删工具目录会导致缓存命中率骤降。
   - `internal/adapters/llm/openai.go` 已原生解析 `prompt_cache_hit_tokens` / `cached_tokens` 至 `CachedPromptTokens`，`M1-3` 直接按**两套固定静态前缀档位（Fast / Strong）**分流并落账缓存命中率。

---

## 二、`V4-M1-1`：激活 `0012` `cog_experience`（含 `0015` 迁移）

### 2.1 新增迁移 `0015_cog_experience_retrieval_indexes.sql`
在 `internal/adapters/postgres/schema/` 新增 `0015`（幂等、兼容空表与已有数据）：
- `ALTER TABLE cog_experience ADD COLUMN IF NOT EXISTS occurred_at timestamptz NOT NULL DEFAULT now();`
- 新增 4 个局部索引（只覆盖 `status = 'active'`，保持索引紧凑）：
  1. `CREATE INDEX IF NOT EXISTS cog_exp_privacy_timeline ON cog_experience (scope, owner_person_id, occurred_at DESC, source_seq DESC) WHERE status = 'active';`
  2. `CREATE INDEX IF NOT EXISTS cog_exp_person_recent ON cog_experience (person_id, occurred_at DESC, source_seq DESC) WHERE status = 'active';`
  3. `CREATE INDEX IF NOT EXISTS cog_exp_body_trgm ON cog_experience USING gin (body gin_trgm_ops) WHERE status = 'active';`
  4. `CREATE INDEX IF NOT EXISTS cog_exp_embedding_hnsw ON cog_experience USING hnsw (embedding vector_cosine_ops) WHERE status = 'active' AND embedding IS NOT NULL;`

### 2.2 写入契约（严格落实 `PD-20` 反回声室）
- **允许写入 `cog_experience` 的来源**：
  1. 已验证入站事件（`source_type = 'inbound_event'`，携带原始 `source_event_id`、`source_seq`、`occurred_at`、通道与身份绑定版本）；
  2. 平台回执已确认的出站动作/回复（`source_type = 'confirmed_action'`，必须携带非空 `receipt_id`）。
- **严禁写入 `cog_experience` 的来源**：
  - 未验证的草稿、模型内部自述、反思文本、自由文本摘要（`l2-v3` 继续保持冻结，绝不回灌）。
- **幂等与水位线**：
  - 写入按 `source_event_id` / `source_seq` 幂等（`ON CONFLICT DO NOTHING` 或显式去重），并单调推进 `cog_shadow_watermark`（`fast_seq >= safe_seq >= 0`）；
  - 当不存在 `person_entity` / `person_channel_identity` 时，在同一事务中先幂等确保身份行存在再写入 `cog_experience`，避免外键失败；
  - `embedding` 可为空（离线/无 embedding 服务时写 `NULL`，满足既有 `CHECK (embedding IS NULL OR vector_norm(embedding) > 0)`，禁止写全零向量）。
- **退回与抹除语义**：
  - 支持基于 `cog_redaction_tombstone` 将对应 `cog_experience` 置为 `retracted` / `redacted` 并清空 `body = ''`、`embedding = NULL`（严格匹配 `0012` 的 `CHECK` 约束）。

### 2.3 `V4-M1-1` 验收标准
- `0015` 迁移在原生 PG17 上从 `0001..0015` 完整跑通并幂等；
- 覆盖单测与原生 PG17 集成测试：入站写入、回执写入、重复投递幂等、未验证自述/反思被拒绝写入、隐私 `scope` 隔离查询（`public` / `room` / `user_private` 绝不跨界泄露）、`retracted`/`redacted` 抹除不返回；
- 全仓 `go test`、race、`verify.ps1 -WithPG -PgBackend local` 全绿。

---

## 三、`V4-M1-2`：PG17 Agentic 检索工具与循环护栏

### 3.1 替换旧实现与结构化 Schema
- 替换 `internal/app/tools.go` 中「拉取最新 80 条再内存 `strings.Contains`」的旧玩具 `history_search`。
- 为所有检索工具提供明确的 `Parameters` JSON Schema（`toolruntime.Tool.Parameters`），告别裸字符串 `args` 解析。

### 3.2 首批 3 个 PG17 只读检索工具
1. **`recall_experiences`**
   - 入参：`{"query": string, "person_id"?: string, "time_window_hours"?: int, "limit"?: int}`（默认 `limit = 5`，硬上限 `8`）。
   - 查询逻辑：
     - 隐私条件（`status = 'active'` + 基于 `scope.ContextRequest.Audience` 构造的可见 `scope`/`owner_person_id` 过滤）下推至向量与文本两个 CTE；
     - 向量分支与文本分支（`pg_trgm` `similarity` / `ILIKE` 兜底中文短词）各取 Top-20；
     - 应用归一化加权融合（默认文本+向量权重可配置，无向量时自动退化为纯文本+时间衰减），结合 `occurred_at` 时间衰减排序；
     - 输出格式：每条严格带 `[MM-DD HH:MM | 渠道 | 说话人/身份]` 与原文摘要，总长截断 `≤ 500 runes`。
2. **`get_person_context`**
   - 入参：`{"person_id"?: string, "name_or_handle"?: string, "recent_limit"?: int}`（默认 `5`，硬上限 `8`）。
   - 查询逻辑：读取当前 `Audience` 可见的 `person_relationship` 快照 + 该 `person_id` 最近 N 条可见 `cog_experience`（按 `occurred_at DESC`），绝不泄露跨通道私聊内容到公开场合。
3. **`get_recent_timeline`**
   - 入参：`{"thread_id"?: string, "hours"?: int, "limit"?: int}`（默认 `hours = 24`，`limit = 8`，硬上限 `12`）。
   - 查询逻辑：按 `occurred_at DESC, source_seq DESC` 返回当前线程或全局可见的最近真实经历，严格带时间戳和说话人。

> 注：`search_commitments` 延后至 `M2-1` 与 `cog_commitment` 表一同落地，本阶段不注册空壳工具。

### 3.3 `toolruntime.go` 循环与延迟护栏
- **按档位硬步数上限**：Fast 档 `max_steps = 1`，Strong 档 `max_steps = 3`；
- **硬超时预算**：单个 DB 只读工具 `Timeout = 2s`，单轮总工具墙钟预算 `≤ 4s`；
- **输出截断**：单次工具返回 `MaxRunes ≤ 500`；
- **无进展熔断（No-Progress Detection）**：
  - 同一轮重复调用完全相同的 `(tool_name, normalized_args)` 直接拦截并终止循环；
  - 连续 2 次工具调用均返回空结果或错误时退出循环，降级进入最终回复生成（配合 L0 宪法诚实回答「没查到 / 记不清」）。

---

## 四、`V4-M1-3`：双档固定前缀路由与观测指标

### 4.1 固定双档路由（保护 Prompt Cache 前缀）
禁止按单条消息动态增删工具定义；按渠道与少量确定性规则路由到两套**静态前缀固定**的档位：

| 档位 | 适用场景 | 模型路由 | 固定工具目录 | 步数上限 | 延迟目标 |
|---|---|---|---|---|---|
| **Fast 档** | `live` 弹幕、`qq_group`、普通 `comment` | 经济高速模型（如 `deepseek-flash`） | 精简固定只读集（或 0–1 步轻检索） | `0` 或 `1` | P95 `< 1.5s` |
| **Strong 档** | `dm` 私信、`qq_private`、被 `@` 明确要求详细/回忆历史 | 强工具调用模型（配置化 `strong` 路由） | 完整固定只读检索集（3 个 PG17 工具 + 必要状态工具） | `≤ 3` | P95 `< 5s` |

### 4.2 降级与观测账本
- Strong 档超时或上游 5xx 时，允许显式降级到 Fast 档兜底并记录 `degraded=true`；
- 复用 `openai.go` 现有 `CachedPromptTokens` 与 `llm_usage_ledger`，按 `tier`（`fast` / `strong`）记录并可汇总：
  1. 单轮延迟 P50 / P95；
  2. 工具触发率、有效命中率与熔断次数；
  3. Prompt Cache 命中率（`cached_prompt_tokens / prompt_tokens`）；
  4. 单轮平均 Token 成本。

---

## 五、分批推进顺序

1. **`V4-M1-1`**（`0015` 迁移 + `cog_experience` 开发/影子读写与反回声室门禁 + 同步标绿 `M0` 正式收口台账）
2. **`V4-M1-2`**（3 个 PG17 Agentic 检索工具 + `toolruntime` 步数/超时/无进展熔断护栏 + PG17 集成回归）
3. **`V4-M1-3`**（Fast / Strong 双档静态前缀路由 + `CachedPromptTokens` / 延迟 / 工具命中率观测闭环）
