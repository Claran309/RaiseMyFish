package context

import (
	"fmt"
	"sort"
	"strings"
)

const (
	// MaxPromptLessons 为单轮注入 Tier 2 动态尾部的程序性经验上限（2–3 条）。
	MaxPromptLessons = 3
	// ProceduralLessonsOpenTag 为程序性经验显式边界起始标签。
	ProceduralLessonsOpenTag = "<procedural_lessons>"
	// ProceduralLessonsCloseTag 为程序性经验显式边界闭合标签。
	ProceduralLessonsCloseTag = "</procedural_lessons>"
	// ProceduralLessonsDisclaimer 为程序性经验必须附带的权威边界声明。
	ProceduralLessonsDisclaimer = "仅为历史经验参考，若与当前语境或 L0 核心人设冲突一律以后者为准"
)

// PromptTier 标识 Prompt Cache 分层编排中的静态前缀层与动态尾部层。
type PromptTier string

const (
	// PromptTier0Static 表示缓存断点 1 前严格渠道/档位无关的完全静态全局层（硬约束 + L0 宪法 + 静态人格核心）。
	PromptTier0Static PromptTier = "tier0_static"
	// PromptTier1Channel 表示缓存断点 2 前的渠道与路由档位固定层（渠道/档位工具目录 + 渠道格式契约与房间固定规则）。
	PromptTier1Channel PromptTier = "tier1_channel_static"
	// PromptTier2Dynamic 表示静态断点之后的动态尾部层（当轮程序性经验 + M2 状态 + 动态场景与对话）。
	PromptTier2Dynamic PromptTier = "tier2_dynamic"
)

// SectionTier 返回指定上下文段所属的 Prompt Cache 分层。
func SectionTier(s Section) PromptTier {
	switch s {
	case SectionSafety, SectionConstitution, SectionPersona, SectionPersonaSnapshot:
		return PromptTier0Static
	case SectionToolSchemas, SectionChannelRules:
		return PromptTier1Channel
	default:
		return PromptTier2Dynamic
	}
}

// ProceduralLessonView 是注入到 Tier 2 动态尾部的程序性经验只读视图。
type ProceduralLessonView struct {
	ID               string `json:"id"`
	RuleKey          string `json:"rule_key"`
	TrustTier        string `json:"trust_tier"`
	Title            string `json:"title"`
	AppliesWhen      string `json:"applies_when"`
	DoesNotApplyWhen string `json:"does_not_apply_when,omitempty"`
	Guidance         string `json:"guidance"`
}

// escapeLessonField 转义可能闭合边界标签或伪造结构标签的尖括号并清除回车控制符。
func escapeLessonField(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	repl := strings.NewReplacer("\r", "", "<", "&lt;", ">", "&gt;")
	return repl.Replace(s)
}

// FormatProceduralLessons 将至多 3 条程序性经验封装为带显式边界标签与 L0 优先声明的 Tier 2 文本块，
// 并对全部渲染字段做边界标签转义，防止内嵌闭合标签逃逸。
func FormatProceduralLessons(lessons []ProceduralLessonView) (text string, lines []string, items []ItemRef, capped []ProceduralLessonView) {
	if len(lessons) == 0 {
		return "", nil, nil, nil
	}
	capped = make([]ProceduralLessonView, 0, min(len(lessons), MaxPromptLessons))
	lines = make([]string, 0, min(len(lessons), MaxPromptLessons))
	items = make([]ItemRef, 0, min(len(lessons), MaxPromptLessons))
	for _, l := range lessons {
		title := escapeLessonField(l.Title)
		guidance := escapeLessonField(l.Guidance)
		if title == "" || guidance == "" {
			continue
		}
		if len(capped) >= MaxPromptLessons {
			break
		}
		ruleKey := escapeLessonField(l.RuleKey)
		trustTier := escapeLessonField(l.TrustTier)
		capped = append(capped, l)
		var b strings.Builder
		fmt.Fprintf(&b, "%d. [%s|%s] %s", len(capped), ruleKey, trustTier, title)
		if aw := escapeLessonField(l.AppliesWhen); aw != "" {
			b.WriteString("\n   适用条件：")
			b.WriteString(aw)
		}
		if daw := escapeLessonField(l.DoesNotApplyWhen); daw != "" {
			b.WriteString("\n   不适用边界：")
			b.WriteString(daw)
		}
		b.WriteString("\n   参考指引：")
		b.WriteString(guidance)
		lines = append(lines, b.String())
		items = append(items, ItemRef{Kind: "procedural_lesson", ID: l.ID, Label: ruleKey})
	}
	if len(capped) == 0 {
		return "", nil, nil, nil
	}
	return wrapProceduralLessonsBlock(lines), lines, items, capped
}

func wrapProceduralLessonsBlock(lines []string) string {
	if len(lines) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(ProceduralLessonsOpenTag)
	b.WriteByte('\n')
	b.WriteString("声明：")
	b.WriteString(ProceduralLessonsDisclaimer)
	b.WriteString("。\n")
	b.WriteString(strings.Join(lines, "\n"))
	b.WriteByte('\n')
	b.WriteString(ProceduralLessonsCloseTag)
	return b.String()
}

// TieredPrompt 按 Tier 0 / Tier 1 / Tier 2 显式拆分渲染结果，便于 Prompt Cache 断点校验与单测断言。
type TieredPrompt struct {
	Tier0Static  string
	Tier1Channel string
	Tier2Dynamic string
	StaticPrefix string
	Full         string
}

// RenderTiered 按静态前缀（Tier 0/1）与动态尾部（Tier 2）拆分渲染，且 Full 与 DefaultRenderer 逐字节一致。
func RenderTiered(s Snapshot, sections []SectionData) TieredPrompt {
	var t0, t1, t2 []SectionData
	for _, sec := range sections {
		if strings.TrimSpace(sec.Text) == "" {
			continue
		}
		switch SectionTier(sec.Section) {
		case PromptTier0Static:
			t0 = append(t0, sec)
		case PromptTier1Channel:
			t1 = append(t1, sec)
		default:
			t2 = append(t2, sec)
		}
	}
	renderSlice := func(list []SectionData) string {
		if len(list) == 0 {
			return ""
		}
		ordered := append([]SectionData(nil), list...)
		sort.SliceStable(ordered, func(i, j int) bool {
			return renderOrder(ordered[i].Section) < renderOrder(ordered[j].Section)
		})
		var b strings.Builder
		for _, sec := range ordered {
			if b.Len() > 0 {
				b.WriteString("\n\n")
			}
			b.WriteString("## ")
			b.WriteString(sectionTitle(sec.Section))
			b.WriteByte('\n')
			b.WriteString(strings.TrimSpace(sec.Text))
		}
		return b.String()
	}
	joinNonEmpty := func(parts ...string) string {
		nonEmpty := make([]string, 0, len(parts))
		for _, part := range parts {
			if part != "" {
				nonEmpty = append(nonEmpty, part)
			}
		}
		return strings.Join(nonEmpty, "\n\n")
	}
	tier0 := renderSlice(t0)
	tier1 := renderSlice(t1)
	tier2 := renderSlice(t2)
	staticPrefix := joinNonEmpty(tier0, tier1)
	full := joinNonEmpty(staticPrefix, tier2)
	_ = s
	return TieredPrompt{
		Tier0Static:  tier0,
		Tier1Channel: tier1,
		Tier2Dynamic: tier2,
		StaticPrefix: staticPrefix,
		Full:         full,
	}
}
