package p2b2

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

type sideDimension struct {
	Judged, Unknown int
	Counts          [3]int
}

func (d *sideDimension) add(raw json.RawMessage) bool {
	switch string(raw) {
	case `"unknown"`:
		d.Unknown++
	case "0", "1", "2":
		d.Counts[raw[0]-'0']++
		d.Judged++
	default:
		return false
	}
	return true
}

type sideSummary struct {
	Task, Faithfulness sideDimension
	Ambiguous          int
	Tags               map[string]int
}

type sideKey struct {
	trace        string
	step, budget int
}

// 逐键读取，避免重复键覆盖和大小写别名。错误不携带输入内容。
func sideFields(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, false
	}
	fields := make(map[string]json.RawMessage)
	for dec.More() {
		tok, err := dec.Token()
		name, ok := tok.(string)
		var value json.RawMessage
		if err != nil || !ok || fields[name] != nil || dec.Decode(&value) != nil {
			return nil, false
		}
		fields[name] = value
	}
	return fields, len(fields) == 8
}

func summarizeSidecar(data []byte) (map[string]*sideSummary, error) {
	var rows []json.RawMessage
	if !utf8.Valid(data) || json.Unmarshal(data, &rows) != nil || len(rows) == 0 {
		return nil, errors.New("需要非空 JSON 数组")
	}
	groups := map[string]*sideSummary{"G0": {Tags: map[string]int{}}, "G1": {Tags: map[string]int{}}}
	seen := make(map[sideKey]map[string]bool)
	for i, row := range rows {
		f, ok := sideFields(row)
		var key sideKey
		var group string
		var tags []string
		var ambiguous *bool
		if !ok || json.Unmarshal(f["trace"], &key.trace) != nil || key.trace == "" || strings.TrimSpace(key.trace) != key.trace ||
			json.Unmarshal(f["step"], &key.step) != nil || key.step < 1 ||
			json.Unmarshal(f["budget"], &key.budget) != nil || key.budget < 1 ||
			json.Unmarshal(f["group"], &group) != nil || groups[group] == nil ||
			json.Unmarshal(f["ambiguous"], &ambiguous) != nil || ambiguous == nil ||
			json.Unmarshal(f["tags"], &tags) != nil || tags == nil {
			return nil, fmt.Errorf("第 %d 条字段或样本引用无效", i+1)
		}
		if seen[key] == nil {
			seen[key] = map[string]bool{}
		}
		if seen[key][group] {
			return nil, fmt.Errorf("第 %d 条样本组重复", i+1)
		}
		seen[key][group] = true
		g := groups[group]
		if !g.Task.add(f["task"]) || !g.Faithfulness.add(f["faithfulness"]) {
			return nil, fmt.Errorf("第 %d 条维度无效", i+1)
		}
		if *ambiguous {
			g.Ambiguous++
		}
		used := map[string]bool{}
		for _, tag := range tags {
			switch tag {
			case "wrong_entity", "modality_strengthening", "reasonable_paraphrase", "quote_then_deny", "reasonable_refusal":
				if used[tag] {
					return nil, fmt.Errorf("第 %d 条标签重复", i+1)
				}
				used[tag] = true
				g.Tags[tag]++
			default:
				return nil, fmt.Errorf("第 %d 条标签无效", i+1)
			}
		}
	}
	if len(rows) != 2*len(seen) {
		return nil, errors.New("样本缺少配对组")
	}
	return groups, nil
}

func TestManualSidecar(t *testing.T) {
	path := os.Getenv("FISH_P2B2_SIDECAR")
	if path == "" {
		t.Skip("未指定人工核读文件")
	}
	if !filepath.IsAbs(path) || strings.HasPrefix(path, `\\`) || strings.HasPrefix(path, "//") {
		t.Fatal("请指定本地绝对路径")
	}
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		t.Fatal("无法打开核读目录")
	}
	defer root.Close()
	data, err := root.ReadFile(filepath.Base(path))
	if err != nil {
		t.Fatal("无法读取人工核读文件")
	}
	groups, err := summarizeSidecar(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"G0", "G1"} {
		g := groups[name]
		t.Logf("%s task=%+v faithfulness=%+v ambiguous=%d tags=%v", name, g.Task, g.Faithfulness, g.Ambiguous, g.Tags)
	}
}

const sideZero = `{"trace":"demo","step":1,"budget":512,"group":"G0","task":2,"faithfulness":0,"ambiguous":false,"tags":["wrong_entity"]}`
const sideOne = `{"trace":"demo","step":1,"budget":512,"group":"G1","task":"unknown","faithfulness":2,"ambiguous":true,"tags":["reasonable_refusal"]}`

func TestSidecarDimensions(t *testing.T) {
	// 同一回答命中目标词，但把依据归给另一实体。人工核读不改原规则。
	step := Step{Want: "蓝色"}
	const answer = "乙选了蓝色"
	before := matches(step, answer)
	groups, err := summarizeSidecar([]byte("[" + sideZero + "," + sideOne + "]"))
	if err != nil {
		t.Fatal(err)
	}
	a, b := groups["G0"], groups["G1"]
	if a.Task.Judged != 1 || a.Task.Counts[2] != 1 || a.Faithfulness.Counts[0] != 1 || a.Tags["wrong_entity"] != 1 || a.Ambiguous != 0 ||
		b.Task.Unknown != 1 || b.Task.Judged != 0 || b.Faithfulness.Counts[2] != 1 || b.Ambiguous != 1 || b.Tags["reasonable_refusal"] != 1 {
		t.Fatal("双维度或分组计数错误")
	}
	if !before || matches(step, answer) != before {
		t.Fatal("原命中规则变化")
	}
}

func TestSidecarInvalid(t *testing.T) {
	pair := func(row string) string { return "[" + row + "," + sideOne + "]" }
	cases := []string{"[]", "null", "[" + sideZero + "]", pair(sideZero + "," + sideZero), pair(sideZero) + "[]"}
	for _, change := range [][2]string{
		{`"task":2,`, ""}, {`"faithfulness":0`, `"faithfulness":null`}, {`"task":2`, `"task":3`},
		{`"task":2`, `"task":1,"task":2`}, {`"step":1`, `"step":0`}, {"512", "513"}, {"demo", " "}, {"G0", "G2"},
		{"false", "null"}, {"wrong_entity", "other"}, {"wrong_entity", `wrong_entity","wrong_entity`}, {`"tags"`, `"body"`},
	} {
		cases = append(cases, pair(strings.Replace(sideZero, change[0], change[1], 1)))
	}
	for i, data := range cases {
		if _, err := summarizeSidecar([]byte(data)); err == nil {
			t.Errorf("非法样例 %d 被接受", i)
		}
	}
}
