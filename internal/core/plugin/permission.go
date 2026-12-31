package plugin

import (
	"errors"
	"math"
	"regexp"
	"slices"
	"strings"
)

func ValidID(id string) bool {
	ok, _ := regexp.MatchString("^[a-z][a-z0-9_-]{0,63}$", id)
	return ok
}
func (p PermissionSpec) Valid() bool {
	valid := func(xs []string, choices ...string) bool {
		for _, x := range xs {
			if !slices.Contains(choices, x) {
				return false
			}
		}
		return true
	}
	return len(p.AllowedChannels) > 0 && len(p.AllowedScopes) > 0 && valid(p.AllowedChannels, "qq", "dm", "comment", "live") && valid(p.AllowedScopes, "private", "group") && rank(p.MinRole) > 0 && valid(p.Capabilities, "kv", "llm_proxy", "cron", "local_sys", "http_allowlist")
}
func rank(role string) int { return slices.Index([]string{"anyone", "trusted", "owner"}, role) + 1 }
func (p PermissionSpec) Allows(a Access) bool {
	return p.Valid() && slices.Contains(p.AllowedChannels, a.Channel) && slices.Contains(p.AllowedScopes, a.Scope) && rank(a.Role) >= rank(p.MinRole) && (a.Scope != "group" || !p.RequireAtInGroup || a.At)
}
func ValidateKey(id, key string) error {
	if !ValidID(id) || strings.TrimSpace(key) == "" || strings.ContainsRune(key, 0) {
		return errors.New("插件或键无效")
	}
	return nil
}
func ValidatePrototypes(id string, items []Prototype) error {
	if !ValidID(id) {
		return errors.New("插件无效")
	}
	seen := map[string]bool{}
	for _, v := range items {
		if (v.Kind != "pos" && v.Kind != "neg") || ValidateKey(id, v.Phrase) != nil || seen[v.Kind+v.Phrase] || len(v.Embedding) != 0 && len(v.Embedding) != 1024 {
			return errors.New("原型无效")
		}
		seen[v.Kind+v.Phrase] = true
		for _, n := range v.Embedding {
			if math.Abs(float64(n)) > 65504 || math.IsNaN(float64(n)) {
				return errors.New("向量无效")
			}
		}
	}
	return nil
}
