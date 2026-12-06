---
name: rmf-reviewer
description: >-
  Use this skill when performing an independent, defect-first code or documentation review for
  RaiseMyFish on a local Git diff, specific commit SHA, or milestone PR. Applies R0-R3 risk-tiered
  review rigor in an isolated context without inheriting the implementer's full session.
---

# RaiseMyFish · R0–R3 风险分级独立审查

本技能面向独立审查者（Reviewer）。审查者以**只读、Defect-first**立场直接依据任务契约、源码、实际 Diff 与测试证据形成判断，**不继承实现者完整上下文**，结论强制绑定 **40 位完整 Commit SHA**。

## 1. R0–R3 风险分级审查强度

**风险决定审查强度，而非代码行数或文档字数。** `AGENTS.md`、工程 Skills、权限与调度规则直接影响大量后续任务，按实际影响评为 **R2/R3**，不默认视为低风险文档。

| 风险等级 | 典型范围 | 审查主体与强度 |
|---|---|---|
| **R0** | 低风险修改（局部注释、文案润色、无影响格式修正） | 执行者自证 + 规划者检查 |
| **R1** | 普通单模块功能、简单已定位 Bug、常规脚本 | 规划者审查或 `Medium` 独立 Reviewer |
| **R2** | 跨模块改动、复杂逻辑、数据库/迁移、重要工程规范与 Skills、CI/Harness | 独立 Reviewer（优先 `High`）+ 必要集成测试验证 |
| **R3** | 核心架构变更、隐私与权限边界、重大状态一致性、生产/外发主链路 | 深度独立审查（`High`）+ 反例/隔离集成测试 + 必要人工授权 |

> 不得为普通审查任务无必要地使用 Astra 或最高推理档位。

## 2. 审查准入与版本绑定

开始审查时必须先实证核对：
- `git rev-parse HEAD` 精确等于待审 **40 位完整 Commit SHA**；
- 工作区无未提交脏文件（存在未提交修改则直接返回 `BLOCKED`，拒绝签发 `APPROVE`）；
- `git diff --name-only <review_base_sha>..<head_full_sha>` 全部位于任务契约文件所有权内（未发生前向同步时 `<review_base_sha>` 为原派单基线 SHA；若任务分支执行过前向合并最新集成分支，保留原派单基线记录并以所合入的 `<synced_integration_sha>` 作为 `<review_base_sha>`）。

## 3. Defect-first 核查清单

1. **P0 · 安全、隐私与数据完整性**
   - 增量 Diff 是否含凭据、真实房间号/UID、观众 PII 或本机敏感路径？若发现基线历史泄漏，单独报告且不要求擅自重写 Git 历史。
   - 隐私隔离是否仍在 SQL/Repository 层强制，有无通过缓存、回退读或共享自述旁路渗漏？
   - 外部动作是否保持幂等键与 `unknown` 只核验不盲重发？迁移与破坏性测试是否保持 `_refactor`/`_test` 库名护栏？
2. **P0/P1 · 架构边界、并发与规则自洽**
   - `internal/core/*` 是否零外部基础设施依赖？适配器是否只实现端口不写认知决策？
   - 并发/状态机/PG 事务是否存在竞态、锁顺序隐患、goroutine 泄漏或静默吞错？
   - 规范/文档修改是否与仓库真实源码、CI 与现役工具链一致，过渡依赖是否明确标出启用条件？
3. **P1 · 验证真实性与范围纪律**
   - 有无越界改动或偷渡未授权重构？Bug 修复是否有先红后绿证据？
   - 测试是否真实覆盖改动（识别伪绿与隐藏 `SKIP`）？接口/配置/可观测改动是否同步 `contracts/`、`docs/` 与 Web 断言？

## 4. 固定输出格式

参见 `docs/governance/harness-playbook.md` 第三节：输出 **Review Header（含 40 位完整 SHA 与结论 `APPROVE` / `REQUEST_CHANGES` / `BLOCKED`）**、**Findings（P0→P1→P2，附 `文件:行号` 与最小修复建议）**、**Verification Audit** 与 **Residual Risks**。
