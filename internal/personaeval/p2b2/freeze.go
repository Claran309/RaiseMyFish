// Package p2b2 仅在隔离的合成轨迹上执行配对评测。
package p2b2

import (
	c "RaiseMyFish/internal/core/cognition"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"math"
)

//go:embed dev.json
var dev []byte

//go:embed holdout.json
var holdout []byte

type Step struct {
	Body, Question, Want, Ban string
	Day, Delete               int
	Restart, Intent           bool
}
type Trace struct {
	ID    string
	Steps []Step
}
type Protocol struct {
	CodeSHA, Phase, ModelParams, Scoring string
	ContextTokens                        int
	MinGain, CostTolerance               float64
}
type Manifest struct {
	Protocol
	DatasetSHA256, PromptSHA256 string
}

func digest(b []byte) string { v := sha256.Sum256(b); return hex.EncodeToString(v[:]) }
func dataset(phase string) []byte {
	switch phase {
	case "dev":
		return dev
	case "holdout":
		return holdout
	}
	return nil
}
func Freeze(p Protocol, prompts string) (Manifest, error) {
	code, err := hex.DecodeString(p.CodeSHA)
	data := dataset(p.Phase)
	if err != nil || len(code) != 20 || len(data) == 0 || prompts == "" || p.ModelParams == "" || p.Scoring == "" || p.ContextTokens <= 0 || p.CostTolerance < 0 || math.IsNaN(p.MinGain) || math.IsNaN(p.CostTolerance) || math.IsInf(p.CostTolerance, 0) || math.Abs(p.MinGain) > 1 {
		return Manifest{}, c.ErrRejected
	}
	return Manifest{p, digest(data), digest([]byte(prompts))}, nil
}
func (m Manifest) Verify(p Protocol, prompts string) ([]Trace, error) {
	current, err := Freeze(p, prompts)
	if err != nil || current != m {
		return nil, c.ErrConflict
	}
	var traces []Trace
	if err := json.Unmarshal(dataset(p.Phase), &traces); err != nil {
		return nil, c.ErrRejected
	}
	return traces, nil
}
