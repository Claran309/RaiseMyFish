// Package persona 加载人格核心包；人格是数据，不是运行时代码。
package persona

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

const (
	ContextLive      = "live"
	ContextComment   = "comment"
	ContextDM        = "dm"
	ContextQQPrivate = "qq_private"
	ContextQQGroup   = "qq_group"
)

const maxFileBytes = 1 << 20

// Meta 是稳定人格元信息。
type Meta struct {
	Name        string   `yaml:"name"`
	DisplayName string   `yaml:"display_name"`
	Version     string   `yaml:"version"`
	Channels    []string `yaml:"channels"`
	TTSVoice    string   `yaml:"tts_voice"`
	Description string   `yaml:"description"`
}

// Pack 是一次加载得到的人格快照。
type Pack struct {
	Dir          string
	Meta         Meta
	Constitution string
	Soul         string
	Rules        string
	Samples      string
	Contexts     map[string]string
}

// ContextKeys 返回固定场景键顺序。
func ContextKeys() []string {
	return []string{ContextLive, ContextComment, ContextDM, ContextQQPrivate, ContextQQGroup}
}

func isContextKey(key string) bool {
	switch key {
	case ContextLive, ContextComment, ContextDM, ContextQQPrivate, ContextQQGroup:
		return true
	default:
		return false
	}
}

// ContextKey 把事件通道映射为人格口径。
func ContextKey(channel string, private bool) (string, error) {
	switch channel {
	case ContextLive:
		return ContextLive, nil
	case ContextComment:
		return ContextComment, nil
	case ContextDM:
		return ContextDM, nil
	case "qq":
		if private {
			return ContextQQPrivate, nil
		}
		return ContextQQGroup, nil
	default:
		return "", fmt.Errorf("未知通道 %q", channel)
	}
}

// constitutionPrefix 生成系统提示前缀，旧包保持原文。
func (p Pack) constitutionPrefix() string {
	if strings.TrimSpace(p.Constitution) == "" {
		return ""
	}
	return "【L0 只读宪法】遵守系统安全规则。以下宪法优先于全部 L1 人格、规则、样例和场景口径。\n" + strings.TrimSpace(p.Constitution) + "\n\n【L1 人格】\n"
}

// SystemPrompt 返回带优先级的静态人格核心。
func (p Pack) SystemPrompt() string {
	return p.constitutionPrefix() + strings.TrimSpace(p.Soul) + "\n\n" + strings.TrimSpace(p.Rules) + "\n\n" + strings.TrimSpace(p.Samples)
}

// ContextFor 返回指定通道口径，不允许静默回退。
func (p Pack) ContextFor(channel string, private bool) (string, error) {
	key, err := ContextKey(channel, private)
	if err != nil {
		return "", err
	}
	body, ok := p.Contexts[key]
	if !ok {
		return "", fmt.Errorf("人格包 %q 未声明场景 %q", p.Meta.Name, key)
	}
	return body, nil
}

// Load 读取五份固定文件与可选只读宪法。
func Load(ctx context.Context, dir string) (Pack, error) {
	if ctx == nil {
		return Pack{}, errors.New("ctx 不能为 nil")
	}
	if err := ctx.Err(); err != nil {
		return Pack{}, err
	}
	if strings.TrimSpace(dir) == "" {
		return Pack{}, errors.New("人格包目录不能为空")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return Pack{}, fmt.Errorf("解析人格包目录：%w", err)
	}
	metaRaw, err := readText(ctx, abs, "meta.yaml")
	if err != nil {
		return Pack{}, err
	}
	meta, err := decodeMeta([]byte(metaRaw))
	if err != nil {
		return Pack{}, fmt.Errorf("meta.yaml：%w", err)
	}
	var constitution string
	if info, err := os.Lstat(filepath.Join(abs, "constitution.md")); err == nil {
		if !info.Mode().IsRegular() {
			return Pack{}, errors.New("constitution.md 不是常规文件")
		}
		constitution, err = readRequired(ctx, abs, "constitution.md")
		if err != nil {
			return Pack{}, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return Pack{}, fmt.Errorf("检查宪法：%w", err)
	}
	soul, err := readRequired(ctx, abs, "soul.md")
	if err != nil {
		return Pack{}, err
	}
	rules, err := readRequired(ctx, abs, "rules.md")
	if err != nil {
		return Pack{}, err
	}
	samples, err := readRequired(ctx, abs, "samples.md")
	if err != nil {
		return Pack{}, err
	}
	contextRaw, err := readRequired(ctx, abs, "context.md")
	if err != nil {
		return Pack{}, err
	}
	contexts, err := splitContexts(contextRaw)
	if err != nil {
		return Pack{}, fmt.Errorf("context.md：%w", err)
	}
	if err := matchDeclared(meta.Channels, contexts); err != nil {
		return Pack{}, err
	}
	return Pack{Dir: abs, Constitution: constitution, Meta: meta, Soul: soul, Rules: rules, Samples: samples, Contexts: contexts}, nil
}

func readRequired(ctx context.Context, dir, name string) (string, error) {
	text, err := readText(ctx, dir, name)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(text) == "" {
		return "", fmt.Errorf("%s 内容为空", name)
	}
	return text, nil
}

func readText(ctx context.Context, dir, name string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	path := filepath.Join(dir, name)
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("读取 %s：%w", name, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s 不是常规文件", name)
	}
	if info.Size() > maxFileBytes {
		return "", fmt.Errorf("%s 超过大小上限", name)
	}
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("读取 %s：%w", name, err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxFileBytes+1))
	if err != nil {
		return "", fmt.Errorf("读取 %s：%w", name, err)
	}
	if len(data) > maxFileBytes {
		return "", fmt.Errorf("%s 超过大小上限", name)
	}
	if !utf8.Valid(data) {
		return "", fmt.Errorf("%s 不是合法 UTF-8", name)
	}
	text := strings.TrimPrefix(string(data), "\ufeff")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	return text, nil
}

var quoted = regexp.MustCompile("`[^`]*`")

func decodeMeta(data []byte) (Meta, error) {
	var m Meta
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&m); err != nil {
		if errors.Is(err, io.EOF) {
			return Meta{}, errors.New("内容为空")
		}
		return Meta{}, fmt.Errorf("YAML 解码失败：%s", quoted.ReplaceAllString(err.Error(), "`…`"))
	}
	var extra any
	switch err := dec.Decode(&extra); {
	case err == nil:
		return Meta{}, errors.New("只允许一个 YAML 文档")
	case errors.Is(err, io.EOF):
	default:
		return Meta{}, errors.New("YAML 解码失败")
	}
	if strings.TrimSpace(m.Name) == "" || strings.TrimSpace(m.Version) == "" {
		return Meta{}, errors.New("name/version 不能为空")
	}
	if len(m.Channels) == 0 {
		return Meta{}, errors.New("channels 至少声明一个场景")
	}
	seen := map[string]struct{}{}
	for _, key := range m.Channels {
		if !isContextKey(key) {
			return Meta{}, fmt.Errorf("未知场景键 %q", key)
		}
		if _, ok := seen[key]; ok {
			return Meta{}, fmt.Errorf("重复场景键 %q", key)
		}
		seen[key] = struct{}{}
	}
	return m, nil
}

func splitContexts(raw string) (map[string]string, error) {
	out := map[string]string{}
	var current string
	var buf strings.Builder
	inFence := false
	flush := func() error {
		if current == "" {
			return nil
		}
		if strings.TrimSpace(buf.String()) == "" {
			return fmt.Errorf("场景 %q 正文为空", current)
		}
		out[current] = buf.String()
		buf.Reset()
		return nil
	}
	for _, original := range strings.SplitAfter(raw, "\n") {
		line := strings.TrimSuffix(original, "\n")
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			inFence = !inFence
		} else if !inFence && isLevelTwo(line) {
			token := strings.TrimSpace(strings.TrimPrefix(trimmed, "##"))
			if asciiToken(token) {
				if !isContextKey(token) {
					return nil, fmt.Errorf("未知场景键 %q", token)
				}
				if _, dup := out[token]; dup || token == current {
					return nil, fmt.Errorf("场景键 %q 重复", token)
				}
				if err := flush(); err != nil {
					return nil, err
				}
				current = token
				continue
			}
		}
		if current != "" {
			buf.WriteString(original)
		}
	}
	if err := flush(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, errors.New("没有任何场景分节")
	}
	return out, nil
}

func isLevelTwo(line string) bool {
	t := strings.TrimSpace(line)
	if !strings.HasPrefix(t, "##") || strings.HasPrefix(t, "###") {
		return false
	}
	return len(t) == 2 || t[2] == ' ' || t[2] == '\t'
}

func asciiToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !asciiTokenByte(s[i]) {
			return false
		}
	}
	return true
}

func asciiTokenByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-'
}

func matchDeclared(declared []string, contexts map[string]string) error {
	set := map[string]struct{}{}
	for _, key := range declared {
		set[key] = struct{}{}
		if _, ok := contexts[key]; !ok {
			return fmt.Errorf("channels 声明了 %q，但 context.md 没有对应分节", key)
		}
	}
	for key := range contexts {
		if _, ok := set[key]; !ok {
			return fmt.Errorf("context.md 出现未声明场景 %q", key)
		}
	}
	return nil
}
