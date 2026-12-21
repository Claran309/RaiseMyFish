package llm

import (
	c "RaiseMyFish/internal/core/cognition"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
)

// 静态结构与快照无关。取代目标的类型只有拿到历史后才能确定。
func TestReflectionSchema(t *testing.T) {
	for _, part := range []string{"单条日常闲聊", "重复写入", "信息压缩", "public 分区禁止写入 tentative_interest", "24h", "持久计划", "No-op"} {
		if !strings.Contains(ReflectionPrompt, part) {
			t.Error(part)
		}
	}
	_, raw, ok := strings.Cut(ReflectionPrompt, "JSON Schema: ")
	if !ok {
		t.Fatal("缺少协议")
	}
	var schema struct {
		Properties struct {
			Changes struct {
				Items struct {
					AdditionalProperties bool
					Properties           map[string]json.RawMessage
					OneOf                []struct {
						Required   []string
						Properties map[string]json.RawMessage
					}
				}
			}
		}
	}
	if err := json.Unmarshal([]byte(raw), &schema); err != nil {
		t.Fatal(err)
	}
	spec := schema.Properties.Changes.Items
	if spec.AdditionalProperties || len(spec.Properties) != 6 || len(spec.OneOf) != 6 {
		t.Fatal("操作分支不完整")
	}
	var body struct{ Pattern string }
	if err := json.Unmarshal(spec.Properties["body"], &body); err != nil {
		t.Fatal(err)
	}
	testBodyPattern(t, body.Pattern)
	eachShape(func(op string, mask int, fields map[string]any, want bool) {
		branches := 0
		for _, b := range spec.OneOf {
			var tag struct{ Const string }
			if err := json.Unmarshal(b.Properties["op"], &tag); err != nil {
				t.Fatal(err)
			}
			valid := op == tag.Const
			for _, k := range b.Required {
				valid = valid && fields[k] != nil
			}
			for k := range fields {
				valid = valid && spec.Properties[k] != nil && string(b.Properties[k]) != "false"
			}
			if valid {
				branches++
			}
		}
		if (branches == 1) != want {
			t.Fatalf("静态协议错误 %s %d", op, mask)
		}
	})
}
func eachShape(check func(string, int, map[string]any, bool)) {
	for _, op := range []string{"episode", "episodic_note", "tentative_interest", "open_intent", "supersede", "expire"} {
		for mask := range 32 {
			fields := map[string]any{"op": op}
			for i, k := range []string{"body", "evidence_ids", "target_id", "expected_version", "ttl_seconds"} {
				if mask&(1<<i) != 0 {
					fields[k] = []any{"摘要", []string{"new"}, "old", 1, 3600}[i]
				}
			}
			// 掩码各位按上面的字段顺序排列。
			const (
				content = 1 | 2
				target  = 4 | 8
				ttl     = 16
			)
			want := mask == content
			switch op {
			case "expire":
				want = mask == target
			case "open_intent":
				want = mask == content|ttl
			case "supersede":
				want = mask == content|target || mask == content|target|ttl
			}
			check(op, mask, fields, want)
		}
	}
}

// 动态校验独立于 Schema，对每个目标分别验证带与不带有效期的取代。
func TestSnapshotShape(t *testing.T) {
	eachShape(func(op string, mask int, fields map[string]any, want bool) {
		in := schemaInput()
		for _, kind := range []c.UnitKind{c.EpisodicNote, c.TentativeInterest, c.OpenIntent} {
			in.History[0].Kind = kind
			allowed := want && (op != "supersede" || (kind == c.OpenIntent) == (fields["ttl_seconds"] != nil))
			_, err := parseChanges(changeJSON(t, fields), in)
			if (err == nil) != allowed {
				t.Fatalf("操作 %s 字段掩码 %d 目标 %s 与解析不一致", op, mask, kind)
			}
		}
	})
}

func schemaInput() c.ReasonerInput {
	return c.ReasonerInput{Partition: c.Partition{Level: "l2"}, Events: []c.InputEvent{{Evidence: c.Evidence{ID: "new"}}}, History: []c.CognitionUnit{{Kind: c.EpisodicNote, Projection: c.Projection{ID: "old", Status: c.Active, Version: 1}}}}
}

func changeJSON(t *testing.T, fields map[string]any) string {
	t.Helper()
	buf, err := json.Marshal(map[string]any{"changes": []any{fields}})
	if err != nil {
		t.Fatal(err)
	}
	return string(buf)
}

func testBodyPattern(t *testing.T, pattern string) {
	t.Helper()
	re, err := regexp.Compile(pattern)
	if err != nil {
		t.Fatal(err)
	}
	in := c.ReasonerInput{Partition: c.Partition{Level: "l2"}, Events: []c.InputEvent{{Evidence: c.Evidence{ID: "new"}}}}
	for _, tc := range []struct {
		body string
		want bool
	}{{"\u0085", false}, {"\ufeff", false}, {" \u0085\ufeff\n", false}, {"\u3000", false}, {"\ufeff内容\u0085", true}, {"内\x00容", false}} {
		body, want := tc.body, tc.want
		_, err := parseChanges(changeJSON(t, map[string]any{"op": "episode", "body": body, "evidence_ids": []string{"new"}}), in)
		if re.MatchString(body) != want || (err == nil) != want {
			t.Errorf("正文 %q 预期 %t，协议 %t，解析 %t", body, want, re.MatchString(body), err == nil)
		}
	}
}
