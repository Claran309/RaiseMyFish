package bilibili

import (
	"errors"
	"os"
	"strings"
)

// loadCookie 只从显式环境变量或环境变量指向的文件读取凭据。
func loadCookie(cookieEnv, fileEnv string) (string, error) {
	if env := strings.TrimSpace(cookieEnv); env != "" {
		if value := strings.TrimSpace(os.Getenv(env)); value != "" {
			if strings.ContainsAny(value, "\r\n\x00") {
				return "", errors.New("B站凭据格式非法")
			}
			return value, nil
		}
	}
	if env := strings.TrimSpace(fileEnv); env != "" {
		path := strings.TrimSpace(os.Getenv(env))
		if path != "" {
			data, err := os.ReadFile(path) //nolint:gosec // 路径来自主人显式环境变量，不是外部请求输入
			if err != nil {
				return "", errors.New("读取B站凭据文件失败")
			}
			value := strings.TrimSpace(string(data))
			if value == "" || strings.ContainsAny(value, "\r\n\x00") {
				return "", errors.New("B站凭据格式非法")
			}
			return value, nil
		}
	}
	return "", errors.New("未配置B站凭据")
}
