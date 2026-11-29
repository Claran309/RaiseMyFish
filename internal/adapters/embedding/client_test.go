package embeddingadapter

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	coreembedding "RaiseMyFish/internal/embedding"
)

func TestClientEmbedsToFloat32(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Input []string `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Input) != 1 {
			t.Errorf("请求体错误：%v %+v", err, body)
		}
		vector := make([]float64, 1024)
		vector[0] = 0.25
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{{"embedding": vector}},
		})
	}))
	defer server.Close()
	client, err := New(coreembedding.Options{
		URL: server.URL, Model: "fake-embed", Timeout: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	vectors, err := client.Embed(context.Background(), []string{"测试记忆"})
	if err != nil {
		t.Fatal(err)
	}
	if len(vectors) != 1 || len(vectors[0]) != 1024 || vectors[0][0] != 0.25 || client.Model() != "fake-embed" {
		t.Fatalf("适配结果错误：len=%d model=%s", len(vectors), client.Model())
	}
}
