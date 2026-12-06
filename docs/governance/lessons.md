# RaiseMyFish · 工程经验教训与跨项目复用候选（Lessons）

> **状态**：`Active Living Document`
> 记录真实踩坑、可验证根因与防护落点（明确区分「已实施」与「计划中」）；登记可跨项目复用的工程资产候选（**不擅自新建个人级仓库，不将历史实现写死为限制探索的教条**）。

---

## 一、已验证工程教训（Lessons Learned）

### L-001 · 2026-12-07 · Windows PowerShell 5.1 解析无 BOM 的 UTF-8 中文脚本失败
- **现象**：在 CP936 代码页下的 Windows PowerShell 5.1 运行 `scripts/privacy-audit.ps1` 时，中文双引号字符串解析错位并报 `TerminatorExpectedAtEndOfString`。
- **根因**：PowerShell 5.1 在读取 `.ps1` 源码阶段即按本地 ANSI（GBK/CP936）解码无 BOM 文件；运行期设置 `OutputEncoding` 或 `ReadAllText` 只影响执行后的 I/O，无法阻止源码解析失败。
- **防护措施**：`[计划中 · R2-2]` 新建 `scripts/harness/*.ps1` 脚本须保持脚本源码为纯 ASCII（或显式使用 UTF-8 with BOM 并在 PowerShell 5.1 实测通过），同时在运行期对文件读写与标准输出显式指定 UTF-8。

### L-002 · 2026-12-07 · Git 默认八进制转义会遮蔽含中文路径的漏网隐私文件
- **现象**：常规 `git ls-files` 对非 ASCII 路径输出八进制转义，导致路径前缀匹配与 `Test-Path` 跳过或报错，漏检仍在索引中的 `shots/弹幕归档-2026-11-05.md`（417 条记录）及 25 份 `docs/update/*.md` 被忽略文件。
- **根因**：未禁用 `core.quotepath`，且旧 `scripts/privacy-audit.ps1` 报告模式恒返回 `exit 0`。
- **防护措施**：`[已实施于过渡规范 · 计划落脚本 R2-2]` 所有仓库卫生与隐私扫描强制使用 `git -c core.quotepath=false`，同时检查 `git -c core.quotepath=false ls-files -ci --exclude-standard`（仍在索引的忽略文件），扫描异常或有效命中一律返回非零退出码；`[计划中 · R1-3]` 对上述漏网路径执行 `git rm --cached`。

### L-003 · 2026-12-07 · 清理本地目录前必须核查活跃进程与离线测试隐式路径依赖
- **现象**：Stage 0 清理前核查发现：① 本机正从 `tmp/full-tonight/` 与 `data/full-tonight-pg/` 实时运行 LIVE 魔鱼实例；② `internal/personaeval/*_test.go` 有 9 处测试按相对路径读取 `plans/reports/{persona-eval,p0h-cases,persona-v4-preflight}`。
- **根因**：历史部署与离线评测测试隐式依赖了 `.gitignore` 忽略的本地路径。
- **防护措施**：`[已实施于 Stage 0 流程]` 清理任何本地目录前必须先查活跃进程与源码引用；`[计划中 · Stage 2.5]` 将稳定日常运行版迁移至与仓库完全隔离的独立运行目录。

### L-004 · 2026-12-05 · 生产装配加装饰器后，集成测试强转具体类型直接 panic（EF-04）
- **现象**：`app/prod.go` 用 `dmSendGuard` 包装 `dryrun.New()` 后，`internal/app` 与 `internal/adapters/bilibili` 的 PG 集成测试因强转 `.(*dryrun.Sender)` 在设置 `FISH_REFACTOR_DSN` / `FISH_BILI_REPLAY_TEST_DSN` 时直接 panic；无 DSN 的普通单测跳过这些用例掩盖了故障。
- **根因**：测试耦合内部具体类型，且缺乏强制运行的隔离 PG 门禁。
- **防护措施**：`[计划中 · R2-1 / R2-2 / R2-3]` 改为通过可注入的发送观察端口或 PG 账本断言（保留生产 `dmSendGuard`），并将 `adapters/postgres`、`app`、`adapters/bilibili` 隔离 PG17 集成测试纳入本地验证脚本与 CI 必跑项。

### L-005 · 2026-12-05 · 生产不可达的孤儿包也会拖红全仓 `go test ./...`（EF-05）
- **现象**：`internal/trace` 未被 `cmd/fishd` 引用，但其 `TestLocalExportsEndedSpans` 因双 channel `select` 缺少排空屏障，20 次定向运行失败 9 次。
- **根因**：历史包滞留且缺少「保留即维持确定性绿灯、淘汰即及时移除」的治理机制。
- **防护措施**：`[计划中 · R1-4 / R2-1]` 逐包核查不可达 Go 包去留，淘汰已替代废弃包，对保留/暂留的 `internal/trace` 修复 flush 顺序屏障并用 `-count=100` 验证零 flake。

### L-006 · 2026-12-07 · 严禁假设新建 Worktree 会继承主工作区的未提交资产
- **现象**：`git worktree add` 默认从 `HEAD`（或显式指定的 `<commit-ish>`）检出已提交快照，不会带走主工作区未提交修改与未跟踪研究文件。
- **根因**：早期串行会话在主工作区积累了大量未入库文档。
- **防护措施**：`[已实施 · Stage 0]` 启动多 Worktree 协作前先执行仓外冷备份 + 白名单提交锚定基线，确保所有新 Worktree 从包含最新研究基线的统一提交派生。

---

## 二、跨项目复用候选资产（仅供登记参考，不建新仓）

| 候选资产 / 模式 | 本仓位置 | 复用价值与适用边界 |
|---|---|---|
| **隔离数据库名安全护栏** | `internal/adapters/postgres` + `scripts/harness/`（`R2-2`） | 基线迁移强制校验库名含 `_refactor` / `_test`，彻底防止测试误连生产库 |
| **ActionLedger + `unknown` 只读核验状态机** | `internal/core/action/` | 面向不可靠外部平台的幂等外发与启动恢复范式，杜绝盲目重发 |
| **查询层硬隐私隔离 + 金丝雀红队回归** | `internal/core/event/`、`internal/adapters/postgres/`、`internal/app/narrative_privacy_test.go` | 用 SQL/Repository 过滤替代 Prompt 自觉隔离 |
| **零侵入 `go test -overlay` 故障复现探针** | `docs/design/2026-12-05-cognitive-evidence.md`（计划 `R1-2` 归入 `docs/research/`） | 不污染源码即可固化并重跑并发/恢复反例 |
| **独立运维组件（看门狗 / 有界日志 tail）** | `internal/watchdog/`、`internal/logview/` | 零外部依赖的跨平台进程探活与只读 JSONL 日志流查看 |
| **通用角色卡与内容创作技能** | `skills/{csp,dice,foreverse-character-card-skills,white-rice}` | 独立于 Go 工程的人设创作工具包 |
