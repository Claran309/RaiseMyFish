# 文档权威总索引（v2+）

> **状态**：`Active Ledger` · 最后更新：2026-12-19（Roadmap V4.0 Rebaseline + 详版工程规格补齐）
> **阅读原则**：仅 `L0 / L1 / L2`（以及显式标注为 `Approved` 的 V4.0 架构规格）可作为现役开发约束与实施依据；未批准的 `L3` 研究提案不得直接开工；`L4` 为历史只读证据，不得直接外推至当前版本。

---

## L0 · 工程宪法与多 Agent Harness

| 文档 | 内容 | 状态 |
|---|---|---|
| [AGENTS.md](../AGENTS.md) | 仓库唯一顶层工程宪法（V2 边界、混合工作流、审查收敛、算力预留、环境发布与权限红线） | `Active Constitution` |
| [governance/harness-playbook.md](governance/harness-playbook.md) | Task Contract、Task Ledger、Review 模板、本地 PG17 策略、发布实操与 DSH 实验登记 | `Active` |
| [governance/lessons.md](governance/lessons.md) | 已验证工程教训与跨项目复用候选清单 | `Active Living` |
| `.agents/skills/rmf-*/SKILL.md` | 5 个跨 Provider 可自动发现的项目级工程 Skills（`planner`/`worker`/`reviewer`/`integrator`/`knowledge`） | `Active` |

---

## L1 · 现役正式架构、决策与接口契约

| 文档 | 内容 | 状态 |
|---|---|---|
| [product/vision-and-principles.md](product/vision-and-principles.md) | **产品知识层**：最终产品形态、六大支柱、环境/心智职责边界、Web 双视角与 8 条已确认产品原则 | `L1 Product Truth` |
| [product/decisions-and-open-questions.md](product/decisions-and-open-questions.md) | **产品知识层**：已确认产品决策账本（`PD-01`～`PD-23`，含 2026-12-19 Roadmap V4.0 Rebaseline 决策）、重讨论触发条件与开放问题 | `L1 Product Truth` |
| [02-architecture.md](02-architecture.md) | 认知核心 V2 架构、模块分层、一致性与七维内在状态 | `Approved / Active` |
| [design/refactor-adr.md](design/refactor-adr.md) | V2 认知核心正式重构决策（D1–D12 及 2026-11-26 增补） | `Approved / Active` |
| [05-context.md](05-context.md) | `ContextSnapshot` 固定段、预算、manifest 与 V4.0 Prompt Cache / 裁剪演进目标 | `Approved / Active` |
| [06-memory.md](06-memory.md) | 记忆权威层级、混合检索、遗忘与 V4.0 `l2-v3` 冻结 / PG17 主动检索演进口径 | `Approved / Active` |
| [presence.md](presence.md) | 在场区间、自我状态、关系、承诺与事实检测 | `Approved / Active` |
| [operator.md](operator.md) | 主人控制面 API/CLI、审批与审计 | `Approved / Active` |
| [config.md](config.md) | 配置 v2、环境变量与 QQ 陪测会话范围 | `Approved / Active` |
| [runbook.md](runbook.md) | 启动、监控、故障与恢复手册 | `Approved / Active` |
| [testing.md](testing.md) | V2 验收场景清单与测试门禁 | `Approved / Active` |
| [01-vision.md](01-vision.md) | 产品愿景、范围与单机约束 | `Long-term Active` |
| [08-persona.md](08-persona.md) | 人格包规范、离线回归要求与 V4.0 六层解耦人格/受控演化规范 | `Long-term Active` |
| [12-security-compliance.md](12-security-compliance.md) | 安全、隐私与合规底线 | `Long-term Active` |
| [glossary.md](glossary.md) / [reference-projects.md](reference-projects.md) | 术语表与工程码风参考 | `Reference` |
| [contracts/README.md](../contracts/README.md) | 8 份模块接口契约（改接口前先改契约） | `Approved / Active` |

---

## L2 · 实时状态与现役计划台账

| 文档 | 内容 | 状态 |
|---|---|---|
| [status.md](status.md) | 单一实时真相页：当前版本、Stage 4 收官与 V4.0 切换状态、已/未验证边界 | `Active Ledger` |
| [plans/README.md](../plans/README.md) | 全局计划总控入口、Roadmap V4.0 阶段顺序与远期愿景线索 | `Active Ledger` |
| [plans/roadmap.md](../plans/roadmap.md) | **Roadmap V4.0（2026-12-19 主人批准）**：Stage 4 收官、`l2-v3` 冻结、模块清单、`M0`–`M5` DAG 与主任务台账 | `Active Roadmap` |
| [plans/global-planner-handoff.md](../plans/global-planner-handoff.md) | Global Planner 双模式宪章、云端 Gemini+GitHub MCP 分工、五层恢复协议与模型/额度守卫 | `Active Ledger` |
| [plans/bug-tracker.md](../plans/bug-tracker.md) | 日常零碎与生产 Bug 清单（与 `EF-*` 分离，已登记 `BUG-001`） | `Active Inbox` |
| [plans/companion-experience-refactor.md](../plans/companion-experience-refactor.md) | V2 现役陪伴体验交付、验收记录与剩余待办 | `Active Ledger` |
| [plans/engineering-foundation-backlog.md](../plans/engineering-foundation-backlog.md) | 系统工程缺陷台账（`EF-01`–`EF-18` 与 `R2-F1`–`R2-F4`，区分已关闭 / `deferred_to_replacement`） | `Active Backlog` |
| [plans/stage-2.5-stable-release.md](../plans/stage-2.5-stable-release.md) | Stage 2.5 稳定版交付 Task Contract / Ledger（`SR-01`，PR #8 已合入 `master@b89c4cf` / Tag `v2.0.3`） | `Active Ledger` |

---

## L3 · 研究规格、提案与蓝图

| 文档 | 内容 | 状态 |
|---|---|---|
| [research/2026-12-19-v4-cognitive-rebaseline-spec.md](research/2026-12-19-v4-cognitive-rebaseline-spec.md) | **Roadmap V4.0 认知架构深度研究与 M0–M4 工程规格书**：R4/Holdout/源码实证、M1 4 工具契约、M2 双时态/承诺 Schema、M3–M4 三速成长与反操纵验收标准 | `Approved V4.0 Spec` |
| [research/cognitive-evolution-review.md](research/cognitive-evolution-review.md) | R1（2026-12-05）：当前代码能力、调用链与六维工程审查 | `Proposal` |
| [research/cognitive-architecture-options.md](research/cognitive-architecture-options.md) | R1（2026-12-05）：四路线技术研究（Route A–D）与模型层取舍 | `Proposal` |
| [research/2026-12-05-cognitive-evidence.md](research/2026-12-05-cognitive-evidence.md) | R1（2026-12-05）：实测记录、反事实/消融实验协议与 3 项可重跑 overlay 探针 | `Evidence + Proposal` |
| [research/2026-12-06-cognitive-architecture-research-r2.md](research/2026-12-06-cognitive-architecture-research-r2.md) | R2（2026-12-06）：去锚定独立认知架构研究（双时标神经符号内核、6 表概念与 EXP-1~6） | `Proposal` |
| [research/arc-01-memory-first-spec.md](research/arc-01-memory-first-spec.md) | Stage 4 Phase 1 `ARC-01` 研究规格书（Memory-first × 三时间尺度、E1/E2 对照消融与存储选型） | `Research Spec` |
| [research/arc-01-s1-s2-report.md](research/arc-01-s1-s2-report.md) | `ARC-01` Round 1（S1 源码审计 + S2 候选模型 + S3-E1 方案） | `Research Report` |
| [research/arc-01-stage0-review-notes.md](research/arc-01-stage0-review-notes.md) | `ARC-01` Stage 0 复审笔记（含 PG17 `COALESCE` 全零向量 `NaN` 排序实证） | `Research Evidence` |
| [research/arc-01-s4-adr-and-closure.md](research/arc-01-s4-adr-and-closure.md) | `ARC-01` S4 最终研究收口与 Memory-first 架构/存储 ADR（历史阶段性 ADR，部分结论已随 2026-12-19 `PD-18` V4.0 Rebaseline 演进） | `Historical ADR` |
| [plans/cognitive-evolution.md](../plans/cognitive-evolution.md) | R1 候选认知演进任务卡（`CE-01`–`CE-07`）与双轨里程碑 | `Proposal` |
| [research/companion-agent-blueprint.md](research/companion-agent-blueprint.md) | 2026-11-25 顶层陪伴体蓝图构想（Neuro-sama + JARVIS） | `Blueprint` |

---

## L4 · 历史档案与阶段验证证据（只读追溯）

| 目录 / 文档 | 内容与适用边界 | 状态 |
|---|---|---|
| [14-decisions.md](14-decisions.md) | V1 阶段 ADR-0001~0017（文首已标明各条现行或已被 `refactor-adr.md` 取代状态） | `Historical ADR` |
| `docs/evidence/v2-refactor/` | V2 重构日志、前后对照、缺口修复、上下文注入修复、旧库 dry-run 与硬化验收报告（2026-11-25~27） | `Historical Evidence` |
| `docs/evidence/v2-live/` | V2 直播回放基线、注意力前后对照与影子试跑记录（2026-11-27~28） | `Historical Evidence` |
| `docs/reports/` | V1 30 天运行报告、staging 容量/故障/瓶颈与 2026-11-25 隐私审计（仅反映 V1 旧表口径，不代表 V2 基线） | `Historical Evidence` |
| `docs/eval/` | 蠢回复评测集（`2026-11-18-bad-replies.md` + `bad-replies.jsonl`） | `Eval Asset` |

> **范围说明**：本索引与仓内治理文档相对链接门禁覆盖 `README.md`、`AGENTS.md`、`CHANGELOG.md`、`docs/`、`plans/`、`contracts/` 及 `.agents/skills/`；根目录 `skills/` 属于引入的第三方外围角色卡/内容创作技能包，保留上游原文不做本地篡改（其中上游参考文档自带的外部相对路径不纳入本仓治理链接门禁）。
