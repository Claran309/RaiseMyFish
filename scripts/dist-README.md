# RaiseMyFish 稳定版（Windows AMD64）

一条会看直播、回弹幕/评论/私信、有记忆与知识库的 AI 陪伴体。本包是可直接运行的 Windows 稳定版候选包。

## 包内容

| 路径 | 说明 |
|---|---|
| `fishd.exe` | 主服务（版本用 `fishd.exe version` 查看） |
| `fishctl.exe` | 运维/主人 CLI（版本用 `fishctl.exe version` 查看） |
| `start.bat` / `start.ps1` | 一键启动：加载 `.env`、校验 `RUNTIME.json`/配置/人格、启动 fishd、等待就绪并打开面板 |
| `config/fishd.example.toml` | 示例配置；复制为 `config/fishd.toml` 后按需修改 |
| `.env.example` | 环境变量模板；复制为 `.env` 并填真实值 |
| `tools/bili-whale/` | 直播弹幕/发送脚本（Node 运行时）与第三方 `LICENSE` |
| `RUNTIME.json` | 当前版本 fishd/fishctl/直播脚本/第三方 LICENSE 的 SHA256 清单 |
| `personas/README.md` | 人格目录说明；真实人格包需单独放置 |
| `MANIFEST.json` / `SHA256SUMS` | 版本、Git Commit、构建信息与文件哈希 |

**本包不包含**：真实人格、记忆、观众数据、`.env`、`config/fishd.toml`、Cookie/Token、日志、数据库、运行状态。这些必须在运行目录中单独准备，且不得提交到代码仓库。

## 依赖

- PostgreSQL 17 + `pgvector` + `pg_trgm`（必须；建议独立实例）
- Node 24（直播弹幕/发送脚本需要；不启用直播可忽略）
- ffmpeg / ffprobe（看直播、声音/画面采样需要）
- 本机 ASR 服务（可选；未启动时声音感知自动降级，不影响文字回复）

## 首次安装

1. 复制环境变量模板并填写：
   ```bat
   copy .env.example .env
   ```
   至少填 `FISH_REFACTOR_DSN`、`FISH_OPERATOR_TOKEN`；启用文本模型时填 `FISH_LLM_KEY`，启用向量时填 `FISH_EMBED_KEY`。
   `.env` 只由 `start.ps1` 显式加载，程序本身不读取 `.env`；已存在的进程环境变量优先。

2. 复制配置模板并修改：
   ```bat
   copy config\fishd.example.toml config\fishd.toml
   ```
   至少设置 `[persona].dir`、通道开关、`[web].addr` 与 `[db].dsn_env`。
   配置值支持 TOML 双引号或单引号；Windows 路径建议使用单引号。`[web].addr = ':8090'` 的空监听主机名会由启动器按回环 `127.0.0.1` 检查。

3. 放置人格包。目录必须包含：
   ```text
   personas/<name>/meta.yaml
   personas/<name>/soul.md
   personas/<name>/rules.md
   personas/<name>/samples.md
   personas/<name>/context.md
   ```

4. 初始化数据库（仅首次或迁移版本变化时）：
   ```bat
   fishd.exe -config config\fishd.toml migrate
   ```

5. 先做启动前自检，再启动：
   ```bat
   start.bat -CheckOnly
   start.bat
   ```
   `-CheckOnly` 会校验 `fishd`/`fishctl` 版本、`RUNTIME.json`、配置、人格五件套、必需环境变量、直播脚本哈希与面板地址，不启动服务。

## 版本、健康与停止

- 版本：`fishd.exe version`、`fishctl.exe version`
- 健康：`/healthz`、`/readyz`；面板地址见 `config/fishd.toml` 的 `[web].addr`
- 停止：优先使用面板右上角一键关闭（或 HTTP `/api/operator/shutdown`，已验证退出码 `0`、端口释放）；也可关闭 fishd 控制台窗口。Windows 控制台 `Ctrl+C` 可能返回非零退出码，仅作人工路径，不作为验收口径；不要直接强杀进程。

## 升级与回滚（版本化目录）

稳定运行目录与代码仓库、Paseo Worktree 严格分离。推荐布局：

```text
<稳定根>/
  app/<version>/fishd.exe
  app/<version>/fishctl.exe
  app/<version>/RUNTIME.json
  tools/bili-whale/           # 与当前版本 RUNTIME.json 匹配
  config/fishd.toml
  current.txt                 # 当前版本指针
  personas/                   # 运行数据，单独维护
  data/  logs/  state/  tmp/
  start.bat  start.ps1
```

- 升级：把新版本的 `fishd.exe`、`fishctl.exe`、`RUNTIME.json` 放入 `app/<new-version>/`，并把同一发行包的 `tools/bili-whale` 同步到稳定根；运行 `start.ps1 -SetVersion <new-version>`（会校验工具哈希），再启动。
- 回滚：恢复旧版本匹配的 `tools/bili-whale`，运行 `start.ps1 -SetVersion <old-version>`，再启动；旧版本目录保留，不删除。
- `RUNTIME.json` 或直播脚本哈希与当前版本不一致时，启动器/`-SetVersion` 会拒绝启动或切换并保留现场。
- 升级/回滚不改变数据库 schema；不要执行 down migration。切换前先停止旧实例，确保单写单发。
- 本包不替你读取、复制或迁移真实人格/知识/游标；这些运行数据由主人按受控流程维护。
- **历史版本边界**：`v2.0.2-synthetic` 仅用于同提交的版本指针/数据分离演练；真实历史 v2.0.2 发行包不含 `RUNTIME.json`，不能直接接入本启动器，回滚真实旧版请使用其原启动器/目录。

## 安全

- `.env`、`config/fishd.toml`、Cookie/Token、人格与记忆文件不得提交到 Git，也不得打进发布包。
- `start.ps1` 只回显变量是否已设置，不打印变量值。
- 发布包可用 `SHA256SUMS` 校验；`MANIFEST.json`/`RUNTIME.json` 记录版本、Commit、脚本与第三方 LICENSE 哈希。
- 包内 `tools/bili-whale/LICENSE` 为第三方许可文件，随发行包保留；不得移除。

## 常见问题

- **端口未就绪**：看 fishd 控制台与 `[log].dir`；常见原因是 DSN 不通、数据库未迁移或人格包缺文件。
- **提示缺少环境变量**：检查 `.env` 是否与 `config/fishd.toml` 的 `*_env` 名称一致。
- **声音感知降级**：ASR 未启动；文字回复不受影响。
- **直播取流失败**：日志会区分“未开播”与“直播中但没有可用流”；后者检查 Cookie 是否过期。
