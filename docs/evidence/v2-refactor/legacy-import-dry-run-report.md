# 旧数据迁移 Dry-run 报告

> 日期：2026-11-26  
> 状态：工具已实现；本机没有可用的旧生产库 DSN，因此以下为 **synthetic fixture**
> 的验收样本，不是生产统计。

> 2026-11-26 晚补强：`LegacySource` 现在会探测每张旧表的真实 columns；
> 缺表/缺字段写入 `report.schema.tables[...].missing`，不再“查不到就静默空跑”。
> 本机仍未配置真实 `FISH_LEGACY_DSN`，所以真实生产迁移结果仍是 **未执行**。

## 1. 运行方式

```powershell
$env:FISH_LEGACY_DSN = "postgres://readonly@legacy/raisemyfish"
go run ./cmd/fishd -config config/fishd.toml import-legacy -dry-run -report state/legacy-import-report.json
```

真实运行需要旧库只读凭据；本轮未读取 `.env`，也没有连接生产库。

## 2. Synthetic fixture 结果

输入：

| 类型 | 数量 |
|---|---:|
| 旧 memory_records | 4 |
| 旧 viewer_profiles | 2 |
| 旧 memory_relations | 1 |

输出：

```json
{
  "dry_run": true,
  "memories_scanned": 4,
  "memories_kept": 2,
  "memories_skipped": 1,
  "duplicates": 1,
  "conflicts": 0,
  "quarantined": 1,
  "viewers_scanned": 2,
  "viewers_kept": 2,
  "viewers_skipped": 0,
  "relations_kept": 1,
  "relations_skipped": 0,
  "reasons": {
    "low_quality": 1,
    "duplicate": 1
  }
}
```

验证断言：

- 高质量“喜欢猫”进入长期记忆并可按 scope 召回；
- 重复条目不重复写；
- 玩笑/低质量条目 quarantine；
- DM 观众档案与 private memory 不出现在 live scope；
- relation 只写成观众档案事实，不伪造 self 关系；
- dry-run 不写业务表。

测试：`TestDryRunAndQualityGatedImport`。

### schema 报告示例

```json
{
  "schema": {
    "tables": {
      "memory_records": {
        "present": true,
        "loaded": true,
        "columns": ["id", "kind", "title", "summary", "importance", "confidence",
                    "private", "channel", "session", "event_ids", "archived", "created_at"]
      },
      "viewer_profiles": {
        "present": true,
        "loaded": true,
        "columns": ["uid", "name", "hits", "replies", "profile_summary"]
      },
      "memory_relations": {
        "present": true,
        "loaded": false,
        "missing": ["source_event_ids"]
      }
    }
  }
}
```

缺字段的表会标 `loaded=false`，并在最终报告“真实旧库迁移结果”中列为未完成；
不能用 synthetic 结果替代。

## 3. 真实迁移前检查

1. 用报告核对 `quarantined/reasons`；
2. 确认 private 条目都有 thread/scope；
3. 抽样检查 legacy provenance；
4. 正式导入后重跑 dry-run，预期新增为 0；
5. 检查 ContextSnapshot 中只出现允许 scope 的 viewer facts。
