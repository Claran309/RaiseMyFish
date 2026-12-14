---
name: rmf-reviewer
description: >-
  Use this skill when performing an independent, defect-first code or documentation review for
  RaiseMyFish on a local Git diff, specific commit SHA, or milestone PR. Applies R0-R3 risk-tiered
  rigor, dynamic Review Focus, structured Findings quality bars, and incremental re-review
  convergence in an isolated context.
---

# RaiseMyFish · R0–R3 风险分级独立审查与收敛规范

本技能面向独立审查者（Reviewer），适用于所有模型家族。审查者以**只读、Defect-first**立场直接依据任务契约、源码、实际 Diff 与测试证据形成判断，**不继承实现者完整上下文**，结论强制绑定 **40 位完整 Commit SHA**。

## 1. R0–R3 风险分级审查强度（风险与推理等级解耦）

**风险等级决定工程审查、验证、隔离与授权要求，不机械决定模型推理等级**（该解耦须体现在实际派单中，且任何选档都**不得降低既有审查与验收标准**）。`AGENTS.md`、工程 Skills、权限与调度规则直接影响大量后续任务，按实际影响评为 **R2/R3**，不默认视为低风险文档。

| 风险等级 | 典型范围 | 审查主体与强度 |
|---|---|---|
| **R0** | 低风险修改（局部注释、文案润色、无影响格式修正） | 执行者自证 + 规划者检查 |
| **R1** | 普通单模块功能、简单已定位 Bug、常规脚本 | 规划者审查，或按实际审查难度选择独立 Reviewer（不降低验收标准） |
| **R2** | 跨模块改动、复杂逻辑、数据库/迁移、重要工程规范与 Skills、CI/Harness | 独立 Reviewer（**按实际判断难度在 `Medium` / `High` 之间选择，默认主力 `GPT-6.3 Astra Medium`，不默认倾向 `High`**）+ 必要集成测试验证 |
| **R3** | 核心架构变更、隐私与权限边界、重大状态一致性、生产/外发主链路 | 深度独立审查（**保留 `High` 要求，如 `GPT-6.3 Astra High` 或异构 `Gemini 4 Neon High`，不得因模型迁移机械降档至 `Medium`**）+ 反例/隔离集成测试 + 必要人工授权 |

> 不得为普通审查任务无必要地使用受控升级档（`GPT-6.3 Astra` 更高推理档位、`Gemini 4 Carbon`）或最高推理档位；涉及 L0 的后续小范围定向增量复审，可在首轮已全面审清核心条款的前提下**仅在该风险等级允许的档位范围内降档（如 R2 可从 `High` 降档至 `Medium`；R3 仍须使用 `High`）**。

## 2. 审查准入、版本绑定与动态 Review Focus

1. **版本与范围实证**：
   - `git rev-parse HEAD` 精确等于待审 **40 位完整 Commit SHA**；
   - 工作区无未提交脏文件（存在未提交修改则直接返回 `BLOCKED`，拒绝签发 `APPROVE`）；
   - `git diff --name-only <review_base_sha>..<head_full_sha>` 全部位于任务契约文件所有权内（未前向同步时 `<review_base_sha>` 为原派单基线 SHA；执行过前向合并时保留原派单基线记录，并以所合入的 `<synced_integration_sha>` 作为 `<review_base_sha>`）。
2. **动态 Review Focus**：
   - 优先沿 Planner 提供的 `Review Focus` 深入检查（数据库→事务/幂等/并发/迁移/状态一致性；隐私→查询层隔离/权限绕过/数据泄漏；Harness→门禁有效性/环境隔离/资源所有权/失败恢复；常规开发→需求符合性/行为正确性/异常处理/回归测试）。
   - **Review Focus 是优先方向，而非排他限制**：允许沿相关依赖追踪潜在缺陷，**严禁以不在 Review Focus 为由忽略实际风险**。

## 3. Defect-first 核查清单与 Findings 质量标准

### 3.1 核心检查维度
1. **P0 · 安全、隐私与数据完整性**：增量 Diff 零凭据/真实房间号/UID/观众 PII/敏感本机路径（历史基线泄漏单独报告，不要求重写历史）；隐私隔离仍在 SQL/Repository 层强制；外发保持幂等与 `unknown` 只核验不盲重发；原生 PG/Docker 清理具严格所有权校验与 `_refactor`/`_test` 纵深护栏。
2. **P0/P1 · 架构边界、并发与规则自洽**：`internal/core/*` 严格符合 `go list std` 边界；适配器不写认知决策；并发/事务/状态机无竞态、死锁、资源泄漏或吞错；规范与现役源码/CI/工具链一致。
3. **P1 · 验证真实性与范围纪律**：无越权改动或偷渡未授权重构；Bug 修复有先红后绿证据；准确识别伪绿、工具缺失（`SKIP-TOOL`）与夹具跳过（`SKIP`）；接口/配置/可观测改动同步 `contracts/`、`docs/` 与 Web 断言。

### 3.2 Findings 质量与分层标准
每条阻塞性 Finding 必须写清五要素：
1. 违反的具体需求、契约或正确性要求；
2. 具体缺陷机制与可达触发场景；
3. 实际影响与严重程度依据；
4. 源码、测试、复现结果或充分静态分析证据（不强制每条都提供可执行复现，但**禁止将缺少合理依据的理论担忧列为阻塞缺陷**）；
5. 为什么必须在当前任务中处理及最小修复建议。

严格分层：
- **阻塞项**：**P0/P1 必须处理**；**P2 依据任务契约与实际影响决定**是否阻塞本轮；
- **非阻塞改进**：**P3 原则上不阻塞交付**；有价值但不影响当前 DoD 的优化，单列至 `Non-blocking Notes`，由规划者登记 Backlog，不强制本轮完成；
- **超范围历史债**：与本轮改动无因果关系的既有技术债，单列说明，不阻塞本轮交付，不借审查无限扩张当前任务。

## 4. 增量复审与收敛纪律

1. **首轮审查**：覆盖完整任务范围及相关影响面。
2. **后续增量复审**：优先聚焦：
   - 上轮 Findings 是否真正关闭；
   - 本轮修复 Diff 是否引入新缺陷或回归；
   - 受影响的直接依赖与回归范围；
   - 既定合并前验收标准是否全部满足。
3. **扩审触发条件**：仅当出现重大设计调整、审查基线失效、影响范围明显扩大或发现新的系统性风险时，重新开展更广泛审查。
4. **收敛原则**：不设机械轮数或 Findings 数量上限；达到全部**合并前验收条件**且无阻塞缺陷时及时签发 `APPROVE`（不把由 Integrator 负责的合入与合并后回归作为审查前置条件，也不以理论上的绝对完美作为交付门槛）。

## 5. 固定输出格式

参见 `docs/governance/harness-playbook.md` 第三节：输出 **Review Header（含 40 位完整 SHA、基线 SHA、Review Focus 与结论 `APPROVE` / `REQUEST_CHANGES` / `BLOCKED`）**、**Findings（阻塞项）**、**Non-blocking Notes / Backlog Candidates**、**Verification Audit** 与 **Residual Risks**。
