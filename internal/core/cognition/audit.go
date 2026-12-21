package cognition

type RunAudit struct {
	Request
	JobID, AttemptID, Status, ErrorCode       string
	Generation, From, To, Version, DurationMS int64
	Usage                                     Usage
	IDs                                       []string
	Ops                                       []AppliedOp
}

func (x ConsolidationCommit) Audit(code string, ops []AppliedOp) (RunAudit, error) {
	s := x.Snapshot
	a := RunAudit{Request: x.Request, JobID: x.JobID, AttemptID: x.Attempt(), Generation: x.Generation, From: s.CoveredFromSeq, To: s.CoveredToSeq, Version: max(1, s.Version), Usage: x.Usage, DurationMS: x.DurationMS, IDs: []string{}, Ops: ops, ErrorCode: code}
	if !x.Usage.Valid() || x.DurationMS < 0 {
		return a, ErrRejected
	}
	switch code {
	case "":
		if ops == nil {
			return a, ErrRejected
		}
		a.Status = "committed"
		if x.Proposal.Noop {
			a.Status = "noop"
		}
	case "input_exceeds_budget", "budget_blocked", "failed", "rejected", "conflict":
		a.Status = code
		if code == "input_exceeds_budget" {
			a.Status = "rejected"
		}
		a.Ops = []AppliedOp{}
	default:
		return a, ErrRejected
	}
	for _, e := range s.Dependencies.Events {
		if !opaqueID(e.ID) {
			return a, ErrRejected
		}
		a.IDs = append(a.IDs, e.ID)
	}
	return a, nil
}
