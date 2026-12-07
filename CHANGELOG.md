# Changelog

本项目遵循 [Keep a Changelog](https://keepachangelog.com/zh-CN/1.1.0/) 与语义化版本。

## [Unreleased]

### Added
- Stage 2.5 稳定版发布链路：Windows 原生 `scripts/build-dist.ps1`（版本化包 + `MANIFEST.json` + `SHA256SUMS`）、`scripts/dist-start.ps1`（`.env` 显式加载、版本指针、配置/人格/环境校验、健康等待）与 `scripts/dist-smoke.ps1` + runner（隔离原生 PG17 新安装、升级、回滚冒烟）。
- `plans/stage-2.5-stable-release.md`：`SR-01` Task Contract 与 Task Ledger；候选版本 `v2.0.3-rc.1`。

### Fixed
- 修复稳定包启动器使用不存在的 `--env-file`、未加载 `.env`、未指定 `run` 子命令的问题。
- 修复 `Makefile` 在 Windows 生成无扩展名 `bin/fishd` / `bin/fishctl` 的问题，并新增 `dist` 目标。
- `paseo.json` 的 `verify-pg` 显式使用 `-PgBackend local`。

### Changed
- 稳定包只包含运行白名单资产；不再打包真实 `config/fishd.toml`、`.env`、人格/记忆、日志或运行数据；旧 `scripts/build-dist.sh` 由 Windows 原生 `scripts/build-dist.ps1` 取代。
- 启动 Repository Rehabilitation：确立混合 Git 工作流（Local-first / PR-optional / Milestone-based Delivery）、重写 V2+ `AGENTS.md`、落地 `.agents/skills/` 项目级工程 Skills、重构五层文档权威索引与 `docs/status.md`，清理历史 V1 过程产物与废弃包。

## [2.0.2] - 2026-12-03

### Fixed
- 补回已核实的历史私信与自有作品评论积压，完成平台实投回查与隔离 PG17 回归。

## [2.0.1] - 2026-12-03

### Fixed
- 修复 B 站私信历史分页（`end_seqno` 翻页与缺口持久化）及评论采集器切换期水位续接。
- 新增评论续接、消息附图理解、临时注入版本区间与七维内在状态优化。

## [2.0.0] - 2026-11-26

### Changed
- 全量重构为「事件 → 场景 → 注意力 → 统一上下文 → 动作账本 → 回执」认知脊柱。
- 新 `cmd/fishd` 只依赖 `internal/app`；旧逐事件 scheduler/brain/context/presence 删除。
- 场景、称呼、边界、承诺、关系、在场、自我叙事、记忆与动作全部结构化。
- 新 PostgreSQL baseline；不迁移旧表，不做旧配置/旧 API 兼容。
- 隐私过滤下移到 repository/SQL：DM 不进公开上下文。
- 发送改为 proposal→policy→send→receipt；只有 verified receipt 才 acked。
- 新增主人控制面：问答、注入离线原因、审批、暂停、解释。
- 新增最小 Web 面板：「为什么这样回复」由 ContextManifest 回答。

### Added
- `ContextSnapshot` 固定段与预算 manifest。
- `MemoryBrief` 权威/scope/provenance、pgvector 混合检索、MMR、遗忘。
- `presence_interval`、`self_state`、`self_narrative`、关系/承诺/边界一等对象。
- 事实检测 `supported/contradicted/unknown`。
- B站 live/comment/DM、QQ OneBot 新 Channel 适配。
- ToolGateway：风险等级、审批、白名单、幂等、审计。
- 场景回放、600/min、向量故障、重启不重发、工具审批等验收测试。

### Removed
- 旧 scheduler、brain、reasoning、presence、proactive、viewer、store、database、旧 conversation window、旧 9 页面板、旧 config、旧 migrations 与旧入口。

---

## 历史记录（V1 旧架构，仅作追溯）

> 以下为 2026-10-31 至 2026-11-25 V1 阶段演进摘要，已被 `2.0.0` 重构取代，保留供审计回查。

- 2026-10-31~11-05：搭建 V1 骨架（弹幕/评论/私信、K0 知识库、人格回归、Web 面板、Watchdog）。
- 2026-11-23~25：完成 B/L/M/R/C 系列专项优化、原生 Tool Calling 第一批、记忆版本链与质量闸门、会话状态灰度、30 天运营只读报告与 staging 压测交付。
