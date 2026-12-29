package llm

import (
	"RaiseMyFish/internal/core/reasoner"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestImageWire(t *testing.T) {
	requests := make(chan []json.RawMessage, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct{ Content json.RawMessage }
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		var content []json.RawMessage
		for _, m := range body.Messages {
			content = append(content, m.Content)
		}
		requests <- content
		if _, err := w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`)); err != nil {
			t.Error(err)
		}
	}))
	defer srv.Close()
	client, err := NewOpenAI(OpenAIOptions{BaseURL: srv.URL, APIKey: "test", Model: "m", Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	bad := []string{"ftp://bad", "https://", "https://a/" + strings.Repeat("x", 2048)}
	for i, urls := range [][]string{nil, bad, append(bad, "https://a", "http://b", "http://c", "http://d", "http://e"), {"https://a"}} {
		req := reasoner.Request{System: "s", User: "u", ImageURLs: urls}
		if i == 3 {
			req = reasoner.Request{Messages: []reasoner.Message{{Role: "system", Content: "s"}, {Role: "user", Content: "u", ImageURLs: urls}}}
		}
		if _, err := client.Generate(t.Context(), req); err != nil {
			t.Fatal(err)
		}
		c := <-requests
		if string(c[0]) != `"s"` {
			t.Fatal(string(c[0]))
		}
		if i < 2 {
			if string(c[1]) != `"u"` {
				t.Fatal(string(c[1]))
			}
			continue
		}
		var parts []struct {
			Type, Text string
			Image      struct{ URL string } `json:"image_url"`
		}
		if json.Unmarshal(c[1], &parts) != nil || len(parts) != map[int]int{2: 5, 3: 2}[i] || parts[0].Type != "text" || parts[0].Text != "u" || parts[1].Type != "image_url" || parts[1].Image.URL != "https://a" {
			t.Fatal(string(c[1]))
		}
	}
}
