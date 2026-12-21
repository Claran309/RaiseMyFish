package llm

import (
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/id"
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type completionEnvelope struct {
	ID, Model, Object, Provider string
	Created                     int64
	Fingerprint                 string `json:"system_fingerprint"`
	Choices                     []struct {
		Index    int
		Finish   string `json:"finish_reason"`
		Logprobs json.RawMessage
		Message  struct {
			Role, Content string
			Reasoning     string `json:"reasoning_content"`
		}
	}
	Usage struct {
		Prompt        int64           `json:"prompt_tokens"`
		Completion    int64           `json:"completion_tokens"`
		Total         int64           `json:"total_tokens"`
		Hit           int64           `json:"prompt_cache_hit_tokens"`
		Miss          int64           `json:"prompt_cache_miss_tokens"`
		Details       json.RawMessage `json:"completion_tokens_details"`
		PromptDetails json.RawMessage `json:"prompt_tokens_details"`
	}
}

// 先按对象作用域检查键。拒绝大小写别名覆盖、深层嵌套与结构化空值。
func uniqueValue(d *json.Decoder, depth int, proposal bool) bool {
	if depth > 32 {
		return false
	}
	tok, err := d.Token()
	if err != nil || proposal && tok == nil {
		return false
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return true
	}
	seen := map[string]bool{}
	for d.More() {
		if delim == '{' {
			key, err := d.Token()
			k, ok := key.(string)
			if err != nil || !ok || len(k) != utf8.RuneCountInString(k) || seen[strings.ToLower(k)] || k != strings.ToLower(k) {
				return false
			}
			seen[strings.ToLower(k)] = true
		}
		if !uniqueValue(d, depth+1, proposal) {
			return false
		}
	}
	_, err = d.Token()
	return err == nil
}
func strictJSON(buf []byte, v any, proposal bool) bool {
	if !utf8.Valid(buf) || !uniqueValue(json.NewDecoder(bytes.NewReader(buf)), 0, proposal) {
		return false
	}
	d := json.NewDecoder(bytes.NewReader(buf))
	d.DisallowUnknownFields()
	return d.Decode(v) == nil && d.Decode(new(any)) == io.EOF
}
func parseChanges(body string, in c.ReasonerInput) (c.Proposal, error) {
	var out struct {
		Changes []struct {
			Op       string
			Body     *string
			Target   *string  `json:"target_id"`
			Expected *uint64  `json:"expected_version"`
			TTL      *int     `json:"ttl_seconds"`
			IDs      []string `json:"evidence_ids"`
		}
	}
	var zero c.Proposal
	if !strictJSON([]byte(body), &out, true) || out.Changes == nil || len(out.Changes) > 8 {
		return zero, c.ErrRejected
	}
	refs := map[string]c.Evidence{}
	targets := map[string]c.CognitionUnit{}
	for _, h := range in.History {
		if h.Status == c.Active && h.Access == in.Access {
			if h.Kind == c.OpenIntent || h.Kind == c.EpisodicNote || h.Kind == c.TentativeInterest {
				targets[h.ID] = h
			}
			for _, e := range h.EvidenceIDs {
				refs[e.ID] = e
			}
		}
	}
	for _, e := range in.Events {
		refs[e.ID] = e.Evidence
	}
	p := c.Proposal{Noop: len(out.Changes) == 0, ToSeq: in.CoveredToSeq}
	for _, ch := range out.Changes {
		if len(in.Events) == 0 && (!in.CanReflect() || ch.Op != "open_intent") {
			return zero, c.ErrRejected
		}
		op := "upsert"
		v := c.CognitionUnit{Projection: c.Projection{ID: id.New("l2"), Access: in.Access, Status: c.Active}}
		switch ch.Op {
		case "expire", "supersede":
			if ch.Target == nil || ch.Expected == nil || *ch.Expected == 0 {
				return zero, c.ErrRejected
			}
			old, ok := targets[*ch.Target]
			if !ok || old.Version != *ch.Expected {
				return zero, c.ErrRejected
			}
			delete(targets, *ch.Target)
			if ch.Op == "expire" {
				if ch.Body != nil || ch.IDs != nil || ch.TTL != nil {
					return zero, c.ErrRejected
				}
				p.Changes = append(p.Changes, c.Change{Op: "expire", Value: old})
				continue
			}
			op = "supersede"
			v.Kind = old.Kind
			v.SupersedesID = old.ID
			v.SupersedesVersion = old.Version
		case "episode", "episodic_note", "tentative_interest", "open_intent":
			if ch.Target != nil || ch.Expected != nil {
				return zero, c.ErrRejected
			}
			if ch.Op != "episode" {
				v.Kind = c.UnitKind(ch.Op)
			}
		default:
			return zero, c.ErrRejected
		}
		if ch.Body == nil || strings.TrimFunc(*ch.Body, reflectionSpace) == "" || strings.ContainsRune(*ch.Body, 0) || utf8.RuneCountInString(*ch.Body) > 1024 || len(ch.IDs) == 0 {
			return zero, c.ErrRejected
		}
		v.Body = *ch.Body
		if v.Kind != "" {
			v.ValidFrom = time.Now().UTC()
		}
		if v.Kind == c.OpenIntent {
			if ch.TTL == nil || *ch.TTL < 1 || *ch.TTL > 86400 {
				return zero, c.ErrRejected
			}
			v.ValidUntil = v.ValidFrom.Add(time.Duration(*ch.TTL) * time.Second)
		} else if ch.TTL != nil {
			return zero, c.ErrRejected
		}
		seen := map[string]bool{}
		for _, key := range ch.IDs {
			ref, ok := refs[key]
			if !ok || seen[key] {
				return zero, c.ErrRejected
			}
			seen[key] = true
			v.EvidenceIDs = append(v.EvidenceIDs, ref)
		}
		if v.Kind == c.OpenIntent && !in.SupportsIntent(v.EvidenceIDs) {
			return zero, c.ErrRejected
		}
		p.Changes = append(p.Changes, c.Change{Op: op, Value: v})
	}
	return p, nil
}

// 与反思协议正文正则使用相同的 Unicode 白空格和 BOM 集合。
func reflectionSpace(r rune) bool { return unicode.IsSpace(r) || r == '\ufeff' }
