# Memory 契约

## MemoryBrief

```go
type Brief struct {
    Items []BriefItem
    Degraded bool
    DegradedReason string
}
type BriefItem struct {
    Text string
    Authority Authority
    Scope event.Scope
    SourceID, Kind string
    Confidence, Score float64
    Subject string
    At time.Time
}
```

保留结构化 pins，候选按检索分加权威加分排序后取限额。条目以 UTC+8（RFC3339 的 +08:00）渲染有效起点（缺失时取创建时间）、所属主体（未知时明示）、类型与来源 ID。普通 Brief 不读 LatestSummaries。

权威顺序：

```text
persona > self ledger > structured facts > episodic > knowledge
```

## MemoryItem

必须包含：

- kind / scope / owner / thread；
- content / content_hash；
- embedding + embedding_model（可空）；
- authority / importance / confidence / strength；
- valid_from / valid_to / status；
- source_event_ids；
- access_count / last_accessed_at。

## 检索

- repository 在 SQL 层过滤 scope/owner/thread/kind/validity。
- 查询未指定线程时保留 public 召回。指定线程时同时匹配全局公开记录和目标线程，room 的非空线程必须匹配受众线程，空线程的主体级公开偏好与事实保留跨公开通道可见性，私聊依旧按所有者隔离。
- 支持 trigram 与字面关键词子串，SQL 截断前归一化加权融合 pgvector 余弦，NULL 或任一零向量的向量分为 0。
- Go 侧做权威排序与 MMR。
- 查询 embedding 失败时退回文本/trigram；向量故障时返回降级 brief，
  结构化称呼/边界/承诺仍可用。

## 写入

- 称呼/边界/承诺/纠正：同步 upsert。
- 向量回填、长尾摘要/反思/清理：持久 job，可重试并进死信。
- embedding 不阻塞回复；没有配置时明确跳过，不伪称语义检索已运行。
- 摘要只压缩，不传播新事实。

## 遗忘

- strength 按类别半衰期衰减；
- access 强化；
- 普通低强度记忆 archive；
- 边界/承诺/称呼/核心永不自动归零。
