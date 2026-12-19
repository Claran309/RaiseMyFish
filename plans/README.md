# 开发计划总控入口（v2+）

> **状态**：`Active Ledger` · 最后更新：2026-12-19（Roadmap V4.0 Rebaseline）
> **说明**：旧版 V1 Phase 0–8 过程派发单已随 V2 重构与仓库治理退场（可追溯于 Git 历史）。本页是当前全部现役账本、候选台账与后续里程碑的唯一总控入口。

---

## 一、现役与候选计划清单

| 文件 | 权威层级 | 定位与当前状态 |
|---|---|---|
| [../docs/product/vision-and-principles.md](../docs/product/vision-and-principles.md) | `L1 Product Truth` | **产品知识层**：最终产品形态、六大支柱、环境/心智边界、Web 双视角与产品原则 |
| [../docs/product/decisions-and-open-questions.md](../docs/product/decisions-and-open-questions.md) | `L1 Product Truth` | **产品知识层**：已确认产品决策账本（`PD-01`～`PD-23`，含 2026-12-19 V4.0 Rebaseline 决策）、重讨论触发条件与开放问题 |
| [roadmap.md](roadmap.md) | `L2 Active Roadmap` | **Roadmap V4.0（2026-12-19 主人批准重构）**：Stage 4 收官与 `l2-v3` 冻结、模块保留/冻结清单、`M0`–`M5` 能力里程碑、DAG 与主任务台账（`V4-M0-0`～`V4-M5-3`） |
| [global-planner-handoff.md](global-planner-handoff.md) | `L2 Active Ledger` | Global Planner 双模式宪章、云端 Gemini+GitHub MCP 协作分工、五层恢复协议、模型调度与 Codex 1% 硬性余量守卫 |
| [bug-tracker.md](bug-tracker.md) | `L2 Active Inbox` | 长期日常与生产零碎 Bug 清单（与 `EF-*` 分离，已登记 `BUG-001`） |
| [companion-experience-refactor.md](companion-experience-refactor.md) | `L2 Active Ledger` | V2 现役陪伴体验交付、验收记录与剩余开放待办 |
| [engineering-foundation-backlog.md](engineering-foundation-backlog.md) | `L2 Active Backlog` | 系统工程缺陷台账（`EF-01`–`EF-18` 与 `R2-F1`–`R2-F4`，含已关闭与 `deferred_to_replacement`） |
| [stage-2.5-stable-release.md](stage-2.5-stable-release.md) | `L2 Active Ledger` | Stage 2.5 稳定版交付 Task Contract / Ledger（`SR-01`，PR #8 合入 `master@b89c4cf` / Tag `v2.0.3`；生产 `v2.0.3 LIVE` 按 `PD-22` 暂缓变更） |
| [cognitive-evolution.md](cognitive-evolution.md) | `L3 Proposal` | R1 认知演进历史研究提案（`CE-01`–`CE-07`），仅供回溯参考 |

---

## 二、当前演进里程碑顺序

1. **Repository Rehabilitation & Stage 2.5 Stable Release（已完成）**：PR #7（`master@5c7d2f0d`）与 PR #8（`master@b89c4cf` / Tag `v2.0.3`）已合入，独立稳定版 `v2.0.3 LIVE` 运行中（当前按 `PD-22` 暂缓生产变更）。
2. **Stage 3 & Stage 4 Phase 1–2A（已完成并留用）**：`R3-1` 控制面、`ARC-01` 研究、留骨层 5 组（`EF-09/02/10/01+06/08+16`，PR #10）与 Phase 2A `0012` PG17 影子地基（`P2A-1/2/3`，PR #13）全部合入 `master`。
3. **Stage 4 Phase 2B 收官与 Roadmap V4.0 Rebaseline（2026-12-19 正式切换）**：
   - 基于 R4 收益审计（`l2-v3` 分段净差 `-0.08063`）正式结束 Stage 4，冻结 `l2-v3` 自由文本摘要并保持 Holdout 冻结（`PD-18`）；
   - **M0（止血与人格立根）**：`V4-M0-0` 文档对齐 → 并行推进 `V4-M0-1`（检索/Brief/Context 止血）与 `V4-M0-2`（`dafeiyu` L0/L1 人格拆分与 `personaeval ≥ 90%`）；`V4-M0-3` 生产发布暂缓；
   - **M1（PG17 主动检索与分级路由）**：激活 `0012` `cog_experience` + 4 个 PG17 检索工具 + 弹幕/私聊分级模型路由；
   - **M2（双时态状态/承诺 + `QQ-Lite` + 统一身份）**：`cog_state_edge`、`cog_commitment`、`QQ-Lite` 安全接入、`PersonEntity` 合流与主人日常体验反馈闭环；
   - **M3–M4（三速可控成长闭环）**：显式 `stay_silent` + L4 可逆行为经验课（反谄媚过滤）→ L5 受控长期成长（精修版反回声室 + 可证伪验收 + 一键回滚）；
   - **M5（远期受控自主探索与 WebUI 重构）**：严格后置，须待 M0–M4 稳态并获主人单独授权。

---

## 三、历史远期愿景线索（保留备忘，暂未立项）

以下来自 V1 愿景与阶段规划的长期方向仅作产品备忘留存，待主干稳定后按需纳入未来 Roadmap：
- **MCP 对外工具接口**（原 P6）：对外暴露受控工具能力，内部模块继续坚持 Go interface（ADR-0005）。
- **玩游戏闭环**（原 P7）：如《星露谷物语》SMAPI 接入与决策循环。
- **自主开播管线**（原 P8）：虚拟形象渲染、语音与低延迟多模态直播互动。
