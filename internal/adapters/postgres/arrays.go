package postgres

import (
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// stringArray 让 GORM/pgx 以 text[] 形式读写 Go 字符串切片。
type stringArray []string

func (a stringArray) Value() (driver.Value, error) {
	if len(a) == 0 {
		return "{}", nil
	}
	parts := make([]string, 0, len(a))
	for _, value := range a {
		value = strings.ReplaceAll(value, `\`, `\\`)
		value = strings.ReplaceAll(value, `"`, `\"`)
		parts = append(parts, `"`+value+`"`)
	}
	return "{" + strings.Join(parts, ",") + "}", nil
}

func (a *stringArray) Scan(value any) error {
	if value == nil {
		*a = nil
		return nil
	}
	switch v := value.(type) {
	case []byte:
		*a = parsePGArray(string(v))
		return nil
	case string:
		*a = parsePGArray(v)
		return nil
	default:
		return fmt.Errorf("无法扫描 text[] 类型 %T", value)
	}
}

func parsePGArray(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "{}" {
		return nil
	}
	if strings.HasPrefix(raw, "[") {
		var values []string
		if json.Unmarshal([]byte(raw), &values) == nil {
			return values
		}
	}
	raw = strings.TrimPrefix(raw, "{")
	raw = strings.TrimSuffix(raw, "}")
	var out []string
	var current strings.Builder
	inQuote := false
	escaped := false
	flush := func() {
		if current.Len() > 0 {
			out = append(out, current.String())
			current.Reset()
		}
	}
	for _, r := range raw {
		switch {
		case escaped:
			current.WriteRune(r)
			escaped = false
		case r == '\\':
			escaped = true
		case r == '"':
			inQuote = !inQuote
		case r == ',' && !inQuote:
			flush()
		default:
			current.WriteRune(r)
		}
	}
	flush()
	return out
}

func jsonBytes(raw []byte) (string, error) {
	if len(raw) == 0 {
		return "{}", nil
	}
	if !json.Valid(raw) {
		return "", errors.New("JSON 字段无效")
	}
	return string(raw), nil
}
