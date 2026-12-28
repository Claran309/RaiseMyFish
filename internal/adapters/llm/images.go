package llm

import (
	"RaiseMyFish/internal/core/reasoner"
	"encoding/json"
)

func (m chatMessage) MarshalJSON() ([]byte, error) {
	type plain chatMessage
	urls := reasoner.FilterImageURLs(m.ImageURLs)
	if m.Role != "user" || len(urls) == 0 {
		return json.Marshal(plain(m))
	}
	parts := []any{map[string]string{"type": "text", "text": m.Content}}
	for _, u := range urls {
		parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]string{"url": u}})
	}
	return json.Marshal(struct {
		plain
		Content []any `json:"content"`
	}{plain(m), parts})
}
