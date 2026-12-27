# M4-2 经历与意图契约

- 触发、入队、认领、提取回写、巩固列表（含按 ID 重试）、就绪统计和消费均按当前授权复核。所有任务须有非空来源，逐条匹配活跃经历的 scope、owner、channel、thread。self 要求原账号仍绑定主人、允许私聊且版本一致，私聊要求同主体授权和版本一致。公域来源不能冒用其他作用域。入队和认领的原文由仓储从有效来源重建。
- ShadowStore.Nearest 的经历分支只召回 hot 原件，显式重热后恢复可见。认知单元分支沿用原有效期规则。

- GrowthStore.RecordGrowthExperience 接受可信采集端的 ExperienceInput，复用 ExperienceEvent 的稳定 ID、全局序号、来源、绑定版本、墓碑和更正链。五模态为 dialogue、media_watch、sandbox_play、local_compute、self_reflect。自主活动须为 self，使用已绑定主人身份 person:owner，按 global_self 约定留空 owner_person_id、channel、thread_id，不创建虚拟账号。仅限内部写入。沿用 PollGrowthTriggers 的静默窗口进入 global_self，私聊仍按主体隔离。相同输入重放不增加访问。
- 首次发生计一次。UTC+8 日桶记录次数和最后访问时间，t_b 为距该时间的小时数，至少 1 小时。按规格 §3.2 计算，重要度 0–10 除以 10，情感显著度 0–1。普通读取 SearchHotExperiences 通过 Audience 与精确 Access 双重过滤，命中后在返回前复核授权并串行更新侧表。self 仅限经验证的主人系统受众。0024 收紧 0022 七表的 self 可见性，先前普通受众可见 self 的测试预期失效。
- DecayGrowthMemory 是内部维护入口，按分区、主题和 UTC+8 日滚动汇总。发生超过 45 天且当前概率低于 0.25 的非里程碑原件转 cold_archive，保留正文和向量，warm_summary 保存摘要与来源。RewarmExperience 仅在显式指定 ID 且通过同等授权时恢复热索引并计一次。摘要随重热、撤回及归属变更失效或重建。
- FetchIntentSignals(ctx, ownerPersonID, now) 仅供内部主人主体调用，数据库只读。返回带真实来源表和主键的未完成承诺、活跃 L2（置信度至少 0.8、好奇心为正、距上次行动或首次创建超过七天）、近七天未分享且重要度至少 6 的 self 经历和活跃 L5 精力/情绪条目。全局账本兼容空 owner。缺失数据不补造，不启动行为循环。
