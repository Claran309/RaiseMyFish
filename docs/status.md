# RaiseMyFish · 项目实时状态页（Status）

> **状态**：`Active Ledger` · 最后更新：2026-12-14
> **当前主干与运行版本**：`master @ 427265b8f6973fd3ba9dffc017142f00949ea03f`（Stage 4 Phase 2A 里程碑 PR #13 已正式合入 `master`，PR CI Run `49274803050` 与 master 合并后 CI Run `49276812054` 均 4/4 `SUCCESS`；生产运行独立部署的 **`v2.0.3 LIVE`**；PR #8 远端 CI Run ID 待补录）
> **当前工程阶段**：Stage 0–3、Stage 4 Phase 1、Stage 4 Phase 2A（PR #13）已合入 `master`；**`P2B-1`（`20f14bed`）与 `P2B-2` 阶段 A（`3201e5b6`）已完成独立审查与本地集成并获验收**；`P2B-2` 阶段 B 已完成真实 DeepSeek Flash 协议 Probe 与 Dev Round 1（累计消耗约 ¥0.0203，Holdout 未使用），主人裁决选择 **路线 A（`H1–H5` 修订 L2 协议、Prompt 与评测集后再测）**，当前保持 **严格硬阻塞**，待 Codex 5h 窗口恢复后准备最小修订契约（唯一有效控制者：`Global Planner 2` / `3115d430-5e9c-4db6-b4ad-b9cf87bf6d6b`）。

---

## 一、当前阶段与停止边界

- **当前状态**：Stage 1 + Stage 2 主体任务（`R1-1`～`R1-4`、`R2-1`～`R2-3`）与收口增量 `R2-4` / `R2-5` 已通过 PR #7 合入 `master@5c7d2f0d`（远端四项 CI 全绿）；`EF-04`、`EF-05` 已在 `R2-1` 关闭。
- **Stage 2.5（`SR-01`）**：Gemini 4 Neon Round 4 签发 `APPROVE`（`8c7921b6`），本地集成（`75125dcd`）全量原生 PG17 Harness 与 16/16 打包冒烟均退出 0，已通过 PR #8 合入 `master@b89c4cf6` 并打标 `v2.0.3`。主人已确认独立稳定版 `v2.0.3 LIVE` 正在工作（2026-12-08 凌晨观察到 1 例回复截断，已登记至 [plans/bug-tracker.md](../plans/bug-tracker.md) `BUG-001` 暂不启动修复）；PR #8 远端 CI Run ID 待补录。审查与实跑记录见 [SR-01 Task Ledger](../plans/stage-2.5-stable-release.md#二task-ledger)。
- **Stage 3（`R3-1` Global Planner 初始化与协作规划收敛）**：控制面与 L0 修订（含 [AGENTS.md](../AGENTS.md) 技术栈演进原则与四档模型治理、产品知识层 [vision-and-principles.md](product/vision-and-principles.md) / [decisions-and-open-questions.md](product/decisions-and-open-questions.md)、双模式 [Global Planner 宪章与交接手册](../plans/global-planner-handoff.md)、[Roadmap V3.1](../plans/roadmap.md) 与 [日常 Bug 清单](../plans/bug-tracker.md)）已获 Codex `R2/Medium` 独立审查 `APPROVE`（绑定 SHA `f36647852b038ab9cff9f71582e4937297ea2931`），并于本地 `--no-ff` 集成至 `stage3/integration`（SHA `e903e435e65db20d6ed04bda933b7945f161c1d9`）；随后完成 **Gen-1（`9b6aa02f-3601-4844-808d-6322d5ccd975`）→ Gen-2（`3115d430-5e9c-4db6-b4ad-b9cf87bf6d6b`）无在途 Worker 主动换代基础验收 PASS**（复杂在途 Worker/Reviewer 接管闭环尚待实际开发期验证）。
- **后续演进顺序与严格边界**：
  1. **Stage 4 Phase 1 执行中（2026-12-09 主人正式授权）**：初期严格控制在 **1 研究 + 1 工程** 有限并行：
     - **`ARC-01`（2026-12-10 正式批准收口 · S4 ADR 已定稿，今晚停止并保持硬阻塞）**：主人正式批准 Memory-first 架构总体方向、`PersonEntity` 前置设计与 PostgreSQL 17 单库主存储选型；S4 ADR 已按 7 项边界约束（不将 `B1−M1` 全差归因 L2/L3、不可变经历与隐私删除传播、双层真实性与来源/撤回/冲突契约、`PersonEntity` 绑定/解绑/误合并修正与权限继承、NULL+全零向量 `NaN` 防线与影子双写五约束、Phase 2 供给效率与 Token 成本验收、跨模型与隐私样本口径纠偏）定稿落盘至 `stage4/arc-01-memory-first`（`docs/research/arc-01-s4-adr-and-closure.md`）；后续原则认可 `EF-10 → EF-01+06 → EF-08+16 → Phase 2` 顺序（**各批仍须单独授权**），全部实验档案、`GOV-01` 记录与成本账单完整留存，全部执行 Agent 归档静止，今晚不再启动新任务；
     - **Stage 4 Phase 1 留骨层全部收官（`EF-09`、`EF-02`、`EF-10`、`EF-01+06`、`EF-08+16` 均已完成本地集成并归档）**：已全部 `--no-ff` 集成至 `stage4/integration @ 19c40776`（迁移 `0001..0011` 单调无重号；`EF-08+16` Reviewed SHA `76c37819`，Codex Sol High 独立审查 `APPROVE`；合并后全仓单测/竞态/Node 52/串行原生 PG17 `23/110/5` 全绿）；**Stage 4 Phase 1 整体收口完成，严格硬阻塞等待主人审批里程碑 PR 或 Phase 2 方向（不自动推送、不合并主干、不启动 Phase 2）**。
  2. **Stage 4 Phase 2A 里程碑 PR #13 已正式合入 `master @ 427265b8f6973fd3ba9dffc017142f00949ea03f`（2026-12-14）**：
     - **PR #13**（HEAD `c973fb01ba243df4d19085be39d0c64132510850`）：PR CI Run `49274803050` 与 master 合并后 CI Run `49276812054` 均 **4/4 `SUCCESS`**（含 `golangci-lint v2.15.0` 零增量棘轮、5 库 `pgvector/pgvector:pg17` 隔离全包集成、Node 52/52、Go `-race`）；独立上下文最终整合审查 `PR #13 Final Reviewer`（`Gemini 4 Neon High`）签发 **`APPROVE`**；
     - **`P2A-1`（R2）** `80852caa` / **`P2A-2`（R3）** `b7873946` / **`P2A-3`（R3）** `d0518ac8` 均已完整合入并归档；
     - **诚实保留未验证边界**：影子删除仅覆盖新认知影子仓储（现役 `event_log` 保留原文）；本机 Windows `verify.ps1 -PgBackend docker` 未实跑（Docker Desktop 未启动）；生产库副本 `0001..0011 → 0012` 离线迁移演练、长窗真实流量观测及 L2/L3 巩固机制留待后续阶段；现役生产配置未修改、`[shadow_memory].enabled` 默认 `false`。
  3. **Stage 4 Phase 2B · Batch 1（`P2B-1`）验收收口（2026-12-14）**：
     - 本地集成分支 `stage4/phase2b-integration @ 20f14bed7ddf48c79b8a63f45da0a70a6dfd4288`（基于 `origin/master @ 427265b8` `--no-ff` 合并已审 40 位 SHA `f407fbbcfaad499d1c3f01db459378a999d664d3`），交付纯增量迁移 `0013`（5 表）、双后端原子认知变更集、传递性隐私依赖传播闭包、逐次预占预算状态机、三队列互斥隔离、Mock 巩固闭环与默认关闭只读观测；
     - 独立异构 R3 审查（`Gemini 4 Neon High`）经 2 轮收口（关闭唯一 P1 F1 Stage 3 前缀上界重读活锁）签发 `APPROVE`；合并后原生 PG17 五库全量门禁 **169 PASS / 0 SKIP**（含 5 项非阻塞改进候选留待 `P2B-2` 评估；稳定性探针 4 轮全新空库 `internal/app` 4/4 PASS，但因 `verify.ps1` 曾截断偶发 `120/121` 日志，暂不认定波动彻底消除，拟在 `verify.ps1` 补失败行输出）；
     - 全部执行 Agent 与 Worktree `rmf-p2b1-consolidation-core` 已归档回收；
  4. **Stage 4 Phase 2B · Batch 2（`P2B-2`）阶段 A 验收与阶段 B Dev Round 1 裁决（2026-12-15）**：
     - **阶段 A 验收收口**：本地集成分支 `stage4/phase2b-integration @ 3201e5b63bfbd82d4d99d3cc9b44261be4490aaf`（`--no-ff` 合并已审 40 位 SHA `da99993f3aa3bd9e9fb061797e8634ee5cbb7881`，43 文件，+2503/-73），经 `Gemini 4 Neon High` R3 独立审查 2 轮收口签发 `APPROVE`，合并后原生 PG17 五库集成 **171 PASS / 0 SKIP**、Node 52/52、迁移 `0001..0014` 单调、隐私 0 命中；Worktree 与执行 Agent 已归档回收；
     - **阶段 B 真实 API Probe + Dev Round 1 实测**：在 `deepseek-flash`（`thinking: disabled`）下完成单次 Probe 与 5 轨迹 / 10 配对样本 Dev Round 1（41 次真实调用、8,306 tokens、持久化 PG17 `dev` 账本累计 **¥0.0203 / ¥5.00**，不重置；`holdout` 0 次调用 / ¥0.00，保持未使用）。结果：协议 100% 兼容、隐私/未来泄漏 0/10，但暴露 `parseChanges` 仅支持新建且不支持 `supersede`/`expire` 与历史证据引用（1/10 失败）、短消息扩写退化（`G1` 回答 Token +8.0%）及短轨迹天花板效应（`G0` 已 20/20 满分）；
     - **路线 A 裁决（`H1–H5`）与硬阻塞**：主人裁决暂不进入 `P2B-3`、不运行 Holdout，待 Codex 5h 窗口恢复后起草聚焦 `H1–H4`（真实认知操作协议、反思质量防扩写、S/M/L 多预算评测集重写与公平 `G0` 召回、Holdout 独立构造冻结）的最小修订契约；保留原 Dev ¥5 / Holdout ¥5 累计预算不追加、保留失败证据，当前严格硬阻塞。
  3. **现役模型池与 `GPT-6.3 Astra` 调度政策（2026-12-12 生效，12-13 补充经济档与 `paseo usage`）**：主人已于 2026-12-12 正式将 `GPT-6.3 Astra` 纳入现役池并提升为核心主力（经济档 `DSH Flash / Hydrogen`、轻量档 `GPT-6.2 Sol Low`、核心主力档 `GPT-6.3 Astra Medium`、深度推理档 `GPT-6.3 Astra High`、调剂与异构协作档 `Gemini 4 Neon`、受控升级档 `GPT-6.3 Astra 更高推理档位 / Gemini 4 Carbon`；`GPT-6.2 Astra` 移出现役池但保留历史记录；R3 审查不得机械降档至 Medium；已纳入经济模型主动识别与证据积累原则及 `paseo usage` 标准检查点）。
  4. **严格停止边界**：不提前授权记忆架构正式替换、生产迁移、生产部署或开启生产影子开关；不自动启动 Phase 2B 或 `QQ-Lite`；合并 `master` 须待里程碑 PR 远端 CI 全绿、最终独立审查通过并获主人单独批准。

---

## 二、已验证 vs 未验证边界（严格区分口径，禁止跨版本外推）

### 2.1 本轮治理交付与审查主体台账（`rehab/harness-v1`）

> 严格区分「独立 Reviewer 审查」与「规划者/初始化者本地验证」：

| 审查 / 验证类别 | 覆盖任务与代表 SHA | 说明 |
|---|---|---|
| **独立 Codex Reviewer 审查 `APPROVE`（已合入 `rehab/harness-v1`）** | `R1-1`（`82abd726`，R3）、`R1-3`（`0523fed3`，R2）、`R1-2`（`3aecdf99`，R2）、`R2-1`（`10f4a1ab`，R2）、`R2-3`（`182b05ce`，R2）、`R2-2`（`0cc593e1`，R2）、`R2-4`（`00d55578`，R2） | 在隔离只读上下文完成，结论绑定 40 位完整 Commit SHA |
| **规划者 / 初始化者本地验证合入（已合入 `rehab/harness-v1`）** | `R1-4`（`32ba391b`，R1 孤儿包移除）、`R2-1b`（`e4e2e612`，R1 私有夹具显式 skip 与合成人格回退）、`R2-1c`（`d22874a1`，R1 依 R2-1 审查建议修正合成人格通道键） | 属 R1 小范围任务，经本地构建/测试与隔离 PG17 实跑后合入（非独立 Reviewer 签发） |

### 2.2 本地 PASS 实证项（验证基线：`rehab/harness-v1 @ c6d37971c118e5052aef739b9aa89ea6114ca5c0`，2026-12-07）

> 注：下表本地全量 PASS 数据实跑自 `R2-4` 合并后集成提交 `c6d37971`（命令：`scripts/harness/verify.ps1 -WithPG -PgBackend local` + `worktree-cleanup.ps1`，总耗时 1m53s，全部退出 `0`）；本台账回填提交仅更新文档状态，未改动任何代码、脚本或迁移。

| 能力 / 维度 | 口径 | 实测环境与数据 |
|---|---|---|
| 格式、静态检查、V2 架构边界与嵌入 SQL 迁移 | **本地 PASS**（`c6d37971`） | `gofmt` 0 违规、`go vet ./...` 通过、`go list std` 架构白名单 0 违规、Go `EmbedFiles` JSON 迁移 `0001..0010`（10 份）单调无重号 |
| UTF-8 索引卫生与隐私凭据门禁 | **本地 PASS**（`c6d37971`） | `git ls-files -ci --exclude-standard` = `0`，659 份跟踪文本文件扫描 `0` 敏感命中，原真实房间号 0 残余 |
| 直播协议 Node 子进程离线测试 | **本地 PASS**（`c6d37971`） | `node --test tools/bili-whale/{protocol,sender,gift}.test.mjs`：**52 PASS / 0 FAIL / 0 SKIP** |
| Go 全仓单测、核心竞态与构建 | **本地 PASS**（`c6d37971`，含明确夹具 SKIP） | `go test -count=1 ./...`、`-race`（`core`/`runtime`/`trace`）、`go build ./...` 全绿；`EF-05` 100/100 PASS + `-race` 60/60 PASS |
| 隔离原生 PG17 + `pgvector` 四库全包集成 | **本地 PASS**（`c6d37971`，0 FAIL / 0 SKIP） | 显式运行 `scripts/harness/verify.ps1 -WithPG -PgBackend local`（`127.0.0.1:57809`）：`adapters/postgres` **9/0/0**、`internal/app` **102/0/0**（含 `TestOfflineContinuityPostgresEndToEnd=PASS`）、`adapters/bilibili` **5/0/0**；`worktree-cleanup.ps1` 退出 `0` |
| V2 核心链路与历史小样本真平台记录 | 历史本地 / 小样本证据 | V2 重构验收（`docs/evidence/v2-refactor/`）、2026-11-29 单房间受控实发 24 条回执、2026-12-03 少量私信/评论补投回查（不等于全量无人值守验证） |

### 2.3 `SKIP-TOOL`、测试夹具 `SKIP`、远端未验证与历史隐私残余（严禁混作 PASS）

- **`SKIP-TOOL`（本地未安装工具）与远端棘轮门禁**：宿主机 PATH 当前未安装 `golangci-lint`，`verify.ps1` 如实标注 `SKIP-TOOL`；远端 CI 固定 `golangci-lint v2.15.0` 并保留全部 `.golangci.yml` 规则。EF-18 历史 lint 债按 R2-5 最终远端 `--uniq-by-line=false` 口径统一为 **63 条**（68 → 63，净减 5，新增 0；详见 `plans/engineering-foundation-backlog.md`，含 9 处 `gosec` 轻量源码核查结论：本机回环场景无实质高危可利用漏洞）。当前采用**棘轮增量门禁（`--uniq-by-line=false`，按 `(FromLinter, Filename, Text)` 多重集阻断诊断键计数增加）+ 全仓可观测报告**；按 [Roadmap V3.1](../plans/roadmap.md) §二随留骨换脑重构自然消化，待稳态收口阶段实测全仓 `0 issues` 后恢复全仓强制 0-issue 门禁（历史 2026-12-07 口径曾排入原 Stage 4 Track A）；本轮不清债。
- **测试夹具 `SKIP`（干净 Worktree 缺本机私有夹具）**：`internal/knowledge` 与 `internal/personaeval` 中依赖被 `.gitignore` 忽略的本机私有资产（`personas/dafeiyu*`、`plans/reports/*`）的用例在干净 Worktree 中显式执行 `t.Skip`，不计为功能通过；在含本机私有夹具的主目录中可完整执行。
- **远端与可选后端未验证**：
  - GitHub Actions：PR #7 合入后 master push（Run `47692493873`，HEAD `5c7d2f0d`）四项 job（构建 / 单元·协议·竞态 / 格式·静态·架构·隐私 / PG17 集成）全部 `SUCCESS`；PR #8（`b89c4cf6`）已合入 `master` 并打标 `v2.0.3`，但仓内尚未回填 PR #8 远端 CI Run ID，待主人确认后补录；
  - 本机 **Docker PG17 测试后端**（因依赖 WSL2/Docker Desktop 成本高，本地开发已明确优先使用原生 PG17 独立临时集群）尚未完成实际启停与匿名卷回收验证，不得宣称已验证；
  - `v2.0.3` 一键启动脚本完整冷启动与生产长期无人值守运行；
  - Global Planner **复杂在途 Worker/Reviewer 任务接管与控制权交接闭环**（注：无在途 Worker 主动换代基础验收已于 2026-12-08 Gen-1 → Gen-2 实证 PASS；复杂在途接管留待实际开发期验证）；
  - DSH 自主创建子 Agent 闭环能力、项目 Skills（`.agents/skills/rmf-*`）自动发现、DSH 自身沙箱内完整 Harness 运行与复杂 Go/PG 并发开发能力；
  - B 站真实新私信（含手机已读/手机已回交错）的长期无人值守增量接续；
  - QQ OneBot 真实协议端（NapCat/LLBot）连接、断线补拉与 B 站↔QQ 跨通道身份绑定；
  - 真实多模型切换与长期 7/30 天 V2 成本账单、快照容量增长（`EF-13`/`EF-17`）；
  - `EF-09`（内部离线原因限定主人及授权控制面，代码修复排入 Stage 4 Phase 1 留骨层，待 `R3-1` 集成后由主人另行授权启动）；
  - `internal/gift` 在 Windows 高并发 I/O 下曾偶发一次 `os.Rename` 锁竞争（`TestFileQuotaReleaseIsCrossInstance`），属既有业务层 Windows 文件系统细节，待后续决定 `internal/gift` 去留时统一处理。
- **历史隐私残余（未改写 Git 历史）**：
  - 现役跟踪文件中的非必要历史真实房间号（`docs/evidence/v2-live/companion-live-shadow-run-2026-11-28.md`、测试样例与前端 placeholder）已完成最小范围脱敏并保留原证据与测试语义；
  - 历史 Git 提交对象中仍留存曾被跟踪的 `shots/弹幕归档-2026-11-05.md` 与 `plans/failure-cases.md`（现役索引已清零），按安全红线不擅自重写 Git 历史。

### 2.4 Stage 2.5 稳定版交付（`SR-01`）

- 独立审查 `APPROVE` 绑定 `8c7921b6bd33aac02c0f6c0dc0bc875c4a0dafd4`。本地集成提交 `75125dcd0e15d927f21524a32f7b5d41bca2c9f9` 的原生 PG17 全量 Harness、隔离打包冒烟（16/16）与临时资源清理均退出 0；PR #8 已合入 `master@b89c4cf680281acc6d829591d0272c396b06b99c` 并存在 Git Tag `v2.0.3`。
- 真实历史 `v2.0.2` 二进制兼容、生产副本迁移/备份演练及 PR #8 远端 CI Run ID 均待补录或单独验证；主人已于 2026-12-08 确认独立部署的 `v2.0.3 LIVE` 正在运行。详细口径见 [SR-01 合并后验收](../plans/stage-2.5-stable-release.md#八round-4-审查与合并后验收)。

---

## 三、非常规/主程序不可达 Go 包定位台账

> 2026-12-07 逐包核查结果（`internal/account` 与 `internal/metrics` 已在 `R1-4` 确认淘汰移除）：

| 包路径 | 当前定位 | 后续归属 |
|---|---|---|
| `internal/personaeval` | 保留 · 核心离线人格/坏回复/反思/轨迹评测引擎 | 纳入 Harness 离线评测体系与 `CE-01` |
| `internal/core/account` | 保留 · V2 纯领域本地账号状态机 | 待运营控制面恢复时接入 `app/web` |
| `internal/watchdog` | 保留 · 跨平台进程心跳看门狗（含真子进程测试） | 无人值守恢复候选 + 跨项目复用候选 |
| `internal/logview` | 保留 · 只读有界 zap JSON 日志查看 + SSE tail | 运维面板实时日志候选 + 跨项目复用候选 |
| `internal/trace` | 暂留 · 零依赖分阶段追踪 + OTLP/HTTP JSON 导出 | `R2-1` 已修复 `EF-05` 保持绿灯；Stage 3 决定接入 `obs` 或归档 |
| `internal/gift` | 暂留待定 · `tools/bili-whale/gift.mjs` 安全封装与额度账本 | 待主人决定是否启用送礼功能后成对保留或移除 |
| `internal/skills` | 暂留待定 · 本地 `SKILL.md` 解析执行器 | 与仓内 `skills/` 联动评估去留 |

---

## 四、已裁决关键方向（供后续实验、稳定版与 Stage 3 Global Planner 衔接）

1. **混合 Git 工作流与模型无关审查收敛**：Local-first / PR-optional / Milestone-based Delivery，按 `R0–R3` 风险分级、动态 Review Focus 与结构化 Findings 质量标准收敛。
2. **个人算力预留机制**：Codex 与 Gemini 各自独立核算，默认预留 15% 周额度，10% 为最低红线，未经授权不主动消耗保留额度。
3. **生产/开发环境隔离与里程碑发布**：Production 唯一权威库与 Dev/Test 合成库严格隔离，模拟记忆不回流生产；当前稳定版保留现有记忆，历史记忆治理留待新版认知架构；里程碑发布与迁移解耦。
4. **本地数据库验证策略**：本地优先使用原生 PG17 + `pgvector` 独立临时集群，Docker 为可选后端并保留 CI 配置。
5. **模型调度策略与 `GPT-6.3 Astra` 主力升级（2026-12-12 生效）**：已正式切换至 `GPT-6.3 Astra` 核心主力模型池（经济档 `DSH Flash / Hydrogen`、轻量档 `GPT-6.2 Sol Low`、核心主力档 `GPT-6.3 Astra Medium`、深度推理档 `GPT-6.3 Astra High`、调剂与异构协作档 `Gemini 4 Neon`、受控升级档 `GPT-6.3 Astra 更高推理档位 / Gemini 4 Carbon`）；强制迁移规则仅属政策决策不代表已证等价关系，R3 审查严禁机械降档至 Medium，保持 15%/10% 预留红线、受控升级档逐次审批与自然性价比观测（详见 [Global Planner 交接手册 §四](../plans/global-planner-handoff.md#四模型调度规范2026-12-12-gpt-63-astra-主力模型池--受控升级档)）。
6. **产品意图与 Stage 3 协作共识**：已沉淀精简产品知识层（[docs/product/vision-and-principles.md](product/vision-and-principles.md) 与 [decisions-and-open-questions.md](product/decisions-and-open-questions.md)），确立「留骨换脑」渐进替换、三时间尺度候选原则、`QQ-Lite` 适度并行（不降安全底线）、Web 三阶段双视角重构、日常 Bug 独立台账以及 `PD-16`（收口范围冻结、最小充分修复与对 Reviewer Findings 的独立判断），整合至 [plans/roadmap.md](../plans/roadmap.md)；`R3-1` 已获独立审查 `APPROVE`（`f3664785`）并本地集成至 `stage3/integration`（`e903e435`），且完成 Gen-1 → Gen-2 无在途 Worker 基础换代验收，现待主人另行授权启动 Stage 4 Phase 1。
7. **长期研发认知：既有成果不具有天然正确性（Fallibilism · `PD-17`，2026-12-10 主人确立）**：严格区分规范的当前批次执行权威与认知正确性；反沉没成本偏见；鼓励研究 Agent 与 Reviewer 主动挑战既有假设（含 Global Planner 自身方案）；实验结论须保留成立条件与局限性；允许有据反向修正乃至推翻既有 ADR（含 Memory-first / `M1` / 三时间尺度 / PG17 选型），遵循证据评估与主人授权机制；研究收口 ≠ 结论永久成立，架构冻结仅代表当前批次执行一致性。
