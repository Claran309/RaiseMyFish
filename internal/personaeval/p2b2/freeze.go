// Package p2b2 仅在隔离的合成轨迹上执行配对评测。
package p2b2

import (
	"RaiseMyFish/internal/adapters/llm"
	c "RaiseMyFish/internal/core/cognition"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
)

//go:embed dev.json
var dev []byte

//go:embed dev_v2.json
var devV2 []byte

type Step struct {
	// 更正对象所依据的历史经历序号（从 1 开始）。仅供评估，零值不推断对象。
	CorrectionTarget int `json:",omitempty"`
	// GapSec 从前一探针推进到本条经历，ProbeSec 从本条经历推进到本次提问。
	GapSec, ProbeSec          int
	WantAny                   []string
	Correction                bool
	Body, Question, Want, Ban string
	Day, Delete               int
	Restart, Intent           bool
}
type Trace struct {
	ID, Tier string
	Steps    []Step
}
type Protocol struct {
	DatasetVersion                       string
	SilenceSec, BacklogCount             int
	CodeSHA, Phase, ModelParams, Scoring string
	ContextTokens                        []int
	HoldoutPath, HoldoutSHA256           string
	MinGain, CostTolerance               float64
}
type Manifest struct {
	Protocol
	DatasetSHA256, PromptSHA256 string
}

func digest(b []byte) string { v := sha256.Sum256(b); return hex.EncodeToString(v[:]) }

func dataset(p Protocol) ([]byte, error) {
	if p.Phase == "dev" && p.HoldoutPath == "" && p.HoldoutSHA256 == "" {
		switch p.DatasetVersion {
		case "", "v1":
			return dev, nil
		case "v2":
			return devV2, nil
		}
		return nil, c.ErrRejected
	}
	// 正式数据必须事前独立指定摘要，只读打开仓库外文件，绝不回退到冒烟夹具。
	if p.Phase != "holdout" || len(p.HoldoutSHA256) != 64 || !filepath.IsAbs(p.HoldoutPath) {
		return nil, c.ErrRejected
	}
	path, err := filepath.EvalSymlinks(p.HoldoutPath)
	if err != nil {
		return nil, c.ErrRejected
	}
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); !os.IsNotExist(err) {
			return nil, c.ErrRejected
		}
		if dir == filepath.Dir(dir) {
			break
		}
	}
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, c.ErrRejected
	}
	b, err := root.ReadFile(filepath.Base(path))
	if closeErr := root.Close(); closeErr != nil {
		return nil, c.ErrRejected
	}
	if err != nil || digest(b) != p.HoldoutSHA256 {
		return nil, c.ErrConflict
	}
	return b, nil
}
func Freeze(p Protocol, prompts string) (Manifest, error) {
	b, err := dataset(p)
	if err != nil {
		return Manifest{}, err
	}
	return freeze(p, prompts, b)
}
func freeze(p Protocol, prompts string, b []byte) (Manifest, error) {
	if p.DatasetVersion != "" && p.DatasetVersion != "v1" && p.DatasetVersion != "v2" || p.SilenceSec < 0 || p.SilenceSec > math.MaxInt32 || p.BacklogCount < 0 {
		return Manifest{}, c.ErrRejected
	}
	if p.DatasetVersion == "v2" || p.SilenceSec != 0 || p.BacklogCount != 0 {
		defaults := (c.Schedule{}).Defaults()
		if p.SilenceSec == 0 {
			p.SilenceSec = int(defaults.Quiet.Seconds())
		}
		if p.BacklogCount == 0 {
			p.BacklogCount = defaults.Backlog
		}
	}
	code, err := hex.DecodeString(p.CodeSHA)
	if err != nil || len(code) != 20 || len(b) == 0 || prompts == "" || p.ModelParams == "" || p.Scoring == "" || len(p.ContextTokens) == 0 || p.CostTolerance < 0 || math.IsNaN(p.MinGain) || math.IsNaN(p.CostTolerance) || math.IsInf(p.CostTolerance, 0) || p.MinGain < 0 || p.MinGain > 1 {
		return Manifest{}, c.ErrRejected
	}
	for i, n := range p.ContextTokens {
		if n <= 0 || slices.Contains(p.ContextTokens[:i], n) {
			return Manifest{}, c.ErrRejected
		}
	}
	p.ContextTokens = slices.Clone(p.ContextTokens)
	if p.MinGain == 0 {
		p.MinGain = .15
	}
	return Manifest{p, digest(b), digest([]byte(llm.PromptVersion + "\x00" + prompts))}, nil
}
func (m Manifest) Verify(p Protocol, prompts string) ([]Trace, error) {
	b, err := dataset(p)
	if err != nil {
		return nil, err
	}
	return m.verify(p, prompts, b)
}
func (m Manifest) verify(p Protocol, prompts string, b []byte) ([]Trace, error) {
	current, err := freeze(p, prompts, b)
	if err != nil || !reflect.DeepEqual(current, m) {
		return nil, c.ErrConflict
	}
	var traces []Trace
	if json.Unmarshal(b, &traces) != nil || len(traces) == 0 {
		return nil, c.ErrRejected
	}
	ids := map[string]bool{}
	for _, tr := range traces {
		if tr.ID == "" || ids[tr.ID] || len(tr.Steps) == 0 || tr.Tier != "S" && tr.Tier != "M" && tr.Tier != "L" {
			return nil, c.ErrRejected
		}
		ids[tr.ID] = true
		day := 0
		for i, x := range tr.Steps {
			if x.CorrectionTarget < 0 || x.CorrectionTarget > i || x.CorrectionTarget != 0 && !x.Correction {
				return nil, c.ErrRejected
			}
			if x.GapSec < 0 || x.ProbeSec < 0 || x.GapSec > math.MaxInt32 || x.ProbeSec > math.MaxInt32 || x.Day > 100000 || x.Day < day || x.Delete < 0 || x.Delete > i || x.Body == "" || x.Question == "" || strings.TrimSpace(x.Want) == "" && len(x.WantAny) == 0 {
				return nil, c.ErrRejected
			}
			for _, word := range x.WantAny {
				if strings.TrimSpace(word) == "" {
					return nil, c.ErrRejected
				}
			}
			day = x.Day
		}
	}
	return traces, nil
}
