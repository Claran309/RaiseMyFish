# RaiseMyFish · 工程经验教训与跨项目复用候选（Lessons）

> **状态**：`Active Living Document`
> 记录真实踩坑、可验证根因与防护落点（明确区分「已实施」与「计划中」）；登记可跨项目复用的工程资产候选（**不擅自新建个人级仓库，不将历史实现写死为限制探索的教条**）。

---

## 一、已验证工程教训（Lessons Learned）

### L-001 · 2026-12-07 · Windows PowerShell 5.1 解析无 BOM 的 UTF-8 中文脚本失败
- **现象**：在 CP936 代码页下的 Windows PowerShell 5.1 运行旧 `scripts/privacy-audit.ps1` 时，中文双引号字符串解析错位并报 `TerminatorExpectedAtEndOfString`。
- **根因**：PowerShell 5.1 在读取 `.ps1` 源码阶段即按本地 ANSI（GBK/CP936）解码无 BOM 文件；运行期设置 `OutputEncoding` 或 `ReadAllText` 只影响执行后的 I/O，无法阻止源码解析失败。
- **防护措施**：`[已实施 · R2-2]` 退役旧 `scripts/privacy-audit.ps1`，新建 `scripts/harness/{worktree-init,verify,worktree-cleanup}.ps1` 全部采用纯 ASCII + LF 源码并通过 PowerShell 5.1 AST 零错误校验，运行期通过 `.NET Process` 字节流与显式 UTF-8 编码处理路径和文本。

### L-002 · 2026-12-07 · Git 默认八进制转义会遮蔽含中文路径的漏网隐私文件
- **现象**：常规 `git ls-files` 对非 ASCII 路径输出八进制转义，导致路径前缀匹配与 `Test-Path` 跳过或报错，漏检仍在索引中的 `shots/弹幕归档-2026-11-05.md`（417 条记录）及 25 份 `docs/update/*.md` 被忽略文件。
- **根因**：未禁用 `core.quotepath`，且旧 `scripts/privacy-audit.ps1` 报告模式恒返回 `exit 0`。
- **防护措施**：`[已实施 · R1-3 / R2-2 / R2-3]` 已对 32 个漏网忽略路径执行 `git rm --cached`（索引命中清零）；本地 `scripts/harness/verify.ps1` 对索引卫生与文本扫描均使用 `git -c core.quotepath=false` + `-z` 零字节分隔并按快照各自 `.gitignore` 规则计算命中；`.github/workflows/ci.yml` 对索引卫生使用 `git -c core.quotepath=false ls-files -ci --exclude-standard`、对跟踪文本枚举使用 `git ls-files -z`；两端在扫描异常或有效命中时一律返回非零退出码。

### L-003 · 2026-12-07 · 清理本地目录前必须核查活跃进程与离线测试隐式路径依赖
- **现象**：Stage 0 清理前核查发现：① 本机正从 `tmp/full-tonight/` 与 `data/full-tonight-pg/` 实时运行 LIVE 魔鱼实例；② `internal/personaeval/*_test.go` 有 9 处测试按相对路径读取 `plans/reports/{persona-eval,p0h-cases,persona-v4-preflight}`。
- **根因**：历史部署与离线评测测试隐式依赖了 `.gitignore` 忽略的本地路径。
- **防护措施**：`[已实施 · Stage 0 / R2-1b]` 清理任何本地目录前必须先查活跃进程与源码引用，且干净 Worktree 缺失本机私有夹具时测试显式 `t.Skip` 而非隐蔽失败；`[计划中 · Stage 2.5]` 将稳定日常运行版迁移至与代码仓库及 Paseo Worktree 完全隔离的独立运行目录。

### L-004 · 2026-12-05 · 生产装配加装饰器后，集成测试强转具体类型直接 panic（EF-04）
- **现象**：`app/prod.go` 用 `dmSendGuard` 包装 `dryrun.New()` 后，`internal/app` 与 `internal/adapters/bilibili` 的 PG 集成测试因强转 `.(*dryrun.Sender)` 在设置 `FISH_REFACTOR_DSN` / `FISH_BILI_REPLAY_TEST_DSN` 时直接 panic；无 DSN 的普通单测跳过这些用例掩盖了故障。
- **根因**：测试耦合内部具体类型，且缺乏强制运行的隔离 PG 门禁。
- **防护措施**：`[已实施 · R2-1 / R2-1c / R2-2 / R2-3]` 保留生产 `dmSendGuard` 装配并改用只读统计快照与独立 schema 隔离；本地 `verify.ps1 -WithPG` 与 CI 均将 `adapters/postgres`、`internal/app`（含 `FISH_CONTINUITY_TEST_DSN`）与 `adapters/bilibili` 四库隔离 PG17 集成纳入必跑验证。

### L-005 · 2026-12-05 · 生产不可达的孤儿包也会拖红全仓 `go test ./...`（EF-05）
- **现象**：`internal/trace` 未被 `cmd/fishd` 引用，但其 `TestLocalExportsEndedSpans` 因双 channel `select` 缺少排空屏障，20 次定向运行失败 9 次。
- **根因**：历史包滞留且缺少「保留即维持确定性绿灯、淘汰即及时移除」的治理机制。
- **防护措施**：`[已实施 · R1-4 / R2-1]` 已逐包核查不可达 Go 包去留，淘汰移除 `internal/account` 与 `internal/metrics`，并为暂留的 `internal/trace` 修复 flush 排空屏障与 `Close()` 收口（100/100 + `-race` 验证零 flake）。

### L-006 · 2026-12-07 · 严禁假设新建 Worktree 会继承主工作区的未提交资产
- **现象**：`git worktree add` 默认从 `HEAD`（或显式指定的 `<commit-ish>`）检出已提交快照，不会带走主工作区未提交修改与未跟踪研究文件。
- **根因**：早期串行会话在主工作区积累了大量未入库文档。
- **防护措施**：`[已实施 · Stage 0]` 启动多 Worktree 协作前先执行仓外冷备份 + 白名单提交锚定基线，确保所有新 Worktree 从包含最新研究基线的统一提交派生。

### L-007 · 2026-12-07 · 审查轮数较多不必然意味着过度审查，应以缺陷实质价值与收敛归因判断
- **现象**：`R2-2`（Worktree 隔离 Harness 脚本）在独立审查中经历了多轮迭代，每轮均由审查者以最小反例揭露出真实边界缺陷（原生 PG 进程 `SafeHandle` 钉住与重复 `-D` 解析、PowerShell 5.1 单元素 `HashSet` 展开导致差集子串误抵消、Docker 模板内层双引号被剥、外置锁覆盖初始化与删除等）。
- **根因**：Windows PowerShell 5.1 与进程生命周期控制本身存在大量隐蔽边界；若仅凭“轮数偏多”机械截停审查，上述实质 P0/P1 风险将直接漏入基础设施层。
- **防护措施**：`[已实施 · R2-4 收口规范]` 在 `AGENTS.md`、`harness-playbook.md` 与 `rmf-{planner,worker,reviewer,integrator}` Skills 中建立模型无关的审查焦点与收敛机制：不设机械轮数或 Findings 数量上限，而是依据 Findings 的实际价值、修复质量、既定 DoD 及四类不收敛归因（缺陷复杂 / 修复引入回归 / 契约不清 / 范围无依据扩张）判断是否收敛。

---

## 二、跨项目复用候选资产（仅供登记参考，不建新仓）

| 候选资产 / 模式 | 本仓位置 | 复用价值与适用边界 |
|---|---|---|
| **隔离数据库名纵深护栏 + 进程所有权校验** | `internal/adapters/postgres` + `scripts/harness/` | 基线迁移校验库名含 `_refactor` / `_test`，属于降低测试误连生产库风险的纵深防御之一（不可单独宣称彻底杜绝误连），须与环境变量清空、端口与 `data_directory` 就绪校验、原生进程 `SafeHandle` 及唯一 `-D` 路径核验共同生效 |
| **ActionLedger + `unknown` 只读核验状态机** | `internal/core/action/` | 面向不可靠外部平台的幂等外发与启动恢复范式，杜绝盲目重发 |
| **查询层硬隐私隔离 + 金丝雀红队回归** | `internal/core/event/`、`internal/adapters/postgres/`、`internal/app/narrative_privacy_test.go` | 用 SQL/Repository 过滤替代 Prompt 自觉隔离 |
| **零侵入 `go test -overlay` 故障复现探针** | `docs/research/2026-12-05-cognitive-evidence.md` | 不污染源码即可固化并重跑并发/恢复反例 |
| **独立运维组件（看门狗 / 有界日志 tail）** | `internal/watchdog/`、`internal/logview/` | 零外部依赖的跨平台进程探活与只读 JSONL 日志流查看 |
| **通用角色卡与内容创作技能** | `skills/{csp,dice,foreverse-character-card-skills,white-rice}` | 独立于 Go 工程的人设创作工具包 |
