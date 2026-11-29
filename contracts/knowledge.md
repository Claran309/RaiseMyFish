# Knowledge 契约

## KnowledgeProvider

```go
type KnowledgeProvider interface {
    Brief(context.Context, context.Request) (string, []context.ItemRef, error)
}
```

`ContextCompiler` 只消费 brief；知识包不直接拼 prompt。

## 边界

- 知识条目必须带 scope 与来源。
- 私密知识不得进入公开上下文。
- 知识是 `MemoryBrief` 权威链的最低层，不能覆盖结构化事实。
- 知识检索故障只降级 knowledge 段，不影响称呼/边界/承诺。

## 素材

人格包内 `knowledge/`、梗库与官方设定继续作为文件资产保留。
旧 `knowledge_embeddings` 表不迁移；新库由 adapter 重新建索引。
