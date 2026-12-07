# 开发计划总控入口（v2+）

> **状态**：`Active Ledger` · 最后更新：2026-12-07  
> **说明**：旧版 V1 Phase 0–8 过程派发单已随 V2 重构与仓库治理退场（可追溯于 Git 历史）。本页是当前全部现役账本、候选台账与后续里程碑的唯一总控入口。

---

## 一、现役与候选计划清单

| 文件 | 权威层级 | 定位与当前状态 |
|---|---|---|
| [companion-experience-refactor.md](companion-experience-refactor.md) | `L2 Active Ledger` | V2 现役陪伴体验交付、验收记录与剩余开放待办（B 站主线、面板、离线接续、旧版差异） |
| [engineering-foundation-backlog.md](engineering-foundation-backlog.md) | `L2 Active Backlog` | 开放工程基础缺陷台账（已合流 R1 `EF-01`–`EF-17` 与 R2 `R2-F1`–`R2-F4`） |
| [stage-2.5-stable-release.md](stage-2.5-stable-release.md) | `L2 Active Ledger` | Stage 2.5 稳定版交付 Task Contract / Ledger（`SR-01`，候选 `v2.0.3-rc.1`） |
| [cognitive-evolution.md](cognitive-evolution.md) | `L3 Proposal` | 认知演进候选任务卡（`CE-01`–`CE-07`），**未批准提案**，待与 R2 双时标神经符号研究在全局 Roadmap 阶段整合裁决 |
| `plans/roadmap.md`（待建） | `L2 Active Roadmap` | 将于 **Stage 3** 正式启动长期 Global Planner 后整合产出并提请主人批准 |

---

## 二、当前演进里程碑顺序

1. **Repository Rehabilitation（已完成）**：Stage 1 + Stage 2 主体及 `R2-4` 最终收口增量经独立审查与本地全量原生 PG17 验收后，已通过 PR #7 合入 `master@5c7d2f0d`，远端四项 CI 全绿。
2. **DSH 独立接入实验（规划中，暂未启动）**：本轮治理交付后，计划优先开展独立的 DeepSeek Harness 接入 Paseo 验证实验（重点验证 Provider 兼容、原生插件、Skills、权限隔离、任务契约遵循、交付质量与综合返工成本；未通过验证前不修改当前 Sol / Neon 常规模型白名单）。
3. **Stage 2.5 · Stable Release（Round 2 返工待增量复审）**：基于 `5c7d2f0d` 交付与代码仓库及 Paseo 开发环境严格隔离的日常直播间稳定运行版；按 `SR-01` 修复 `dist` 打包/启动链路、fishctl 版本注入、`RUNTIME.json`/直播脚本一致性、临时 PG 护栏、TOML 单引号/空主机与第三方 LICENSE，候选 `v2.0.3-rc.1`。正式 LIVE 路径与切换窗口后续由主人决定。
4. **Stage 3 · Global Planner 启动与全局 Roadmap 整合**：统一排期以下三大业务轨道（不提前越权开工）：
   - **Track A · 工程地基止血**：按依赖修复 `EF-01~03`、`EF-06~10`（含 `EF-09` 内部离线原因限定主人）、`EF-16` 与 `R2-F1/F3`。
   - **Track B · QQ V2 高优先级支线**（已解除暂缓）：基于现有 `internal/adapters/qq/onebot.go` 重新评估真实缺口（连接与断线补拉策略、离线回复账本、`Verify` 防重、面板独立开关、跨通道身份绑定），不再沿用过时的 V1 `pkg/onebot` 方案。
   - **Track C · 认知演进双轨**：以 R1 `CE-01` 离线反事实基线与 R2 目标架构候选融合，经主人最终裁决后分阶段推进。

---

## 三、历史远期愿景线索（保留备忘，暂未立项）

以下来自 V1 愿景与阶段规划的长期方向仅作产品备忘留存，待主干稳定后按需纳入未来 Roadmap：
- **MCP 对外工具接口**（原 P6）：对外暴露受控工具能力，内部模块继续坚持 Go interface（ADR-0005）。
- **玩游戏闭环**（原 P7）：如《星露谷物语》SMAPI 接入与决策循环。
- **自主开播管线**（原 P8）：虚拟形象渲染、语音与低延迟多模态直播互动。
