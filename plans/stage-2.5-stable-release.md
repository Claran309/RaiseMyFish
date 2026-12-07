# Stage 2.5 · Stable Release（SR-01）

> **状态**：`Active Ledger` · 基线 `5c7d2f0dc4ed327839def7a02fb9329805110ddc` · 分支 `stage2.5/stable-release`
> **性质**：工程阶段，不对应产品版本号；候选版本 `v2.0.3-rc.1`，最终验收后拟发布 `v2.0.3`。

---

## 一、Task Contract · SR-01

- **基线分支与完整 SHA**：`master @ 5c7d2f0dc4ed327839def7a02fb9329805110ddc`（PR #7 合入后）
- **前置依赖**：Rehab Exit Gate 已通过；PR #7 远端四项 CI 全绿。无其他开发依赖。
- **任务分支 / Worktree / 隔离资源**：`stage2.5/stable-release` / Paseo Worktree `hideous-leopard` / `GOTMPDIR=<worktree>/.worktree-tmp/go` / 原生 PG17 临时集群（端口 `56000..58999`）/ `_test` 库。
- **目标**：
  1. 修复 Windows 可复现打包链路，产出不含私有数据的候选包。
  2. 修复启动器与环境变量注入，使新安装可完成迁移、启动、健康检查与优雅停止。
  3. 补齐合法运行资产、版本标识、`MANIFEST.json` 与 `SHA256SUMS`。
  4. 在隔离原生 PG17 + 合成人格上完成新安装、升级、回滚验收。
  5. 形成可执行的发布/回滚 runbook，并如实记录未验证边界。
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
  - `docs/runbook.md`、`docs/status.md`、`CHANGELOG.md`
- **风险等级**：`R2`（发布链路、启动链路与隔离运行验收；不涉及认知代码与生产切换）。
- **Review Focus**：
  1. 发布包白名单：不得含 `.env`、`config/fishd.toml`、真实人格/记忆、日志或运行数据。
  2. 启动器：`.env` 显式加载、密钥不回显、版本指针/路径校验、错误信息可操作。
  3. 版本与清单：`fishd version`、`MANIFEST.json`、`SHA256SUMS` 与 Git 40 位 SHA 一致。
  4. 隔离与回滚：版本化程序目录与共享数据目录分离；升级/回滚只切换程序指针，不迁移数据库。
  5. 环境边界：所有未执行门禁必须如实标注原因，禁止以 skip 冒充 PASS。
- **选定执行配置**：DSH Worker（本轮会话）· R2 · `workspace-write`；未使用 `danger-full-access`。
- **先红后绿要求**：是（启动器 `--env-file` 失败、打包输入缺失均先复现再修复）。
- **必须执行的验证**：
  - `go build ./...`、`go vet ./...`、`gofmt -l cmd internal`。
  - `scripts/build-dist.ps1 -Version v2.0.3-rc.1`（干净包白名单/版本/哈希断言）。
  - `scripts/dist-smoke.ps1 -Version v2.0.3-rc.1`（隔离原生 PG17 + 合成人格 + 升级/回滚）。
  - 当前沙箱允许的隐私/索引检查；`verify.ps1` 与 Node 52 测试如受沙箱限制，记录真实原因。
- **停止条件与失败处理**：完成本地 Commit、自证与证据汇报即停；同根因失败最多 2 轮；超出授权范围立即上报。

---

## 二、Task Ledger

| Task ID | Branch / Worktree | Owner Files | Dependencies | Risk | Review Focus | Execution Config | Status | Reviewer | Reviewed Commit | Integration Commit | Evidence |
|---|---|---|---|---|---|---|---|---|---|---|---|
| `SR-01` | `stage2.5/stable-release` / Paseo Worktree `hideous-leopard` | 见 Task Contract | `5c7d2f0` | R2 | 包白名单、启动器、版本清单、隔离/回滚、门禁如实性 | DSH Worker · R2 · workspace-write | `in_review` | 待独立 Reviewer | 待回填 | 待回填 | 打包 15 文件/版本/哈希 PASS；隔离冒烟 12/12 PASS；未执行门禁见 §四 |

---

## 三、验收标准（Exit Criteria）

- **A. 可复现打包**：干净 Worktree 从指定 Commit 生成 ZIP；包内仅白名单文件；`SHA256SUMS` 全部校验通过。
- **B. 版本标识**：`fishd.exe version` 输出 `v2.0.3-rc.1`；`MANIFEST.json` 的 commit 与构建基线一致；无 `dev` 残留。
- **C. 新安装**：独立原生 PG17 `_test` 库 + 合成人格；`migrate` 成功且重复执行幂等；`/healthz`、`/readyz`、面板均 `200`；Ctrl+C 优雅退出码 `0`。
- **D. 启动器**：显式加载 `.env`；缺必填变量时清晰失败；不打印密钥；使用 `run -config`；无 `--env-file`。
- **E. 升级/回滚**：版本化 `app/<version>` 目录 + 共享数据目录；切换指针后同库同数据可启动；迁移账本不变；合成标记文件/标记行不丢失。
- **F. 隐私与包边界**：包内 0 真实人格/记忆/凭据/日志/运行数据；0 真实房间号/UID；Git Diff 隐私预检 0 命中。
- **G. 门禁**：当前沙箱允许的构建/静态/冒烟全绿；`verify.ps1`、Node 52、远端 CI 若未执行，逐项记录真实原因与责任边界。

---

## 四、本地验收证据（待独立 Reviewer 复核）

- **打包**：`scripts/build-dist.ps1 -Version v2.0.3-rc.1` 成功；包内 15 个白名单文件；`fishd version` = `v2.0.3-rc.1`；`SHA256SUMS` 全部通过；`MANIFEST.json` 含 40 位 Git Commit。
- **隔离冒烟**：`scripts/dist-smoke.ps1 -Version v2.0.3-rc.1` **12/12 PASS**：
  - 候选包/回滚包构建、白名单、版本、SHA、ZIP 解压；
  - 原生 PG17 临时集群（`_test` 库）启动；
  - 合成人格新安装 `start.bat -CheckOnly`；
  - `migrate` 两次均 `ok`，迁移账本 10 条；
  - `/healthz`、`/readyz`、`/login` 均 `200`，运营端 shutdown 退出码 `0`；
  - `current.txt` 指针与 `-CheckOnly`；
  - `v2.0.3-rc.1` → `v2.0.2-synthetic` → `v2.0.3-rc.1` 升级/回滚；迁移账本与合成标记行/文件保持。
- **构建/静态**：`go build ./...`、`go vet ./...` 通过；`gofmt -l cmd internal` 为空（本轮无 Go 源码改动）。
- **未执行门禁（如实记录）**：
  - `scripts/harness/verify.ps1`：Harness 外置锁位于主仓 `.git`，当前 `workspace-write` 沙箱拒绝写入，命令在锁获取阶段失败；
  - Node 52 测试：沙箱禁止带管道 stdio 的子进程，`node --test` 报 `spawn EPERM`；
  - `go test ./...` 未全量执行；Docker PG17 后端未验证；
  - 远端 CI 未触发（未推送）；正式 LIVE 切换、真实数据复制、生产库备份/恢复未执行。
- **残余风险**：`pg_ctl stop` 在当前沙箱被拒绝，冒烟脚本仅对本测试集群在核对 `postmaster.pid`/进程路径后回退 `Stop-Process`；生产 PostgreSQL 必须使用正常服务控制方式。Windows 控制台 `Ctrl+C` 的退出码未作为验收口径；本冒烟以面板/HTTP 优雅停机（exit 0）为准。
