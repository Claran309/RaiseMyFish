# Changelog

本项目遵循 [Keep a Changelog](https://keepachangelog.com/zh-CN/1.1.0/) 与语义化版本。

## [Unreleased]

### Added
- Stage 2.5 稳定版发布链路：Windows 原生 `scripts/build-dist.ps1`（版本化包 + `RUNTIME.json` + `MANIFEST.json` + `SHA256SUMS`）、`scripts/dist-start.ps1`（`.env` 显式加载、版本指针、`RUNTIME.json`/直播脚本/配置/人格/环境校验、健康等待）与 `scripts/dist-smoke.ps1` + runner（隔离原生 PG17 新安装、合成升级/回滚、TOML 单引号/空主机与脚本错配回归）。
- 发行包加入 `tools/bili-whale/LICENSE` 与 `RUNTIME.json`（fishd/fishctl/直播脚本/第三方 LICENSE 哈希）。
- `plans/stage-2.5-stable-release.md`：`SR-01` Task Contract 与 Task Ledger；候选版本 `v2.0.3-rc.1`。

### Fixed
- 修复稳定包启动器使用不存在的 `--env-file`、未加载 `.env`、未指定 `run` 子命令的问题。
- 修复 `fishctl` 未注入发布版本的问题；`fishd`/`fishctl` 均断言 `v2.0.3-rc.1`。
- 修复版本化运行目录中直播脚本与二进制版本可能错配的问题：`RUNTIME.json` 校验脚本/License 哈希，`-SetVersion` 错配时拒绝切换。
- 修复 TOML 单引号路径、必要转义与空监听主机名解析。
- 强化临时 PG 护栏（Round 3 fail-closed）：固定自有进程句柄；CIM/命令行/`postmaster.pid`/可执行文件/启动时间任一不可用或不匹配即拒绝强制终止；`owned_running` 仅用 `pg_ctl stop/status/immediate`；半启动仅用自有句柄；清理错误非零；递归删除前逐段拒绝 reparse point。新增 `-SecuritySelfTest` mock 回归。
- 修复 `Makefile` 在 Windows 生成无扩展名 `bin/fishd` / `bin/fishctl` 的问题，并新增 `dist` 目标。
- `paseo.json` 的 `verify-pg` 显式使用 `-PgBackend local`。
- Git 命令失败或 ZIP 写入/条目校验失败时显式失败，不再生成来源不明的兜底发行包。

### Changed
- 稳定包只包含运行白名单资产；不再打包真实 `config/fishd.toml`、`.env`、人格/记忆、日志或运行数据；旧 `scripts/build-dist.sh` 由 Windows 原生 `scripts/build-dist.ps1` 取代。
- 停机验收改为面板或 HTTP `/api/operator/shutdown` 的退出码 0 + 端口释放 + 资源清理；Windows `Ctrl+C` 仅保留人工路径。
- EF-18 历史 lint 债按最终远端口径统一为 63 条（68 → 63，净减 5，新增 0；不清债）。
- 明确区分 `v2.0.2-synthetic` 合成版本回滚与真实历史 v2.0.2 二进制兼容性。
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
