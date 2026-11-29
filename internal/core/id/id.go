// Package id 生成核心领域使用的不透明标识。
package id

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"time"
)

// New 返回带前缀、时间和随机熵的标识；前缀只用于可读性，不参与权限判断。
func New(prefix string) string {
	var buf [12]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return fmt.Sprintf("%s-%d", prefix, time.Now().UnixNano())
	}
	return fmt.Sprintf("%s-%d-%s", prefix, time.Now().UnixMilli(), hex.EncodeToString(buf[:]))
}
