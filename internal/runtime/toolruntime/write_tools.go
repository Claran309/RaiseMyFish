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
		props["shared_cross_channel"] = map[string]string{"type": "boolean"}
		required = append(required, "shared_cross_channel")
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
		desc := "记录用户本人明确陈述的记忆，origin 只能为 user"
		required := fields
		if name == "commitment_upsert" {
			fields = []string{"action_summary", "kind", "due_at"}
			required = fields[:2:2]
			desc = "记录明确约定，due_at 用 RFC3339，定时提醒 kind 为 reminder"
		}
		tools = append(tools, Tool{Name: name, Description: desc, Parameters: objectSchema(fields, required, true), Risk: operator.RiskWriteLocal, Timeout: DefaultDBToolTimeout, Run: func(ctx context.Context, raw string, s Scope) (Output, error) {
			q := s.ContextRequest
			if !operator.DecideTool(policy.DefaultToolPolicy(), operator.RiskWriteLocal, s.call(name, raw)).Allowed || s.tainted || q.Opportunity == nil || q.Opportunity.ID == "" || q.SnapshotID == "" || q.Opportunity.AddresseeID != s.ActorID || len(q.Opportunity.EventIDs) == 0 {
				return Output{}, errors.New("缺少已授权的本轮写入来源")
			}
			subject := WriteSubject{q.Audience, q.Opportunity.ID, append([]string(nil), q.Opportunity.EventIDs...)}
			var obj map[string]json.RawMessage
			var shared *bool
			bad := parameterError{"写入参数无效"}
			if len(raw) > 16384 || json.Unmarshal([]byte(raw), &obj) != nil || json.Unmarshal(obj["shared_cross_channel"], &shared) != nil || shared == nil {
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
				if json.Unmarshal(v, &str) != nil || strings.TrimSpace(str) == "" || strings.ContainsRune(str, 0) || strings.Contains(str, "rmf_data_") {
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
