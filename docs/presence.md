# Presence 与自我 v2

## 1. 在场账本

`presence_interval` 记录：

- online/offline；
- started_at / last_seen_at / ended_at；
- reason_code / 内部 reason_text / public explanation；
- source、confidence、actor。

启动时：

1. 读取未结束区间；
2. 若 last_seen 已超过心跳阈值，关闭为 `process_interrupted`；
3. 记录 offline gap；
4. 开启新的 online 区间；
5. gap 原因未知时给 operator 生成待办。

主人可通过 `/api/operator/inject_presence` 或 `fishctl` 注入内部原因与公开解释。
公开解释与内部原因分离；公开回复只使用 public explanation。

SelfProvider 读取最近 7 天内的 gap：

- 普通 live/comment/群聊只注入 public_text；
- **【现有实现缺口 · `EF-09`】**当前代码实现仍对普通 DM/私密上下文注入内部原因；**2026-12-07 主人已裁决目标隐私边界为「内部离线原因默认限定为主人及授权控制面，不允许直接向普通私聊暴露」**，待 Stage 4 Track A 修复（修复前禁止新增依赖普通私聊读取内部原因的功能或测试）；
- 超过 7 天的 gap 不再进入上下文；
- 自我叙事只使用 24 小时内 startup gap，避免旧原因无限重复。

## 2. SelfState

`self_state` 有界：

- energy
- mood
- arousal
- social_battery
- engagement
- stress
- boredom

数值限制在 `[0,1]`，按时间向中性值衰减，事件只做小幅更新。

## 3. 叙事

`self_narrative` 存储第一人称共享自述。确定性日自述采用当前在场状态、24 小时内的启动离线缺口和公开原因，以及可跨会话共享的近期已确认发言。
周期任务 `self.reflection` 将时间、在场状态和同口径的发言交给模型，成功后存为 `period_kind=reflection`。两种自述都把引用的发言记录在 `source_event_ids`。

生成前，仓储按鱼的身份查询 `public` 级别的直播和评论 `action_sent` 事件，再取最近记录。现行发送链路的 `room` 发言仍限定在原线程，私信、QQ 私密发言、系统证据及线程内的承诺和问题均不纳入共享自述。SelfCard 仍从当前线程读取最近已确认动作和未结清承诺，场景继续维护本线程的未回答问题。

SelfCard 和反思任务都使用受限的共享查询。仓储仅选经本规则生成的 `version=2` 记录，读取时再次核验每条来源事件。任何缺失、越权或尚未支持核验的动作来源都会令整条记录被跳过。新规则允许只依据在场状态等公开事实生成无发言来源的记录。

旧版本保留在库中，用于归档。旧版生成器曾使用跨线程且未完整记录来源的输入，因此即便旧记录列出了公开来源，也无法据此证明全文可共享。遇到旧记录时，读取端选用最近的可信记录，或省略共享自述。下一次成功生成的新记录可直接使用，无需迁移表结构或回写历史数据。

## 4. 关系、承诺、边界

- `relationship`：熟悉度、信任、好感、张力、最近互动。
- `commitment`：对谁、什么、到期、状态、来源。
- `boundary`：明确边界、来源、撤回。
- `alias_binding`：称呼、owner、scope、来源、状态、有效期。

四者都是一等对象，不靠 prompt 临时记忆。

称呼支持“公开全局绑定 + 线程/私密覆盖”：本人明确授权优先；围观者的
“叫小哥吧/叫他…”只写 `social_observation(topic=称呼)`，不能覆盖 alias。

## 5. 事实检测

`FactGuard` 查 presence/action/event 账本，返回：

- supported
- contradicted
- unknown / ambiguous

“大家都看到”不是证据；不知道必须承认。事实检测结果会进入 ContextSnapshot 的 policy hints。

回复机会/动作账本的 retry/dead/unknown 计数与最近状态会进入 Operator Status、
`/api/status`、explain 与面板；失败不会把事件静默写成 dropped。

## 6. 成长审批

成长候选先进 `self_growth_log(status=pending)`，只允许主人
`approve/reject`，记录批准人、原因、决定时间与审计事件。
批准只表示候选通过，不代表已自动改写人格；人格版本升级与回滚仍需单独流程。
