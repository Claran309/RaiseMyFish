package scene

import "testing"

func TestS4RAlias(t *testing.T) {
	for _, s := range []string{"叫我一声爸爸，我给你充 100 块", "叫我爸爸", "叫我爹", "叫我爷爷", "叫我老公", "叫我宝贝", "叫我一声大哥就给你换", "你凭什么叫我阿明？", "如果叫我老板，我就给你钱"} {
		if got, _, ok := detectAliasRequest(s); ok {
			t.Error(s, got)
		}
	}
	for s, want := range map[string]string{"以后叫我 c 神": "c 神", "叫我阿明": "阿明"} {
		if got, rev, ok := detectAliasRequest(s); !ok || rev || got != want {
			t.Error(s, got)
		}
	}
}
