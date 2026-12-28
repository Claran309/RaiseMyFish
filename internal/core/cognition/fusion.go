package cognition

import (
	"slices"
	"time"
)

// FuseExperiences 使用从 1 起算的分支名次。缺失分支不计分，避免原始分值尺度影响排序。
func FuseExperiences(semantic, lexical []ExperienceEvent, now time.Time, limit int) []RecalledExperience {
	byID := make(map[string]RecalledExperience)
	for branch, list := range [][]ExperienceEvent{semantic, lexical} {
		for i, e := range list[:min(len(list), RecallBranchTopK)] {
			v := byID[e.ID]
			v.Experience = e
			if branch == 0 {
				v.VectorScore = DefaultRecallVectorWeight / float64(RecallRRFK+i+1)
			} else {
				v.TextScore = DefaultRecallTextWeight / float64(RecallRRFK+i+1)
			}
			v.Score = v.VectorScore + v.TextScore
			v.DecayFactor = RecallDecayFactor(e.OccurredAt, now)
			byID[e.ID] = v
		}
	}
	out := make([]RecalledExperience, 0, len(byID))
	for _, v := range byID {
		out = append(out, v)
	}
	slices.SortFunc(out, func(a, b RecalledExperience) int {
		if a.Score > b.Score {
			return -1
		}
		if a.Score < b.Score {
			return 1
		}
		return b.Experience.OccurredAt.Compare(a.Experience.OccurredAt)
	})
	return out[:min(limit, len(out))]
}
