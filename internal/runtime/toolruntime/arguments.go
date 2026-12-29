package toolruntime

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// ArgumentSchema 让工具目录和执行时的参数约束共用同一份定义。纯文本仅映射到指定的兼容字段。
type ArgumentSchema struct {
	TextKey  string
	Required string
	Strings  []string
	Integers map[string]int
}

// Parameters 生成只含字符串与有界整数的对象 Schema。
func (s ArgumentSchema) Parameters() json.RawMessage {
	props := map[string]any{}
	for _, name := range s.Strings {
		p := map[string]any{"type": "string"}
		if name == s.Required {
			p["minLength"] = 1
		}
		props[name] = p
	}
	for name, limit := range s.Integers {
		minValue := 1
		if name == "offset_runes" {
			minValue = 0
		}
		props[name] = map[string]any{"type": "integer", "minimum": minValue, "maximum": limit}
	}
	schema := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if s.Required != "" {
		schema["required"] = []string{s.Required}
	}
	raw, err := json.Marshal(schema)
	if err != nil {
		panic(err)
	}
	return raw
}

type Arguments struct {
	Text    map[string]string
	Numbers map[string]int
}

const maxArgumentBytes = 4096

func validateArgumentSize(raw string) error {
	if len(raw) > maxArgumentBytes {
		return parameterError{fmt.Sprintf("工具参数超过 %d 字节上限", maxArgumentBytes)}
	}
	return nil
}

type parameterError struct{ message string }

func (e parameterError) Error() string {
	return fmt.Sprintf(`{"error":"invalid_arguments","message":%q}`, e.message)
}

// Parse 拒绝未知字段、null、越界整数和损坏的 JSON，不把原始输入回显给模型。
func (s ArgumentSchema) Parse(raw string) (Arguments, error) {
	a := Arguments{Text: map[string]string{}, Numbers: map[string]int{}}
	if err := validateArgumentSize(raw); err != nil {
		return a, err
	}
	raw = strings.TrimSpace(raw)
	fields := map[string]json.RawMessage{}
	switch {
	case raw == "":
	case strings.HasPrefix(raw, "{"):
		if json.Unmarshal([]byte(raw), &fields) != nil {
			return a, parameterError{"请传入合法 JSON 对象"}
		}
	case s.TextKey == "" || strings.HasPrefix(raw, "[") || strings.HasPrefix(raw, "\"") || raw == "null" || raw == "true" || raw == "false" || strings.HasSuffix(raw, "}") || strings.HasSuffix(raw, "]"):
		return a, parameterError{"参数应为 JSON 对象"}
	default:
		a.Text[s.TextKey] = raw
	}
	for _, name := range s.Strings {
		if v, ok := fields[name]; ok {
			var value *string
			if json.Unmarshal(v, &value) != nil || value == nil {
				return a, parameterError{name + " 应为字符串"}
			}
			a.Text[name] = strings.TrimSpace(*value)
			delete(fields, name)
		}
	}
	for name, limit := range s.Integers {
		if v, ok := fields[name]; ok {
			var value *int
			low := 1
			if name == "offset_runes" {
				low = 0
			}
			if json.Unmarshal(v, &value) != nil || value == nil || *value < low || *value > limit {
				return a, parameterError{fmt.Sprintf("%s 应为 %d 至 %d 的整数", name, low, limit)}
			}
			a.Numbers[name] = *value
			delete(fields, name)
		}
	}
	if len(fields) > 0 {
		return a, parameterError{"含未定义字段，请按工具 Schema 传参"}
	}
	if s.Required != "" && a.Text[s.Required] == "" {
		return a, parameterError{s.Required + " 必须为非空字符串"}
	}
	return a, nil
}

func ViewerSchema() ArgumentSchema {
	return ArgumentSchema{Strings: []string{"actor_id", "uid"}, TextKey: "actor_id"}
}

// ViewerTarget 在授权检查和实际查询中统一解析目标，拒绝有歧义的双标识。
func ViewerTarget(raw string, scope Scope) (string, error) {
	a, err := ViewerSchema().Parse(raw)
	if err != nil {
		return "", err
	}
	id, uid := a.Text["actor_id"], a.Text["uid"]
	if id != "" && uid != "" && id != uid {
		return "", parameterError{"actor_id 与 uid 必须一致"}
	}
	if id == "" {
		id = uid
	}
	if id == "" {
		id = scope.ActorID
	}
	if scope.ContextRequest.Audience.Private && id != scope.ActorID {
		return "", errors.New("私密资料未授权")
	}
	return id, nil
}
