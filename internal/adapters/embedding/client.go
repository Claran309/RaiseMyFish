// Package embeddingadapter 把 OpenAI 兼容 embedding 客户端适配成记忆端口。
package embeddingadapter

import (
	"context"

	coreembedding "RaiseMyFish/internal/embedding"
)

// Client 实现 memory.Embedder。
type Client struct {
	client *coreembedding.Client
	model  string
}

// New 构造适配器；不发起网络请求。
func New(opts coreembedding.Options) (*Client, error) {
	client, err := coreembedding.New(opts)
	if err != nil {
		return nil, err
	}
	return &Client{client: client, model: opts.Model}, nil
}

// Embed 批量生成向量，并把 float64 收敛为仓储使用的 float32。
func (c *Client) Embed(ctx context.Context, inputs []string) ([][]float32, error) {
	vectors, err := c.client.Embed(ctx, inputs)
	if err != nil {
		return nil, err
	}
	out := make([][]float32, 0, len(vectors))
	for _, vector := range vectors {
		converted := make([]float32, len(vector))
		for i, value := range vector {
			converted[i] = float32(value)
		}
		out = append(out, converted)
	}
	return out, nil
}

// Model 返回当前向量空间使用的模型名。
func (c *Client) Model() string {
	if c == nil {
		return ""
	}
	return c.model
}
