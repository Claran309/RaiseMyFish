package personaeval

import (
	"os"
	"testing"
)

// requireLocalFixture 在公开工作区或 CI 缺少未入仓本地私有素材时显式跳过测试，
// 避免因私有语料/历史评测快照缺席导致假失败；本地存在对应路径时照常完整执行。
func requireLocalFixture(t *testing.T, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if _, err := os.Stat(p); err != nil {
			t.Skipf("本地私有评测夹具不在公开工作区，跳过：%s", p)
		}
	}
}
