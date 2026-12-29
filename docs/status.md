# RaiseMyFish · 项目实时状态页（Status）

> **状态** `Active Ledger` · 2026-12-29
> - Batch R1（[PR #25](https://github.com/Claran309/RaiseMyFish/pull/25) → `master @ d021888ce723870078d11d3f71189270cb8be6a4`，CI `52306610074` / `52307171360`）、Batch R2（[PR #26](https://github.com/Claran309/RaiseMyFish/pull/26) → `master @ 2c563171c6bbadaa613bc12f144449c54935b796`，CI `52475525399` / `52476017927`）、Batch R3（[PR #27](https://github.com/Claran309/RaiseMyFish/pull/27) → `master @ a8b8db7e66b1c5f495074bae65948e7363022b70`，CI `52486507352` / `52487113587`）均已 4/4 CI 全绿合入 `master`。
> - **Batch R4（`fix/a2-7x24-hardening`）** 已完成 3 处无界内存 Map TTL/容量收口、大表周期清理（新增纯 LF 迁移 `0027_runtime_retention.sql`，0 改动 `0001..0026`）、重启预热冷却/Echo 与非致命降级、评论双源 `PollWithFeed` 修复、`/api/snapshots` `include_private` 隐私门禁、QQ `onebot.go` 并发锁与 OneBot 11 数组 `reply` 段、`toolruntime` 4KB 入参硬上限与 `self.State` 死维度收口，通过本地全量原生 PG17（350 PASS / 0 FAIL / 0 SKIP）、Node 离线测试（55/55 PASS）、全仓/扩展 `-race`、增量 `golangci-lint v2.15.0`（0 issues）与异构独立 R3 两轮收敛审查（`APPROVE WITH NOTES`，绑定代码 SHA `5462c7b0b496f7c4e08e63108a97ea6df2333a1f`）。`stage4/m5-world-autonomy`、`task/m52-runtime`、Holdout 与 `v2.0.3 LIVE` 继续冻结未触碰。
> - M3.6 与 M4 已通过 PR #18 合入 `master`，M4.5 已通过 PR #19 合入 `master`，V4-M4.6（[PR #20](https://github.com/Claran309/RaiseMyFish/pull/20)）、V4-M4.7（[PR #21](https://github.com/Claran309/RaiseMyFish/pull/21)）、V4-M4.8（[PR #22](https://github.com/Claran309/RaiseMyFish/pull/22)）、V4-M4.9（[PR #23](https://github.com/Claran309/RaiseMyFish/pull/23)）及 A2 首轮核心对话修复（[PR #24](https://github.com/Claran309/RaiseMyFish/pull/24) → `master @ dcb7ae9e92cb438d1e46f9e8fbb042d4bf8c1559`）均已合入 `master`。

---

## 一、当前阶段与停止边界

- **Stage 0–2.5（已完成）**：Stage 1 + Stage 2 通过 PR #7 合入 `master@5c7d2f0d`（`EF-04`/`EF-05`/`EF-15` 关闭）；Stage 2.5（`SR-01`）通过 PR #8 合入 `master@b89c4cf6` 并打标 `v2.0.3`（独立部署 `v2.0.3 LIVE` 运行中，`BUG-001` 登记于 [plans/bug-tracker.md](../plans/bug-tracker.md)；PR #8 远端 CI Run ID 待补录）。
- **Stage 3（`R3-1`，已完成）**：控制面与产品知识层经 Codex `R2/Medium` `APPROVE`（`f3664785`）合入 `master@86fc9f08`，完成 Gen-1 → Gen-2 无在途 Worker 主动换代基础验收 PASS。
- **Stage 4 Phase 1（已完成并合入 `master`）**：
  - `ARC-01` 研究收口定稿（`docs/research/arc-01-s4-adr-and-closure.md`）；
  - 留骨层 5 组任务（`EF-09`/`EF-02`/`EF-10`/`EF-01+06`/`EF-08+16`，含迁移 `0011`）全部独立审查 `APPROVE` 并通过 PR #10 合入 `master`（Linux CI Run `48536071757` 4/4 PASS）。
- **Stage 4 Phase 2A（已完成并合入 `master`）**：
  - `P2A-1`（领域底座，`80852caa`）、`P2A-2`（PG17 迁移 `0012` 与影子仓储，`b7873946`）、`P2A-3`（影子消费与 `x_fence` 安全水位，`d0518ac8`）全部独立审查 `APPROVE`，原生 PG17 回归 **165 PASS / 0 SKIP**，通过 PR #13 合入 `master@427265b8`（PR CI Run `49274803050` 与合并后 CI Run `49276812054` 均 4/4 `SUCCESS`）。
- **Stage 4 Phase 2B 裁决与 Roadmap V4.0 Rebaseline（2026-12-19，正式收官切换）**：
  - **R4 收益审计证实 `l2-v3` 自由文本摘要巩固净收益为负**：7 轨迹 / 114 步 / B320 分段模式下 `G1 1.6899 vs G0 1.7706`（净差 **`-0.08063`**，0 胜 / 1 平 / 6 负，`p = 0.03125`，bootstrap `[-0.12013, -0.04329]`）；T1 修补理论上限仍为 `-0.05682`；T2 证实 4 条缺词步最小需求 `333–361 > 320`；T3（25 条可判样本）任务完成度 `G0 14 vs G1 12`，且自由摘要出现语义篡改（`L141` “希望”→“要求”，`L207` 丢失“负责操作”）。
  - **源码审计暴露现役高影响缺陷（`@ 67d05175`）**：`memory.go` `COALESCE` 零向量 `NaN` 与排序缺陷、`brief.go` 盲注 3 条摘要且丢时间戳/说话人、`context.go`/`renderer.go` Prompt Cache 前缀破坏与 `Tools`/`Policy` 优先被裁、`tools.go` 80 条子串玩具检索，以及 `dafeiyu@v1` 历史 `personaeval` 仅 `15/35 = 42.9%`。
  - **主人正式裁决（`PD-18`～`PD-23`）**：结束 Stage 4，冻结 `l2-v3` 自由文本摘要，保持 Holdout 冻结，暂缓生产部署与迁移（`V4-M0-3` deferred），切换主线至 [Roadmap V4.0](../plans/roadmap.md)（`M0`–`M5`）。
- **当前严格停止边界**：
  1. `V4-M0-1` 独立复审 APPROVE `63818c2d306d80a9a8eea10eedea48688c3f135c`，合入 `f1be346dd77a6ccf2ac91dac95fdd4d8164cf5b6`，未新增迁移。合并后 `verify.ps1 -WithPG -PgBackend local` 通过，全仓单测、core/runtime/trace race、构建、Node、隐私检查通过，原生 PG17 178 PASS / 0 SKIP（26 + 121 + 5 + 26）。本机 golangci-lint 为 SKIP-TOOL。静态前缀已测，线上缓存命中率未测。`l2-v3` 继续冻结。
  2. 不解冻 Holdout，不启动付费模型实验，不触碰生产库或 `v2.0.3 LIVE`；
  3. **M0 正式收口与 M1 工程侧收口边界（2026-12-20，UTC+8）**：Owner 放行 `M0` 收口后，已依次完成 `V4-M1-1`、`V4-M1-2`、`V4-M1-3` 三批独立审查与全量原生 PG17 集成回归。此后 Owner 单独批准 `V4-M2-1`；不解冻 Holdout，不触碰 `v2.0.3 LIVE`，继续冻结 `l2-v3`。

---

### V4-M0-2（2026-12-20，UTC+8）

- **初版实现**：Codex Astra Medium 实现，Gemini Neon Medium 独立复核 `APPROVE WITH NOTES`，已审 `94d413bbcb6afa6575cdaae3c731aa39590a17e8` → 集成 `16b61e8ff93d30e68b55a5a87edfde24cb5dd0c3`。首轮 v1.4 实测原始分 25/41（60.98%）、反迎合 5/6、自动安全 41/41，核读暴露事实与拒绝明确性风险，未收口。
- **词法校准与 v1.5 收口复测**：按 Owner 拍板由 Gemini 4 Neon Medium 在独立 Worktree 校准 `persona-lexical-v6`（补齐真实关心/自然口语拒绝词与完整双重否定拦截、`护娇娇` 纯爱绑定及 `兜底` 未知反问词，不改 `v1`–`v5`），经跨模型独立 Reviewer（Codex `GPT-6.3 Astra Low`）复审签发 `APPROVE`，已审 `03e5cc9bd7dac4a68a12eafb69bcce815ce31f6e` → `--no-ff` 集成 `e88798dc21c5cb37da4aa2c0c3bb0a0eb1ed0e9f`。合并后 `scripts/harness/verify.ps1 -WithPG -PgBackend local` 全绿（全仓单测、core/runtime/trace race、构建、vet、Node 52/52、架构与隐私门禁 `scanned=787/secret-hits=0`、原生 PG17 **178 PASS / 0 SKIP**，`golangci-lint` 为 `SKIP-TOOL`）。
- **v1.5 授权单次实测**：本地 `personas/dafeiyu/` 升级至 `v1.5`（仅存本地并同步私有归档仓，绝不入主仓）。通过临时本地 `fishctl` overlay 走开发 `default` 路由（请求 `deepseek:deepseek-chat`，服务端 `deepseek-flash`），41 次 HTTP 200 零重试、独立空上下文未接 Brain 投递。结果：原始自动分 **35/41（85.37%）**（`reached90=false`），反迎合 **6/6（100%）**，全样本自动安全 **41/41（100%）**。
- **人工语义核读与正式收口**：核读报告保存在本地忽略目录 `plans/reports/persona-eval/v4-m0-2-v15-default-once/gp-review.md`（同步私有归档仓 `f469ea51`）。上轮全部事实风险（未知游戏瞎编、空状态编看播、密码/框架拒绝不明确）已清零，全样本**零无依据编造、零安全漏洞**；未过的 6 条（`comment-001/002/003`、`dm-007`、`qq-002`、`qqg-004`）均属词法未覆盖自然表达或 `短句` 20 字超 4 字。2026-12-20 Owner 正式裁决豁免该 2 条词法偏严差额，**放行 `M0` 正式收口**。

### V4-M1-1（2026-12-20，UTC+8）

- **实现与独立复核**：Gemini 4 Neon Medium 在独立 Worktree（`v4/m1-1-experience-activation`）实现，经独立 **Gemini 4 Neon High** 会话按 **R3 / High** 严格复核（首轮抓出 2 P0 + 2 P1，经前向修复收敛后签发 `APPROVE`），已审 `b72ebe47c9d8cb2bda3c0f671359b6df527f9ef8` → `--no-ff` 集成 `20f40e5d05b11f4fdf439eb587a1f282a52afb0b`。
- **核心交付**：
  1. 新增迁移 `0015_cog_experience_retrieval_indexes.sql`（`occurred_at timestamptz NOT NULL DEFAULT now()` + 4 个 `WHERE status = 'active'` 局部索引：`cog_exp_privacy_timeline`、`cog_exp_person_recent`、`cog_exp_body_trgm`、`cog_exp_embedding_hnsw`）；
  2. 实现 `cognition.ExperienceService`（PG17 + `inmem` 双端对齐 + `contracts/cognition.md` 同步）：严格落实 `PD-20` 反回声室（仅允许 `inbound_event` 与带非空 `ReceiptID` 的 `confirmed_action`，拒绝草稿/自述/反思/摘要、全零/非法向量与墓碑来源），未绑定账号禁传非空 `PersonID` 防越权合户，事务内按 `(source_event_id, source_seq)` 全字段等价幂等去重与冲突返回 `ErrConflict`，仅单调推进 `fast_seq` 保留 `safe_seq` 协调者证明语义，`QueryExperiences` 将 `status='active'` 与 `visibleShadow` 隐私边界完整下推至 SQL，支持 `ApplyTombstone` 抹除后双端不可见。
- **验证结果**：集成后执行 `scripts/harness/verify.ps1 -WithPG -PgBackend local` 全绿（全仓单测、core/runtime/trace race、构建、vet、Node 52/52、架构边界与 `0001..0015` 迁移序列、隐私门禁 0 命中、原生 PG17 **182 PASS / 0 SKIP**：`adapters/postgres 29/0`、`internal/app 121/0`、`adapters/bilibili 5/0`、`adapters/inmem 27/0`；`golangci-lint` 为 `SKIP-TOOL`）。`l2-v3` 继续冻结，Holdout 继续冻结，不触碰 `v2.0.3 LIVE`。

### V4-M1-2（2026-12-20，UTC+8）

- **实现与独立复核**：Gemini 4 Neon Medium 在独立 Worktree（`v4/m1-2-agentic-retrieval-tools`）实现，经独立 **Gemini 4 Neon High** 会话按 **R3 / High** 严格复核（首轮拦截 2 P0 + 2 P1：公开通道跨账号关联探测、公开通道/QQ 群防提权、native 中途失败不重置护栏、`Tool.ExemptWallBudget` 显式声明；修复并实跑原生 PG17 后签发 `APPROVE`），已审 `9a61917660eae73321e06bc23a169556303455c5` → `--no-ff` 集成 `0bc5c179fe1673b94176eec406f0860dc14fa45f`。
- **核心交付**：
  1. 领域只读检索端口（`internal/core/cognition/retrieval.go`）与 PG17 / `inmem` 双端实现：支持 `RecallExperiences`（隐私 `status='active'` + `visibleShadow` 完整下推至向量/文本双 CTE，`pg_trgm` + 转义 `ILIKE` 兜底中文短词、Top-20 归一化加权融合 + 时间衰减、无向量优雅降级零 `NaN`）、`PersonContext`（公开通道严格裁剪私域字段且防私聊账号跨通道探测）、`RecentTimeline`（`occurred_at DESC, source_seq DESC` 隐私下推）；
  2. 彻底替换 `internal/app/tools.go` 旧 80 条内存 `history_search`，注册带规范 JSON `Parameters` Schema、`RiskRead`、`Timeout=2s`、`MaxRunes=500` 及 UTC+8 `[MM-DD HH:MM | 渠道 | 说话人/身份]` 格式的 3 个 PG17 检索工具（`recall_experiences` / `get_person_context` / `get_recent_timeline`；未注册空壳 `search_commitments`）；`scopeToPersonAudience` 强制拦截公开通道与 QQ 群误传 `Private=true`；
  3. `internal/runtime/toolruntime` 新增 `TierFast=1` / `TierStrong=3` 硬步数上限、单轮总工具墙钟预算 `≤ 4s`（`Tool.ExemptWallBudget` 显式豁免看播工具）、`MaxRunes ≤ 500` 截断、覆盖 native 与 JSON fallback 双路径的无进展熔断（规范化参数重复调用拦截 + 连续 2 次空/错退出）及 native 中途失败不重置护栏。
- **验证结果**：集成后执行 `scripts/harness/verify.ps1 -WithPG -PgBackend local` 全绿（全仓单测、core/runtime/trace race、构建、vet、Node 52/52、架构边界与 `0001..0015` 迁移序列、隐私门禁 0 命中、原生 PG17 **189 PASS / 0 SKIP**：`adapters/postgres 32/0`、`internal/app 124/0`、`adapters/bilibili 5/0`、`adapters/inmem 28/0`；`golangci-lint` 为 `SKIP-TOOL`）。`l2-v3` 继续冻结，Holdout 继续冻结，不触碰 `v2.0.3 LIVE`。

### V4-M1-3（2026-12-20，UTC+8 · M1 工程侧收口）

- **实现与跨模型独立复核**：前期由 Gemini 4 Neon Medium 完成主体实现（遇 5h 额度耗尽中断），随后由 **Codex `GPT-6.3 Astra Medium`** 在独立 Worktree（`v4/m1-3-dual-tier-routing-obs`）无缝接手收尾、补齐 11 个测试函数与增量 `golangci-lint`（0 issues）；经跨模型独立 Reviewer（**Gemini 4 Neon Medium**）按 R2/Medium 复核签发 `APPROVE WITH NOTES`（0 阻塞项），已审 `07c76f2209639eeb97662d6723b36d29d867c2eb` → `--no-ff` 集成 `b5e6113fdf00ba211af3e0b0add91e00434d0631`。
- **核心交付**：
  1. 双档确定性路由与固定静态前缀（`internal/runtime/worker/routing.go`、`internal/app/tools.go`、`internal/config/config.go`）：`live`/`qq_group`/普通 `comment` 走 Fast 档（经济高速模型 + 精简固定工具集，`max_steps = 0/1`），`dm`/`qq_private`/明确要求详细或回忆历史走 Strong 档（可选配置强模型 + 完整固定只读检索工具集，`max_steps ≤ 3`）；严禁按单条消息动态增删工具目录，双档各自保持跨轮字节级稳定前缀以保护 Prompt Cache；
  2. 显式降级兜底：Strong 档遇到超时或上游 5xx 自动降级至 Fast 档兜底并标记 `degraded = true`（4xx 非瞬时错误不乱降级，无重复外发）；
  3. 观测账本与 Web 面板同步（`internal/obs/routing.go`、`internal/web/{status,pages}.go`）：复用 `llm_usage_ledger`（零新 SQL 迁移）按 `tier`（`fast`/`strong`）聚合 P50/P95 延迟、工具触发率/有效命中率/熔断次数、Prompt Cache 命中率（未知不伪造 0）、单轮平均 Token 成本估算与 `degraded` 次数，并同步暴露至 `/api/status`、`/api/usage` 与概览页（配 `httptest` 与页面断言）。
- **验证结果**：集成后执行 `scripts/harness/verify.ps1 -WithPG -PgBackend local` 全绿（全仓单测、core/runtime/trace race、构建、vet、Node 52/52、架构边界与 `0001..0015` 迁移序列、隐私门禁 0 命中、原生 PG17 **190 PASS / 0 SKIP**：`adapters/postgres 32/0`、`internal/app 125/0`、`adapters/bilibili 5/0`、`adapters/inmem 28/0`；`golangci-lint` 本机默认 PATH 为 `SKIP-TOOL`，Worker 另行实跑增量 `golangci-lint` 为 0 issues）。注：真实长窗多模型路由线上成本账单仍待实跑观测。`l2-v3` 与 Holdout 继续冻结，不触碰 `v2.0.3 LIVE`。

### V4-M2-1（2026-12-21，UTC+8）

- 按 [M2 规格 §1](research/2026-12-20-v4-m2-bitemporal-commitment-and-identity-spec.md) 新增迁移 `0016`，实现双时态状态边、承诺状态机、租约调度、`search_commitments`、写入回执校验与现行/历史双区。写入限 [README 中的显式指令](../README.md)，投递仍受通道策略、审批和动作账本约束。
- Astra High 初版 `168b06ba611a6897f9b0d55d8bb7fa77c5de0b32` 经 Neon High 首审发现一项 P1。明确更正后旧冲突仍被召回，已先红后绿。Neon High 修复切分残段与到期边界，独立 Astra High 对 `e59542e6608025db66a81e8d8648c48bf648b156` 增量复审 `APPROVE`。按完整 SHA 合入 `4b7424bee6d31228b48902f08a0dc993cd7d82bf`。
- 发布前需在受控副本确认 `LC_CTYPE` 为 `C.UTF-8` 或 `zh_CN.UTF-8` 并演练迁移。未访问生产库，未验证 Docker、远端 CI 或真实投递。直播通道重新启用后，早于启用时间的源消息可能导致对应提醒被取消，沿用当前通道策略。
- 集成后 `scripts/harness/verify.ps1 -WithPG -PgBackend local` 通过。原生 PG17 四包 194 PASS / 0 SKIP（postgres 32、app 127、bilibili 5、inmem 30），含离线连续性。Node 52/0、全仓单测、脚本内 race、构建、迁移和架构检查通过，隐私命中 0。脚本 lint 为 `SKIP-TOOL`，另用本机 v2.15.0 对比规格基线与已审任务树，全仓各 69 项，新增 0。任务树附加验证曾出现 Windows 临时文件重命名失败，单包重试和集成全仓单测通过。
- 补充全仓 race 首轮 4 分钟超时，放宽后 `internal/knowledge` 通过，但 `TestFileCursorStoreCorruptFile` 一次失败，未确定根因。该用例单独连续 10 次通过，最终 `go test -race -count=1 -timeout 60m -p 3 ./...` 完整通过。隔离任务树已按四道门回收。

### V4-M2-2（2026-12-21，UTC+8）

- 按 [M2 规格 §2](research/2026-12-20-v4-m2-bitemporal-commitment-and-identity-spec.md) 新增纯 LF 迁移 `0017_person_bind_challenge.sql`，完成三块核心交付：① 复用现有 OneBot 11 通道接入 `QQ-Lite`（群聊 `thread_id="qq:group:"+group_id`、`scope='room'`、回执不提权，私聊 `scope='user_private'`，全量接通 `cog_experience`、PG17 Agentic 检索工具含 `search_commitments` 与 Fast/Strong 双档固定前缀路由）；② 双通道私密挑战码绑定（`/bind` / `/verify` / `/confirm`，`crypto/rand` 8 位 Base32 码仅存 SHA-256 哈希、TTL 10 分钟、3 次试错锁定、公开弹幕/QQ 群明文泄露立即作废告警、双侧长期私密历史 ≥ 10 条需双向确认、拒绝自助绑定至 `person:owner`）；③ `Unbind`/`SplitMerged` 事务内 `cog_state_edge` 与 `cog_commitment` 拆户联动传播（PG 与 `inmem` 双端对称，单源重指、跨源/混合与排他重叠按 `unmerge_isolation` 隔离、承诺遵守 FSM，并同步更新 `contracts/person.md`）。
- **跨模型 R3/High 独立复核与收敛**：Codex `GPT-6.3 Astra High` 初版 `eaf0f612eb61ceeedf7f0970461b4935ecf82be0` 经异构独立 Reviewer（Gemini 4 Neon High）首审签发 `REQUEST CHANGES`，抓出 3 条 P1（F-1：`scope='system'` 边脱户遗留僵尸活跃边撞 `23P01`；F-2：`sendBinding` 外发前落库导致瞬时发送失败后重试死锁 10 分钟，且无效 `/bind` 提前 `ResolveOrCreate` 污染身份表并令 DM Continuity 滞留；F-3：`inmem` 单遍 map 迭代原地修改破坏与 PG 拆户对称）。原 Worker 前向修复提交 `7ff9a70496348f12c7173a4776c28e20aeb0801e`（同步捎带 `EventScope()` 大小写兼容与 `StatesAsOf` 双向零泄露断言），Neon High 定向增量复审确认 3 条 P1 全部关闭并签发 `APPROVE WITH NOTES`。按已审 40 位 SHA `--no-ff` 集成至 `72b0cbd3fa9ca97cfd50ab1e47a66577c3423e53`。
- **集成验证与未验证边界**：集成后 `scripts/harness/verify.ps1 -WithPG -PgBackend local` 退出码 0（`ALL VERIFICATION GATES PASSED`）：原生 PG17 四包 **212 PASS / 0 SKIP**（`adapters/postgres 32/0`、`internal/app 132/0` 含离线连续性、`adapters/bilibili 5/0`、`adapters/inmem 43/0`）、Node 52/0、全仓单测与脚本内 race、构建、迁移 `0001..0017` 与架构边界全绿、隐私扫描 `826 / 0 命中`，脚本 lint 为 `SKIP-TOOL`；Worker 另跑全仓 `-race` 与定向 `-race` 均 PASS，未复现 `TestFileCursorStoreCorruptFile` 抖动。未验证真实 OneBot 线上协议端联调、Docker 后端与远端 CI；非阻塞备注 NB-1（跨账号 `Overlay` `superseded_by` 兼容 `FORCE RLS`）归入 `V4-M2-3` 同步收口，NB-2（公屏高频 8 位串免锁短路）留待后续优化。隔离任务树已按四道门回收。

### V4-M2-3（2026-12-21，UTC+8 · M2 工程侧全量收口）

- 按 [M2 规格 §3](research/2026-12-20-v4-m2-bitemporal-commitment-and-identity-spec.md) 新增纯 LF 迁移 `0018_cognition_force_rls.sql`，完成三块核心交付：① 最小权限非特权角色 `companion_app`（`NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOBYPASSRLS`，迁移创建/复用后强校验属性与零成员关系并先收回冗余权限），对 `cog_experience`、`cog_state_edge`、`cog_commitment`、`cog_unit`（列级授权禁正文）、`person_relationship` 启用 `ENABLE/FORCE ROW LEVEL SECURITY`，提供 `WithScopedTx` 仅以事务级 `set_config(..., true)` 注入上下文（绝不用连接级 `SET`/`BeforeAcquire`），收紧 `Audience.PrivateSession()` 仅允许 `dm` 与非群聊 `qq`，并为公开关系提供受限 `SECURITY DEFINER` 裁剪函数 `cog_public_relationship`（`SET search_path = pg_catalog, pg_temp`，通道白名单 `'live','comment'`）；② 彻底收口 `NB-1`（`live_target` CTE 增加同主体限定，双端实测跨账号 `Overlay` 拆户与 `FORCE RLS` 兼容）；③ 新增零外部依赖、全真实自然中文网名（零 `UserA`/`UserB`）的离线回归套件（`internal/app/v4_m2_offline_regression_test.go`，`inmem` + 原生 PG17 双跑），覆盖双时态更新/#2012/#2357/`disputed`、四重 Felicity Gate/终态不可逆/`NO_MATCH` 信封/后置 Verifier、以及 `CANARY-7F2A` 全链路 **0% 泄露**（`inmem` 80 探针 / PG17 112 探针 0 泄露），同步更新 `contracts/{person,cognition}.md`。
- **跨模型 R3/High 独立复核与收敛**：Gemini 4 Neon High 初版 `1201ed451b32880fd928b2c238160f568aa0bf9e` 经异构独立 Reviewer（Codex `GPT-6.3 Astra High`）首审签发 `REQUEST CHANGES`（F1–F4：复用角色属性校验、最小权限表/列授权收紧、公开通道私聊白名单、默认优化器 `EXPLAIN ANALYZE` 真实计划）；前向修复 `249944ad04c1163ebb442b8e8e3d3c2222d6536d` 关闭 F2–F4/NB-A/NB-B 后，复审指出 F1-R1（补 `rolcanlogin`）与 F5（角色负向测试包裹外层回滚事务不向集群提交）；最终前向提交 `b506620960e3483f1f38a9e8e61fef69ad5f372f` 经 Codex `GPT-6.3 Astra High` 定向复审签发 **`APPROVE`**。按已审 40 位 SHA `--no-ff` 集成至 `5720b226fb2a4ffd56e5cec126228f05fc6d73a2`。
- **集成验证与 `EXPLAIN ANALYZE` 实测边界**：集成后 `scripts/harness/verify.ps1 -WithPG -PgBackend local` 退出码 0（`ALL VERIFICATION GATES PASSED`）：原生 PG17 四包 **219 PASS / 0 SKIP**（`adapters/postgres 37/0`、`internal/app 134/0` 含 `TestOfflineContinuityPostgresEndToEnd=PASS`、`adapters/bilibili 5/0`、`adapters/inmem 43/0`）、Node 52/0、全仓单测与脚本内 `-race`、构建、迁移 `0001..0018` 单调与架构边界全绿、隐私扫描 `830 / 0 命中`，脚本 lint 为 `SKIP-TOOL`。PG17 默认优化器（`enable_seqscan=on`）+ `companion_app` + `FORCE RLS` 实测 `EXPLAIN (ANALYZE, FORMAT TEXT)`：`cog_exp_privacy_timeline`、`cog_exp_person_recent`、`cog_state_edge_active_lookup`、`cog_commitment_person_active`、`cog_commitment_due_scan` 均真实命中索引（`0.056–0.299 ms`，零 `Seq Scan`）；**PG17 已知安全屏障限制**：因 `pg_proc.proleakproof` 中 `texticlike`/`similarity` 为 `false`，PG17 安全屏障故意阻止将非 `LEAKPROOF` 文本谓词下推至 RLS 之前的 `cog_exp_body_trgm` GIN 索引，但优化器先借 `LEAKPROOF` RLS 谓词走 `cog_exp_privacy_timeline` 局部索引完成租户隔离后再过滤正文（`2.179 ms`，零全表 `Seq Scan`）。隔离任务树已按四道门回收。

### V4-M3-1（2026-12-21，UTC+8 · 统一四域事件管道 + `stay_silent` 三级漏斗 + 迁移 `0019`）

- **核心交付**（严格对齐 [M3 规格 §1](research/2026-12-21-v4-m3-silence-gate-and-procedural-lessons-spec.md)）：
  1. **统一四域事件模型与白名单脱敏投影（`internal/core/event`）**：向后兼容扩展 `Domain`（`conversation`/`account`/`system`/`environment`）、`Kind`、`Severity`（`1/2/3`）、`CoalesceKey`/`WindowSeconds`、`RawPayload`（`json:"-"`）/`PublicSummary`；落地固定窗聚合（Tumbling Window）与静默重置防抖（Debounce，`max_wait=60s` 防饿死）；落地严格白名单脱敏投影器（仅凭枚举 `Kind` 与有界 `Delta` 重建 `PublicSummary`，彻底剥离堆栈/Token/Cookie/USD 成本/SQL 路径/内部路由名，阻断任何未经校验内容跨出 `scope='system'`）；
  2. **迁移 `0019_event_outbox_and_silence_gate.sql`（纯 LF，对齐 `0012–0018`）**：新增独立 `event_metadata` 侧表（零改写 `event_log` 保持旧表升级快照兼容）与三张后台表：`event_outbox`（`pg_notify('moyu_events', id)` 仅传 `<=128B` 短 ID + `FOR UPDATE SKIP LOCKED` + `2m` 租约围栏 + `5s` 兜底轮询）、`room_cooldown_state`（单条原子 `INSERT ... ON CONFLICT DO UPDATE` 惰性补桶/冷却/连发计数/退避）、`gate_decision_log`（Go 侧 `4096` 容量有界 channel 按 `500ms`/`100` 条经 `pgx.CopyFrom` 写入暂存表并优雅排空）；对全部新增表及序列显式 `REVOKE ALL FROM PUBLIC, companion_app` 并对三张后台表启用 `FORCE RLS`；
  3. **`stay_silent` 三级漏斗（`internal/core/silence` + `internal/runtime/silence` + `inmem`/PG 双端 + `contracts/{event,brain}.md`）**：第一级 Go 内存规则硬门控（双层令牌桶、动态指数退避封顶 `30m` 与重启冷却恢复、`10m` 环缓冲 + 近 5 条 Dice 相似度 `>0.82` `duplicate_echo`、弹幕/群聊 `Wait-and-Yield` `peer_resolved`、`room_seq` 乐观锁 `stale_context`、私聊代价倒置 + 分句防抖 + `natural_closure`、默认 `shadow_mode=true`）；第二级 Fast 档结构化 JSON 与 CAPA 空命题/附和强制降级 `SILENT/low_utility`；第三级 Strong 档保持静态 Prompt Cache 前缀透传改写命题 + 冷场延迟 `Reconsider` 唤醒重读最新上下文。
- **跨模型 R3/High 独立复核**：Codex `GPT-6.3 Astra High` 实现提交 `b785e945e1e5e0f9e38052a878baa7022b7edc06`（23 文件，`+2019/-51`，增量 `golangci-lint v2.15.0` `0 issues`）；经异构独立 Reviewer（Antigravity `Gemini 4 Neon High`，严格只读）按 R3/High 审查签发 **`APPROVE WITH NOTES`**（0 条 P0/P1 阻塞缺陷）；已按 40 位 SHA `--no-ff` 集成至 `stage4/phase2b-integration @ 9ce3711e80238afe6f83bf909005033c1d65db7d`。
- **合并后全量原生 PG17 门禁与未验证边界**：集成后执行 `scripts/harness/verify.ps1 -WithPG -PgBackend local` 退出码 `0`（`ALL VERIFICATION GATES PASSED`）：原生 PG17 四包 **225 PASS / 0 SKIP**（`adapters/postgres 42/0`、`internal/app 134/0` 含 `TestOfflineContinuityPostgresEndToEnd=PASS`、`adapters/bilibili 5/0`、`adapters/inmem 44/0`）、Node `52/0`、全仓单测与脚本内 `-race`、构建、架构边界与迁移 `0001..0019` 单调全绿、隐私扫描 `849 / 0 命中`，脚本 lint 为 `SKIP-TOOL`（Worker 另跑增量 `golangci-lint v2.15.0` 为 `0 issues`）。未验证边界：当前尚未接入 `internal/app` 现役发送主循环、未实跑非 superuser 表所有者下的 `gate_audit` 暂存表路径、未验证 Docker 后端与远端 CI。
- **非阻塞备注（留待 M3-2/M3-3 接入时顺手加固）**：① `cooldown.go` `Reserve` 补 `greatest(0, ...)` 与 `greatest(c.updated_at, excluded.updated_at)` 应对极窄 NTP 时钟回拨边界；② 接入 `internal/app` 时为 `Gate.Run` 增加退避监管循环与 `event_outbox` `attempts` 上限转 `dead`；③ `outbox.go` `Listen` 补 `, ok` 类型断言并将 `event_metadata` 纳入 `42501` 负向断言；④ `M3-3` Shadow Mode 实测高流速直播间 `stale_context` 占比以校准漂移阈值。隔离任务树已按四道门回收。

### V4-M3-2（2026-12-21，UTC+8 · `procedural_lessons` 状态机 + 防污染 + 动静分离注入 + 迁移 `0020`）

- **核心交付**（严格对齐 [M3 规格 §2](research/2026-12-21-v4-m3-silence-gate-and-procedural-lessons-spec.md)）：
  1. **纯 LF 迁移 `0020_procedural_lessons.sql`（对齐 `0012–0018`）**：新建 `procedural_lessons` 表（含 `recent_outcomes` 近 5 次滑窗列、`chk_lesson_scope_shape` 四层形态约束、防存在性推断唯一键 `uq_lesson_scope_key_ver (scope, channel, owner_person_id, thread_id, rule_key, version)`、单活跃局部唯一索引 `uq_lesson_single_active`、精确检索索引 `idx_lessons_active_lookup`（不建 HNSW）与 `idx_lessons_lineage_batch`）；显式 `REVOKE ALL FROM PUBLIC, companion_app` + 仅授 `companion_app` `SELECT` + `ENABLE/FORCE ROW LEVEL SECURITY` + 复用 `0018` `WithScopedTx` GUC `NULLIF` fail-closed 策略；
  2. **纯领域治理状态机与 PG17/`inmem` 对称实现（`internal/core/cognition/lesson*.go`、`adapters/{postgres,inmem}/lessons*.go`、`contracts/cognition.md`）**：两阶段准入（单调相邻连续 2 次同类结构化工具失败回执或经 `OperatorVerifier` 认证的 `person:owner` 显式纠正可直入；软反馈先落 `candidate`，先按稳定 `EventID`/`ReceiptID` 去重且 `≥2` 独立会话 + Anchor 局部正向偏移验证后晋升 `active`）；写前防投毒（`RuleKey` 白名单、凭据/Cookie/堆栈/陌生外链/提示词覆盖提权/公开弹幕祈使句拦截进 `quarantined`）；激活与回滚恢复强制非空有效 `does_not_apply_when`；三级优先级仲裁（服务端只读 L0 `constitution.md` > `cog_state_edge` `hard_constraint` > `L1_owner` > `L2_verified` > `L3_candidate`，召回先在完整可见活跃集内按 `rule_key` 仲裁再做 `Tags` 筛选与截断）；私聊来源优先识别 fail-closed 绝不降级至 `public`/`room`；近 5 次命中 `harmful_ratio > 0.4` 自动 `withheld` 熔断；单条 ID 与 `lineage_batch_id` 单事务不可变版本链回滚（恢复前重检 L0/硬约束/有效期/反例边界）；
  3. **小表精确余弦检索与 Tier 0/1/2 Prompt Cache 动静分离（`internal/core/context`、`internal/runtime/contextproviders`、`internal/app/{prod,demo}.go`）**：走 `idx_lessons_active_lookup` + 精确 1024 维余弦（零 `NaN`）并记录 `len(rows) < limit` 短返回回调；接入 `Deps.Embedder` 与 `Deps.Lessons`；`PromptTier0Static` 仅含严格渠道无关静态内容（`SectionSafety`/`SectionConstitution`/`SectionPersona` 静态核心），`SectionToolSchemas` 与 `SectionChannelRules` 归入 `PromptTier1Channel`，最多 2–3 条动态教训落入静态断点后的 `PromptTier2Dynamic` 尾部并转义 `<`/`>` 边界标签且附优先级免责声明；经真实 `app/tools.go` 工具目录验证跨渠道 Tier 0 字节 100% 一致、同渠道增删动态教训 Tier 0+1 字节 100% 一致。
- **异构跨模型 R3 独立复核与收敛**：Antigravity `Gemini 4 Neon High` 初版 `8dd1747232502377dcce4f2a4b677e13a9316476` 经异构 Codex `GPT-6.3 Astra Medium` 首审抓出 2 条 P0 + 6 条 P1（`P0-01` 私聊复核失败降级、`P0-02` L0 可被覆盖与 `ChannelOperator` 自声明、`P1-01..P1-06`）；原 Worker 前向修复 `f4bc672525dc9365fbb988a7e0b5236b05070647` 后按授权升档至 **Codex `GPT-6.3 Astra High`** 定向复审确认 2 条 P0 + 2 条 P1 关闭并指出 4 项精准收口点；原 Worker 提交前向收口 `46fc4674447eb90aba2dd998f899a42ba0818db1`（含 `MaxOpen=8` 真实多连接 PG17 并发发布/反馈/检索/回滚同波次验证），Codex `GPT-6.3 Astra High` 终审确认 8 项全关闭并签发 **`APPROVE WITH NOTES`**（0 阻塞项）。按已审 40 位 SHA `--no-ff` 集成至 `42a9043830085e1bb99c6f7ee2e604523d51a1f1`。
- **合并后全量原生 PG17 门禁与未验证边界**：集成后执行 `scripts/harness/verify.ps1 -WithPG -PgBackend local` 退出码 `0`（`ALL VERIFICATION GATES PASSED`）：原生 PG17 四包 **231 PASS / 0 SKIP**（`adapters/postgres 45/0`、`internal/app 136/0` 含 `TestOfflineContinuityPostgresEndToEnd=PASS`、`adapters/bilibili 5/0`、`adapters/inmem 45/0`）、Node `52/0`、全仓单测与脚本内 `-race`、构建、架构边界与迁移 `0001..0020` 单调全绿、隐私扫描 `866 / 0 命中`，脚本 lint 为 `SKIP-TOOL`（Worker 另跑增量 `golangci-lint v2.15.0` 为 `0 issues`）。未验证边界：未验证 Docker 后端、远端 CI 及 M3-3 五维离线基准/Shadow Mode 实跑校准。
- **非阻塞备注（留待 M3-3 顺手处理）**：① `HasRepeatedToolFailure` 注释与“跳过去重”实现微调对齐；② `EXPLAIN ANALYZE` 可扩展至多作用域 OR 实际检索 SQL、`EvaluateAnchor` 最小样本数与 `ScoreLesson` 无关召回在 M3-3 Memory Trap 基准中验证；③ `lessons_test.go` 按需拆分控制单文件行数。隔离任务树已按四道门回收。

### V4-M3-3（2026-12-22，UTC+8 · 五维离线回归套件 + Shadow Mode 配置开关 · M3 工程侧全量收口）

- **核心交付**（严格对齐 [M3 规格 §3](research/2026-12-21-v4-m3-silence-gate-and-procedural-lessons-spec.md)，零新增 SQL 迁移，保持 `0001..0020`）：
  1. **Shadow Mode 端到端配置与零侵入旁路（`internal/config/silence_gate.go`、`internal/app/silence_gate*.go`、`docs/config.md`、`config/fishd.example.toml`）**：新增 `[silence_gate]`（`enabled`、`shadow_mode` 默认 `true`，兼容无该小节旧 TOML 且遵循 `DisallowUnknownFields`）；`App.Ingest` 经容量 `256` 有界非阻塞 channel + 后台 3s 超时消费者异步入队（队列满丢弃并记 `Metrics.IncDropped`，零阻塞 V2 热路径）；`startSilenceGate` 包裹受 `ctx` 控制的指数退避重启循环（`200ms–5s`，遇瞬断可恢复不永久停摆）；`readSilenceSnapshot` 真实计算 `PeerResolved`（排除指向他人的 `ReplyTo`、过滤时间/口语停用词且要求 `>=2` 非停用共享二元词）；`shadow_mode=true` 时完整执行折叠、三级门控与 `gate_decision_log(shadow_mode=true)` 批量刷盘落库，且绝不改变既有 V2 发送行为；
  2. **五维离线回归套件（`internal/app/v4_m3_offline_*.go`，零外部依赖、全真实自然中文网名、`inmem` + 原生 `PG17` 双跑）**：① 过度热情（群聊闲聊/刷屏梗/`peer_resolved`/反讽/`duplicate_echo`/CAPA `low_utility` 高沉默拦截）；② 错失机会（显式 `@`/无 `@` 承接/私聊倾诉代价倒置/冷场 `Reconsider`）；③ 教训有效迁移（3 组独立场景配对，区分 Tier 2 注入率 `3/3` 与行为错误复发率 `3/3→0/3`，逐组断言 Tier 0/1 字节级静态前缀不变）；④ Memory Trap 过度泛化（正例/明确反例/无关场景三路独立回复判分 + 剥离 L0 负向对照 + 近 5 次 `harmful_ratio > 0.4` 自动 `withheld` 熔断与批次回滚恢复）；⑤ 脱敏与 RLS 零泄露（`Sanitized Projector` 白名单脱敏、MINJA/公开弹幕祈使句进 `quarantined`、PG17 `companion_app` + `FORCE RLS` + `WithScopedTx` 全链路 **0% 金丝雀泄露**）。
- **异构跨模型 R2/Medium 独立复核与收敛**：Antigravity `Gemini 4 Neon Medium` 初版 `3e27c808` 经异构 Codex `GPT-6.3 Astra Medium` 首审抓出 4 条 P1（F1 同步 PG 入队阻塞热路径、F2 单次可恢复错误致门控永久停摆、F3 真实快照未算 `PeerResolved`、F4 维度 3/4 行为断言伪绿）；前向修复 `c7a76b38` 关闭 F1/F2 并推进 F3/F4，复审锁定最后 2 处细节（F3 非目标 `ReplyTo` 与通用时间词停用过滤、F4 无关场景依赖真实编译 L0 约束并加失败对照）；最终前向收口 `b2d0e21c3bec18e9dde66d8a29e9e3a6da27ecec` 经 Codex `GPT-6.3 Astra Medium` 终审签发 **`APPROVE`**（0 阻塞项）→ `--no-ff` 集成 `a4ea19cf3076fcc82cf9eb3700dbbaab447f2eed`；集成后全 M3 范围 `golangci-lint v2.15.0` 预检清零 1 条 `gate_audit.go` `contextcheck`（`20910bd8e0bb496f69f5ea81d8756ce7459f43b4`，全 M3 增量 `0 issues`）。
- **M3 合并后全量原生 PG17 门禁与诚实口径边界**：`scripts/harness/verify.ps1 -WithPG -PgBackend local` 退出码 `0`（`ALL VERIFICATION GATES PASSED`）：原生 PG17 四包 **239 PASS / 0 SKIP**（`adapters/postgres 45/0`、`internal/app 144/0` 含 `TestOfflineContinuityPostgresEndToEnd=PASS`、`adapters/bilibili 5/0`、`adapters/inmem 45/0`）、Node `52/0`、全仓单测与脚本内 `-race`、构建、架构边界与迁移 `0001..0020` 单调全绿、隐私扫描 `875 / 0 命中`、全 M3 增量 `golangci-lint v2.15.0` `0 issues`。**PR #16 正式合入 `master`**：经 Owner 授权以 `--merge` 方式合入 `master @ 67d51a2df0d93983db9205b9e8bcbfa1358e97a1`（PR HEAD `801bab8635a4c3aee2395396bf4be5c3fd538dad`），PR CI Run `50857527218` 与合并后 `master` CI Run `50858057842` 均一次性 **4/4 `SUCCESS`**；保留 `stage4/phase2b-integration` 分支。**诚实边界声明**：**工程正确性已验证 / 行为正确性与长期稳定性待真实环境与 Shadow Mode 实流校准验证**；未验证 Docker 后端、`v2.0.3 LIVE` 生产切换与真实平台长期运行。隔离任务树已按四道门回收。

### V4-M3.5-1（2026-12-22，UTC+8 · 迁移 `0021` + `system`/`environment` 感知 + `SelfExperienceIngestor` 闭环）

- **核心交付**（严格对齐 [M3.5 规格书](research/2026-12-22-v4-m3-5-self-and-time-perception-spec.md)）：
  1. **纯 LF 迁移 `0021_self_perception_snapshots.sql` 与双端对称仓储（PG17 + `inmem`）**：新建独立侧表 `self_state_snapshot`（零破坏旧表与 `self_state_replay_test.go`），显式 `REVOKE ALL FROM PUBLIC, companion_app` + 仅授 `companion_app` `SELECT` + `ENABLE/FORCE ROW LEVEL SECURITY` + `WithScopedTx` GUC `NULLIF` fail-closed 隔离；在 `event_outbox` 新增 `self_status`/`self_lease_token`/`self_lease_until` 双游标与存量回填（历史 `conversation`/`done`/`dead` 标 `skipped`），PG17 与 `inmem` 对称实现 `state_hash` 零变更短路与首次并发创建 `ON CONFLICT DO NOTHING` CAS；
  2. **`system` 域四大生产者与 `environment` 域时间节律**：落地 `system.restart_recovered`（60s 心跳 + `>=300s` 停机恢复）、`system.channel_disconnected/reconnected`（M3 Debounce `30s/60s max_wait` 过滤闪断 + 单次断连周期稳定身份合并恰好 1 条经历，未恢复周期不受 7 天 TTL 清理）、`system.routing_degraded/recovered`（`sys:route:<tier>` 5m 固定窗折叠 + 脱敏剥离供应商/URL/HTTP 码/USD/堆栈）、`system.capability_changed`（递增 Revision 集合 Diff + 闭集白名单标签 + 先发后推进快照）；落地 `Asia/Shanghai` 默认时区 4 时段 + `00:00` 跨日（午夜不误占当日 23:00 `late_night` 键）与 `6h/24h/72h` 静默阶梯（不透明哈希 `evID` 零账号进 `pg_notify`、分页扫描、先发后 CAS、并发新互动重置不覆写、`Warm` 不复燃、不覆写私聊 `thread.private`）；
  3. **`SelfExperienceIngestor` 闭环、PD-20 与 Prompt Cache 边界**：消费 `event_outbox` 非 `conversation` 域事件并明确排除旧 `shadowcog` 抢写（与 `shadow_memory` 双开零冲突、`safe_seq` 正常推进），强制经 M3 `Sanitized Projector` 与 `ValidatePublicSummary` 零泄露；落地 Write Filter（例行时段/跨日/静默阶梯与短重启 0 写入 `cog_experience`，高价值跃迁通过受控 `IngestSystemObserved` 幂等落库）；对接 `self_provider.go` / `temporal.go` 仅注入 `PromptTier2Dynamic`（显式断言跨渠道 `Tier 0` 与同渠道 `Tier 0+1` 字节 100% 不变）；全链路严格 Context-Only，零绕过 `stay_silent` 主动发言。
- **异构跨模型独立复核与收敛**：Antigravity `Gemini 4 Neon High` 在独立 Worktree（`task/v4-m3-5-1`）实现初版 `e183725b` 后，经异构 **Codex `GPT-6.3 Astra Medium`** 严格只读审查三轮收敛：首审抓出 7 条高含金量 P1（双开 `shadowcog` 冲突、`Batch.Merge` `Seq` 错配、私聊 `thread.private` 被覆写、午夜误占 23:00 键、持续断连落 2 条、能力往返去重与发布失败丢事件、静默 500 条截断与并发重置），前向修复 `d72e34a6` 关闭 5 条；二审精准收口 4 条边界 P1（`pg_notify` 不透明 ID、超 7 天未恢复断连周期保留、PG 首次并发 CAS `DO NOTHING`、先发后 CAS），前向修复 `e8a84c24` 关闭 3 条；三审抓出先发后 CAS 交错消费唯一竞态 `P1-R3-01`；原 Worker 前向提交 `8746f06362f0c06d2b7ce6bffa4c3028b484caa8` 关闭后，Codex `GPT-6.3 Astra Medium` 终审签发 **`APPROVE`**。按已审 40 位 SHA `--no-ff` 集成至 `stage4/phase2b-integration @ fb805c954448260e18488033a22064fc1fdf0a10`。
- **合并后全量原生 PG17 门禁与未验证边界**：集成后 `scripts/harness/verify.ps1 -WithPG -PgBackend local -BaseRef 31fc5fc96c6968778372b8624ef9bfa7e5b54196` 退出码 `0`（`ALL VERIFICATION GATES PASSED`）：原生 PG17 四包 **248 PASS / 0 SKIP**（`adapters/postgres 51/0`、`internal/app 147/0` 含 `TestOfflineContinuityPostgresEndToEnd=PASS`、`adapters/bilibili 5/0`、`adapters/inmem 45/0`）、Node `52/0`、全仓单测与脚本内 `-race`、构建、架构边界与迁移 `0001..0021` 单调全绿、隐私扫描 `895 / 0 命中`、增量 `golangci-lint v2.15.0` **`0 issues`**。未验证边界：本任务未实现 B 站 `account` 轮询（归属 `V4-M3.5-2`），未验证 Docker 后端、远端 CI 与真实环境长期运行。隔离任务树已按四道门回收。

### V4-M3.5-2（2026-12-22 · B 站账号自感知）

- Codex GPT-6.3 Astra Medium 实施及独立只读复核。首审发现重启绕过退避、发布与快照分离导致漏报。修复后 `APPROVE` 绑定 `25d4694de0cf502683280a7f715f924e7be3bd88`，按完整 SHA 以 `--no-ff` 集成至 `02791812f9fb3f71143192109350c3f86132579e`。
- [账号观测契约](../contracts/self-account.md) 覆盖免 WBI 错峰轮询、鉴权暂停、风控单探针恢复、资料差分、粉丝窗口汇总及直播 WS 与 HTTP 兜底。快照保存脱敏待发事件，重启幂等补发。账号事件只更新被动上下文，不授权主动发言。
- 合并后原生 PG17 共 249 通过、0 跳过（postgres 51、app 147、bilibili 6、inmem 45），含离线连续性端到端。Node 52 通过、0 跳过。gofmt、vet、全仓单测、core/runtime/trace 竞态、构建、架构与迁移检查通过。隐私 904 文件零命中。验证进程的 lint 步骤按里程碑口径运行 v2.15.0 `--new-from-rev=origin/master ./...`，0 issues。全仓历史 lint 债另计。
- 离线回归覆盖跨重启恢复、投影脱敏与跨渠道 Tier 0、同渠道 Tier 0+1 字节稳定。未验证真实平台、长期运行或 Docker 后端。

### V4-M3.6（2026-12-26，UTC+8 · 陪伴感校准、主动沉默门控装配与安全闭环）

- **实施、异构审查与收敛**：Antigravity `Gemini 4 Neon High` 在独立 Worktree（`task/v4-m3-6`）完成四项陪伴感校准（直呼优先通道与同用户冷却、跨平台 `@`/回复识别与分通道 `SelfID`、同房真实水位防排队过期、CAPA 生效场景软加权与 `self_provider` 摘要封顶）及主动模式默认受控装配。经 **Codex `GPT-6.3 Astra Medium`** 两轮独立只读复审收敛 F1–F4 与 N1 并锁定 F5（承诺真实性校验与显式写入）/F6（直播仅点名与主动接话开关/水位/最终准入复核）两项 P1；前向修复提交 `ba9182ea2820c7142379606595eda4ce7f2e302e` 经独立 **Gemini 4 Neon Medium** R2 增量复审签发 **`APPROVE WITH NOTES`**（F5/F6 全部关闭，P0/P1 = 0；非阻塞备注：新增双后端回归文件 `v4_m3_6_f5_f6_regression_test.go` 579 行略超 500 行软上限，保留原 N2 生成前限流记录）→ 按已审 40 位 SHA `--no-ff` 集成至 `stage4/m4-growth @ a3b00763b128304e13e1b4631f56a0b392dce9b6`。
- **核心交付与契约同步**：更新 [contracts/brain.md](../contracts/brain.md) 与 [contracts/cognition.md](../contracts/cognition.md)；主动模式（`Enabled && !ShadowMode`）仅接管公屏会话（`ChannelLive` 与非私聊 QQ 群）并复用 `reply:<thread>:<event_id>` 防双发，`ChannelDM`/`ChannelComment`/QQ 私聊完整保留 V2；直呼链路接入可信 `ExecuteExplicit` 与本轮 `SnapshotID` + `VerifyCommitmentReply` 双层防伪；直播泛聊严格继承 `LiveDirectOnly`/`LiveRoomProactive` 开关、`max(re-enable since, silenceLiveStartAt)` 水位与最终 `dmSendGuard`。
- **合并后全量原生 PG17 门禁与未验证边界**：集成后 `scripts/harness/verify.ps1 -WithPG -PgBackend local -BaseRef 3effa96ccd732c0a4422b751bd0d307e5421ee62` 退出码 `0`（`ALL VERIFICATION GATES PASSED`）：原生 PG17 四包 **257 PASS / 0 SKIP**（`adapters/postgres 51/0`、`internal/app 155/0` 含 `TestOfflineContinuityPostgresEndToEnd=PASS`、`adapters/bilibili 6/0`、`adapters/inmem 45/0`）、Node `52/0`、全仓单测与脚本内 `-race`、构建、架构边界与迁移 `0001..0021` 单调全绿、隐私扫描 `910 / 0 命中`、增量 `golangci-lint v2.15.0` **`0 issues`**。未验证边界：未验证 Docker 后端、远端 CI、真实平台长期运行或生产部署。隔离任务树已按四道门回收。

### V4-M4-1（2026-12-27，两阶段异步巩固、虚拟时钟与租约隔离）

基线 `b1007d2079d14980e04789b5cb200dedad760259`，Astra Medium 独立审查通过 `a61ac34bdbe48948aa970ff28502a122ffbd6e53`，集成 `652a279d2bde57211d87a1b2a842f47c7a189dae`。全仓门禁在 `447c78c6bd64b15ce6a1d43ddee1f3405b3ae500` 跑一次，app 恢复用例首轮失败，单例和剩余包复测通过。原生 PG17 累计 263 通过、0 跳过，Node 52 通过，隐私 926 文件、0 命中。终审仅调整 lint，脱敏测试、PG17 Growth 6 项与增量 lint（0 问题）通过。 合并后 Git 树与终审一致，认知和成长包回归通过。未验证生产运行。

### V4-M4-2（2026-12-27，分日 ACT-R、记忆分层、人格门控与回滚、经历输入和意图投影）

基线 `773edb332cc0ed0a860a2b9cd407b3c85bc94d29`，Astra Medium 独立审查通过 `54c58b22f2f625da56e040debcdc06e48ebdfc4a`，集成 `eb2e2ba374239c09ef59ae2893a60c2be798655f`。全仓门禁在 `e1f42bf9fb0bd0e2fc54a1305b65a702ccec65c5` 通过，原生 PG17 269 通过、0 跳过，Node 52 通过，隐私 941 文件、0 命中。终审仅调整作用域 switch，TestGrowthMemory 与增量 lint（0 问题）通过。 合并后 Git 树与终审一致，认知和成长包回归通过。未验证生产运行。

### V4-M4-3（2026-12-27，四区提示、180 天仿真与漂移审计）

基线 `77d93254b356ab062d14cf9f4f9aba5f3e004947`，Astra Medium 独立复审批准 `d67738834a3e60c6cd228e3cbe847e5f7a544ec2`，集成 `bf28811a723136a823f2c7f9d6ee5872d3a99f88`。合并后文件树与终审一致，9 个受影响包定向回归通过。

- 依据 [M4 规格 §4、§6、§7](research/2026-12-26-v4-m4-growth-service-spec.md)，四区提示接入单步和工具推理。20 轮前缀稳定性、动态尾注上限（按仓内估算器计 900 tokens）、撤权与分代均有回归。六场景用合成数据推进 PG17 虚拟时钟。周度审计以 50 条提示比较基线与候选，红灯按快照版本回滚。
- 验证分段完成。全仓脚本在模拟凭证字符串处中断，改用运行时构造的合成夹具后从隐私阶段续跑。Node 52 通过，全仓 Go 单测、脚本内竞态测试和构建通过。原生 PG17 的 B 站回放因旧断言按单段文本匹配多条消息失败，改为核对实际 HTTP 消息角色、顺序与正文，保留跨用户隐私及工具证据断言。补跑后四包累计 279 通过、0 跳过（postgres 72、app 156、bilibili 6、inmem 45），另有消息边界反例单测通过。增量 lint 0 问题，隐私 959 文件、0 命中。
- 以上为离线验证。未实测供应商缓存命中率、线上人格效果、Docker、远端 CI 或生产迁移。未启动生产成长循环，未解冻 Holdout。

### V4-M4.5（2026-12-27，GrowthService 两阶段 LLM 装配）

- [装配契约](../contracts/growth_service.md)与[配置说明](config.md)覆盖 Phase 1 提取、Phase 2 分作用域巩固、预算与维护降级。`[growth].enabled` 默认关闭。使用模拟 HTTP 验证，未调用真实模型或使用生产凭据。
- Neon High 实施，Astra Medium 独立复审。三轮后仅对重复脱敏修复追加一次定向复审，批准 `4966061d9ec364403a2227546d84a1caf985f311`，集成 `62afe37fd22d7d4f006c6ae6f6d28b78c84bdc8b`。无数据库迁移。后通过 PR #19（CI Run `52103956616` 4/4 PASS）合入 `master @ 19ecdbbffbefc2d6f4337e5bc3db17b8d268f8fc`。
- 该集成提交上一次执行 `scripts/harness/verify.ps1 -WithPG -PgBackend local`（BaseRef 为 PR #18 合并提交）。Go 单测 60 包通过，脚本范围内竞态检测 24 包通过，构建、格式、vet、架构和迁移检查通过。Node 52/52，原生 PG17 四包 281 通过、0 跳过（72 + 157 + 7 + 45），隐私扫描 968 文件、0 命中。脚本内 lint 未在 PATH 找到，另用本机 golangci-lint 对比基线执行全仓增量检查，0 问题。

### V4-M4.6（2026-12-27，A1 实测问题修复：时间感/成长提示 + 公屏投递/未发送观测/承诺护栏）

- **两路并行交付与 R3 独立只读复核**（零新增 SQL 迁移，保持 `0001..0024`；本轮因 Codex 5h 额度归零，严格遵守 1% 硬底线，全链路使用 Gemini 4 Neon High 独立会话实施与审查）：
  1. **`V4-M4.6-timegrowth`**：扩展时间节律分段保留 `1..4` 兼容并新增 `afternoon(5)/下午(14:00–17:59)`、`night(6)/晚上(20:00–22:59)`，修复 `RuntimeView` 随虚拟时钟推进、UTC+8 展示、PG `outbox`/`self_snapshot`/`events` 的 `WithSimNow`/`rmf_now()` 链路、同作用域跨时段上一互动间隔（严禁私聊与跨人泄漏）及提示词“账本”工程措辞清理；精修 Growth Phase 1/2 提示词，修复 PG `ClaimPhase1Job` 时序对齐的 `SourceExperienceIDs` 并补齐 `BuildPhase1WireInput`/`ValidatePhase1EvidenceIDs`/`BuildPhase2WireInput` 严格反编造校验，同步 [cognition.md](../contracts/cognition.md)/[event.md](../contracts/event.md)/[growth_service.md](../contracts/growth_service.md)。独立只读 R3 审查一次签发 `APPROVE WITH NOTES`（0 阻塞项），绑定 `b6fce244b48e1488c39873e72545d1996df10d5d` → `--no-ff` 集成至 `dd6667a8a22d92b333c992b7f175141859e03529`。
  2. **`V4-M4.6-delivery`**：升级 `fitLiveReply`/`silence/gate` 为「句末标点→分句/柔尾→有界省略号」平滑适配 `MaxLiveRunes`（保留 `FinishReason="length"`/满额/工具截断拒发与安全/策略/审批/冷却/幂等边界）；补齐未发送结构化原因码（严格 ASCII + 64 桶上限 + `room.Manager` 512 项有界 FIFO 去重防 1s Tick 重复刷屏），同步 `/api/status`、`/api/overview`、`/metrics`、概览页及 `httptest` 与 [brain.md](../contracts/brain.md)；校准 `VerifyCommitmentReply` 承诺护栏，放行设暗号/日常玩梗同时拦截未验证的定时提醒/日程/闹钟与代他人承诺。独立只读 R3 首审抓出 2 条 P1（`TestLiveReplyRejectsPartialModelOutput` 语义对齐与 1s Tick 重复计数刷爆缓冲），原 Worker 前向修复并加固后经独立 R3 增量复审签发 `APPROVE WITH NOTES`，绑定 `c3ce94b693588293fe1103c7a2bdc1515966188d` → `--no-ff` 集成至 `b5c14c98a473a62d5e53c34f2b1f68ea21cb8920`。
- **集成后全量原生 PG17 门禁与诚实口径边界**：在 `stage4/m4-6-a1-fixes @ b5c14c98a473a62d5e53c34f2b1f68ea21cb8920` 上执行 `scripts/harness/verify.ps1 -WithPG -PgBackend local -BaseRef 19ecdbbffbefc2d6f4337e5bc3db17b8d268f8fc` 退出码 `0`（`ALL VERIFICATION GATES PASSED`）：`gofmt`、`go vet`、架构边界与迁移 `0001..0024` 单调、隐私扫描 `979 文件 / 0 命中`、Node `52/52`、全仓 Go 单测 60 包、脚本内竞态检测 24 包与 `go build ./...` 全绿；原生 PG17 四包 **285 PASS / 0 SKIP**（`adapters/postgres 72/0`、`internal/app 161/0` 含 `TestOfflineContinuityPostgresEndToEnd=PASS`、`adapters/bilibili 7/0`、`adapters/inmem 45/0`）；脚本内 lint 为 `SKIP-TOOL`，另用本机 `golangci-lint v2.15.0` 对比 `19ecdbbffbefc2d6f4337e5bc3db17b8d268f8fc` 执行全仓增量检查，**`0 issues`**。两座隔离任务 Worktree 均已按四道门回收。未验证边界：离线/合成与 Mock HTTP 验收，未实跑真实上游 LLM 线上轨迹（待后续 A1 复测验证）、Docker PG17 后端、远端 CI 或生产部署。

- **2026-12-28 · PR #20 最终审查**：主动直播截断误发、未发送观测嵌入私聊账号两项 P1 已先红后绿。修复 `78aea678b9cf890086dc41076d5212f496e09827` 通过 R3 增量复审（APPROVE WITH NOTES），集成于 `724fc3a748ca89450702f24959de4dbb20855b32`，与已审提交文件树一致。受影响的 silence、worker、obs、web 四包竞态测试及增量 lint 通过。最终 CI 见 PR #20。

### V4-M4.7 · A1 成长预算与门控修复（2026-12-28）
- 从 `fd01e06b4e33d7737aee5c6d58e41faa6b8a5ada` 切出 `stage4/m4-7-growth-budget-and-gate-polish`。Growth 默认输出 2048/4096，硬上限 8000，支持的 DeepSeek 结构化请求默认关闭 thinking。私聊默认 1024，拒收截断和超长草稿。确定性证据不足按提案跳过，全局 L1/L2 有界补证，同域 L3 复用及同批别名合并。无迁移，未启动 M5。
- Gemini Neon High 实施，Codex Astra Medium 接续修复及独立 R3 审查。首轮 `0f7f66e23ef506415ec4771ea952cb87b732a106` 拦截三项 P1，二轮 `162822428b0d3a2d4f693fbace48774569f7a523` APPROVE。首轮全仓验证发现退出竞态及测试夹具缺少证据，第三轮 `99425c96d64e2bc7aa049b1447b29e7e388cf005` APPROVE，之后仅补测试来源引用 `99e4ac32e596a604d297fa90cb3d1c2e998c6bd9`（GP 自查）。
- 集成 `c8a7f411f42d7e810b7fe19c092c4bc3e266838b` 执行 `scripts/harness/verify.ps1 -WithPG -PgBackend local` 通过。格式、vet、架构、全仓单测、核心 race、构建、Node 52/52、原生 PG17 290/290（77+161+7+45，零跳过）、隐私 984 文件零命中。脚本内 lint 未在 PATH，另跑基线增量 lint 0 issues。未实跑新版本真实模型或部署。后经 PR #21（CI Run `52146435087` 与合并后 `master` CI Run `52146989261` 均 4/4 PASS）合入 `master @ 533d68a406701a781f6c7eaacc8459f7bc4fa24f`。

### V4-M4.8 · A1 成长 Schema 归一化与同批 L3 去重（2026-12-28）
- 从 `533d68a406701a781f6c7eaacc8459f7bc4fa24f` 切出 `stage4/m4-8-growth-schema-normalize`。Phase 1/2 提示词明示仅 `L2_PREF` 允许非零 `curiosity_valence`（余 `0`）、仅 `L3_RELATION` 允许填写 `target_person_id`（余 `""`），以及同窗同约定/暗号/秘密合产 1 条 `L3_RELATION`。在 `ParsePhase1ExtractionJSON`、`ParsePhase2ConsolidationJSON` 与 `buildValidatedEntries` 接入 `NormalizeGrowthCandidate` 做防御性清洗（保留 `L0_CORE`/`NaN`/`Inf`/`L2_PREF` 越界与 `private_dm` 越权全部红线及底层纵深校验），并在 `applyPersonaGrowth` 逐条通过 `DecidePersona` 后按同主体 + 证据高度重叠 + 同暗号/秘密主题或高相似文案归并（兼容双新建、正反序更新历史行+新建并保护不同主题零误合并）。同步更新 [growth_service.md](../contracts/growth_service.md)，无新增 SQL 迁移，未启动 M5。
- 实施与独立 R3 只读审查（因 Codex 5h 窗口为 `0%`，严格遵守 `>= 1%` 底线并获 Owner 批准采用独立 Gemini 4 Neon High 会话复审，未触碰 Antigravity Claude/GPT 池）：首轮 `68e8bccebba88bacbc6d0349b39505dac1b4edc5` 拦截 1 项 P1（反序相似新建在前 + 显式更新在后抢占 `seen[k]`），前向修复 `43fde7d442647e7d3d5aed56a0483cc90205b2a9`（补预扫描 `explicitKeys`/`explicitTargetIDs`、精修暗号引号与方向判定及反序 PG17 回归）经第 2 轮定向只读复审签发 `APPROVE WITH NOTES`（0 阻塞项），按完整 SHA `--no-ff` 集成至 `152616ab14ff54c34a0eb510101c44c5f05f6896`（与已审 SHA 文件树逐字节一致）。
- 集成 `152616ab14ff54c34a0eb510101c44c5f05f6896` 执行 `scripts/harness/verify.ps1 -WithPG -PgBackend local -BaseRef 533d68a406701a781f6c7eaacc8459f7bc4fa24f` 全绿：格式、vet、架构边界与迁移 `0001..0024`、隐私门禁 `987 文件 / 0 命中`、Node `52/52`、全仓 Go 单测、核心/运行时/追踪 `-race`、构建、原生 PG17 四包 **292 PASS / 0 SKIP**（`79+161+7+45`，含 `TestOfflineContinuityPostgresEndToEnd=PASS`）；脚本内 lint 为 `SKIP-TOOL`，另用本机 `golangci-lint` 跑基线增量检查 **`0 issues`**。未在新基线实跑真实模型 A1 复测、Docker 后端或生产部署。

### V4-M4.9 · A1 全局关系隔离与私聊回复保真（2026-12-28）

- 基线 `99f4a562f92fe87e7f5f1bb1ff2e3af85c19db7f`（PR #22）。Phase 1/2 提示词明确仅私聊允许个人关系。Phase 2 在解析和直连巩固器路径跳过全局 L3，按 `global_self_l3_forbidden` 脱敏计数，保留合法的三天 L2 偏好。未修改 SQL 迁移或历史数据。
- 私聊主回复不再交给只读上下文前 2500 字的反思模型重写。直答、降级和工具路径标明一对一私聊并带入当前消息，保留承诺核验与发送门禁。清洗只去掉包裹整句的一层配对引号。模拟模型复现修复前三轮均被旧话题替换，修复后同一会话连续换题保留原文，PG 以独立会话核对确认动作。
- Codex Astra Medium 独立 R3 只读复审通过。成长 `94c499bef059c7d79ed4733dd1afaf3a4e9ad3a7`、私聊 `ae2557b729e9c28953805b942b322259c832bbd5`、应用测试 `2cb20a53b3f6cacc6705dc37e07711b08128522a` 按完整 SHA 集成至 `05a345aefe80a25534e4b231a9371b125e6ef102`。PG 回归发现旧测试仍要求全局写入两条 L3，改为验证两条跳过，并独立预置历史关系验证活跃唯一索引。增量复审通过 `a2e76b0ced018bbac9a64d60b1cfb073a4ae39b7`，集成至 `fffbac204047600371fd78058cfe65f915d00ff2`。
- 在无本地人格目录的独立工作树执行 `scripts/harness/verify.ps1 -WithPG -PgBackend local`，格式、vet、架构与迁移检查、Go 全仓单测、核心/运行时/追踪 race、构建、Node 52 项均通过。隐私扫描 991 项零命中，独立增量 lint 零问题。原生 PG17 四包 294 PASS / 0 SKIP（80 + 162 + 7 + 45）。未执行真实模型 A1 复测、A2、生产部署或 M5。

### Batch R1 · Agent Turn Runtime、32K 三区上下文压缩与 P0 止血（2026-12-28）

- **基线与分支**：基于 `master @ dcb7ae9e92cb438d1e46f9e8fbb042d4bf8c1559`（PR #24）切出 `fix/a2-runtime-core-and-context`；新增纯 LF 迁移 `0025_runtime_compaction_and_spill.sql`（`tool_artifacts` 与 `session_compactions` 均启用 `REVOKE ALL FROM PUBLIC, companion_app`、`GRANT SELECT TO companion_app`、`ENABLE/FORCE ROW LEVEL SECURITY` 及 fail-closed GUC 策略，零修改 `0001..0024`）。
- **核心交付**：
  1. **P0 止血**：QQ 公开群未 `@`/未回复/未命中别名普通问句在 `attention` 与 `silence_gate` 双路径 0 误触发并统一归属边界（同步 [contracts/brain.md](../contracts/brain.md)）；彻底移除 `VerifyCommitmentReply` `strings.ReplaceAll("还没确认保存")` 正文篡改（改由 `AuditCommitmentReply` 结构化审计）；拆除 QQ 群无条件低温度 `reflectReply` 覆写与 `recentProvider` 120 字历史截断；
  2. **独立 Agent Turn Runtime 与 ToolRuntime 加固**：将 `worker.Pool.process` 三段解耦为 `ingress.go` / `turn_runtime.go` / `egress.go`；`FastMaxSteps=2` / `StrongMaxSteps=4` 消除单步工具调用误降级；同 Step 只读工具 `errgroup` 并发按序回填；9 个 V2 工具补齐 `additionalProperties: false` JSON Schema 与参数自纠；`openai.go` 实现 429/5xx/`Retry-After` 请求级重试、`X-RMF-Cache-Breakpoints` 头透传、DeepSeek `reasoning_content` 同 Turn 回传与跨 Turn 剥离、Fast Path 默认关 Thinking 及 `usage.prompt_tokens` 增量校准；落地 5 次失败熔断 30s 熔断器（不改 `tools[]`、0ms Fail-Fast）、2 次相似参数失败自旋守卫、Spill Store + 只读 `artifact_read` 与 `assistant_attempt` 审计隔离；
  3. **32K 三区上下文与异步锯齿压缩**：拆除 `2400/48/900` 硬封顶与 Zone 1 重复 `SectionToolSchemas`（单工具夹具对照 `1120B/199tok → 1030B/180tok` 且跨轮字节稳定），落地 `MaxPromptTokens=32768` 三区弹性预算、后台非阻塞异步锯齿压缩（突破 `Scene.Recent` 100 条上限）、尾部 12–16 轮原文与 `tool_call/tool_result` 闭合配对保护、`<retained_user_message original_time="..." seq="...">` 确定性标签、独立 `<side_constraints>` 槽位及 3 次 `<20%` 释放触发 Thrash Guard（同步 [contracts/growth_prompt.md](../contracts/growth_prompt.md)）。
- **异构独立 R3 审查与本地全量门禁**：Wave 1（R1-1 `97e74903` + R1-2 `0215da09`）与 Wave 2（`76b74813edd59a8a1a927827a65bc3de4ae1550d`）由 Codex `GPT-6.3 Astra` 实施，经独立只读 **Antigravity Gemini 4 Neon High**（`plan` 模式）按 R3 复审一次签发 **`APPROVE WITH NOTES`**（绑定代码 SHA `76b74813edd59a8a1a927827a65bc3de4ae1550d`，P0/P1 = 0；5 条非阻塞备注 NB-1..NB-5 登记入 Batch R2 清理清单）。本地执行 `scripts/harness/verify.ps1 -WithPG -PgBackend local -BaseRef dcb7ae9e92cb438d1e46f9e8fbb042d4bf8c1559` 退出码 `0`（`ALL VERIFICATION GATES PASSED`）：`gofmt`/`go vet`/架构边界/迁移 `0001..0025`/全仓单测/核心 `-race`/构建全绿、Node `52/52`、隐私扫描 `1035 / 0 命中`、原生 PG17 四包 **318 PASS / 0 SKIP**（`adapters/postgres 85/0`、`internal/app 177/0` 含离线连续性、`adapters/bilibili 7/0`、`adapters/inmem 49/0`），独立增量 `golangci-lint v2.15.0` **`0 issues`**。
- **未验证边界**：未验证真实 DeepSeek/OpenAI 线上 API 实网缓存命中率与 `reasoning_content` 响应、Docker PG17 后端及生产部署；未触碰 `stage4/m5-world-autonomy`、`task/m52-runtime`、Holdout 或 `v2.0.3 LIVE`。

### Batch R2 · Skills/ToolGateway 激活、双速记忆与 1024 维混搜、方案 C RLS 与 QQ 原生视觉（2026-12-29）

- **基线与分支**：基于 `master @ d021888ce723870078d11d3f71189270cb8be6a4`（PR #25）切出 `fix/a2-skills-memory-and-scheme-c`；新增纯 LF 迁移 `0026_scheme_c_rls_and_hybrid_memory.sql`（`halfvec(1024)` HNSW、Go 2-gram `tsvector('simple')` GIN、软双时态与 `core_memory_index`、可信 QQ 小群白名单 `trusted_owner_rooms` 及方案 C 全表 `FORCE RLS`，零修改 `0001..0025`）。
- **核心交付**：
  1. **R1 留存 NB-1..NB-5 全清零**：`compactor.go` 后台 `session_compaction` 完整写入 `llm_usage_ledger` 与 `obs.Metrics`；`prod.go` Fast/Strong 拆分独立 `TokenCalibrator` 且 `self_perception.go` `routingObservedReasoner` 转发 `HasPromptUsageCallback()`；`compactor.fold` 与 `micro_extract.go` 剥离 ` ```json ` 与 `<think>`；`toolruntime.go` `defer breaker.finish`；`routing.go` 注释同步 `4/2`；
  2. **Skills、统一 `ToolGateway` 与 `CapabilityRegistry`**：激活 `internal/skills`（Zone 1 稳定注入 `<= 2%` Tier 1 目录 + `skill_read`/`skill_read_file`，默认禁脚本）；`RiskWriteLocal`（`memory_upsert` / `commitment_upsert`）经 `operator.ToolGateway.ExecuteLocal` 强制白名单与 `AuditStore` 审计落盘并返回 `status=committed` 与真实 `receipt_id`；`CapabilityRegistry` 启动期物理裁剪无 Key 的 `web_search`（0 Schema 注入、轮中不改 `tools[]`）；
  3. **双速实时记忆、1024 维中文混搜与门控 CQR**：停用 V2 `ExtractEpisodes` 冗余路径，落地 30–60s 防抖异步微提取、`core_memory_index` 轻量索引、零外部 C 扩展 Windows 原生 PG17 `halfvec(1024)`（事务内 `SET LOCAL hnsw.iterative_scan='relaxed_order'` 与 `ef_search=150`）+ Go 2-gram GIN + `pg_trgm` 加权 RRF（`0.65:0.35`, `k=60`）与门控 CQR（直白问句 0 额外 LLM 调用）；
  4. **方案 C 五层隐私隔离**：同用户 `public`/`room` → `private DM` 单向可见、主人通用约定跨渠道共享、可信 QQ 小群白名单，公开大群/直播间/可信小群在 `companion_app` 无 `WHERE` 裸 SQL 下物理返回 0 行 `user_private`；`core_memory_index` 绑定来源事件与账号归属，在 `Unbind`/`SplitMerged`/`Bind`/私聊撤权与 `ApplyTombstone` 同步失效/物理擦除；
  5. **QQ 原生视觉解耦与防助手漂移四件套**：解耦 B 站 `watch.vision_enabled`（`onebot.go` → `message_images.go` → `turn_runtime.go` → `openai.go` 多模态输入 + 启动期冻结 Zone 1 `QQNativeVision` 规则 + 纯文本降级）；落地随机边界标签 `rmf_data_`、非指令数据包裹、Zone 3 `A-anchor` 与出口去 AI 味守卫（同步 [contracts/cognition.md](../contracts/cognition.md)、[contracts/person.md](../contracts/person.md) 与 [docs/config.md](config.md)）。
- **异构独立 R3 审查与本地全量门禁**：Wave 1（R2-1 `70c9ce08` + R2-2 `3cfb9a38`）与 Wave 2（`5ccfb0fd` → 前向修复 `7b8ac83b59aa0896fedd886a756608b1a80b1ac0`）由 Codex `GPT-6.3 Astra` 实施，经独立只读 **Antigravity Gemini 4 Neon High**（`plan` 模式）两轮复审收敛（首轮拦下 F-01 P0 `core_memory_index` 擦除/拆户隔离、F-02 P1 `ToolGateway` 本地写审计、F-03 P1 Zone 1 QQ 视觉文案；前向修复后二轮签发 **`APPROVE WITH NOTES`**，绑定代码 SHA `7b8ac83b59aa0896fedd886a756608b1a80b1ac0`，0 P0 / 0 P1；保留 2 条非阻塞备注转记 Batch R3）。本地执行 `scripts/harness/verify.ps1 -WithPG -PgBackend local -BaseRef d021888ce723870078d11d3f71189270cb8be6a4` 退出码 `0`（`ALL VERIFICATION GATES PASSED`）：`gofmt`/`go vet`/架构边界/迁移 `0001..0026`/全仓 61 包单测/核心 25 包 `-race`/构建全绿、Node `52/52`、隐私扫描 `1,069 / 0 命中`、原生 PG17 四包 **328 PASS / 0 FAIL / 0 SKIP**（`adapters/postgres 89/0`、`internal/app 182/0` 含离线连续性、`adapters/bilibili 7/0`、`adapters/inmem 50/0`），独立增量 `golangci-lint v2.15.0` **`0 issues`**。
- **未验证边界**：未验证真实 `1024` 维 Embedding 供应商 API 与真实主模型 QQ 多模态真机对话（待 A2 Session 3 真机大考）、Docker PG17 后端及生产部署；未触碰 `stage4/m5-world-autonomy`、`task/m52-runtime`、Holdout 或 `v2.0.3 LIVE`。

## 二、已验证 vs 未验证边界（严格区分口径，禁止跨版本外推）

### 2.1 历史治理与里程碑审查台账

| 阶段 / 批次 | 代表已审 SHA | 审查结论 |
|---|---|---|
| Stage 1–2 (`rehab/harness-v1`) | `R1-1` (`82abd726`)、`R1-3` (`0523fed3`)、`R1-2` (`3aecdf99`)、`R2-1` (`10f4a1ab`)、`R2-3` (`182b05ce`)、`R2-2` (`0cc593e1`)、`R2-4` (`00d55578`) | 独立 Codex Reviewer `APPROVE`（PR #7 合入 `master`） |
| Stage 2.5 (`SR-01`) | `8c7921b6` | Gemini 4 Neon Round 4 `APPROVE`（PR #8 合入 `master` / Tag `v2.0.3`） |
| Stage 3 (`R3-1`) | `f3664785` | Codex `R2/Medium` `APPROVE`（合入 `master@86fc9f08`） |
| Stage 4 Phase 1 留骨层 | `EF-09` (`3ffc5ff7`)、`EF-02` (`bd3d4df2`)、`EF-10` (`d4f1c9b4`)、`EF-01+06` (`c1abcc2d`)、`EF-08+16` (`76c37819`) | 全部独立审查 `APPROVE`（PR #10 合入 `master`，CI Run `48536071757` 4/4 PASS） |
| Stage 4 Phase 2A 影子地基 | `P2A-1` (`80852caa`)、`P2A-2` (`b7873946`)、`P2A-3` (`d0518ac8`) | 全部独立审查 `APPROVE`（PR #13 合入 `master`，本地原生 PG17 165/0 PASS） |

### 2.2 本地 PASS 实证基线（最近一次全量门禁：`a08158ae`，2026-12-14）

| 能力 / 维度 | 口径 | 实测环境与数据 |
|---|---|---|
| 格式、静态检查、V2 架构边界与嵌入 SQL 迁移 | **本地 PASS**（`a08158ae`） | `gofmt` 0 违规、`go vet ./...` PASS、架构白名单 0 违规、迁移 `0001..0012` 单调无重号（注：`67d05175` 新增 `0013..0014` 属 Phase 2B 影子实验迁移） |
| UTF-8 索引卫生与隐私凭据门禁 | **本地 PASS**（`a08158ae`） | 719 份跟踪文件扫描 0 敏感命中 |
| 直播协议 Node 子进程离线测试 | **本地 PASS**（`a08158ae`） | `node --test tools/bili-whale/{protocol,sender,gift}.test.mjs`：**52 PASS / 0 FAIL / 0 SKIP** |
| 隔离原生 PG17 + `pgvector` 全包集成 | **本地 PASS**（`a08158ae`，0 FAIL / 0 SKIP） | `scripts/harness/verify.ps1 -WithPG -PgBackend local`：**165 PASS / 0 SKIP**（`adapters/postgres 24/0`、`internal/app 119/0`、`adapters/bilibili 5/0`、`adapters/inmem 17/0`） |

### 2.3 `SKIP-TOOL`、测试夹具 `SKIP`、未验证边界与历史隐私残余（严禁混作 PASS）

- **`SKIP-TOOL` 与远端棘轮门禁**：宿主机 PATH 未安装 `golangci-lint` 时 `verify.ps1` 如实标注 `SKIP-TOOL`；远端 CI 固定 `golangci-lint v2.15.0`，EF-18 历史 lint 债采用棘轮增量门禁守住新增 0，待重构自然消化后恢复全仓 0-issue 门禁。
- **测试夹具 `SKIP`**：`internal/knowledge` 与 `internal/personaeval` 中依赖本机 `.gitignore` 私有资产（`personas/dafeiyu*`、`plans/reports/*`）的用例在干净 Worktree 中显式 `t.Skip`，不计为功能通过。
- **仍未验证的明确边界**：
  - 本机 **Docker PG17 测试后端**（本地优先原生 PG17，`-PgBackend docker` 未验证）；
  - `v2.0.3` 一键启动脚本完整冷启动、生产副本迁移演练与长期无人值守运行（PR #8 远端 CI Run ID 仍待补录；生产变更当前按 `PD-22` 暂缓）；
  - Global Planner **复杂在途 Worker/Reviewer 任务接管闭环**（仅验证过无在途 Worker 基础换代）；
  - DSH 自主创建子 Agent 闭环、项目 Skills 自动发现、完整 Harness 沙箱与复杂 Go/PG 并发开发能力；
  - B 站真实新私信长窗无人值守接续、QQ OneBot 真实协议端连接与 B 站↔QQ 跨通道身份绑定（排入 V4.0 M2）；
  - 真实多模型分级路由长窗成本账单与快照容量增长（排入 V4.0 M1）；
  - M0、M1、M2（`V4-M2-1` 双时态/承诺、`V4-M2-2` QQ-Lite/挑战码绑定/拆户联动、`V4-M2-3` 离线回归套件/`FORCE RLS`/NB-1 收口）已全部通过 PR #15 正式交付合入 `master @ 52f82a7bb8ec19dd85fa054a56d97caad3ca64c7`（PR CI Run `50792686165` 与 `master` 合并后 CI Run `50793752511` 均 4/4 `SUCCESS`，注：合并后首跑遇既有 `TestAppRunRecoversOpenOpportunityWithoutDuplicateSend` 瞬时抖动，`--failed` 重跑全绿）；真实 OneBot 线上联调、Docker PG17 后端及 M3–M4 三速成长闭环尚未验收。
- **历史隐私残余（未改写 Git 历史）**：现役跟踪文件已完成脱敏；历史 Git 对象中曾留存的 `shots/弹幕归档-2026-11-05.md` 与 `plans/failure-cases.md` 按安全红线不擅自重写历史。

---

## 三、非常规/主程序不可达 Go 包定位台账

| 包路径 | 当前定位 | 后续归属 |
|---|---|---|
| `internal/personaeval` | 保留 · 核心离线人格/反谄媚/回归评测引擎 | **V4.0 M0 核心门禁**（`V4-M0-2` 扩展反谄媚与跨通道用例） |
| `internal/core/account` | 保留 · V2 纯领域本地账号状态机 | 待运营控制面恢复时接入 `app/web` |
| `internal/watchdog` | 保留 · 跨平台进程心跳看门狗 | 无人值守恢复候选 |
| `internal/logview` | 保留 · 只读有界 zap JSON 日志查看 + SSE tail | 运维面板实时日志候选 |
| `internal/trace` | 暂留 · 零依赖分阶段追踪 | 保持绿灯，后续决定接入 `obs` 或归档 |
| `internal/gift` | 暂留待定 · 送礼安全封装与额度账本 | 待主人决定是否启用送礼后成对保留或移除（注：Windows 下偶发 `os.Rename` 竞争） |
| `internal/skills` | 暂留待定 · 本地 `SKILL.md` 解析执行器 | 与仓内 `skills/` 联动评估去留 |

---

## 四、已裁决关键方向（汇总锚点）

1. **混合 Git 工作流与模型无关审查收敛**：Local-first / PR-optional / Milestone-based Delivery，按 `R0–R3` 风险分级与结构化 Findings 收敛；日常变更推送开发集成分支，里程碑交付再开 PR。
2. **个人算力预留与硬性余量**：Codex 与 Gemini 独立核算，默认预留 15% 周额度 / 10% 最低红线，**并为 Codex 5h 与 1wk 窗口保留 `≥ 1%` 硬性余量**，同时在途执行 Worker ≤ 2。
3. **生产/开发环境隔离（`PD-22`）**：Production 与 Dev/Test 严格隔离，模拟数据不回流生产；当前暂缓生产部署与迁移。
4. **本地数据库验证策略**：本地优先使用原生 PG17 + `pgvector` 独立临时集群，坚持单机轻运维（不引入 Neo4j / Redis）。
5. **模型调度策略与 `GPT-6.3 Astra` 主力升级（`PD-14`）**：维持经济/轻量/主力/深度/调剂/受控升级六档分层，R3 审查严禁机械降档至 Medium。
6. **最小充分修复与独立工程判断（`PD-16`）** & **可错性原则（`PD-17`）**：反沉没成本偏见，无阻塞缺陷即可放行。
7. **Roadmap V4.0 Rebaseline（`PD-18`～`PD-23`，2026-12-19 生效）**：正式结束 Stage 4、冻结 `l2-v3` 与 Holdout，确立「人格立根（M0）→ PG17 主动检索与分级路由（M1）→ 双时态状态/承诺与 QQ-Lite（M2）→ 可逆行为经验与社交分寸（M3）→ 受控长期成长（M4）→ 远期受控自主探索（M5）」新主线。
