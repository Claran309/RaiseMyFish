package legacy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

type personaMemoryFile struct {
	Schema  string               `yaml:"schema"`
	Entries []personaMemoryEntry `yaml:"entries"`
}

type personaMemoryEntry struct {
	ID         string  `yaml:"id"`
	Kind       string  `yaml:"kind"`
	Title      string  `yaml:"title"`
	Summary    string  `yaml:"summary"`
	Importance float64 `yaml:"importance"`
	ValidFrom  string  `yaml:"valid_from"`
	Subject    string  `yaml:"subject"`
	Source     string  `yaml:"source"`
	Visibility string  `yaml:"visibility"`
	Manual     bool    `yaml:"manual"`
	FromID     string  `yaml:"from_id"`
	FromName   string  `yaml:"from_name"`
	ThreadID   string  `yaml:"thread_id"`
}

// LoadPersonaMemoriesFile 只读解析 soul-memories/v1 格式的人工人格记忆文件。
func LoadPersonaMemoriesFile(path string) ([]PersonaMemoryRecord, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取人格记忆文件失败：%w", err)
	}
	return ParsePersonaMemories(filepath.Base(path), raw)
}

// ParsePersonaMemories 从 YAML 字节流解析人格记忆条目，并分配与行号无关的稳定来源 ID。
func ParsePersonaMemories(sourceFile string, raw []byte) ([]PersonaMemoryRecord, error) {
	var doc personaMemoryFile
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("解析人格记忆 YAML 失败：%w", err)
	}
	fileName := strings.TrimSpace(sourceFile)
	if fileName == "" {
		fileName = "soul-memories.md"
	}
	out := make([]PersonaMemoryRecord, 0, len(doc.Entries))
	for _, entry := range doc.Entries {
		title := strings.TrimSpace(entry.Title)
		summary := strings.TrimSpace(entry.Summary)
		subject := strings.TrimSpace(entry.Subject)
		source := strings.TrimSpace(entry.Source)
		visibility := strings.TrimSpace(entry.Visibility)
		id := strings.TrimSpace(entry.ID)
		if id == "" {
			id = stablePersonaEntryID(fileName, subject, title, summary)
		}
		var validFrom time.Time
		if ts := strings.TrimSpace(entry.ValidFrom); ts != "" {
			if parsed, err := time.Parse(time.RFC3339Nano, ts); err == nil {
				validFrom = parsed.UTC()
			} else if parsed, err := time.Parse(time.RFC3339, ts); err == nil {
				validFrom = parsed.UTC()
			}
		}
		out = append(out, PersonaMemoryRecord{
			ID:         id,
			SourceFile: fileName,
			Kind:       strings.TrimSpace(entry.Kind),
			Title:      title,
			Summary:    summary,
			Importance: entry.Importance,
			ValidFrom:  validFrom,
			Subject:    subject,
			Source:     source,
			Visibility: visibility,
			Manual:     entry.Manual || strings.EqualFold(source, "manual"),
			OwnerID:    strings.TrimSpace(entry.FromID),
			OwnerName:  strings.TrimSpace(entry.FromName),
			ThreadID:   strings.TrimSpace(entry.ThreadID),
		})
	}
	return out, nil
}

func stablePersonaEntryID(sourceFile, subject, title, summary string) string {
	key := strings.ToLower(strings.TrimSpace(sourceFile)) + "\x1f" +
		strings.ToLower(strings.TrimSpace(subject)) + "\x1f" +
		normalize(title) + "\x1f" + normalize(summary)
	sum := sha256.Sum256([]byte(key))
	return "persona:" + hex.EncodeToString(sum[:12])
}

// CompositeSource 将旧库只读源与本地人工人格记忆文件组合为统一对账快照。
type CompositeSource struct {
	Base         Source
	PersonaFiles []string
}

// Load 读取旧库并附加人格记忆文件；两者均严格只读。
func (s CompositeSource) Load(ctx context.Context) (Dataset, error) {
	var data Dataset
	if s.Base != nil {
		var err error
		data, err = s.Base.Load(ctx)
		if err != nil {
			return data, err
		}
	}
	if data.Schema.Tables == nil {
		data.Schema.Tables = map[string]TableSchema{}
	}
	if data.Events == nil {
		data.Events = map[string]EventRecord{}
	}
	for _, path := range s.PersonaFiles {
		trimmed := strings.TrimSpace(path)
		if trimmed == "" {
			continue
		}
		entries, err := LoadPersonaMemoriesFile(trimmed)
		if err != nil {
			return data, err
		}
		data.PersonaMemories = append(data.PersonaMemories, entries...)
		data.Schema.Tables["persona_memory:"+filepath.Base(trimmed)] = TableSchema{
			Present: true,
			Loaded:  true,
			Columns: []string{"title", "summary", "importance", "valid_from", "subject", "source", "visibility", "manual", "from_id", "from_name"},
		}
	}
	return data, nil
}
