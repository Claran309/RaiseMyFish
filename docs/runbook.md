# 运行手册 v2

## 1. 前置

- Go 1.25+
- PostgreSQL 17 + pgvector + pg_trgm
- Node（仅直播通道）
- 一个名字包含 `_refactor` / `_test` 的数据库

## 2. 初始化

```powershell
$env:FISH_REFACTOR_DSN = "postgres://user@127.0.0.1:5432/fish_refactor?sslmode=disable"
go run ./cmd/fishd migrate -config config/fishd.toml
```

## 3. 启动

```powershell
$env:FISH_OPERATOR_TOKEN = "change-me"
go run ./cmd/fishd run -config config/fishd.toml
```

面板：`http://127.0.0.1:8090`

健康：

```powershell
Invoke-WebRequest http://127.0.0.1:8090/healthz
Invoke-WebRequest http://127.0.0.1:8090/readyz
```

启动顺序：

1. 打开 PG 并执行 readiness；
2. `Room.WarmRecent` 恢复活跃场景；
3. 开启 presence、job runner、通道监督器与 Web；
4. 最后进入 attention tick。

启动时还会：

5. `Attention.RecoverPending` 把崩溃遗留的 open/claimed 机会放回 retry_wait；
6. `Dispatcher.Resume` 核验 sending/unknown 动作并处理到期 retry_wait；
7. 若 `[watch].auto_start=true`，后台感知 supervisor 立即跑一次，再按间隔运行。

warm 默认只扫描最近 72 小时/最多 32 个优先线程，单线程最多补 500 个快照后事件；
带未结问题/承诺的线程优先。单个损坏快照只记录并跳过，数据库顶层错误则启动失败。

## 4. 日常操作

```powershell
fishctl status
fishctl pause "维护"
fishctl resume
fishctl ask "你昨天为什么没上线"
fishctl explain <snapshot-id>
fishctl growth
fishctl growth-approve <growth-id> "证据充分"
```

### 旧数据导入

```powershell
$env:FISH_LEGACY_DSN = "postgres://readonly@legacy/raisemyfish"
go run ./cmd/fishd -config config/fishd.toml import-legacy -dry-run -report state/legacy-import-report.json
# 审核报告后去掉 -dry-run 执行正式导入
```

低质量/一次性/玩笑/无证据条目只记 quarantine；不把 JSON 原文、完整私信或凭据写入公开表。

## 5. 故障

### DB 断开

主循环 `ready` 默认每 30 秒 Ping。失败时进程返回错误退出；`deployment/docker-compose.yml`
使用 `restart: unless-stopped`，非 Docker 部署必须由 systemd/Windows Service/`fishwatchdog`
等外部 supervisor 拉起。不要声称进程内自愈。重启后：

- 事件日志仍在；
- 场景可从事件重建；
- 已 acked 动作不重发；
- 停留在 sending 的动作只核验，不盲目重发。

### LLM 超时

单次机会进入原机会的 `retry_wait`，按指数退避重试；达到上限进 `dead`。
错误计数与日志只记安全错误码，不记 prompt。直接 @ 的 mustReply 不应被一次失败吞掉。

### 平台 429/500

可确认未发送的发送失败进入 action retry_wait；结果未知进入 action unknown，
只核验/人工处理，不会因为“可能已发”而盲目重投。面板 `/api/actions?status=unknown`
与 `/api/status` 可见。

### 单通道持续失败

每个通道有独立监督器：`Start` 失败只把该通道标为 `degraded`，指数退避（1s → 30s）
重连，并写 `channel_failed` 审计；恢复后写 `channel_recovered`。其他通道与主进程继续运行。

### 向量不可用

Memory search 降级，ContextSnapshot 带 `degraded=true`；
称呼、边界、承诺仍从 self ledger 直出。

### 凭据失效

通道健康变为 degraded/offline；凭据永不写日志。重新注入环境变量或文件后重启。

账号状态机支持本地 `logged_out → logging_in → active → expired/risk_control → reauth`
与有界健康事件，但真实扫码、验证码、token 刷新尚未联调；不得把 fake 测试当成真实登录。

### 异步任务积压

- `memory.embedding` 失败可重试，最终进死信；
- `memory.summary` 的模型失败保留确定性日摘要；
- `self.reflection` 失败保留旧叙事；
- `memory.cleanup` 只做有界 sweep；
- 不保留无消费者的 outbox；外发一致性由 ActionLedger + job/dead_letter 承担。

### ReAct 工具失败

- 工具失败不终止回复；保留已成功 Evidence，降级单步生成。
- 工具循环最多 3 步、15 秒；超限/解析失败降级。
- 写/外发工具不能在只读循环内执行，必须走 Operator 审批。
- Reflection 失败保留原稿；延迟与 token 写 metrics。

### 看播/ASR

`[watch]` 默认 `enabled=true`、`auto_start=true`。不想看播时显式关闭。启用后：

- 后台 supervisor 按 `interval_seconds` 主动录制/抽帧/视觉/ASR；
- `Observation.StreamID` 保留数字房间号，`Observation.ThreadID` 固定映射为
  `live:<room>`；`/api/status` 与 `/api/overview` 会同时返回两者；
- 视觉和音频分别产出 Observation；未配置 ASR 时允许视觉-only，视觉关闭时允许音频-only；
- Context 只注入最近摘要，原始帧不进 prompt；
- 视觉/ASR 都失败时不声称看到/听到，文本回复照常；
- 失败有退避、指标和 `/api/status` 的 running/degraded/disabled 状态；
- room/cookie 缺失只使 watch degraded，不阻断私信/评论/QQ；
- 凭据只来自显式环境变量或文件。

`watch_stream` 只看画面，`transcribe_audio` 只听音频；工具预算覆盖
`watch.seconds + vision_timeout + asr_timeout`，不使用旧 6 秒常量。

### 机会/动作死信

```powershell
# 状态概览（含 retry/dead/unknown/watch）
Invoke-WebRequest http://127.0.0.1:8090/api/status

# 只看动作未知
Invoke-WebRequest "http://127.0.0.1:8090/api/actions?status=unknown"
```

dead/unknown 不能静默删除；先核对平台回执与账本，再决定人工补发或关闭。

### 长期运行内存

线程 actor 默认空闲 30 分钟后安全淘汰；用户锁默认空闲 15 分钟后回收。
有引用、排队中或正在处理的 actor/锁不会被删除，重新进入会从持久化场景恢复。

## 6. 备份/恢复

- 备份 PG；
- pgvector 索引可从文本与 embedding 重建；
- 恢复后先跑 `migrate` 再起服务；
- 不做跨旧 schema 的自动迁移。

## 7. 关闭

发送 SIGINT。进程：

1. 停止接收新机会；
2. 等待 worker 有界排空；
3. 关闭通道与 Web；
4. 写 presence shutdown 区间；
5. 释放数据库连接。

> Stage 2.5 稳定版验收使用面板或 HTTP `/api/operator/shutdown` 的优雅停机（退出码 0、端口释放、资源清理）。Windows 控制台 `Ctrl+C` 保留为人工操作路径，本轮不宣称已验证其自动化退出码。

---

## 8. 稳定版打包、隔离验收与回滚（Stage 2.5 / SR-01）

> 本节只使用隔离原生 PG17 与合成数据。正式 LIVE 路径、真实人格/记忆/游标和生产库切换必须另行获得主人授权，不在本流程内自动执行。

### 8.1 打包

```powershell
# 推荐：Windows 原生脚本
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/build-dist.ps1 -Version v2.0.3-rc.1

# 或 Makefile（Windows）
make dist VERSION=v2.0.3-rc.1
```

输出：

- `dist/RaiseMyFish-v2.0.3-rc.1-windows-amd64/`
- `dist/RaiseMyFish-v2.0.3-rc.1-windows-amd64.zip`
- 包内 `RUNTIME.json`（版本/Commit/fishd/fishctl/直播脚本/第三方 LICENSE 哈希）、`MANIFEST.json`（版本、Git Commit、工具链、文件哈希）与 `SHA256SUMS`

包内只允许运行白名单：`fishd.exe`、`fishctl.exe`、示例配置、`.env.example`、启动器、运行所需 `tools/bili-whale/*.mjs` 与 `tools/bili-whale/LICENSE`、README/LICENSE、`personas/README.md`、`RUNTIME.json` 以及清单文件。**禁止**打入 `config/fishd.toml`、`.env`、真实人格/记忆、Cookie/Token、日志、`data/`、`state/`、`tmp/`。

Git 缺失、`rev-parse`/`status` 失败、非法 Commit SHA 或工作树不干净（未显式 `-AllowDirty`）时打包器必须失败；ZIP 写入或条目校验失败时删除半成品并失败，不生成兜底包。

### 8.2 隔离验收

```powershell
# 安全状态机 mock 回归（不启动真实 PG，可在受限沙箱运行）
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/dist-smoke.ps1 -SecuritySelfTest

# 真实隔离 PG17 全链路（需要可用的 CIM 与 pg_ctl）
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/dist-smoke.ps1 -Version v2.0.3-rc.1
```

前置：原生 PostgreSQL 17 二进制、Python 3（仅测试脚本）、Node 24（运行时依赖；本冒烟不启动真实平台通道）。脚本会：

1. 从当前工作树构建候选包并校验白名单、`fishd`/`fishctl` 版本、`RUNTIME.json`、`SHA256SUMS`；
2. 启动本机隔离 PG17 临时集群（库名含 `_test`，不连接生产库），校验 `postmaster.pid`、`data_directory`/port、进程路径/启动时间、CIM 命令行与 responder 身份；
3. 用最小合成人格完成新安装、`migrate` 幂等、`/healthz`、`/readyz`、`/login`，以面板/HTTP shutdown 验收退出码 0、端口释放与资源清理；
4. 验证 TOML 单引号路径、空监听主机名、直播脚本哈希不匹配拒绝、`-SetVersion` 工具错配拒绝；
5. 在版本化目录中切换 `v2.0.3-rc.1` → `v2.0.2-synthetic` → `v2.0.3-rc.1`，校验迁移账本与合成标记数据不丢失；
6. 结束后停止并清理临时集群；失败或身份不明确时保留目录/现场供排查。

真实 PG 清理采用 fail-closed：保留 `Start-Process -PassThru` 的自有进程句柄；CIM/命令行/可执行文件/启动时间/`postmaster.pid` 任一不可用或不匹配即 `unverified`，**拒绝任何强制终止**并保留现场；`owned_running` 只用 `pg_ctl stop`/`status`/`immediate stop`，失败即清理错误；仅 `no_pidfile` 半启动允许对自有句柄 `Kill()`。清理错误通过非零退出码返回，不允许 `try` 内提前 `exit 0` 掩盖。递归删除前校验完整路径并逐段拒绝 reparse point。

当前 Worker 沙箱 CIM 与 `pg_ctl stop` 均不可用，真实 PG 启停标记 `BLOCKED-ENV`；`-SecuritySelfTest` 以 mock CIM/`pg_ctl` 和受控 dummy 进程覆盖正常停、半启动、身份不一致、CIM 不可用、清理失败非零与 reparse 拒绝。Windows `Ctrl+C` 退出码不作为验收口径。

### 8.3 稳定运行目录

```text
<稳定根>/
  app/<version>/fishd.exe
  app/<version>/fishctl.exe
  app/<version>/RUNTIME.json
  tools/bili-whale/            # 与当前版本 RUNTIME.json 匹配的共享运行资产
  config/fishd.toml
  current.txt
  personas/
  data/  logs/  state/  tmp/
  start.bat  start.ps1
```

- `current.txt` 只保存版本目录名；`start.ps1 -SetVersion <version>` 切换。
- 启动器先加载 `.env`，校验 `RUNTIME.json`（fishd/fishctl/直播脚本/第三方 LICENSE 哈希）、配置、人格五件套与必需环境变量，最后以 `run -config` 启动。
- `RUNTIME.json` 与 `tools/bili-whale` 必须来自同一发行包；共享直播脚本哈希不匹配或配置路径未被当前版本清单覆盖时，启动/切换必须失败。
- 程序目录与共享数据目录分离；升级/回滚不复制或迁移数据库。

### 8.4 升级与回滚

1. 将新版本的 `fishd.exe`、`fishctl.exe`、`RUNTIME.json` 放入 `app/<new-version>/`；把同一发行包的 `tools/bili-whale` 同步到稳定根；保留旧版本目录与旧运行数据。
2. 正式切换前先停止旧实例，确保单写单发。
3. `start.ps1 -SetVersion <new-version>`（会先校验目标版本 `RUNTIME.json` 与当前共享工具哈希一致），再 `start.ps1 -CheckOnly`，最后启动。
4. 回滚：停止新实例，恢复旧版本匹配的 `tools/bili-whale`，`start.ps1 -SetVersion <old-version>`，启动旧版本；同库同数据，不执行 down migration。
5. 当前迁移基线为 `0001..0010`；Stage 2.5 不新增迁移。
6. **兼容性边界**：本轮 `v2.0.2-synthetic` 由同一提交构建，仅验证版本指针/数据分离，不证明真实历史 v2.0.2 二进制或旧运行目录兼容；真实 v2.0.2 不含 `RUNTIME.json`，回滚到真实旧版必须使用其原启动器/目录或另立兼容性任务。

### 8.5 数据保护与正式切换前置

- 真实人格/知识/游标采用**复制而非移动**进入稳定根，原目录保留作为回滚；必须主人授权。
- 正式切换前在生产库的受控副本上做 `pg_dump`/恢复演练与完整性校验；不得在开发/测试中直连生产库。
- 切换窗口必须确认旧实例停止、只有新实例拥有平台外发与生产库写权限。
- 本仓库本轮只验证合成数据；真实迁移、正式切换与回滚演练由主人在授权环境执行。

### 8.6 本轮未验证边界

- 独立 Reviewer（Gemini 4 Neon）Round 1 已在授权环境补齐原生 PG17 集成、Node 52 项测试、Go 全量单测、竞态、构建及 Harness 门禁；Round 2 仅保留 F3；本地 `golangci-lint` 为 `SKIP-TOOL`，远端 CI 尚未执行。
- 当前 Worker 沙箱内全量 `verify.ps1` 因 Worktree Harness 外置锁被拒绝而未执行；Node 52 测试因 `spawn EPERM` 未执行；`go test ./...` 未全量执行。这些是沙箱边界，不得算作本地 PASS。
- F3 fail-closed 改造后，真实 PG 正常启动/停止需要可用的 CIM 与 `pg_ctl`；当前沙箱两者均不可用，真实 PG 集成标记 `BLOCKED-ENV`，必须由 Reviewer 在具备权限的环境重跑。mock 自测不替代真实集成 PASS。
- Docker PG17 后端未验证；正式 LIVE 切换、真实人格/记忆、生产库备份与恢复未执行。
- 真实历史 v2.0.2 二进制兼容性未验证；本轮仅验证 `v2.0.2-synthetic` 合成版本回滚。
- 远端 CI 需在任务分支推送后验证；未经授权不推送。
