# RaiseMyFish · 工程经验教训与跨项目复用候选（Lessons）

> **状态**：`Active Living Document`  
> 记录真实踩坑、可验证根因与自动化防护落点；登记可跨项目复用的工程模式候选（**不擅自新建个人级仓库，不将历史参考写死为限制探索的教条**）。

---

## 一、已验证工程教训（Lessons Learned）

### L-001 · 2026-12-07 · Windows PowerShell 5.1 解析无 BOM 的 UTF-8 中文脚本失败
- **现象**：运行 `scripts/privacy-audit.ps1` 时，PowerShell 5.1 按系统默认 GBK 解码导致中文字符串闭合丢失并报语法解析错误。
- **根因**：Windows PowerShell 5.1 对无 UTF-8 BOM 的 `.ps1` 文件按本地 ANSI 代码页读取。
- **防护措施**：新建 `scripts/harness/*.ps1` 脚本在关键日志/语法处保持纯 ASCII 关键结构或显式处理 UTF-8 I/O（`[Console]::OutputEncoding = [Text.Encoding]::UTF8` / `[IO.File]::ReadAllText(..., UTF8)`），并在 Windows PowerShell 5.1 下实测通过。

### L-002 · 2026-12-07 · Git 默认八进制转义会遮蔽含中文路径的漏网隐私文件
- **现象**：常规 `git ls-files` 对中文路径输出八进制转义（如 `"shots/\345\274\271..."`），导致普通脚本 `Test-Path` 抛非法路径异常而漏检 `shots/弹幕归档-2026-11-05.md` 与 `docs/update/*`（25 份仍在索引的被忽略文件）。
- **根因**：未设置 `git -c core.quotepath=false` 导致路径无法直接交由文件系统检查。
- **防护措施**：所有隐私与仓库卫生脚本强制使用 `git -c core.quotepath=false ls-files`，并把「命中 `.gitignore` 却仍在索引」纳入自动失败门禁。

### L-003 · 2026-12-07 · 清理本地目录前必须核查活跃进程与离线测试隐式路径依赖
- **现象**：Stage 0 清理前核查发现：① `tmp/full-tonight/` 与 `data/full-tonight-pg/` 正在实时运行 LIVE 魔鱼实例；② `internal/personaeval/*_test.go` 有 9 处测试直接按相对路径读取 `plans/reports/{persona-eval,p0h-cases,persona-v4-preflight}`。
- **根因**：历史部署与离线测试依赖了被 `.gitignore` 忽略的本地路径。
- **防护措施**：任何清理操作前必须先跑活跃进程检查 + 源码路径引用扫描；Stage 2.5 将正式稳定版迁入与仓库完全隔离的独立运行目录。

### L-004 · 2026-12-05 · 生产装配加装饰器后，集成测试对具体类型做强转会直接 panic（EF-04）
- **现象**：`app/prod.go` 用 `dmSendGuard` 包装 `dryrun.Sender` 后，3 处 PG 集成测试因强转 `.(*dryrun.Sender)` 在启用 `FISH_REFACTOR_DSN` 时直接 panic，而无 DSN 的全仓单测跳过这些用例掩盖了故障。
- **根因**：测试耦合了内部具体类型，且缺隔离 PG 自动门禁。
- **防护措施**：通过显式可注入的发送观察端口（或查询 PG `delivery_attempt`/`receipt` 账本）验证发送行为，不剥离生产 guard；CI 与本地验证脚本必跑隔离 PG17 集成套件。

### L-005 · 2026-12-05 · 生产不可达的孤儿包也会拖红全仓 `go test ./...`（EF-05）
- **现象**：`internal/trace` 未被 `cmd/fishd` 引用，但其 `TestLocalExportsEndedSpans` 因双 channel `select` 无屏障顺序导致 20 次运行失败 9 次。
- **根因**：历史包滞留且缺乏「保留即维护绿灯、淘汰即及时移除」的生命周期治理。
- **防护措施**：定期盘点包可达性与用途，保留包必须维持零 flake 确定性测试，已替代旧包及时清理。

### L-006 · 2026-12-07 · 严禁对含主工作区未提交资产的仓库直接开 Worktree
- **现象**：`git worktree add` 只检出 `HEAD` 提交，不会携带主工作区未提交的修改与未跟踪研究文件。
- **根因**：串行会话遗留大量未入库文档在主工作区。
- **防护措施**：开启多 Worktree 协作前先执行仓外冷备份 + 白名单提交锚定基线，确保所有新 Worktree 从统一提交派生。

---

## 二、跨项目复用候选资产（仅供登记参考，不建新仓）

| 候选资产 / 模式 | 本仓位置 | 复用价值与适用边界 |
|---|---|---|
| **隔离数据库名安全护栏** | `internal/adapters/postgres` + `scripts/harness/` | 基线迁移强制校验数据库名含 `_refactor` / `_test`，彻底防止测试脚本误连生产库 |
| **ActionLedger + `unknown` 只读核验状态机** | `internal/core/action/` | 面向不可靠外部平台的幂等外发与启动恢复范式，杜绝盲目重发 |
| **查询层硬隐私隔离 + 金丝雀红队回归** | `internal/core/event/`、`internal/adapters/postgres/`、`internal/app/narrative_privacy_test.go` | 用 SQL/Repository 过滤替代 Prompt 自觉隔离 |
| **零侵入 `go test -overlay` 故障复现探针** | `docs/research/`（12-05 证据页） | 在不污染源码的前提下独立固化并重跑并发/恢复反例 |
| **独立运维组件（看门狗 / 有界日志 tail）** | `internal/watchdog/`、`internal/logview/` | 零外部依赖的跨平台进程探活与只读 JSONL 日志流查看 |
| **通用角色卡与内容创作技能** | `skills/{csp,dice,foreverse-character-card-skills,white-rice}` | 独立于 Go 工程的人设创作工具包 |
