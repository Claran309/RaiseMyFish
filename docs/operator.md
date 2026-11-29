# Operator 控制面 v2

## 1. HTTP API

面板与 API 默认绑定 `127.0.0.1`。设置 `FISH_OPERATOR_TOKEN` 后，
所有非 health/ready 请求需要：

```text
Authorization: Bearer <token>
X-Operator-Token: <token>
```

主要端点：

| 方法 | 路径 | 作用 |
|---|---|---|
| GET | `/api/overview` | 模式、暂停、在场、指标 |
| GET | `/api/status` | retry/dead/unknown、watch、记忆质量与运行状态 |
| GET | `/api/scenes` | 场景列表与摘要 |
| GET | `/api/messages` | 消息（主人本地） |
| GET | `/api/self` | 自我状态 |
| GET | `/api/actions` | 动作账本 |
| GET | `/api/approvals` | 待审批动作 |
| POST | `/api/approvals/{id}/approve` | 批准并投递 |
| POST | `/api/approvals/{id}/reject` | 拒绝 |
| GET | `/api/growth/pending` | 待审批成长候选 |
| POST | `/api/growth/{id}/approve` | 批准成长候选 |
| POST | `/api/growth/{id}/reject` | 拒绝成长候选 |
| GET | `/api/explain?snapshot_id=` | 为什么这样回复 |
| POST | `/api/operator/ask` | 主人问答 |
| POST | `/api/operator/inject_presence` | 注入离线原因 |
| POST | `/api/operator/pause` | 暂停自动回复 |
| POST | `/api/operator/resume` | 恢复 |
| POST | `/api/operator/mode` | normal/busy/text_only/read_only/offline |
| GET | `/api/logs` | 审计 |
| GET | `/api/accounts` | 通道健康 |

## 2. CLI

```text
fishctl status
fishctl ask "你昨天为什么没上线"
fishctl pause "维护"
fishctl resume
fishctl approve <action-id> "同意"
fishctl reject <action-id> "不合适"
fishctl explain <snapshot-id>
fishctl accounts
fishctl growth
fishctl growth-approve <growth-id> "证据充分"
fishctl growth-reject <growth-id> "证据不足"
```

CLI 通过 HTTP 调用正在运行的进程，不直接操作数据库。

## 3. 审计

主人操作写 `operator_message`、`approval`、`audit_log`：

- 问答；
- 在场原因注入；
- 暂停/恢复/模式切换；
- 动作批准/拒绝；
- 成长候选批准/拒绝；
- 工具调用请求/批准/执行/失败。

审计不记录完整 prompt、消息正文、cookie/token。

## 4. 工具网关

- 只读工具默认放行；
- 写操作默认需要确认；
- 外发动作默认需要确认；
- 白名单可按工具名放行；
- 幂等键抑制重复执行；
- 审批与执行全程审计。

动作外发与工具外发都进入账本/审计，不靠提示词自觉。

动作可用 `?status=retry_wait`、`?status=unknown`、`?status=dead` 过滤；
发送结果未知时只核验，不得用 `/api/approvals` 盲目重投。
`/api/explain` 返回关联 Opportunity（含 retry/dead 状态）。

## 5. 账号

`/api/accounts` 当前展示通道健康。账号领域另有本地状态机
`logged_out → logging_in → active → expired/risk_control → reauth`，
健康事件有界保存且不含凭据。真实扫码、验证码、token 刷新尚未联调；
自动化测试只使用 fake 状态事件，不得据此声称真实登录可用。
