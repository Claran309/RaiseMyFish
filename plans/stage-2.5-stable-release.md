# Stage 2.5 · Stable Release（SR-01）

> **状态**：`Active Ledger` · 基线 `5c7d2f0dc4ed327839def7a02fb9329805110ddc` · 分支 `stage2.5/stable-release`
> **性质**：工程阶段，不对应产品版本号；候选版本 `v2.0.3-rc.1`，最终验收后拟发布 `v2.0.3`。

---

## 一、Task Contract · SR-01

- **基线分支与完整 SHA**：`master @ 5c7d2f0dc4ed327839def7a02fb9329805110ddc`（PR #7 合入后）
- **前置依赖**：Rehab Exit Gate 已通过；PR #7 远端四项 CI 全绿。无其他开发依赖。
- **任务分支 / Worktree / 隔离资源**：`stage2.5/stable-release` / Paseo Worktree `hideous-leopard` / `GOTMPDIR=<worktree>/.worktree-tmp/go` / 原生 PG17 临时集群（端口 `56000..58999`）/ `_test` 库。
- **目标**：
  1. 修复 Windows 可复现打包链路，产出不含私有数据的候选包；Git 或 ZIP 失败必须显式失败。
  2. 修复启动器与环境变量注入；支持合法 TOML 单引号路径、必要转义与空监听主机名；以面板/HTTP 优雅停机为验收口径。
  3. 补齐 `fishd` / `fishctl` 版本注入、`RUNTIME.json`、`MANIFEST.json`、`SHA256SUMS` 与第三方 `tools/bili-whale/LICENSE`。
  4. 在隔离原生 PG17 + 合成人格上完成新安装、升级、回滚验收；版本目录与共享直播脚本必须由 `RUNTIME.json` 校验一致。
  5. 形成可执行的发布/回滚 runbook，并如实记录未验证边界与历史版本兼容性边界。
- **非目标**：
  - 不读取/复制/迁移真实 personas、知识库、游标或生产数据库；不停止或切换 LIVE。
  - 不推送、不合并 `master`、不创建正式 Release、不切换生产版本。
  - 不修复 EF-01~18、不开发 QQ 新功能、不重构认知架构、不启动 Stage 3/4。
  - 不修改模型白名单、Harness 权限规则或系统 ACL；不使用 `danger-full-access`。
  - 不清理 EF-18 的 63 条历史 lint 债；不扩大治理范围。
- **文件所有权（仅允许修改）**：
  - `scripts/build-dist.ps1`（新增）、`scripts/build-dist.sh`（退役）
  - `scripts/dist-start.bat`、`scripts/dist-start.ps1`（新增）、`scripts/dist-README.md`
  - `scripts/dist-smoke.ps1`（新增）、`scripts/dist-smoke-runner.py`（新增，仅测试用）
  - `Makefile`、`paseo.json`
  - `plans/stage-2.5-stable-release.md`（新增）、`plans/README.md`、`docs/00-index.md`
  - `plans/engineering-foundation-backlog.md`（仅 EF-18 计数口径）
  - `docs/runbook.md`、`docs/status.md`、`CHANGELOG.md`
- **风险等级**：`R2`（发布链路、启动链路与隔离运行验收；不涉及认知代码与生产切换）。
- **Review Focus**：
  1. 发布包白名单：不得含 `.env`、`config/fishd.toml`、真实人格/记忆、日志或运行数据；包含第三方 LICENSE 与 `RUNTIME.json`。
  2. 启动器：`.env` 显式加载、密钥不回显、版本指针/路径校验、TOML 单引号/转义/空监听主机名、错误信息可操作。
  3. 版本与清单：`fishd version`、`fishctl version`、`MANIFEST.json`、`RUNTIME.json`、`SHA256SUMS` 与 Git 40 位 SHA 一致。
  4. 隔离与回滚：版本化程序目录、`RUNTIME.json` 与共享直播脚本哈希一致；升级/回滚只切换程序指针，不迁移数据库；身份不明时拒绝强制终止 PG。
  5. 环境边界：所有未执行门禁必须如实标注原因，禁止以 skip 冒充 PASS；合成回滚不得冒充真实历史 v2.0.2 二进制兼容。
- **选定执行配置**：DSH Worker（本轮会话）· R2 · `workspace-write`；未使用 `danger-full-access`。
- **先红后绿要求**：是（启动器 `--env-file` 失败、打包输入缺失均先复现再修复）。
- **必须执行的验证**：
  - `go build ./...`、`go vet ./...`、`gofmt -l cmd internal`。
  - `scripts/build-dist.ps1 -Version v2.0.3-rc.1`（干净包白名单/`fishd`+`fishctl` 版本/`RUNTIME.json`/`SHA256SUMS`/LICENSE 断言）。
  - `scripts/dist-smoke.ps1 -Version v2.0.3-rc.1`（隔离原生 PG17 + 合成人格 + F1–F4 回归 + 合成版本升级/回滚）。
  - 当前沙箱允许的隐私/索引检查；`verify.ps1` 与 Node 52 测试如受沙箱限制，记录真实原因。
- **停止条件与失败处理**：完成本地 Commit、自证与证据汇报即停；同根因失败最多 2 轮；超出授权范围立即上报。

---

## 二、Task Ledger

| Task ID | Branch / Worktree | Owner Files | Dependencies | Risk | Review Focus | Execution Config | Status | Reviewer | Reviewed Commit | Integration Commit | Evidence |
|---|---|---|---|---|---|---|---|---|---|---|---|
| `SR-01` | `stage2.5/stable-release` / Paseo Worktree `hideous-leopard` | 见 Task Contract | `5c7d2f0` | R2 | 包白名单、启动器、版本清单、隔离/回滚、门禁如实性 | DSH Worker · R2 · workspace-write | `in_review`（Round 2 返工完成，待增量复审） | Gemini 4 Neon（Round 1） | `1933adede663a14487084a4a133bdf0102c1f6ff`（Round 1 `REQUEST_CHANGES`） | 待回填 | 17 文件（15 payload）/版本/哈希 PASS；隔离冒烟 16/16 PASS；F1–F5 见 §五 |

---

## 三、验收标准（Exit Criteria）

- **A. 可复现打包**：干净 Worktree 从指定 Commit 生成 ZIP；包内仅白名单文件（含 `RUNTIME.json` 与 `tools/bili-whale/LICENSE`）；`SHA256SUMS` 全部校验通过；Git/ZIP 失败必须显式失败，不产生兜底包。
- **B. 版本标识**：`fishd.exe version` 与 `fishctl.exe version` 均输出 `v2.0.3-rc.1`；`MANIFEST.json` / `RUNTIME.json` 的 commit 与构建基线一致；无 `dev` 残留。
- **C. 新安装**：独立原生 PG17 `_test` 库 + 合成人格；`migrate` 成功且重复执行幂等；`/healthz`、`/readyz`、`/login` 均 `200`；**面板或 HTTP `/api/operator/shutdown` 优雅停机、退出码 `0`、端口释放、资源清理**。Windows `Ctrl+C` 仅人工路径，不宣称已验证其自动化退出码。
- **D. 启动器**：显式加载 `.env`；缺必填变量时清晰失败；不打印密钥；使用 `run -config`；无 `--env-file`；支持 TOML 单引号路径、必要转义与空监听主机名（解析为回环）；校验 `RUNTIME.json` 与直播脚本哈希。
- **E. 升级/回滚**：版本化 `app/<version>` 目录 + `RUNTIME.json` + 共享数据目录；切换指针后同库同数据可启动；迁移账本不变；合成标记文件/标记行不丢失；工具/脚本哈希不匹配时拒绝切换。**本轮仅验证 `v2.0.2-synthetic` 合成版本回滚，不代表真实历史 v2.0.2 二进制兼容。**
- **F. 隐私与包边界**：包内 0 真实人格/记忆/凭据/日志/运行数据；0 真实房间号/UID；Git Diff 隐私预检 0 命中；第三方 `tools/bili-whale/LICENSE` 随包发行。
- **G. 门禁**：当前沙箱允许的构建/静态/冒烟全绿；`verify.ps1`、Node 52、远端 CI 若未执行，逐项记录真实原因与责任边界。

---

## 四、本地验收证据（Round 2，待增量复审）

- **打包**：`scripts/build-dist.ps1 -Version v2.0.3-rc.1` 成功；包内 **17 个文件（15 个 payload + MANIFEST/SHA256SUMS）**；`fishd version` 与 `fishctl version` 均为 `v2.0.3-rc.1`；`RUNTIME.json`、`MANIFEST.json`、`SHA256SUMS` 全部通过；包内 `tools/bili-whale/LICENSE`。
- **隔离冒烟**：`scripts/dist-smoke.ps1 -Version v2.0.3-rc.1` **16/16 PASS**：
  - 候选包/合成回滚包构建、白名单、版本、`RUNTIME.json`、SHA、ZIP 解压；
  - 原生 PG17 临时集群（`_test` 库）启动；`postmaster.pid`、进程路径/启动时间、`data_directory`/port 与 responder 身份校验；
  - 合成人格新安装 `start.bat -CheckOnly`；
  - `migrate` 两次均 `ok`，迁移账本 10 条；
  - `/healthz`、`/readyz`、`/login` 均 `200`；面板/HTTP shutdown 退出码 `0`、端口释放、临时资源清理；
  - `current.txt` 指针与 `-CheckOnly`；
  - TOML 单引号路径 + 空监听主机名实际健康检查；TOML 双引号转义配置自检；
  - 直播脚本哈希不匹配被拒绝；`-SetVersion` 在工具哈希不匹配时拒绝切换；
  - `v2.0.3-rc.1` → `v2.0.2-synthetic` → `v2.0.3-rc.1` 合成版本升级/回滚；迁移账本与合成标记行/文件保持。
- **构建/静态**：`go build ./...`、`go vet ./...` 通过；`gofmt -l cmd internal` 为空；`go test -count=1 ./internal/config ./internal/core/persona` PASS。
- **Reviewer 独立验证（Round 1，非本轮本地声明）**：Gemini 4 Neon 已补齐原生 PG17 集成、Node 52 项测试、Go 全量单测、竞态、构建及 Harness 门禁；本地 `golangci-lint` 为 `SKIP-TOOL`，远端 CI 尚未执行。
- **本轮本地未执行门禁（如实记录）**：
  - `scripts/harness/verify.ps1`：外置锁位于主仓 `.git`，当前 `workspace-write` 沙箱拒绝写入；
  - Node 52 测试：沙箱禁止带管道 stdio 的子进程，`node --test` 报 `spawn EPERM`；
  - `go test ./...` 未全量执行；Docker PG17 后端未验证；
  - 远端 CI 未触发（未推送）；正式 LIVE 切换、真实数据复制、生产库备份/恢复未执行。
- **残余风险**：当前沙箱 `pg_ctl stop` 被拒绝；冒烟仅在核对 PID、`data_directory`、port、可执行文件、启动时间与 `postmaster.pid` 后，对**本测试集群**回退 `Stop-Process`。CIM 命令不可用时记录警告并依赖上述身份校验；身份不明确时拒绝强制终止并保留现场。生产 PostgreSQL 必须使用正常服务控制方式。Windows 控制台 `Ctrl+C` 退出码不作为验收口径；已验证路径为面板/HTTP shutdown（exit 0）。

---

## 五、Round 1 Findings 关闭记录（Reviewer：Gemini 4 Neon · `1933adede663a14487084a4a133bdf0102c1f6ff`）

| Finding | 修复与证据 |
|---|---|
| **F1 fishctl 版本注入及断言** | `build-dist.ps1` 对 `fishd` 与 `fishctl` 同时注入 `-X main.version`；`RUNTIME.json` 记录 `fishctl_sha256`；冒烟断言 `fishctl version == v2.0.3-rc.1`。 |
| **F2 直播脚本路径与版本一致性** | 构建生成 `RUNTIME.json`（fishd/fishctl/4 个 live `.mjs`/第三方 LICENSE 哈希）；启动器与 `-SetVersion` 校验脚本哈希及配置路径覆盖；冒烟验证脚本篡改与切换错配均被拒绝。 |
| **F3 临时 PG 护栏** | 启动后校验 PID、`postmaster.pid`（PID/data_directory/port）、可执行文件、启动时间、psql responder 身份；命令可用时校验 `-D` 唯一匹配；半启动由 finally 清理，身份不明确拒绝强制终止并保留现场；停止前重复校验。 |
| **F4 TOML 单引号/转义/空主机** | `dist-start.ps1` 支持 TOML basic/literal 字符串与必要转义；`addr = ':port'` 解析为回环；冒烟以单引号 persona/脚本路径 + 空主机实际启动并完成健康检查。 |
| **F5 验收契约/边界/台账一致性** | 停机验收改为面板/HTTP shutdown exit 0 + 端口释放/资源清理；EF-18 统一 63；Task Ledger 记录 Round 1 `REQUEST_CHANGES`；合成回滚与真实 v2.0.2 二进制兼容明确分离。 |
| **第三方许可** | `tools/bili-whale/LICENSE` 进入发行包、白名单、`MANIFEST.json`、`SHA256SUMS`、`RUNTIME.json` 与冒烟断言。 |
| **Git/ZIP 失败策略** | Git 缺失/命令失败/非法 SHA/无分支即失败；ZIP 写入或条目校验失败即删除半成品并失败，不再回退 `Compress-Archive`。 |

---

## 六、历史版本兼容性边界

- 本轮升级/回滚使用 `v2.0.2-synthetic`：由**同一提交**构建、仅版本字符串不同；它验证版本指针、共享数据分离、迁移账本与合成标记数据保持，**不证明真实历史 v2.0.2 二进制、旧配置或旧运行目录兼容**。
- 新启动器要求目标版本目录存在 `RUNTIME.json`；真实 v2.0.2 发行包不含该文件，因此不能直接接入新版版本化目录。回滚到真实 v2.0.2 必须使用其原启动器/目录，或另行完成兼容性任务。
- 本轮未新增数据库迁移；基线仍为 `0001..0010`。
