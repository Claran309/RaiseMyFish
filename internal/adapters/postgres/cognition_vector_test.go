package postgres

import (
	"math"
	"strings"
	"testing"
)

func TestShadowVectorBoundaries(t *testing.T) {
	for _, size := range []int{0, 1023, 1025} {
		if _, err := shadowVector(make([]float32, size)); err == nil {
			t.Errorf("接受维度 %d", size)
		}
	}
	v := make([]float32, 1024)
	for _, x := range []float32{0, float32(math.NaN()), float32(math.Inf(1)), float32(math.Inf(-1))} {
		v[1023] = x
		if _, err := shadowVector(v); err == nil {
			t.Errorf("接受无效分量 %v", x)
		}
	}
	for _, x := range []float32{math.SmallestNonzeroFloat32, math.MaxFloat32} {
		v[1023] = x
		got, err := shadowVector(v)
		if err != nil || got != "["+strings.Repeat("0,", 1023)+"1]" {
			t.Errorf("极值归一化失败 %v: %v", x, err)
		}
	}
}
