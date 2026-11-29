package self

import "context"

// FactKind 是自我事实检测的类别。
type FactKind string

const (
	FactOnline  FactKind = "online"
	FactSaid    FactKind = "said"
	FactDid     FactKind = "did"
	FactStream  FactKind = "stream"
	FactUnknown FactKind = "unknown"
)

// FactVerdict 是账本事实检测的三值结果。
type FactVerdict string

const (
	VerdictSupported    FactVerdict = "supported"
	VerdictContradicted FactVerdict = "contradicted"
	VerdictUnknown      FactVerdict = "unknown"
	VerdictAmbiguous    FactVerdict = "ambiguous"
)

// FactClaim 是被检测的自我断言。
type FactClaim struct {
	Kind      FactKind
	Subject   string
	Predicate string
	From      *int64
	To        *int64
	At        *int64
	Raw       string
}

// FactEvidence 是账本中的一条可公开引用的证据。
type FactEvidence struct {
	Kind     string
	ID       string
	Summary  string
	At       int64
	Verified bool
}

// FactResult 是事实检测输出；Summary 不包含凭据或完整私密正文。
type FactResult struct {
	Verdict  FactVerdict
	Summary  string
	Evidence []FactEvidence
}

// FactGuard 检查自我断言与账本是否一致。
type FactGuard interface {
	Check(context.Context, FactClaim) (FactResult, error)
}
