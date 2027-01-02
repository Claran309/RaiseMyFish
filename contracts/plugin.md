# 插件宿主契约

总开关默认关。宿主使用可信身份构造 Access，缺失或未知渠道、范围、角色一律拒绝。最长完整词命令匹配后鉴权，拒绝不回退。模型、自然触发与命令均经 Registry.Invoke 复验。输出只提供文本，B 对应 persona_wrap，投递仍走策略与账本。参数 Schema 描述 args 字符串。

插件 ID 是存储隔离边界。KV 键由宿主按插件绑定，过期即不可见。原型按插件原子替换。禁用或重载同步撤下旧命令、定时任务和内存原型，取消旧上下文。定时任务只走宿主注入的回调，宿主负责可信目标和策略。说明技能仅载入无脚本正文。

外部程序必须是本机可信代码。单行 UTF-8 JSON 请求和响应，私有工作目录 data，回调仅本机一次性 Bearer，权限由宿主锁定。环境裁剪与路径校验不构成操作系统沙箱，无法阻止恶意本机代码自行读盘或联网。禁止在插件配置中放凭据。

## 装配与生命周期

- 传入 `pluginhost.NewRegistry(Options)` 的 Config 来自 `[plugins]`。总开关开启时默认发现 plugins 目录中合法的已安装插件，逐项由 `[plugins.items.<id>]` 覆盖。permission 整组替换，能力只可收窄。require_at_in_group 最后应用。自定义值放在 config 子表。装配后不要修改传入的配置。
- 宿主自动注册 calc、system_status。通过 Builtins 或 Register 扩展 Go 实现，未来 Wasm 适配器同样实现 Plugin。事件型 poke 设 EventOnly，仅从可信事件经 InvokeEvent 调用。说明技能默认 owner。侧车只暴露获准的非事件插件，Parameters 仅允许一个必填字符串 args。
- Snapshot 返回深拷贝的同代 Manifests、Prototypes 和 Generation。路由缓存依 Generation 失效，清单的 tau_low 映射为 Threshold。重载先构建候选，再整体发布。清单校验失败返回错误并保留上一代，紧急撤权应先 Disable。启停覆盖仅保存在当前进程。Close 取消全部活动上下文。
- KV 与 Prototypes 可共享 postgres.NewPluginStore(db) 或 inmem.NewPluginStore()。调用 CleanupExpired 清理已发现插件的过期键，包括禁用项。正负例按插件、种类和短语复用 1024 维向量，缺失项调用 Embed 批量补全，单插件同步限时 10 秒。错误经 OnError 上报，保留短语、正则、Hints 及可复用向量。回调必须遵守上下文，OnError 不可重入注册表写操作。
- Schedules 使用本地时间五字段数字 cron（分、时、日、月、星期 0–6，支持星号、列表、范围、步长）或 `@every 1m`，最短一秒。须有 cron 能力及 OnSchedule(ctx,id,args)。宿主仅从可信配置读取成对的 schedule_channel 和 schedule_scope，缺省仅计数。配置后按 anyone、非 @ 调用 Invoke，丢弃输出。单任务串行，回调限时一分钟，取消后须退出，不得自行外发。

## 外部协议

清单见 plugins/dice/manifest.toml。入口使用相对路径，支持 Node、隔离模式 Python 和直接执行文件。默认 10 秒，heavy 才可用 timeout_seconds 延长至 60 秒。stdin 发送一行 JSON，如 `{"command":"/dice","args":"2d6","config":{"sides":6}}`。stdout 仅允许一行 `{"text":"结果"}`，总计至多 256 KiB。宿主不接收子进程指定的身份、输出模式或外发目标。

有 kv 或 llm_proxy 能力时，请求额外携带 callback.url 和 callback.token。向该 URL 发一次 POST，Authorization 使用 Bearer 加空格和令牌。请求 op 可选 get、put、delete、llm。前三者提供 key，put 还需 value 和可选 RFC3339 expires_at。get 返回 found 和 value。llm 提供 prompt，返回 text。插件 ID 由宿主绑定，KV 为插件级命名空间，禁止将跨用户私密内容存入共享键。local_sys 与 http_allowlist 是能力声明，不提供任意系统调用或网络代理。

## 会话插件与主动投递（Batch 3B）

- 通过 WithConversation 和 WithDigestEvent 注入宿主核验的线程与发言事件。子进程和侧车参数均无权指定消息接收人。link_parser 仅在 QQ、私信、评论可用，同会话相同链接十分钟内静默，私信和评论的入站记录保留未发出的原因。直播通道拒绝解析。
- /digest [N] 只读取当前 QQ 群可见消息。daily_group_summary 仅由宿主定时触发，groups 白名单为空时不调度。日报按配置时区判断自然日，默认北京时间 23 点，少于十条不发布。
- weather、bili_sub 和 daily_group_summary 使用专用调度回调，独立于通用 schedule_channel 和 schedule_scope。仅在 App.Run 已启动且允许 QQ 自动回复时执行。订阅目标来自 QQ 群或同账号私聊，日报目标来自群白名单。主动播报由主模型润色并按 plugin_push 记账，走策略、审批与动作账本。按插件、发送账号、目标线程与业务键去重，仅收到确认回执才记录送达。待审批、结果未知或失败不由插件重发。
- 发送时复核当前 QQ 账号和私聊归属。终态拒绝或永久失败仅消费相应业务键，不产生已送达事件，不阻塞后续动态。待审批、未知和可重试状态继续等待账本确认。
- 复用 0032 存储。联网插件仅适用于可信本机代码，部署前须确认允许向对应公开服务发送链接、城市或订阅标识。离线评测使用确定性向量和模拟侧车，不能代表线上模型准确率。

## 主人热控制与故障诊断

- 仅在宿主启用时挂载 GET /api/plugins（当前启用 ID、代次及最近一次链接诊断）和 POST /api/plugins/{id}/{enable|disable|reload}。须配置非空主人令牌，沿用面板鉴权与同源写保护。仅管理已发现的 ID，不提供路径、脚本、配置或全量扫描入口。操作失败仅返回固定错误，重载构建失败保留旧代。启停仅本进程生效。
- fishctl plugin list 或 fishctl plugin enable|disable|reload <id> 使用同一接口，不跟随重定向。账号与通道页提供相同操作。禁用后再次启用需指定已知 ID。
- link_parser 失败可返回单行 JSON，仅传 stage 固定枚举（参数、策略、DNS、连接、超时、HTTP 类别、媒体、大小、解析、回调）。回调降级允许 text 与 callback 阶段并存。宿主只保留关联序号、阶段和耗时，区分 KV 读写，不回显原始异常。仅成功事实占用冷却。
- 群内文本点名不授予平台 @ 权限。离线摘要按上次本人发言之后、最多 200 条计算，显式时长不支持精确回溯，提示按条数请求。
