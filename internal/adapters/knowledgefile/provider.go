// Package knowledgefile 把审核后的知识文件投影为 ContextSnapshot 的 KnowledgeBrief。
package knowledgefile

import (
	"context"
	"strings"

	corecontext "RaiseMyFish/internal/core/context"
	oldevent "RaiseMyFish/internal/event"
	"RaiseMyFish/internal/knowledge"
)

// Provider 实现 contextproviders.KnowledgeProvider。
type Provider struct {
	reader *knowledge.FileReader
}

// New 从目录加载知识快照。
func New(ctx context.Context, dir string) (*Provider, error) {
	reader, err := knowledge.NewFileReader(ctx, dir)
	if err != nil {
		return nil, err
	}
	return &Provider{reader: reader}, nil
}

// Reader 返回底层只读/可重载的知识读取器，供运维面板浏览与编辑。
func (p *Provider) Reader() *knowledge.FileReader {
	if p == nil {
		return nil
	}
	return p.reader
}

// Brief 返回与当前场景相关的最多三条知识。
func (p *Provider) Brief(ctx context.Context, req corecontext.Request) (string, []corecontext.ItemRef, error) {
	text := ""
	for i := len(req.Scene.Recent) - 1; i >= 0 && len([]rune(text)) < 160; i-- {
		text = req.Scene.Recent[i].Text + " " + text
	}
	scope := knowledge.Scope{
		Channel: oldevent.Channel(req.Scene.Channel),
		Session: req.Audience.ThreadID,
		Private: req.Audience.Private,
	}
	got, err := p.reader.Recall(ctx, knowledge.Query{Scope: scope, Text: strings.TrimSpace(text)})
	if err != nil {
		return "", nil, err
	}
	lines := make([]string, 0, len(got.Items))
	refs := make([]corecontext.ItemRef, 0, len(got.Items))
	for _, item := range got.Items {
		lines = append(lines, "- "+strings.TrimSpace(item.Text))
		refs = append(refs, corecontext.ItemRef{Kind: "knowledge", ID: item.ID, Label: item.Source})
	}
	return strings.Join(lines, "\n"), refs, nil
}
