---
name: rmf-knowledge
description: >-
  Use this skill when maintaining RaiseMyFish documentation, updating docs/00-index.md or
  docs/status.md, classifying proposals vs approved designs vs historical evidence,
  preventing documentation drift, or recording lessons and cross-project reuse candidates.
---

# RaiseMyFish · 知识治理、文档养护与持续改进

本技能用于防止仓库文档再次漂移、重复与混杂，并持续沉淀可复用的工程经验。

## 1. 五层权威分级（严禁跨层混写）

| 层级 | 状态标签 | 目录 / 文件 | 规则 |
|---|---|---|---|
| **L0 · 工程宪法** | `Active Constitution` | `AGENTS.md`、`.agents/skills/*`、`docs/governance/harness-playbook.md` | 最高约束；变更按 `R2/R3` 经独立审查 |
| **L1 · 正式设计与契约** | `Approved / Active` | `docs/{01-vision,02-architecture,05-context,06-memory,08-persona,12-security-compliance,config,glossary,operator,presence,runbook,testing}.md`、`docs/design/refactor-adr.md`、`contracts/*` | 改接口/架构先改契约，与代码变更同步验收 |
| **L2 · 实时状态与已批路线** | `Active Ledger` | `docs/00-index.md`、`docs/status.md`、`plans/{README,roadmap,companion-experience-refactor,engineering-foundation-backlog}.md` | 单一真相入口；只写实证结果，注明基线 SHA 与未验证边界 |
| **L3 · 研究提案** | `Proposal (Unapproved)` | `docs/research/*`、`plans/cognitive-evolution.md` | 仅供评审，**严禁当作已批准开发需求直接开工** |
| **L4 · 历史证据** | `Historical Evidence` | `docs/14-decisions.md`（含状态头注）、`docs/evidence/*`、`docs/reports/*` | 只读追溯；严禁把历史压测或旧版运行数据外推至当前版本 |

## 2. 轻量文档养护规则

- **禁止仓内重复副本**：不创建导出/打包副本目录，统一维护单一权威路径。
- **状态去重**：`README.md` 保持精简并指向 `docs/status.md`，不在多处重复维护易漂移的实测通过率。
- **变更联动与所有权边界**：
  - 修改核心接口或表结构 → 必同步 `contracts/*.md` 与对应架构/配置文档；
  - 新增或移动文档 → 若当前任务拥有 `docs/00-index.md` 所有权则同提交更新并核查相对链接；若 `docs/00-index.md` 属并行的知识索引任务独占，则须在交付说明与台账中登记待接入清单，确保在对应集成节点收口，严禁越界修改造成冲突；
  - 历史 ADR 被覆盖 → 在原条目标注 `Superseded by <新ADR>`，不篡改历史原文。

## 3. Lessons 与跨项目复用沉淀

1. 在排障、审查或集成中发现普遍工程教训时，向 [docs/governance/lessons.md](../../../docs/governance/lessons.md) 追加条目：`日期 · 编号 · 现象 · 根因 · 防护措施（标明已实施或计划任务 ID）`。
2. 登记跨项目复用候选资产时注明路径与适用边界：**严禁擅自新建个人级仓库，严禁把历史参考实现写死成限制探索的教条**。
