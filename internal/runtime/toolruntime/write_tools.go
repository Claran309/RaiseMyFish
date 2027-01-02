package toolruntime

import (
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/policy"
	"RaiseMyFish/internal/operator"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode"
)

// LocalWriter 必须按机会和写入内容幂等，在单一事务内复核主体、来源与跨渠道授权，写入并审计。
// 仅在事务提交后返回持久化的回执 ID。失败或结果未知均不得返回成功。
type LocalWriter interface {
	UpsertMemory(context.Context, WriteSubject, MemoryInput) (string, error)
	UpsertCommitment(context.Context, WriteSubject, CommitmentInput) (string, error)
}
type WriteSubject struct {
	Audience      event.Audience
	OpportunityID string
	EventIDs      []string
}
type MemoryInput struct {
	CanonicalKey, Content, Origin string
	SharedCrossChannel            bool
}
type CommitmentInput struct {
	ActionSummary, Kind string
	DueAt               time.Time
	SharedCrossChannel  bool
}

func objectSchema(fields, required []string, shared bool) json.RawMessage {
	props := map[string]any{}
	for _, name := range fields {
		props[name] = map[string]any{"type": "string", "minLength": 1}
	}
	if shared {
		props["shared_cross_channel"] = map[string]any{"type": "boolean", "default": false, "description": "仅主人明确要求跨渠道共享的通用约定可传 true，普通私聊记事与个人提醒请省略或传 false"}
	}
	b, err := json.Marshal(map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false})
	if err != nil {
		panic(err)
	}
	return b
}
func WriteTools(w LocalWriter) []Tool {
	if w == nil {
		return nil
	}
	var tools []Tool
	for _, name := range []string{"memory_upsert", "commitment_upsert"} {
		fields := []string{"canonical_key", "content", "origin"}
		desc := "用户明确陈述长期偏好或事实时主动调用 memory_upsert 持久化，如「别忘了」「记一下」「记住我喜欢…」。canonical_key 用简短稳定主题，content 仅写本人陈述的事实，origin 固定为 user。忽略提问、猜测与转述，成功后才确认已记住。"
		required := fields
		if name == "commitment_upsert" {
			fields = []string{"action_summary", "kind", "due_at"}
			required = fields[:2:2]
			desc = "遇到有明确时间的提醒请求，如「别忘了 2 分钟后喊我」「提醒我明早八点出门」「过会儿喊我/叫我（十分钟后）」，必须主动调用 commitment_upsert，禁止空口答应或否认能写入。定时提醒 kind 为 reminder，due_at 用 RFC3339，action_summary 只写一次具体动作，不加收件人称呼或提醒前缀，保留动作中的人名和叠词。时间不明先询问，成功后才确认。"
		}
		tools = append(tools, Tool{Name: name, Description: desc, Parameters: objectSchema(fields, required, true), Risk: operator.RiskWriteLocal, Timeout: DefaultDBToolTimeout, Run: func(ctx context.Context, raw string, s Scope) (Output, error) {
			q := s.ContextRequest
			if !operator.DecideTool(policy.DefaultToolPolicy(), operator.RiskWriteLocal, s.call(name, raw)).Allowed || s.tainted || q.Opportunity == nil || q.Opportunity.ID == "" || q.SnapshotID == "" || q.Opportunity.AddresseeID != s.ActorID || len(q.Opportunity.EventIDs) == 0 {
				return Output{}, RejectWrite("write_not_authorized")
			}
			subject := WriteSubject{q.Audience, q.Opportunity.ID, append([]string(nil), q.Opportunity.EventIDs...)}
			var obj map[string]json.RawMessage
			shared := new(bool)
			bad := parameterError{"写入参数无效"}
			if len(raw) > 16384 || json.Unmarshal([]byte(raw), &obj) != nil {
				return Output{}, bad
			}
			if raw, ok := obj["shared_cross_channel"]; ok && (json.Unmarshal(raw, &shared) != nil || shared == nil) {
				return Output{}, bad
			}
			delete(obj, "shared_cross_channel")
			args := map[string]string{}
			for _, k := range fields {
				v, ok := obj[k]
				if !ok && k == "due_at" {
					continue
				}
				var str string
				if json.Unmarshal(v, &str) != nil || (k == "action_summary" && strings.IndexFunc(str, unicode.IsControl) >= 0) || strings.TrimSpace(str) == "" || strings.ContainsRune(str, 0) || strings.Contains(str, "rmf_data_") {
					return Output{}, bad
				}
				args[k] = strings.TrimSpace(str)
				delete(obj, k)
			}
			if len(obj) != 0 {
				return Output{}, bad
			}
			var id string
			var err error
			receipt := map[string]string{"status": "committed"}
			reminder := false
			if name == "memory_upsert" {
				if args["origin"] != "user" || len(args["canonical_key"]) > 128 {
					return Output{}, bad
				}
				receipt["canonical_key"] = args["canonical_key"]
				id, err = w.UpsertMemory(ctx, subject, MemoryInput{args["canonical_key"], args["content"], args["origin"], *shared})
			} else {
				var due time.Time
				if args["due_at"] != "" {
					due, err = time.Parse(time.RFC3339, args["due_at"])
					if err != nil {
						return Output{}, bad
					}
				}
				reminder = args["kind"] == "reminder"
				if reminder && due.IsZero() {
					return Output{}, bad
				}
				id, err = w.UpsertCommitment(ctx, subject, CommitmentInput{args["action_summary"], args["kind"], due, *shared})
			}
			var rejected WriteRejection
			if errors.As(err, &rejected) {
				return Output{}, rejected
			}
			if err != nil || strings.TrimSpace(id) == "" {
				return Output{}, errors.New("写入未确认")
			}
			receipt["receipt_id"] = id
			b, err := json.Marshal(receipt)
			return Output{Summary: string(b), SourceID: id, Verified: true, reminder: reminder}, err
		}})
	}
	return tools
}

// 只把固定原因及纠正建议交给模型，内部故障仍由网关统一屏蔽。
type WriteRejection struct {
	code string
	parameterError
}

func (e WriteRejection) ToolFailureCode() string { return e.code }
func (e WriteRejection) Unwrap() error           { return e.parameterError }
func (e parameterError) ToolFailureCode() string { return "invalid_arguments" }
func RejectWrite(code string) WriteRejection {
	hint, ok := map[string]string{
		"shared_cross_channel_not_allowed": "仅主人明确授权的通用记忆可共享，普通记事和提醒请省略 shared_cross_channel",
		"due_at_in_past":                   "请核对时区并使用未来的 RFC3339 时间",
		"invalid_reminder_action":          "仅可提醒本人明确的日常活动，请勿代办或联系他人",
		"missing_reminder_intent":          "请先确认用户明确要求提醒",
		"unsupported_reminder_channel":     "提醒仅支持已授权的 QQ 私聊",
		"invalid_commitment":               "请核对约定内容和类型 reminder 或 conversation",
		"write_not_authorized":             "请确认本人私聊已授权且来源为本轮用户消息",
	}[code]
	if !ok {
		code, hint = "invalid_arguments", "请核对写入参数"
	}
	return WriteRejection{code, parameterError{code + " " + hint}}
}
