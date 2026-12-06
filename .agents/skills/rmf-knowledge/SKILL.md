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
| **L0 · 工程宪法** | `Active Constitution` | `AGENTS.md`、`.agents/skills/*` | 最高约束；仅经独立审查后变更 |
| **L1 · 正式设计与契约** | `Approved / Active` | `docs/02-architecture.md`、`05-context.md`、`06-memory.md`、`presence.md`、`operator.md`、`config.md`、`runbook.md`、`testing.md`、`12-security-compliance.md`、`docs/design/refactor-adr.md`、`contracts/*` | 改接口/架构先改契约，与代码变更同步验收 |
| **L2 · 实时状态与已批路线** | `Active Ledger` | `docs/00-index.md`、`docs/status.md`、`plans/README.md`、`plans/roadmap.md`、`plans/companion-experience-refactor.md`、`plans/engineering-foundation-backlog.md` | 单一真相入口；实测状态只写实证结果，注明基线 SHA 与未验证边界 |
| **L3 · 研究提案** | `Proposal (Unapproved)` | `docs/research/*`、`plans/cognitive-evolution.md` | 仅供评审，**严禁当作已批准开发需求直接开工** |
| **L4 · 历史证据** | `Historical Evidence` | `docs/14-decisions.md`（含状态头注）、`docs/evidence/*`、`docs/reports/*` | 只读追溯；严禁把历史压测或旧版运行数据外推至当前版本 |

## 2. 轻量文档养护规则

- **禁止复制备份进仓库**：不再创建任何「导出副本目录」（如历史上的重复报告文件夹），统一使用单一权威路径。
- **状态去重**：`README.md` 保持精简并指向 `docs/status.md`，避免在多个文件重复维护易过期的测试通过率与验收状态。
- **变更联动检查**：
  - 修改核心接口或数据表 → 必同步 `contracts/*.md` 与 `docs/02-architecture.md` / `docs/config.md`；
  - 新增或移动文档 → 必同步 `docs/00-index.md` 并核查相对链接有效；
  - 历史 ADR 被新决策覆盖 → 在原条目标注 `Superseded by <新ADR>`，不静默篡改历史原文。

## 3. Lessons 与跨项目复用沉淀

1. 在任务排障、审查或集成中发现具有普遍意义的工程教训时，向 [docs/governance/lessons.md](../../../docs/governance/lessons.md) 追加精炼条目，格式固定：`日期 · 编号 · 现象 · 根因 · 防护措施（优先落为脚本/测试而非口头叮嘱）`。
2. 发现具备跨项目复用潜力的模式或组件时，在 `lessons.md` 的「跨项目复用候选」表中登记路径与边界：
   - **严禁擅自新建个人级跨项目仓库**；
   - **严禁把历史参考实现写死成强制教条**，避免束缚后续模型探索更优解。
