# 开发计划总控入口（v2+）

> **状态**：`Active Ledger` · 最后更新：2026-12-08
> **说明**：旧版 V1 Phase 0–8 过程派发单已随 V2 重构与仓库治理退场（可追溯于 Git 历史）。本页是当前全部现役账本、候选台账与后续里程碑的唯一总控入口。

---

## 一、现役与候选计划清单

| 文件 | 权威层级 | 定位与当前状态 |
|---|---|---|
| [../docs/product/vision-and-principles.md](../docs/product/vision-and-principles.md) | `L1 Product Truth` | **产品知识层**：最终产品形态、六大支柱、环境/心智边界、Web 双视角与产品原则 |
| [../docs/product/decisions-and-open-questions.md](../docs/product/decisions-and-open-questions.md) | `L1 Product Truth` | **产品知识层**：已确认产品决策账本（12/5–12/8）、重讨论触发条件、L0 修订记录与开放问题 |
| [roadmap.md](roadmap.md) | `L2 Active Roadmap` | **Stage 3 · `R3-1` 产出（V3.1，2026-12-08 主人批准）**：留骨换脑切分、宏观 DAG、三时间尺度方向、`QQ-Lite` 适度并行、Web 三阶段与主任务台账 |
| [global-planner-handoff.md](global-planner-handoff.md) | `L2 Active Ledger` | **Stage 3 · `R3-1` 产出**：Global Planner 双模式宪章（Collaborative / Autonomous）、五层产品意图恢复协议与 DSH 能力边界 |
| [bug-tracker.md](bug-tracker.md) | `L2 Active Inbox` | 长期日常与生产零碎 Bug 清单（与 `EF-*` 分离，已登记 `BUG-001`） |
| [companion-experience-refactor.md](companion-experience-refactor.md) | `L2 Active Ledger` | V2 现役陪伴体验交付、验收记录与剩余开放待办（B 站主线、面板、离线接续、旧版差异） |
| [engineering-foundation-backlog.md](engineering-foundation-backlog.md) | `L2 Active Backlog` | 系统工程缺陷台账（`EF-01`–`EF-18` 与 `R2-F1`–`R2-F4`，区分已关闭 / 留骨层优先修 / `deferred_to_replacement`） |
| [stage-2.5-stable-release.md](stage-2.5-stable-release.md) | `L2 Active Ledger` | Stage 2.5 稳定版交付 Task Contract / Ledger（`SR-01`，PR #8 合入 `master@b89c4cf` / Tag `v2.0.3`；主人已确认 `v2.0.3 LIVE` 运行中） |
| [cognitive-evolution.md](cognitive-evolution.md) | `L3 Proposal` | R1 认知演进候选任务卡（`CE-01`–`CE-07`），**历史研究提案**，供下一阶段认知架构专项研究参考 |

---

## 二、当前演进里程碑顺序

1. **Repository Rehabilitation（已完成）**：Stage 1 + Stage 2 主体及 `R2-4`/`R2-5` 收口增量经独立审查与本地全量原生 PG17 验收后，已通过 PR #7 合入 `master@5c7d2f0d`，远端四项 CI 全绿（`EF-04`/`EF-05` 关闭）。
2. **Stage 2.5 · Stable Release（已合入 `master@b89c4cf` / Tag `v2.0.3`）**：[SR-01](stage-2.5-stable-release.md) 经 Round 4 独立审查与本地合并后回归，已通过 PR #8 合入 `master` 并打标 `v2.0.3`；主人已确认独立部署的 `v2.0.3 LIVE` 正在工作（PR #8 远端 CI Run ID 待补录）。
3. **现役模型池与 `GPT-6.3 Astra` 调度政策（2026-12-12 主人批准更新）**：已同步更新 `AGENTS.md` §4.1、`rmf-planner`/`rmf-reviewer` Skills、`harness-playbook.md` 与 `global-planner-handoff.md`，正式确立经济档（`DSH Flash / Hydrogen`）、轻量档（`GPT-6.2 Sol Low`）、核心主力档（`GPT-6.3 Astra Medium`）、深度推理档（`GPT-6.3 Astra High`）、调剂与异构协作档（`Gemini 4 Neon`）与受控升级档（`GPT-6.3 Astra 更高推理档位 / Gemini 4 Carbon`），`GPT-6.2 Astra` 移出现役池（保留历史记录），R3 审查严禁机械降档至 Medium。
4. **Stage 3 · `R3-1` Global Planner 初始化与协作规划收敛（独立 `R2` 审查收口中）**：已落盘 `AGENTS.md` 技术栈演进原则修订、产品知识层、[global-planner-handoff.md](global-planner-handoff.md)、[roadmap.md](roadmap.md)（V3.1）与 [bug-tracker.md](bug-tracker.md)；**Stage 4 Phase 1 待 `R3-1` 完成审查与集成后由主人另行授权启动**：
   - **Phase 1（留骨层最小地基 + 认知架构专项研究并行）**：优先修复 `EF-09`、`EF-02`、`EF-01+06`、`EF-08+16`；同步开展 `ARC-01` 专项研究（三时间尺度经历、长期记忆与七维睡眠巩固，不提前锁死存储结构与模型）。
   - **Phase 2（并行两翼）**：渐进替换新经历与长期记忆内核（`COG-MEM` + 认知观测 API/CLI）∥ 守住安全底线的 `QQ-Lite`，可选独立探索 Web 生活/工程双视角设计原型。
   - **Phase 3–4（身份合流、生命感扩展与完整 Web 重构）**：`PersonEntity` 统一身份合流与双轨验收（工程回归核销 `deferred_to_replacement` 项 + 主人日常体验反馈）→ 情绪/自主生活/成长闭环 → 领域模型稳定后正式重构 WebUI。

---

## 三、历史远期愿景线索（保留备忘，暂未立项）

以下来自 V1 愿景与阶段规划的长期方向仅作产品备忘留存，待主干稳定后按需纳入未来 Roadmap：
- **MCP 对外工具接口**（原 P6）：对外暴露受控工具能力，内部模块继续坚持 Go interface（ADR-0005）。
- **玩游戏闭环**（原 P7）：如《星露谷物语》SMAPI 接入与决策循环。
- **自主开播管线**（原 P8）：虚拟形象渲染、语音与低延迟多模态直播互动。
