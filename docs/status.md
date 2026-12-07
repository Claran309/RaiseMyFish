# RaiseMyFish · 项目实时状态页（Status）

> **状态**：`Active Ledger` · 最后更新：2026-12-07  
> **当前发布版本**：`v2.0.2`（`master@6ed9237`）  
> **当前工程阶段**：Stage 2.5 · Stable Release Round 3 F3 安全收口完成，待单点增量复审（候选 `v2.0.3-rc.1`；基线 `5c7d2f0d`）

---

## 一、当前阶段与停止边界

- **当前状态**：Stage 1 + Stage 2 主体任务（`R1-1`～`R1-4`、`R2-1`～`R2-3`）与最终收口增量 `R2-4`（`00d55578` 获 Codex 独立审查 `APPROVE`，合入 SHA `c6d37971c118e5052aef739b9aa89ea6114ca5c0`）均已集成至 `rehab/harness-v1`，PR #7 已合入 `master@5c7d2f0d`，远端四项 CI 全绿。
- **Stage 2.5（SR-01）**：Round 1 Reviewer（`1933ade…`）要求修复 F1–F5；Round 2 已关闭 F1/F2/F4/F5、第三方 LICENSE 与 Git/ZIP 失败策略。Round 2 Reviewer（`282426ee8e3931fef7bfad512f480a6346e11e57`）仅保留 F3 阻塞；Round 3 已将临时 PG 清理改为 fail-closed：固定自有进程句柄、CIM/命令行/身份不可用即拒绝强制终止、清理错误非零、删除前逐段 reparse 校验。候选 `v2.0.3-rc.1`，待单点增量复审。**未推送、未合并 `master`、未创建正式 Release、未切换 LIVE、未读取真实人格/记忆/生产库**。
- **后续演进顺序与严格边界**：
  1. Stage 2.5 候选包经独立审查后，由主人决定正式 LIVE 路径、数据复制与切换窗口；正式切换前另做受控生产副本备份/恢复演练。
  2. DSH 接入 Paseo 的独立实验仍按原约定另行开展；未通过前不修改 Sol / Neon 白名单。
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

- **`SKIP-TOOL`（本地未安装工具）与远端棘轮门禁**：宿主机 PATH 当前未安装 `golangci-lint`，`verify.ps1` 如实标注 `SKIP-TOOL`；远端 CI 固定 `golangci-lint v2.15.0` 并保留全部 `.golangci.yml` 规则。EF-18 历史 lint 债按 R2-5 最终远端 `--uniq-by-line=false` 口径统一为 **63 条**（68 → 63，净减 5，新增 0；详见 `plans/engineering-foundation-backlog.md#EF-18`，含 9 处 `gosec` 轻量源码核查结论：本机回环场景无实质高危可利用漏洞）。当前采用**棘轮增量门禁（`--uniq-by-line=false`，按 `(FromLinter, Filename, Text)` 多重集阻断诊断键计数增加）+ 全仓可观测报告**，待 Stage 4 Track A 清零 `EF-18` 后恢复全仓强制 0-issue 门禁；本轮不清债。
- **测试夹具 `SKIP`（干净 Worktree 缺本机私有夹具）**：`internal/knowledge` 与 `internal/personaeval` 中依赖被 `.gitignore` 忽略的本机私有资产（`personas/dafeiyu*`、`plans/reports/*`）的用例在干净 Worktree 中显式执行 `t.Skip`，不计为功能通过；在含本机私有夹具的主目录中可完整执行。
- **远端与可选后端未验证**：
  - GitHub Actions：PR #7 合入后 master push（Run `47692493873`，HEAD `5c7d2f0d`）四项 job（构建 / 单元·协议·竞态 / 格式·静态·架构·隐私 / PG17 集成）全部 `SUCCESS`；Stage 2.5 任务分支尚未推送，远端 CI 未触发；
  - 本机 **Docker PG17 测试后端**（因依赖 WSL2/Docker Desktop 成本高，本地开发已明确优先使用原生 PG17 独立临时集群）尚未完成实际启停与匿名卷回收验证，不得宣称已验证；
  - B 站真实新私信（含手机已读/手机已回交错）的长期无人值守增量接续；
  - QQ OneBot 真实协议端（NapCat/LLBot）连接、断线补拉与 B 站↔QQ 跨通道身份绑定；
  - 真实多模型切换与长期 7/30 天 V2 成本账单、快照容量增长（`EF-13`/`EF-17`）；
  - `EF-09`（内部离线原因限定主人及授权控制面，代码修复排入 Stage 4 Track A）；
  - `internal/gift` 在 Windows 高并发 I/O 下曾偶发一次 `os.Rename` 锁竞争（`TestFileQuotaReleaseIsCrossInstance`），属既有业务层 Windows 文件系统细节，待后续决定 `internal/gift` 去留时统一处理。
- **历史隐私残余（未改写 Git 历史）**：
  - 现役跟踪文件中的非必要历史真实房间号（`docs/evidence/v2-live/companion-live-shadow-run-2026-11-28.md`、测试样例与前端 placeholder）已完成最小范围脱敏并保留原证据与测试语义；
  - 历史 Git 提交对象中仍留存曾被跟踪的 `shots/弹幕归档-2026-11-05.md` 与 `plans/failure-cases.md`（现役索引已清零），按安全红线不擅自重写 Git 历史。

### 2.4 Stage 2.5 稳定版交付（`SR-01`，Round 3 F3 待单点复审）

> 任务分支 `stage2.5/stable-release`、本地提交 SHA 与完整 Diff 见本轮交付说明；候选包仅用于隔离验收，未发布。Round 2 Reviewer：Gemini 4 Neon，Reviewed Commit `282426ee8e3931fef7bfad512f480a6346e11e57`，仅 F3 `REQUEST_CHANGES`；F1/F2/F4/F5、license、Git/ZIP 已 CLOSED。

| 能力 / 维度 | 口径 | 实测环境与结果 |
|---|---|---|
| Windows 可复现打包 | **本地 PASS** | `scripts/build-dist.ps1 -Version v2.0.3-rc.1`：17 个文件（15 payload + MANIFEST/SHA）；`fishd version`/`fishctl version` = `v2.0.3-rc.1`；`RUNTIME.json`、`MANIFEST.json`、`SHA256SUMS` 全通过；含 `tools/bili-whale/LICENSE`；无真实 config/人格/凭据/日志/运行数据 |
| 隔离新安装 | **BLOCKED-ENV（Round 3 安全清理）** | Round 2 功能冒烟曾 PASS；fail-closed 改造后，真实 PG 启停因当前沙箱 CIM/`pg_ctl` 不可用未重跑，需 Reviewer 环境补齐 |
| 升级 / 回滚 | **本地 PASS（合成版本，Round 2）** | `v2.0.3-rc.1` ↔ `v2.0.2-synthetic`；`RUNTIME.json`/直播脚本哈希一致才允许切换；迁移账本仍为 10，合成标记行/文件保持。**不代表真实历史 v2.0.2 二进制兼容；Round 3 安全清理未重跑** |
| F1/F2/F4 回归 | **本地 PASS（Round 2，16/16 功能冒烟）** | fishctl 版本断言；直播脚本哈希篡改/版本切换错配被拒绝；TOML 单引号 + 空监听主机实际健康 + 双引号转义自检 |
| F3 安全收口 | **自测 8 PASS / 1 BLOCKED-ENV** | fail-closed 身份校验；固定自有句柄；半启动仅用自有句柄；身份/CIM 不可用拒绝强制终止；清理失败非零；reparse 拒绝。真实 PG 启停 `BLOCKED-ENV` |
| Reviewer 独立验证（Round 1/2） | **独立 Reviewer 已覆盖** | Round 1 补齐原生 PG17 集成、Node 52、Go 全量单测、竞态、构建及 Harness；Round 2 仅保留 F3；本地 `golangci-lint` 为 `SKIP-TOOL`；远端 CI 未执行 |
| 当前 Worker 沙箱门禁 | **BLOCKED-ENV** | `verify.ps1` 因外置锁在主仓 `.git` 被 `workspace-write` 拒绝；CIM/`pg_ctl stop` 被拒绝，真实 PG 安全启停无法在本沙箱完成；Node 52 因 `spawn EPERM` 未执行；`go test ./...` 未全量执行；Docker 未验证。以上不冒充 PASS |
| 正式切换边界 | **未执行** | 未读取/复制真实 personas、知识库、游标或生产库；未停止或切换 LIVE；未推送/合并 `master`、未创建 Release |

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
