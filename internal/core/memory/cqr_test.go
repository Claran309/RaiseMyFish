package memory

import (
	"context"
	"errors"
	"testing"
)

func TestGatedRewrite(t *testing.T) {
	calls := 0
	f := func(context.Context, string, []string) (string, error) { calls++; return "展开", nil }
	for _, q := range []string{"如何饲养金鱼？", "现在上海天气怎么样？", "今天我们来仔细讨论上次提到的水族箱过滤问题"} {
		if RewriteQuery(t.Context(), q, nil, f) != q || calls != 0 {
			t.Fatal(q, calls)
		}
	}
	for _, q := range []string{"第三点是啥", "现在有哪些呀？", "那它呢"} {
		if RewriteQuery(t.Context(), q, nil, f) != "展开" {
			t.Fatal(q)
		}
	}
	if calls != 3 {
		t.Fatal(calls)
	}
	if RewriteQuery(t.Context(), "上次呢", nil, func(context.Context, string, []string) (string, error) { return "", errors.New("失败") }) != "上次呢" {
		t.Fatal("未回退")
	}
	if got := LexicalText("金鱼缸 PG17 1024"); got != "金鱼 鱼缸 pg17 1024" {
		t.Fatal(got)
	}
}
