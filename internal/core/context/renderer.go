package context

import (
	"sort"
	"strings"
)

// Renderer 把快照渲染为模型输入；纯函数，不读外部状态。
type Renderer interface {
	Render(Snapshot, []SectionData) string
}

// DefaultRenderer 使用稳定段标题，便于 prefix cache 与人工审计。
type DefaultRenderer struct{}

// Render 实现 Renderer。
func (DefaultRenderer) Render(s Snapshot, sections []SectionData) string {
	ordered := append([]SectionData(nil), sections...)
	sort.SliceStable(ordered, func(i, j int) bool {
		return renderOrder(ordered[i].Section) < renderOrder(ordered[j].Section)
	})
	var b strings.Builder
	for _, section := range ordered {
		if strings.TrimSpace(section.Text) == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString("## ")
		b.WriteString(sectionTitle(section.Section))
		b.WriteByte('\n')
		b.WriteString(strings.TrimSpace(section.Text))
	}
	return b.String()
}

func sectionTitle(s Section) string {
	switch s {
	case SectionSafety:
		return "硬约束"
	case SectionConstitution:
		return "宪法"
	case SectionToolSchemas:
		return "工具定义"
	case SectionChannelRules:
		return "渠道与房间固定规则"
	case SectionPersona:
		return "人格核心"
	case SectionPersonaSnapshot:
		return "人格静态快照"
	case SectionTemporal:
		return "当前时间与状态"
	case SectionSessionRelation:
		return "会话关系摘要"
	case SectionSelf:
		return "自我卡"
	case SectionL5State:
		return "瞬时状态"
	case SectionScene:
		return "当前场景"
	case SectionInjection:
		return "主人临时注入（当前场景正在生效）"
	case SectionPinned:
		return "必须遵守的事实与约定"
	case SectionTrigger:
		return "本轮触发"
	case SectionAttachments:
		return "本轮消息附图"
	case SectionParticipants:
		return "参与者"
	case SectionPerception:
		return "最近感知"
	case SectionMemory:
		return "记忆"
	case SectionHistory:
		return "历史区间记忆（仅供回顾）"
	case SectionKnowledge:
		return "知识"
	case SectionRecent:
		return "最近原文"
	case SectionTools:
		return "工具证据"
	case SectionPolicy:
		return "策略提示"
	case SectionProceduralLessons:
		return "程序性经验参考"
	default:
		return string(s)
	}
}
