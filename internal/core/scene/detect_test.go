package scene

import "testing"

func TestAliasSpaces(t *testing.T) {
	for raw, want := range map[string]string{"c 神": "c 神", "c  \t 神 就好了": "c 神", "小 白，后续": "小 白", "小 白\n后续": "小 白", "12345678 12345678": "", "谁": ""} {
		if got, _, _ := detectAliasRequest("记住以后叫我 " + raw); got != want {
			t.Errorf("%q => %q", raw, got)
		}
	}
}
