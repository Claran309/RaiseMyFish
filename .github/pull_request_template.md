## 里程碑 / 变更概述

- **交付类型**：[ ] 完整功能里程碑  [ ] 阶段性工程治理  [ ] 重大架构调整  [ ] 远程 CI 门禁验证
- **关联任务 / 集成分支**：（填写 Task ID、本地集成分支及包含的关键 40 位完整 Commit SHA）
- **风险等级**：[ ] R0  [ ] R1  [ ] R2  [ ] R3

## 实际变更清单与非目标边界

- 本次修改范围：
- 明确未改动 / 非目标范围：

## 全量里程碑门禁自证（全部必跑，禁止以 skip 冒充通过）

- [ ] 格式与静态检查（`gofmt -l .` 为空 / `go vet ./...` / `golangci-lint`）
- [ ] 全仓单元与核心并发竞态测试（`go test -count=1 ./...` + `go test -race ./internal/core/... ./internal/runtime/...`）
- [ ] 隔离 PostgreSQL 17 集成全包（`adapters/postgres`、`internal/app`、`adapters/bilibili`，附实际 pass/skip 计数）
- [ ] Node 直播协议全量离线测试（`node --test tools/bili-whale/protocol.test.mjs tools/bili-whale/sender.test.mjs tools/bili-whale/gift.test.mjs`）
- [ ] 架构边界（`core/*` 纯净性）、SQL 迁移序号唯一性与 UTF-8 隐私门禁（0 敏感命中、0 新增漏网忽略文件，异常返回非零）
- [ ] 远程 GitHub Actions PR CI 触发并全绿（前置条件：`R2-3` 已生效）

```text
# 在此粘贴实际验证命令与真实摘要输出（含 pass/fail/skip）
```

## 文档与可观测联动检查

- [ ] 改动核心接口/表结构时已同步 `contracts/` 与对应架构/配置文档
- [ ] 新增可观测数据/状态时已同步 `internal/web` API、`httptest` 与页面断言
- [ ] 已更新 `docs/status.md`（发版时同步更新 `CHANGELOG.md`）
- [ ] 确认本次增量无凭据、真实房间号/UID、观众 PII 或本机敏感路径混入（如发现历史泄漏已单独报告，未重写 Git 历史）

## 独立审查记录与尚未验证事项

- **独立审查绑定完整 Commit SHA**：`<40-char-sha>`（审查者与模型/档位、结论：`APPROVE`）
- **尚未验证事项 / 残余风险**：（如真实 B站/QQ 平台、真实模型、生产数据库等）
