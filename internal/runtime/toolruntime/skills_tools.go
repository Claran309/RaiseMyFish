package toolruntime

import (
	"RaiseMyFish/internal/core/policy"
	"RaiseMyFish/internal/skills"
	"context"
	"errors"
	"io/fs"
	"strings"
)

func SkillTools(r *skills.Registry) []Tool {
	if len(r.List()) == 0 {
		return nil
	}
	var tools []Tool
	for _, name := range []string{"skill_read", "skill_read_file"} {
		fields := []string{"name"}
		if name == "skill_read_file" {
			fields = append(fields, "path")
		}
		args := ArgumentSchema{Strings: fields, Required: "name"}
		tools = append(tools, Tool{Name: name, Risk: policy.RiskRead, Description: map[string]string{"skill_read": "读取技能说明", "skill_read_file": "读取技能 references/ 下的资料"}[name], Parameters: objectSchema(fields, fields, false), MaxRunes: 1100, Run: func(ctx context.Context, raw string, _ Scope) (Output, error) {
			a, err := args.Parse(raw)
			if err != nil {
				return Output{}, err
			}
			key := a.Text["name"]
			var body string
			if name == "skill_read" {
				body, err = r.Read(key)
			} else {
				path := a.Text["path"]
				if !fs.ValidPath(path) || !strings.HasPrefix(path, "references/") || strings.ContainsAny(path, "\\:") {
					return Output{}, parameterError{"仅允许 references/ 下的相对路径"}
				}
				body, err = r.ReadFile(key, path)
			}
			if err != nil {
				return Output{}, errors.New("技能资料不可用")
			}
			return Output{Summary: body, SourceID: key, Verified: true}, nil
		}})
	}
	return tools
}
