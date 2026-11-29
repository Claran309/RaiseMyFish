package self

import (
	"context"
	"errors"
	"strings"
	"time"
)

// GrowthProposal 是人格/自我模型的候选变化。
type GrowthProposal struct {
	Kind         string
	Candidate    string
	Evidence     []string
	DistinctDays int
}

// GrowthGate 是成长门槛。
type GrowthGate struct {
	MinEvidence     int
	MinDistinctDays int
	MaxPerWeek      int
}

// DefaultGrowthGate 默认要求多次跨天证据，且一周最多一条。
func DefaultGrowthGate() GrowthGate {
	return GrowthGate{MinEvidence: 3, MinDistinctDays: 2, MaxPerWeek: 1}
}

// EvaluateGrowth 只产生候选/拒绝记录；核心人格与安全边界不可由单条消息改写。
func EvaluateGrowth(now time.Time, recent []GrowthLog, proposal GrowthProposal, gate GrowthGate) GrowthLog {
	if gate.MinEvidence <= 0 {
		gate.MinEvidence = 3
	}
	if gate.MinDistinctDays <= 0 {
		gate.MinDistinctDays = 2
	}
	if gate.MaxPerWeek <= 0 {
		gate.MaxPerWeek = 1
	}
	status := "pending"
	reason := "等待主人审批"
	switch strings.ToLower(strings.TrimSpace(proposal.Kind)) {
	case "core", "identity", "values", "safety":
		status = "rejected"
		reason = "核心人格/安全边界不允许自动成长"
	case "preference", "belief", "goal", "curiosity":
		if len(proposal.Evidence) < gate.MinEvidence || proposal.DistinctDays < gate.MinDistinctDays {
			status = "rejected"
			reason = "证据不足或未跨天出现"
		} else {
			count := 0
			for _, log := range recent {
				if log.CreatedAt.After(now.Add(-7*24*time.Hour)) && (log.Status == "pending" || log.Status == "approved") {
					count++
				}
			}
			if count >= gate.MaxPerWeek {
				status = "rejected"
				reason = "一周成长变更已达上限"
			}
		}
	default:
		status = "rejected"
		reason = "未知成长类别"
	}
	return GrowthLog{
		ID:   "growth-" + now.UTC().Format("20060102150405.000000000"),
		Kind: proposal.Kind, Candidate: proposal.Candidate,
		Evidence: append([]string(nil), proposal.Evidence...), Gate: reason,
		Status: status, CreatedAt: now.UTC(),
	}
}

// GrowthService 记录成长门槛结果。
type GrowthService struct {
	store GrowthStore
	now   Clock
	gate  GrowthGate
}

// NewGrowthService 构造成长服务。
func NewGrowthService(store GrowthStore, now Clock, gate GrowthGate) (*GrowthService, error) {
	if store == nil {
		return nil, errors.New("成长存储不能为 nil")
	}
	if now == nil {
		now = time.Now
	}
	return &GrowthService{store: store, now: now, gate: gate}, nil
}

// Propose 评估并保存成长候选。
func (s *GrowthService) Propose(ctx context.Context, proposal GrowthProposal) (GrowthLog, error) {
	recent, err := s.store.ListGrowth(ctx, 20)
	if err != nil {
		return GrowthLog{}, err
	}
	log := EvaluateGrowth(s.now().UTC(), recent, proposal, s.gate)
	if err := s.store.SaveGrowth(ctx, log); err != nil {
		return GrowthLog{}, err
	}
	return log, nil
}
