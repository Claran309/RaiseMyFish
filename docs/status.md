# RaiseMyFish · 项目实时状态页（Status）

> **状态**：`Active Ledger` · 最后更新：2026-12-07  
> **当前发布版本**：`v2.0.2`（`master@6ed9237`）  
> **当前工程阶段**：Repository Rehabilitation（本地治理集成分支 `rehab/harness-v1`）

---

## 一、当前阶段与停止边界

- **当前状态**：**Stage 1 + Stage 2 本地治理与验证基线已全部完成**（`R1-1`～`R1-4`、`R2-1`～`R2-3` 均经独立审查并集成至本地集成分支 `rehab/harness-v1`），待主人审阅确认后推送单一里程碑 PR 至 `master`。
- **严格停止边界**：工程初始化通过 Rehab Exit Gate 并合入里程碑 PR 后，先进入 **Stage 2.5 · Stable Release**（交付与 Paseo 开发环境完全隔离的日常直播稳定运行版），再进入 **Stage 3** 启动长期 Global Planner 整合 `plans/roadmap.md`。本阶段**未提前实施** `EF-01~03/06~17` 业务修复、QQ 新功能开发或认知架构重构。

---

## 二、已验证 vs 未验证边界（禁止跨版本外推）

### 已具备证据（按版本与环境区分）

| 能力 / 维度 | 证据状态 | 环境与口径 |
|---|---|---|
| 工程治理、Worktree 隔离 Harness 与 CI 门禁 | 全部本地集成且通过独立审查（2026-12-07） | `rehab/harness-v1`（`R1-1` `82abd726` / `R1-4` `32ba391b` / `R1-3` `0523fed3` / `R1-2` `3aecdf99` / `R2-1` `10f4a1ab` / `R2-1c` `d22874a1` / `R2-3` `182b05ce` / `R2-2` `0cc593e1`） |
| 全仓格式、静态检查、V2 架构边界与嵌入 SQL 迁移 | `PASS`（2026-12-07） | `gofmt` 0 违规、`go vet ./...` 通过、`go list std` 架构白名单 0 违规、Go 实际嵌入迁移 `0001..0010`（10 份）单调无重号 |
| UTF-8 索引卫生与隐私凭据门禁 | `PASS`（2026-12-07） | `git ls-files -ci --exclude-standard` = `0`，659 份跟踪文本文件扫描 `0` 敏感命中 |
| 直播协议 Node 子进程离线测试 | `52/52 PASS`（2026-12-07） | `node --test tools/bili-whale/{protocol,sender,gift}.test.mjs` |
| Go 全仓单测、核心竞态与构建 | `PASS`（2026-12-07） | `go test -count=1 ./...`、`go test -race -count=1 ./internal/core/... ./internal/runtime/... ./internal/trace/...`、`go build ./...` 全绿（含 `EF-05` 100/100 稳定通过；干净 Worktree 缺失本机私有 `personas/dafeiyu` 与 `plans/reports` 夹具的 `knowledge`/`personaeval` 用例显式 `SKIP`） |
| 隔离 PG17 + `pgvector` 四库全包集成 | `PASS`（2026-12-07，0 FAIL / 0 SKIP） | `scripts/harness/verify.ps1 -WithPG` 隔离本地 PG17：`adapters/postgres` `9/0`、`internal/app` `102/0`（含 `TestOfflineContinuityPostgresEndToEnd=PASS` 与合成人格回归）、`adapters/bilibili` `5/0`；`worktree-cleanup.ps1` 干净回收 |
| V2 核心链路（事件→场景→注意力→统一上下文→动作账本→回执） | 本地闭环已验证 | fake / httptest / inmem / 隔离 PG17（见 `docs/evidence/v2-refactor/`） |
| 共享自述隔离、直播主动接话与时效、B 站跨天同 UID 连续性 | 本地独立复核通过 | 合成回放 + 隔离 PG17（见 `plans/companion-experience-refactor.md`） |
| B 站直播间受控实发 | 小样本历史验证（2026-11-29） | 单房间 24 条真实回执（含 23 自动投递）、视觉/ASR 各 4 条真实观察 |
| B 站私信/自有作品评论历史补投回查 | 小样本历史验证（2026-12-03） | 少量核实积压会话与评论实投回查通过，不等于全量无人值守验证 |

### 当前已知验证缺口与未验证事项

- **远端 GitHub Actions 与 `golangci-lint` 待首轮远端 PR CI 验证**：本地 PATH 未安装 `golangci-lint`（`verify.ps1` 如实标注 `SKIP-TOOL`），CI 已锁定 `golangci-lint v2.15.0`、4 库 PG17 集成与架构/隐私门禁，将在主人授权推送单一里程碑 PR 后触发远端真跑验收；Docker 后端实际启停/回收路径同样待启用 Docker daemon 时补测。
- **尚未验证（严禁写成已通过）**：
  - B 站真实新私信（含手机已读/手机已回交错）的长期无人值守增量接续；
  - QQ OneBot 真实协议端（NapCat/LLBot）连接、断线补拉与 B 站↔QQ 跨通道身份绑定；
  - 真实多模型切换与长期 7/30 天 V2 成本账单、快照容量增长（`EF-13`/`EF-17`）；
  - `EF-09`（主人已裁决内部离线原因默认限定主人及授权控制面，代码修复排入 Stage 4 Track A）；
  - `internal/gift` 在 Windows 高并发 I/O 下偶发一次 `os.Rename` 锁竞争（`TestFileQuotaReleaseIsCrossInstance`），属既有业务层 Windows 文件系统细节，待后续决定 `internal/gift` 去留时统一处理。

---

## 三、非常规/主程序不可达 Go 包定位台账

> 2026-12-07 逐包核查结果（`internal/account` 与 `internal/metrics` 已在 `R1-4` 确认淘汰移除）：

| 包路径 | 当前定位 | 后续归属 |
|---|---|---|
| `internal/personaeval` | 保留 · 核心离线人格/坏回复/反思/轨迹评测引擎 | 纳入 Harness 离线评测体系与 `CE-01` |
| `internal/core/account` | 保留 · V2 纯领域本地账号状态机 | 待运营控制面恢复时接入 `app/web` |
| `internal/watchdog` | 保留 · 跨平台进程心跳看门狗（含真子进程测试） | 无人值守恢复候选 + 跨项目复用候选 |
| `internal/logview` | 保留 · 只读有界 zap JSON 日志查看 + SSE tail | 运维面板实时日志候选 + 跨项目复用候选 |
| `internal/trace` | 暂留 · 零依赖分阶段追踪 + OTLP/HTTP JSON 导出 | `R2-1` 修复 `EF-05` 后保持绿灯；Stage 3 决定接入 `obs` 或归档 |
| `internal/gift` | 暂留待定 · `tools/bili-whale/gift.mjs` 安全封装与额度账本 | 待主人决定是否启用送礼功能后成对保留或移除 |
| `internal/skills` | 暂留待定 · 本地 `SKILL.md` 解析执行器 | 与仓内 `skills/` 联动评估去留 |

---

## 四、已裁决关键方向（供 Stage 3 Global Planner 整合）

1. **混合 Git 工作流**：Local-first / PR-optional / Milestone-based Delivery，按 `R0–R3` 风险分级独立审查。
2. **EF-09 隐私边界**：内部离线原因默认限定为主人及授权控制面，不允许直接向普通私聊暴露。
3. **QQ 通道优先级**：解除暂缓，列为高优先级候选开发支线，基于当前 V2 `internal/adapters/qq/onebot.go` 重新评估真实缺口。
4. **认知演进融合方向**：保护 R1/R2 全部研究与证据，R2 新发现（`R2-F1`–`R2-F4`）已合流进 `plans/engineering-foundation-backlog.md`；暂以「R1 可验证基线 + R2 目标架构候选」融合方向交由 Stage 3 全局 Roadmap 整合后最终拍板。
