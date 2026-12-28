package toolruntime

import (
	"RaiseMyFish/internal/operator"
	"RaiseMyFish/internal/skills"
	"errors"
	"slices"
	"strings"
)

// Capability 的探测函数只在构建时调用。
type Capability struct {
	Name    string
	Enabled func() bool
	Tools   []Tool
}
type CapabilityRegistry struct {
	*Registry
	active, disabled []string
}

func (r *CapabilityRegistry) ActiveCapabilities() []string { return slices.Clone(r.active) }
func (r *CapabilityRegistry) DisabledBoundaries() []string { return slices.Clone(r.disabled) }

type CapabilityOptions struct {
	Base         []Tool
	WebSearchKey string
	WebSearch    Tool
	Skills       *skills.Registry
	Writer       LocalWriter
	Artifacts    SpillStore
	Gateway      *operator.ToolGateway
	Extra        []Capability
}

func NewCapabilityRegistry(o CapabilityOptions) (*CapabilityRegistry, error) {
	r := &CapabilityRegistry{}
	slots := []Capability{
		{"web_search", func() bool { return strings.TrimSpace(o.WebSearchKey) != "" && o.WebSearch.Name == "web_search" }, []Tool{o.WebSearch}},
		{"skills", func() bool { return o.Skills != nil }, SkillTools(o.Skills)},
		{"memory_write", func() bool { return o.Writer != nil }, WriteTools(o.Writer)},
		{"artifact_read", func() bool { return o.Artifacts != nil }, []Tool{ArtifactRead(o.Artifacts)}},
	}
	var tools []Tool
	for _, t := range o.Base {
		if strings.TrimSpace(t.Name) == "web_search" {
			if slots[0].Tools[0].Name == "" {
				o.WebSearch = t
				slots[0].Tools[0] = t
			}
			continue
		}
		tools = append(tools, t)
	}
	seen := map[string]bool{}
	for _, slot := range append(slots, o.Extra...) {
		if slot.Name == "" || seen[slot.Name] {
			return nil, errors.New("能力名为空或重复")
		}
		seen[slot.Name] = true
		if slot.Enabled == nil || !slot.Enabled() || len(slot.Tools) == 0 {
			r.disabled = append(r.disabled, slot.Name)
			continue
		}
		r.active = append(r.active, slot.Name)
		tools = append(tools, slot.Tools...)
	}
	// 基础清单及扩展槽位也不能绕过内置能力的开关。
	for _, tool := range tools {
		owner := map[string]string{"web_search": "web_search", "skill_read": "skills", "skill_read_file": "skills", "memory_upsert": "memory_write", "commitment_upsert": "memory_write", "artifact_read": "artifact_read"}[strings.TrimSpace(tool.Name)]
		if owner != "" && !slices.Contains(r.active, owner) {
			return nil, errors.New("基础工具与禁用能力冲突")
		}
	}
	var err error
	r.Registry, err = NewRegistry(tools...)
	if err != nil {
		return nil, err
	}
	r.gateway = o.Gateway
	return r, nil
}
