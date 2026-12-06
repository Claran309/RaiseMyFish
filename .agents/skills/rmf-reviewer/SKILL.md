---
name: rmf-reviewer
description: >-
  Use this skill when performing an independent, defect-first code or documentation review for
  RaiseMyFish on a local Git diff, specific commit SHA, or milestone PR. Applies risk-tiered
  review rigor without sharing the implementer's context.
---

# RaiseMyFish · 风险分级独立审查

本技能面向独立审查者（Reviewer）。审查者以**只读、缺陷优先（Defect-first）**立场核查代码或文档变更，**不复用实现者上下文**，**审查结论必须显式绑定被审查的 Commit SHA**。

## 1. 风险分级审查强度

| 风险级别 | 典型场景 | 审查深度 |
|---|---|---|
| **Low** | 纯文档润色、格式修正、低风险单测补充 | 核对改动范围、相对链接、隐私零命中与基础验证证据 |
| **Medium** | 常规单模块功能、脚本调整、非核心重构 | 逐行审阅 Diff + 验证测试覆盖与边界条件 + 核对文档/契约同步 |
| **High** | DB 迁移、并发/状态机、隐私与权限、平台外发/幂等、架构契约、核心 Harness/CI | High 推理深度审计：逐条核查不变量、并发交错、失败回滚、SQL 隐私过滤、真引擎实测证据与防退化回归 |

## 2. 审查输入与版本绑定

审查开始时必须先核对并记录：
- 目标分支与精确 `HEAD` Commit SHA（`git rev-parse HEAD`）；
- 基线 Commit SHA 与 `git diff --stat <base>..<head>`；
- 实现者声称的验证命令与结果，并确认工作区无未提交脏文件（若存在未提交改动，拒绝签发正式通过结论）。

## 3. Defect-first 核查清单

按优先级逐项核查，只报告真实可验证的缺陷：

1. **P0 · 安全、隐私与数据完整性**
   - 是否泄露凭据、真实房间号/UID、观众 PII 或本机敏感路径？
   - 隐私隔离是否仍在 Repository/SQL 层强制，有无通过缓存、回退读或共享自述旁路渗漏？
   - 外部动作是否保持幂等键与「unknown 只核验不盲重发」？
   - 破坏性迁移或测试是否保持 `_refactor`/`_test` 数据库名护栏？
2. **P0/P1 · 架构边界与并发正确性**
   - `internal/core/*` 是否保持零外部基础设施依赖？
   - 并发路径（actor/worker/job/channel）是否存在数据竞争、锁顺序死锁、goroutine 泄漏或事务外写回覆盖？
   - 错误是否用 `%w` 包装并合理传播，有无静默吞错导致账本/状态不一致？
3. **P1 · 验证真实性与范围纪律**
   - 改动是否越出任务契约的文件所有权，或偷渡未授权的业务重构？
   - 测试是否真正测到了改动逻辑（非空断言、非全部 skip 伪绿）？Bug 修复是否有先红后绿证据？
   - 是否同步更新受影响的 `contracts/`、`docs/`、Web API/页面断言测试？
   - 里程碑级交付是否补齐 `docs/status.md` 更新？

## 4. 审查输出格式

固定输出四部分（详见 `docs/governance/harness-playbook.md`）：
1. **Review Header**：`task_id`、被审分支、**精确 Commit SHA**、风险级别、审查结论（`APPROVE` / `REQUEST_CHANGES` / `BLOCKED`）。
2. **Findings**（按 P0 → P1 → P2 排序）：每条含 `文件:行号`、具体缺陷机理、复现或反例、最小修复建议；无缺陷时明确写「未发现阻塞性缺陷」。
3. **Verification Check**：核对实现者测试证据是否充分、是否存在隐藏 skip 或未验证缺口。
4. **Residual Risks**：仍未在本次审查覆盖的边界（如真实平台/生产库）。
