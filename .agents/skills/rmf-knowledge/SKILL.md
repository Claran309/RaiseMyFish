---
name: rmf-knowledge
description: >-
  Use this skill when maintaining RaiseMyFish documentation, updating docs/00-index.md or
  docs/status.md, classifying proposals vs approved designs vs historical evidence,
  preventing documentation drift, enforcing accurate verification/privacy reporting,
  or recording lessons and cross-project reuse candidates.
---

# RaiseMyFish · 知识治理、文档养护与持续改进

本技能用于防止仓库文档再次漂移、重复与混杂，确保验证口径诚实透明，并持续沉淀可复用的工程经验。

## 1. 五层权威分级（严禁跨层混写）

| 层级 | 状态标签 | 目录 / 文件 | 规则 |
|---|---|---|---|
| **L0 · 工程宪法** | `Active Constitution` | `AGENTS.md`、`.agents/skills/*`、`docs/governance/harness-playbook.md` | 最高约束；变更按 `R2/R3` 经独立审查 |
| **L1 · 正式设计与契约** | `Approved / Active` | `docs/{01-vision,02-architecture,05-context,06-memory,08-persona,12-security-compliance,config,glossary,operator,presence,runbook,testing}.md`、`docs/design/refactor-adr.md`、`contracts/*` | 改接口/架构先改契约，与代码变更同步验收 |
| **L2 · 实时状态与已批路线** | `Active Ledger` | `docs/00-index.md`、`docs/status.md`、`plans/{README,roadmap,companion-experience-refactor,engineering-foundation-backlog}.md` | 单一真相入口；只写实证结果，注明基线 SHA、审查主体与未验证边界 |
| **L3 · 研究提案** | `Proposal (Unapproved)` | `docs/research/*`、`plans/cognitive-evolution.md` | 仅供评审，**严禁当作已批准开发需求直接开工** |
| **L4 · 历史证据** | `Historical Evidence` | `docs/14-decisions.md`（含状态头注）、`docs/evidence/*`、`docs/reports/*` | 只读追溯；严禁把历史压测或旧版运行数据外推至当前版本 |

## 2. 轻量文档养护与诚实口径规则

- **禁止仓内重复副本**：不创建导出/打包副本目录，统一维护单一权威路径。
- **状态去重**：`README.md` 保持精简并指向 `docs/status.md`，不在多处重复维护易漂移的实测通过率。
- **验证与审查口径严格区分**：
  - 准确区分 **独立 Reviewer 审查** 与 **规划者/执行者本地验证**，不得混为一谈；
  - 准确区分 **本地 PASS**、**`SKIP-TOOL`（本地未装工具，如 `golangci-lint`）**、**测试夹具 `SKIP`（干净 Worktree 缺本机私有夹具）**、**远端/可选后端未验证（GitHub Actions、Docker 后端、真实平台长期运行）** 以及 **历史隐私残余**，绝不把任一跳过或未实跑项写成通过。
- **变更联动与所有权边界**：
  - 修改核心接口或表结构 → 必同步 `contracts/*.md` 与对应架构/配置文档；
  - 新增或移动文档 → 若当前任务拥有 `docs/00-index.md` 所有权则同提交更新并核查相对链接；若 `docs/00-index.md` 属并行任务独占，则登记待接入清单在集成节点收口；
  - 历史 ADR 被覆盖 → 在原条目标注 `Superseded by <新ADR>`，不篡改历史原文；
  - 非必要真实历史标识（如房间号）→ 仅在现役跟踪文件中做最小范围脱敏并保留证据含义与测试语义，**严禁擅自重写 Git 历史**。

## 3. Lessons 与跨项目复用沉淀

1. 在排障、审查或集成中发现普遍工程教训时，向 [docs/governance/lessons.md](../../../docs/governance/lessons.md) 追加条目：`日期 · 编号 · 现象 · 根因 · 防护措施`；已落地的措施及时从「计划中」更新为「已实施」，并避免夸大单一护栏的效果（如实表述纵深防御边界）。
2. 登记跨项目复用候选资产时注明路径与适用边界：**严禁擅自新建个人级仓库，严禁把历史参考实现写死成限制探索的教条**。
