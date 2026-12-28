package toolruntime

import (
	"context"
	"errors"
	"fmt"
	"strings"

	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/policy"
)

// SpillStore 的读取实现必须在仓储查询中同时匹配 ArtifactID、Scope、ThreadID、OwnerID。
type SpillStore interface {
	SaveArtifact(context.Context, ArtifactInput) (string, error)
	ReadArtifact(context.Context, ArtifactReadRequest) (ArtifactChunk, error)
}
type ArtifactInput struct {
	Caller   Scope
	ThreadID string
	Scope    event.Scope
	OwnerID  string
	ToolName string
	Content  string
	TokenEst int
}
type ArtifactReadRequest struct {
	Caller      Scope
	ArtifactID  string
	ThreadID    string
	Scope       event.Scope
	OwnerID     string
	OffsetRunes int
	LimitRunes  int
}
type ArtifactChunk struct {
	Content string
	HasMore bool
}

// SetSpillStore 在启动前设置外置存储。读取工具需在构建目录时注册。
func (l *Loop) SetSpillStore(store SpillStore) { l.spill = store }

func artifactScope(s Scope) (event.Scope, error) {
	a := s.ContextRequest.Audience
	if strings.TrimSpace(s.ThreadID) == "" || strings.TrimSpace(s.ActorID) == "" ||
		a.ThreadID != "" && a.ThreadID != s.ThreadID || a.ActorID != "" && a.ActorID != s.ActorID ||
		s.ContextRequest.ThreadID != "" && s.ContextRequest.ThreadID != s.ThreadID {
		return "", errors.New("资料访问范围不匹配")
	}
	if a.Private {
		if a.ActorID == "" || a.ThreadID == "" {
			return "", errors.New("缺少私聊身份")
		}
		return event.ScopeUserPrivate, nil
	}
	return event.ScopeRoom, nil
}

// ArtifactRead 只能从调用方取身份，模型仅能指定指针及页范围。
func ArtifactRead(store SpillStore) Tool {
	schema := ArgumentSchema{Strings: []string{"artifact_id"}, Required: "artifact_id", TextKey: "artifact_id", Integers: map[string]int{"offset_runes": 1 << 30, "limit_runes": 900}}
	return Tool{Name: "artifact_read", Description: "按字符偏移读取当前会话的工具资料，默认每页 500 字", Parameters: schema.Parameters(), Risk: policy.RiskRead, MaxRunes: 1050, Timeout: DefaultDBToolTimeout,
		Run: func(ctx context.Context, raw string, s Scope) (Output, error) {
			args, err := schema.Parse(raw)
			if err != nil {
				return Output{}, err
			}
			scope, err := artifactScope(s)
			if err != nil {
				return Output{}, err
			}
			if store == nil {
				return Output{}, errors.New("未配置资料存储")
			}
			limit := args.Numbers["limit_runes"]
			if limit == 0 {
				limit = 500
			}
			req := ArtifactReadRequest{Caller: s, ArtifactID: args.Text["artifact_id"], ThreadID: s.ThreadID, OwnerID: s.ActorID, Scope: scope, OffsetRunes: args.Numbers["offset_runes"], LimitRunes: limit}
			chunk, err := store.ReadArtifact(ctx, req)
			if err != nil {
				return Output{}, fmt.Errorf("读取资料：%w", err)
			}
			runes := []rune(chunk.Content)
			if len(runes) > limit {
				return Output{}, errors.New("资料页超出请求范围")
			}
			text := chunk.Content
			if chunk.HasMore && len(runes) > 0 {
				text += fmt.Sprintf("\n[下一页 offset_runes=%d]", req.OffsetRunes+len(runes))
			}
			return Output{Summary: text, SourceID: req.ArtifactID, Verified: true, Empty: len(runes) == 0}, nil
		}}
}

func summarize(ctx context.Context, s Scope, tool Tool, raw string, store SpillStore) string {
	tokens := corecontext.EstimateTokens(raw)
	text := strings.TrimSpace(raw)
	if tokens <= 1200 || tool.Name == "artifact_read" {
		return clip(text, tool.MaxRunes)
	}
	marker := "\n…（结果过长，已截断）…\n"
	if scope, err := artifactScope(s); err == nil && store != nil {
		id, err := store.SaveArtifact(ctx, ArtifactInput{Caller: s, Scope: scope, ThreadID: s.ThreadID, OwnerID: s.ActorID, ToolName: tool.Name, Content: raw, TokenEst: tokens})
		if err == nil && strings.TrimSpace(id) != "" {
			marker = fmt.Sprintf("\n[artifact:%s | tokens=%d | 可调用 artifact_read 分页读取]\n", id, tokens)
		}
	}
	// 预留工具名称和协议前缀，避免后续消息裁剪破坏指针。
	r := []rune(text)
	n := min(tool.MaxRunes, 1000) - len([]rune(marker))
	if n < 2 {
		return clip(text, tool.MaxRunes)
	}
	n = min(n, len(r))
	return string(r[:n/2]) + marker + string(r[len(r)-(n-n/2):])
}
