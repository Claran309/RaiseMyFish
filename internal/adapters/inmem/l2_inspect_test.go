package inmem

import c "RaiseMyFish/internal/core/cognition"

// 仅供双后端契约测试核对已提交状态。
func (s *ShadowStore) InspectL2(run, id string) (string, string, []c.AppliedOp, int, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var a c.RunAudit
	for _, v := range s.audits {
		if v.RunID == run {
			a = v
		}
	}
	v := s.views[c.Target{ID: id, IsUnit: true}]
	return a.Status, a.ErrorCode, a.Ops, len(s.views) + len(s.reverse) + len(s.privacy), v.governed && v.Body == ""
}
