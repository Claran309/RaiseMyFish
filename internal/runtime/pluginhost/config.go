package pluginhost

import (
	p "RaiseMyFish/internal/core/plugin"
	"fmt"
	"slices"
)

func cloneValue(v any) any {
	switch x := v.(type) {
	case []string:
		return slices.Clone(x)
	case []any:
		y := make([]any, len(x))
		for i, item := range x {
			y[i] = cloneValue(item)
		}
		return y
	case map[string]any:
		return cloneConfig(x)
	}
	return v
}
func cloneConfig(src map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range src {
		out[k] = cloneValue(v)
	}
	return out
}
func cloneManifest(m p.Manifest) p.Manifest {
	m.Parameters = slices.Clone(m.Parameters)
	m.Commands = slices.Clone(m.Commands)
	for i, c := range m.Commands {
		m.Commands[i].Aliases = slices.Clone(c.Aliases)
	}
	m.Config = slices.Clone(m.Config)
	for i, c := range m.Config {
		m.Config[i].Default = cloneValue(c.Default)
	}
	m.Schedules = slices.Clone(m.Schedules)
	x := &m.Permission
	x.AllowedChannels = slices.Clone(x.AllowedChannels)
	x.AllowedScopes = slices.Clone(x.AllowedScopes)
	x.Capabilities = slices.Clone(x.Capabilities)
	v := &m.Prototypes
	v.Positive = slices.Clone(v.Positive)
	v.Negative = slices.Clone(v.Negative)
	v.Regex = slices.Clone(v.Regex)
	v.Hints = slices.Clone(v.Hints)
	return m
}
func settings(fields []p.ConfigFieldSpec, values map[string]any) (map[string]any, error) {
	out := map[string]any{}
	seen := map[string]bool{}
	for _, f := range fields {
		if f.Name == "" || seen[f.Name] || !slices.Contains([]string{"string", "bool", "int", "list"}, f.Type) {
			return nil, fmt.Errorf("配置声明无效 %q", f.Name)
		}
		seen[f.Name] = true
		v, ok := values[f.Name]
		if !ok {
			v = f.Default
		}
		if v == nil && !f.Required {
			continue
		}
		typ := ""
		switch v.(type) {
		case string:
			typ = "string"
		case bool:
			typ = "bool"
		case int, int64:
			typ = "int"
		case []any, []string:
			typ = "list"
		}
		if typ != f.Type {
			return nil, fmt.Errorf("配置类型错误 %q", f.Name)
		}
		out[f.Name] = cloneValue(v)
	}
	for k := range values {
		if !seen[k] {
			return nil, fmt.Errorf("未知配置 %q", k)
		}
	}
	return out, nil
}
