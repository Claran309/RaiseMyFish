# RaiseMyFish · 项目实时状态页（Status）

> **状态**：`Active Ledger` · 最后更新：2026-12-07  
> **当前发布版本**：`v2.0.2`（`master@6ed9237`）  
> **当前工程阶段**：Repository Rehabilitation 本地收口完成（本地治理集成分支 `rehab/harness-v1`，已通过最终全量原生 PG17 本地验收，待主人确认推送单一里程碑 PR）

---

## 一、当前阶段与停止边界

- **当前状态**：Stage 1 + Stage 2 主体任务（`R1-1`～`R1-4`、`R2-1`～`R2-3`）与最终收口增量 `R2-4`（`00d55578` 获 Codex 独立审查 `APPROVE`，合入 SHA `c6d37971c118e5052aef739b9aa89ea6114ca5c0`）均已集成至 `rehab/harness-v1`（已完整包含 PR #6 的 8 份研究与计划资产），并完成最终全量原生 PG17 本地验收；现待主人审阅确认后推送**单一治理里程碑 PR** 至 `master`。
- **后续演进顺序与严格边界**：
  1. 里程碑 PR 经远端 CI 验收并获主人授权合入 `master` 后，计划先开展独立的 **DSH（DeepSeek Harness）接入 Paseo 实验**（评估其作为经济执行资源池的可行性；实验通过前不修改当前 Sol / Neon 常规模型白名单，当前未安装插件或启动实验）；
  2. 再推进 **Stage 2.5 · Stable Release**（交付与代码仓库及 Paseo 开发环境严格隔离的日常直播稳定版；若 DSH 接入通过则尝试由 DSH 主导打包，遇实际阻塞则回退至独立 DSH 打包方案）；
  3. 随后进入 **Stage 3** 正式启动长期 Global Planner 整合 `plans/roadmap.md`。本阶段**未提前实施** `EF-01~03/06~17` 业务修复、QQ 新功能开发、生产部署或认知架构重构。

---

## 二、已验证 vs 未验证边界（严格区分口径，禁止跨版本外推）

### 2.1 本轮治理交付与审查主体台账（`rehab/harness-v1`）

> 严格区分「独立 Reviewer 审查」与「规划者/初始化者本地验证」：

| 审查 / 验证类别 | 覆盖任务与代表 SHA | 说明 |
|---|---|---|
| **独立 Codex Reviewer 审查 `APPROVE`（已合入 `rehab/harness-v1`）** | `R1-1`（`82abd726`，R3）、`R1-3`（`0523fed3`，R2）、`R1-2`（`3aecdf99`，R2）、`R2-1`（`10f4a1ab`，R2）、`R2-3`（`182b05ce`，R2）、`R2-2`（`0cc593e1`，R2）、`R2-4`（`00d55578`，R2） | 在隔离只读上下文完成，结论绑定 40 位完整 Commit SHA |
| **规划者 / 初始化者本地验证合入（已合入 `rehab/harness-v1`）** | `R1-4`（`32ba391b`，R1 孤儿包移除）、`R2-1b`（`e4e2e612`，R1 私有夹具显式 skip 与合成人格回退）、`R2-1c`（`d22874a1`，R1 依 R2-1 审查建议修正合成人格通道键） | 属 R1 小范围任务，经本地构建/测试与隔离 PG17 实跑后合入（非独立 Reviewer 签发） |

### 2.2 本地 PASS 实证项（验证基线：`rehab/harness-v1 @ c6d37971c118e5052aef739b9aa89ea6114ca5c0`，2026-12-07）

> 注：下表本地全量 PASS 数据实跑自 `R2-4` 合并后集成提交 `c6d37971`（命令：`scripts/harness/verify.ps1 -WithPG -PgBackend local` + `worktree-cleanup.ps1`，总耗时 1m53s，全部退出 `0`）；本台账回填提交仅更新文档状态，未改动任何代码、脚本或迁移。

| 能力 / 维度 | 口径 | 实测环境与数据 |
|---|---|---|
| 格式、静态检查、V2 架构边界与嵌入 SQL 迁移 | **本地 PASS**（`c6d37971`） | `gofmt` 0 违规、`go vet ./...` 通过、`go list std` 架构白名单 0 违规、Go `EmbedFiles` JSON 迁移 `0001..0010`（10 份）单调无重号 |
| UTF-8 索引卫生与隐私凭据门禁 | **本地 PASS**（`c6d37971`） | `git ls-files -ci --exclude-standard` = `0`，659 份跟踪文本文件扫描 `0` 敏感命中，原真实房间号 0 残余 |
| 直播协议 Node 子进程离线测试 | **本地 PASS**（`c6d37971`） | `node --test tools/bili-whale/{protocol,sender,gift}.test.mjs`：**52 PASS / 0 FAIL / 0 SKIP** |
| Go 全仓单测、核心竞态与构建 | **本地 PASS**（`c6d37971`，含明确夹具 SKIP） | `go test -count=1 ./...`、`-race`（`core`/`runtime`/`trace`）、`go build ./...` 全绿；`EF-05` 100/100 PASS + `-race` 60/60 PASS |
| 隔离原生 PG17 + `pgvector` 四库全包集成 | **本地 PASS**（`c6d37971`，0 FAIL / 0 SKIP） | 显式运行 `scripts/harness/verify.ps1 -WithPG -PgBackend local`（`127.0.0.1:57809`）：`adapters/postgres` **9/0/0**、`internal/app` **102/0/0**（含 `TestOfflineContinuityPostgresEndToEnd=PASS`）、`adapters/bilibili` **5/0/0**；`worktree-cleanup.ps1` 退出 `0` |
| V2 核心链路与历史小样本真平台记录 | 历史本地 / 小样本证据 | V2 重构验收（`docs/evidence/v2-refactor/`）、2026-11-29 单房间受控实发 24 条回执、2026-12-03 少量私信/评论补投回查（不等于全量无人值守验证） |

### 2.3 `SKIP-TOOL`、测试夹具 `SKIP`、远端未验证与历史隐私残余（严禁混作 PASS）

- **`SKIP-TOOL`（本地未安装工具）与远端棘轮门禁**：宿主机 PATH 当前未安装 `golangci-lint`，`verify.ps1` 如实标注 `SKIP-TOOL`；远端 CI 固定 `golangci-lint v2.15.0` 并保留全部 `.golangci.yml` 规则，针对 PR #7 首轮全仓扫描剩余的 60 条历史 lint 债（详见 `plans/engineering-foundation-backlog.md#EF-18`，含 9 处 `gosec` 轻量源码核查结论：本机回环场景无实质高危可利用漏洞）采用**棘轮增量门禁（`--uniq-by-line=false`，按 `(FromLinter, Filename, Text)` 多重集阻断诊断键计数增加）+ 全仓可观测报告**，待 Stage 4 Track A 清零 `EF-18` 后恢复全仓强制 0-issue 门禁。
- **测试夹具 `SKIP`（干净 Worktree 缺本机私有夹具）**：`internal/knowledge` 与 `internal/personaeval` 中依赖被 `.gitignore` 忽略的本机私有资产（`personas/dafeiyu*`、`plans/reports/*`）的用例在干净 Worktree 中显式执行 `t.Skip`，不计为功能通过；在含本机私有夹具的主目录中可完整执行。
- **远端与可选后端未验证**：
  - GitHub Actions：PR #7 首轮实跑（Run `#47690104406`）中 `test`、`build`、`integration`（Ubuntu 四库 PG17）已 `SUCCESS`，`lint` 作业的 `gofmt`/`go vet` 已通过、`golangci-lint` 因历史债失败导致架构与隐私步骤被 `skipped`；`R2-5` 已将五步解耦独立执行并接入 `--uniq-by-line=false` 棘轮门禁，待推送完成全量远端 CI 验收；
  - 本机 **Docker PG17 测试后端**（因依赖 WSL2/Docker Desktop 成本高，本地开发已明确优先使用原生 PG17 独立临时集群）尚未完成实际启停与匿名卷回收验证，不得宣称已验证；
  - B 站真实新私信（含手机已读/手机已回交错）的长期无人值守增量接续；
  - QQ OneBot 真实协议端（NapCat/LLBot）连接、断线补拉与 B 站↔QQ 跨通道身份绑定；
  - 真实多模型切换与长期 7/30 天 V2 成本账单、快照容量增长（`EF-13`/`EF-17`）；
  - `EF-09`（内部离线原因限定主人及授权控制面，代码修复排入 Stage 4 Track A）；
  - `internal/gift` 在 Windows 高并发 I/O 下曾偶发一次 `os.Rename` 锁竞争（`TestFileQuotaReleaseIsCrossInstance`），属既有业务层 Windows 文件系统细节，待后续决定 `internal/gift` 去留时统一处理。
- **历史隐私残余（未改写 Git 历史）**：
  - 现役跟踪文件中的非必要历史真实房间号（`docs/evidence/v2-live/companion-live-shadow-run-2026-11-28.md`、测试样例与前端 placeholder）已完成最小范围脱敏并保留原证据与测试语义；
  - 历史 Git 提交对象中仍留存曾被跟踪的 `shots/弹幕归档-2026-11-05.md` 与 `plans/failure-cases.md`（现役索引已清零），按安全红线不擅自重写 Git 历史。

---

## 三、非常规/主程序不可达 Go 包定位台账

> 2026-12-07 逐包核查结果（`internal/account` 与 `internal/metrics` 已在 `R1-4` 确认淘汰移除）：

| 包路径 | 当前定位 | 后续归属 |
|---|---|---|
| `internal/personaeval` | 保留 · 核心离线人格/坏回复/反思/轨迹评测引擎 | 纳入 Harness 离线评测体系与 `CE-01` |
| `internal/core/account` | 保留 · V2 纯领域本地账号状态机 | 待运营控制面恢复时接入 `app/web` |
| `internal/watchdog` | 保留 · 跨平台进程心跳看门狗（含真子进程测试） | 无人值守恢复候选 + 跨项目复用候选 |
| `internal/logview` | 保留 · 只读有界 zap JSON 日志查看 + SSE tail | 运维面板实时日志候选 + 跨项目复用候选 |
| `internal/trace` | 暂留 · 零依赖分阶段追踪 + OTLP/HTTP JSON 导出 | `R2-1` 已修复 `EF-05` 保持绿灯；Stage 3 决定接入 `obs` 或归档 |
| `internal/gift` | 暂留待定 · `tools/bili-whale/gift.mjs` 安全封装与额度账本 | 待主人决定是否启用送礼功能后成对保留或移除 |
| `internal/skills` | 暂留待定 · 本地 `SKILL.md` 解析执行器 | 与仓内 `skills/` 联动评估去留 |

---

## 四、已裁决关键方向（供后续实验、稳定版与 Stage 3 Global Planner 衔接）

1. **混合 Git 工作流与模型无关审查收敛**：Local-first / PR-optional / Milestone-based Delivery，按 `R0–R3` 风险分级、动态 Review Focus 与结构化 Findings 质量标准收敛。
2. **个人算力预留机制**：Codex 与 Gemini 各自独立核算，默认预留 15% 周额度，10% 为最低红线，未经授权不主动消耗保留额度。
3. **生产/开发环境隔离与里程碑发布**：Production 唯一权威库与 Dev/Test 合成库严格隔离，模拟记忆不回流生产；当前稳定版保留现有记忆，历史记忆治理留待新版认知架构；里程碑发布与迁移解耦。
4. **本地数据库验证策略**：本地优先使用原生 PG17 + `pgvector` 独立临时集群，Docker 为可选后端并保留 CI 配置。
5. **DSH 后续独立实验**：本轮治理交付后优先验证 DeepSeek Harness 接入 Paseo（不改当前 Sol/Neon 白名单），再尝试由 DSH 主导稳定版打包（遇阻塞则回退独立 DSH 打包方案）。
6. **业务轨道既定裁决**：`EF-09` 内部离线原因默认限定主人及授权控制面（Stage 4 Track A）；QQ 通道解除暂缓基于 V2 `internal/adapters/qq/onebot.go` 重新评估；认知演进以 R1 基线 + R2 候选交由 Stage 3 全局 Roadmap 整合裁决。
