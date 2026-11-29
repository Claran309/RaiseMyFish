package knowledge

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"RaiseMyFish/internal/event"
	"go.yaml.in/yaml/v3"
)

// EntryRecord 是面向运营后台展示的完整知识条目（保留原文件与别名/关键词/来源元数据）。
type EntryRecord struct {
	ID         string    `json:"id"`
	File       string    `json:"file"`
	Title      string    `json:"title"`
	Keywords   []string  `json:"keywords"`
	Tags       []string  `json:"tags"`
	Scenes     []string  `json:"channels"`
	Priority   int       `json:"priority"`
	Visibility string    `json:"visibility"`
	Scope      *Scope    `json:"scope,omitempty"`
	Source     string    `json:"source"`
	Summary    string    `json:"summary"`
	Usage      string    `json:"usage"`
	Text       string    `json:"text"`
	ModTime    time.Time `json:"mod_time"`
}

// EntryFilter 是知识库列表筛选条件。
type EntryFilter struct {
	Query      string
	File       string
	Channel    string
	Visibility string
	Limit      int
	Offset     int
}

// EntryListResult 是知识库有界分页结果。
type EntryListResult struct {
	Revision string        `json:"revision"`
	Total    int           `json:"total"`
	Files    []string      `json:"files"`
	Items    []EntryRecord `json:"items"`
}

// EntryInput 是新增或编辑知识条目的输入载荷。
type EntryInput struct {
	ID         string   `json:"id"`
	File       string   `json:"file"`
	Title      string   `json:"title"`
	Keywords   []string `json:"keywords"`
	Tags       []string `json:"tags"`
	Scenes     []string `json:"channels"`
	Priority   *int     `json:"priority"`
	Visibility string   `json:"visibility"`
	Scope      *Scope   `json:"scope,omitempty"`
	Source     string   `json:"source"`
	Summary    string   `json:"summary"`
	Usage      string   `json:"usage"`
}

// SaveResult 描述条目落盘与热重载结果。
type SaveResult struct {
	Entry       EntryRecord `json:"entry"`
	Reloaded    bool        `json:"reloaded"`
	Revision    string      `json:"revision"`
	ReloadError string      `json:"reload_error,omitempty"`
}

// Dir 返回当前知识目录路径。
func (r *FileReader) Dir() string {
	if r == nil {
		return ""
	}
	return r.dir
}

func toEntryRecord(e entry) EntryRecord {
	vis := "public"
	if e.item.Private {
		vis = "private"
	}
	var scopeCopy *Scope
	if e.item.Origin != nil {
		cp := *e.item.Origin
		scopeCopy = &cp
	}
	keywords := append([]string(nil), e.keywords...)
	if keywords == nil {
		keywords = []string{}
	}
	tags := append([]string(nil), e.tags...)
	if tags == nil {
		tags = []string{}
	}
	scenes := append([]string(nil), e.item.Scenes...)
	if scenes == nil {
		scenes = []string{}
	}
	return EntryRecord{
		ID:         e.item.ID,
		File:       e.file,
		Title:      e.title,
		Keywords:   keywords,
		Tags:       tags,
		Scenes:     scenes,
		Priority:   e.item.Priority,
		Visibility: vis,
		Scope:      scopeCopy,
		Source:     e.item.Source,
		Summary:    e.summary,
		Usage:      e.usage,
		Text:       e.item.Text,
		ModTime:    e.modTime,
	}
}

// ListEntries 从当前不可变快照按筛选条件分页返回知识条目。
func (r *FileReader) ListEntries(f EntryFilter) EntryListResult {
	st := r.current()
	limit := f.Limit
	if limit <= 0 {
		limit = 30
	}
	if limit > 100 {
		limit = 100
	}
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}
	q := strings.ToLower(strings.TrimSpace(f.Query))
	fileFilter := strings.TrimSpace(f.File)
	channelFilter := strings.TrimSpace(f.Channel)
	visFilter := strings.TrimSpace(f.Visibility)

	fileSet := map[string]struct{}{}
	matched := make([]EntryRecord, 0, len(st.entries))
	for _, e := range st.entries {
		if e.file != "" {
			fileSet[e.file] = struct{}{}
		}
		rec := toEntryRecord(e)
		if fileFilter != "" && rec.File != fileFilter {
			continue
		}
		if visFilter != "" && rec.Visibility != visFilter {
			continue
		}
		if channelFilter != "" && !allowedScene(rec.Scenes, channelFilter) {
			continue
		}
		if q != "" {
			haystack := strings.ToLower(strings.Join([]string{
				rec.ID, rec.Title, rec.Summary, rec.Usage, rec.Source, rec.File,
				strings.Join(rec.Keywords, " "), strings.Join(rec.Tags, " "),
			}, " "))
			if !strings.Contains(haystack, q) {
				continue
			}
		}
		matched = append(matched, rec)
	}
	files := make([]string, 0, len(fileSet))
	for name := range fileSet {
		files = append(files, name)
	}
	sort.Strings(files)

	sort.Slice(matched, func(i, j int) bool {
		if matched[i].Priority != matched[j].Priority {
			return matched[i].Priority > matched[j].Priority
		}
		if matched[i].File != matched[j].File {
			return matched[i].File < matched[j].File
		}
		return matched[i].ID < matched[j].ID
	})
	total := len(matched)
	if offset >= total {
		return EntryListResult{Revision: st.revision, Total: total, Files: files, Items: []EntryRecord{}}
	}
	end := offset + limit
	if end > total {
		end = total
	}
	return EntryListResult{
		Revision: st.revision,
		Total:    total,
		Files:    files,
		Items:    matched[offset:end],
	}
}

// GetEntry 按 ID 从当前快照查询单条知识。
func (r *FileReader) GetEntry(id string) (EntryRecord, bool) {
	id = strings.TrimSpace(id)
	if r == nil || id == "" {
		return EntryRecord{}, false
	}
	for _, e := range r.current().entries {
		if e.item.ID == id {
			return toEntryRecord(e), true
		}
	}
	return EntryRecord{}, false
}

func isAllowedKnowledgeFile(name string) bool {
	switch name {
	case "lore.md", "memes.md", "viewers.md", "games.md", "memes/learned.md":
		return true
	}
	if strings.HasPrefix(name, "memes/batch-") && strings.HasSuffix(name, ".md") &&
		!strings.Contains(name, "..") && strings.Count(name, "/") == 1 && !strings.ContainsAny(name, "\\\r\n\t") {
		return true
	}
	return false
}

func cleanStringList(values []string) []string {
	out := make([]string, 0, len(values))
	seen := map[string]struct{}{}
	for _, v := range values {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}

// UpsertEntry 按 fish-knowledge/v1 原格式校验并原子写回指定知识文件，随后自动尝试 Reload。
func (r *FileReader) UpsertEntry(ctx context.Context, input EntryInput, createOnly bool) (SaveResult, error) {
	if err := checkContext(ctx); err != nil {
		return SaveResult{}, err
	}
	if r == nil || r.dir == "" {
		return SaveResult{}, errors.New("知识目录未初始化")
	}

	r.writeMu.Lock()
	defer r.writeMu.Unlock()

	id := strings.TrimSpace(input.ID)
	if id == "" {
		return SaveResult{}, errors.New("条目 ID 不能为空")
	}
	if strings.ContainsAny(id, "\r\n\t /\\") {
		return SaveResult{}, errors.New("条目 ID 不能包含空白或路径字符")
	}

	existingRec, exists := r.GetEntry(id)
	if createOnly && exists {
		return SaveResult{}, fmt.Errorf("条目 ID %q 已存在", id)
	}
	if !createOnly && !exists {
		return SaveResult{}, fmt.Errorf("条目 ID %q 不存在", id)
	}

	targetFile := strings.TrimSpace(input.File)
	if targetFile == "" {
		if exists {
			targetFile = existingRec.File
		} else {
			targetFile = "memes.md"
		}
	}
	if !isAllowedKnowledgeFile(targetFile) {
		return SaveResult{}, fmt.Errorf("不支持写入知识文件 %q", targetFile)
	}
	if !createOnly && exists && existingRec.File != targetFile {
		return SaveResult{}, fmt.Errorf("编辑条目时暂不支持跨文件移动（当前位于 %s）", existingRec.File)
	}

	isMeme := targetFile == "memes.md" || strings.HasPrefix(targetFile, "memes/")
	scenes := cleanStringList(input.Scenes)
	if len(scenes) == 0 {
		scenes = []string{"live", "comment", "dm", "qq_private", "qq_group"}
	}
	keywords := cleanStringList(input.Keywords)
	tags := cleanStringList(input.Tags)
	priority := 50
	if input.Priority != nil {
		priority = *input.Priority
	} else if exists {
		priority = existingRec.Priority
	}
	visibility := strings.TrimSpace(input.Visibility)
	if visibility == "" {
		visibility = "public"
	}
	source := strings.TrimSpace(input.Source)
	if source == "" {
		if exists && existingRec.Source != "" {
			source = existingRec.Source
		} else {
			source = "operator:web"
		}
	}
	var rawScope *diskScope
	if input.Scope != nil {
		priv := input.Scope.Private
		rawScope = &diskScope{
			Channel: event.Channel(strings.TrimSpace(string(input.Scope.Channel))),
			Session: strings.TrimSpace(input.Scope.Session),
			Private: &priv,
		}
	}
	diskItem := diskEntry{
		ID:         id,
		Title:      strings.TrimSpace(input.Title),
		Scenes:     scenes,
		Keywords:   keywords,
		Tags:       &tags,
		Priority:   &priority,
		Visibility: visibility,
		Scope:      rawScope,
		Source:     source,
		Summary:    strings.TrimSpace(input.Summary),
		Usage:      strings.TrimSpace(input.Usage),
	}
	// 写盘前按原校验规则完整校验。
	converted, err := convertEntry(diskItem, isMeme)
	if err != nil {
		return SaveResult{}, err
	}

	fullPath := filepath.Join(r.dir, filepath.FromSlash(targetFile))
	if _, statErr := os.Lstat(fullPath); statErr == nil {
		if _, pathErr := containedPath(r.dir, fullPath); pathErr != nil {
			return SaveResult{}, pathErr
		}
	}

	var doc diskFile
	data, readErr := os.ReadFile(fullPath)
	if errors.Is(readErr, os.ErrNotExist) && targetFile == "memes/learned.md" {
		empty := []diskEntry{}
		doc = diskFile{Schema: "fish-knowledge/v1", Entries: &empty}
	} else if readErr != nil {
		return SaveResult{}, fmt.Errorf("读取目标知识文件 %s：%w", targetFile, readErr)
	} else {
		doc, _, err = parseDocument(ctx, data, isMeme)
		if err != nil {
			return SaveResult{}, fmt.Errorf("解析目标知识文件 %s：%w", targetFile, err)
		}
	}

	list := append([]diskEntry(nil), (*doc.Entries)...)
	replaced := false
	for i := range list {
		if list[i].ID == id {
			if createOnly {
				return SaveResult{}, fmt.Errorf("条目 ID %q 已存在于 %s", id, targetFile)
			}
			list[i] = diskItem
			replaced = true
			break
		}
	}
	if !replaced {
		if !createOnly {
			return SaveResult{}, fmt.Errorf("目标文件 %s 中未找到条目 %q", targetFile, id)
		}
		list = append(list, diskItem)
	}
	doc.Entries = &list

	body, err := yaml.Marshal(doc)
	if err != nil {
		return SaveResult{}, errors.New("编码知识文件 YAML 失败")
	}
	encoded := make([]byte, 0, len(body)+8)
	encoded = append(encoded, "---\n"...)
	encoded = append(encoded, body...)
	encoded = append(encoded, "---\n"...)
	if len(encoded) > maxFileBytes {
		return SaveResult{}, errors.New("知识文件超过单文件大小上限")
	}
	// 落盘前做一次回读校验，确保生成文件 100% 符合 fish-knowledge/v1 规范。
	if _, _, err := parseDocument(ctx, encoded, isMeme); err != nil {
		return SaveResult{}, fmt.Errorf("写入前校验失败：%w", err)
	}
	if err := writeKnowledgeFile(fullPath, encoded); err != nil {
		return SaveResult{}, err
	}

	reloadErr := r.Reload(ctx)
	info, _ := r.SnapshotInfo()
	savedRec := toEntryRecord(entry{
		item:     converted.item,
		title:    converted.title,
		keywords: converted.keywords,
		tags:     converted.tags,
		summary:  converted.summary,
		usage:    converted.usage,
		file:     targetFile,
		modTime:  time.Now().UTC(),
	})
	if freshRec, ok := r.GetEntry(id); ok {
		savedRec = freshRec
	}
	res := SaveResult{
		Entry:    savedRec,
		Reloaded: reloadErr == nil,
		Revision: info.Revision,
	}
	if reloadErr != nil {
		res.ReloadError = reloadErr.Error()
	}
	return res, nil
}
