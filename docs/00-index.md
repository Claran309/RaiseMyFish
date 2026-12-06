# 文档索引（v2）

## 工程健康与认知演进研究

| 入口 | 内容 |
|---|---|
| [2026-12-05 架构诊断](design/cognitive-evolution-review.md) | 当前能力、调用链、投影与实际行为 |
| [技术研究与候选架构](design/cognitive-architecture-options.md) | 四种路线、原始文献与模型层取舍 |
| [Engineering Foundation 台账](../plans/engineering-foundation-backlog.md) | 独立缺陷、证据状态与回归条件 |
| [Cognitive Evolution 与双轨路线](../plans/cognitive-evolution.md) | 开放任务、依赖、决策与交接 |
| [验证记录与实验协议](design/2026-12-05-cognitive-evidence.md) | 已执行的测试、可重跑的反例和拟议的长期实验 |

## 当前架构

| 文档 | 内容 |
|---|---|
| [02-architecture.md](02-architecture.md) | 事件→场景→注意力→上下文→动作→回执 |
| [05-context.md](05-context.md) | ContextSnapshot、预算、manifest |
| [06-memory.md](06-memory.md) | 权威、检索、摘要、遗忘 |
| [presence.md](presence.md) | 在场、自我、关系、承诺、事实检测 |
| [operator.md](operator.md) | 主人 API/CLI、审批、审计 |
| [config.md](config.md) | 配置 v2 |
| [runbook.md](runbook.md) | 启动、故障、恢复 |
| [testing.md](testing.md) | 验收场景与证据 |
| [design/refactor-adr.md](design/refactor-adr.md) | 重构决策 |
| [design/refactor-log.md](design/refactor-log.md) | 重构日志与阻塞 |
| [design/acceptance-gap-fix-report.md](design/acceptance-gap-fix-report.md) | 验收缺口逐项修复证据 |
| [design/context-injection-fix-report.md](design/context-injection-fix-report.md) | 上下文/ReAct/看播/迁移修复证据 |
| [design/legacy-import-dry-run-report.md](design/legacy-import-dry-run-report.md) | 旧数据迁移 synthetic dry-run 样本 |
| [design/final-hardening-report.md](design/final-hardening-report.md) | 最终硬化：生命周期/看播/ReAct/记忆与未验证项 |

## 保留的长期资产

- [01-vision.md](01-vision.md)：产品愿景。
- [08-persona.md](08-persona.md)：人格包。
- [12-security-compliance.md](12-security-compliance.md)：安全边界。
- [14-decisions.md](14-decisions.md)：既有 ADR（不原地改写）。
- [glossary.md](glossary.md)：术语。
- [reference-projects.md](reference-projects.md)：参考项目。
- `eval/`、`reports/`、`reviews/`、`releases/`：历史证据，不代表当前实现。

## 契约

- [contracts/README.md](../contracts/README.md)
