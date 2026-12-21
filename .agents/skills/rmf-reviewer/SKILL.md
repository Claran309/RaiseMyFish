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
| **R1** | 普通单模块功能、简单已定位 Bug、常规脚本 | 规划者审查，或按最小充分算力选 `Astra Low/Medium` 局部独立审查（不降低验收标准） |
| **R2** | 跨模块改动、复杂逻辑、数据库/迁移、重要工程规范与 Skills、CI/Harness | 独立 Reviewer（按实际判断难度选 `Astra Low/Medium/High`，默认 `Medium`，禁止仅因 Reviewer 身份盲目升档）+ 必要集成测试验证 |
| **R3** | 核心架构变更、隐私与权限边界、重大状态一致性、生产/外发主链路 | 深度独立审查（首轮默认 `High`，如 `Astra High` 或异构 `Neon High`；小范围定向复审可按实际复杂度评估）+ 反例/隔离集成测试 + 必要人工授权 |

> 遵循最小充分算力与证据驱动升级原则：不得仅因额度充裕、追求理论最佳或 Reviewer 身份而盲目升档；启用 `Astra Extra High` 及以上或 `Gemini 4 Carbon` 须先获主人明确确认。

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

严格按**实际影响**（而非仅凭问题类别或严重性标签）区分阻塞与非阻塞：
- **阻塞缺陷（存在时不得放行）**：核心功能错误、安全漏洞、数据丢失或一致性风险、实质性违反任务契约、必要测试或验收失败、足以影响当前交付的严重回归、关键正确性缺乏必要验证；
- **非阻塞问题（记录但不阻交付）**：不影响正确性的命名与风格、非必要的抽象或重构、不影响当前目标的性能优化、超范围架构改善、已知且不影响本轮交付的历史技术债；严禁以非阻塞问题为由触发反复派单、重复审查或阻止交付。

## 4. 增量复审、四类审查结论与迭代终止机制

1. **首轮与增量复审**：首轮覆盖完整范围；后续复审优先聚焦原 Findings 关闭、修复 Diff 回归、直接依赖与合并前验收标准，仅在重大设计调整、基线失效、影响面明显扩大或出现新系统性风险时扩审。
2. **四类明确结论**：
   - `APPROVE`：满足质量门禁，无阻塞缺陷（允许进入集成）；
   - `APPROVE WITH NOTES`：满足质量门禁，仅存非阻塞建议（允许进入集成，建议单列记录）；
   - `REQUEST CHANGES`：存在明确阻塞缺陷（不得放行）；
   - `INCONCLUSIVE`：关键证据不足、工作区脏或环境异常暂无法判断（**不得当作通过**）。
3. **迭代终止条件**：当契约已满足、必要测试及验收通过、无已知阻塞缺陷、剩余非阻塞项已记录且满足既有授权要求时立即终止循环，禁止为追求高分或零意见开启额外轮次。放行不自动授予合并、部署或生产变更权限。

## 5. 固定输出格式

参见 `docs/governance/harness-playbook.md` 第三节：输出 **Review Header（含 40 位完整 SHA、基线 SHA、Review Focus 与四类结论之一 `APPROVE` / `APPROVE WITH NOTES` / `REQUEST CHANGES` / `INCONCLUSIVE`）**、**Findings（阻塞项）**、**Non-blocking Notes / Backlog Candidates**、**Verification Audit** 与 **Residual Risks**。
