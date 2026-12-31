package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/runtime/toolruntime"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

type microSource interface {
	memory.CoreMemoryStore
	cognition.IdentityReader
}
type microBatch struct {
	due    time.Time
	events []event.Event
}
type microQueue struct {
	mu      sync.Mutex
	pending map[string]microBatch
}

func (a *App) microEnabled() bool {
	_, ok := a.Stores.Experiences.(microSource)
	return ok && a.LLMEnabled && a.Reasoner != nil && a.Config.EffectiveShadowMemoryEnabled()
}

// 仅接收入站成功的新事件。按线程合并，限制积压与单个线程的输入量。
func (a *App) queueMicro(r event.AppendResult) {
	e := r.Event
	if !r.Inserted || !a.microEnabled() || !microInbound(e) || len(e.Text) > 2048 || a.skipSpeaker(e.Channel, e.ActorID) {
		return
	}
	now := a.Now()
	if e.OccurredAt.IsZero() || now.Sub(e.OccurredAt) > 5*time.Minute || e.OccurredAt.After(now.Add(time.Minute)) {
		return
	}
	delay := a.Config.Memory.MicroExtractDebounceSeconds
	if delay == 0 {
		delay = 45
	}
	q := &a.micro
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.pending == nil {
		q.pending = make(map[string]microBatch)
	}
	b, ok := q.pending[e.ThreadID]
	if !ok && len(q.pending) >= 256 {
		return
	}
	if len(b.events) > 0 && (b.events[0].ActorID != e.ActorID || b.events[0].Channel != e.Channel) {
		return
	}
	b.due = now.Add(time.Duration(max(30, min(delay, 60))) * time.Second)
	e.RawPayload = nil
	e.Payload = nil
	b.events = append(b.events, e)
	b.events = b.events[max(0, len(b.events)-8):]
	q.pending[e.ThreadID] = b
}

func (q *microQueue) take(now time.Time) []event.Event {
	q.mu.Lock()
	defer q.mu.Unlock()
	var key string
	for k, b := range q.pending {
		if !b.due.After(now) && (key == "" || b.due.Before(q.pending[key].due)) {
			key = k
		}
	}
	events := q.pending[key].events
	delete(q.pending, key)
	return events
}

// 单一后台消费者，随 App.Run 取消并等待退出，慢模型不持有入站锁。
func (a *App) runMicro(ctx context.Context, interval time.Duration) {
	// 只记录固定阶段，不输出模型响应、用户原文或上游错误内容。
	logger := zap.New(zapcore.NewCore(zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()), zapcore.Lock(os.Stderr), zap.WarnLevel))
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			for ctx.Err() == nil {
				events := a.micro.take(a.Now())
				if len(events) == 0 {
					break
				}
				batch, cancel := context.WithTimeout(ctx, 12*time.Second)
				stage, err := a.extractMicroStage(batch, events)
				cancel()
				if err != nil && ctx.Err() == nil {
					logger.Warn("私聊事实提取失败", zap.String("stage", stage))
				}
				if err != nil && ctx.Err() == nil && a.Metrics != nil {
					a.Metrics.AddMemoryExtract(0, 0, 1, 0)
				}
			}
		}
	}
}

func (a *App) extractMicro(ctx context.Context, events []event.Event) error {
	_, err := a.extractMicroStage(ctx, events)
	return err
}
func (a *App) extractMicroStage(ctx context.Context, events []event.Event) (string, error) {
	if len(events) == 0 {
		return "empty", nil
	}
	store := a.Stores.Experiences.(microSource)
	last := events[len(events)-1]
	if a.skipSpeaker(last.Channel, last.ActorID) {
		return "source_skipped", nil
	}
	texts := make([]string, 0, len(events))
	for _, e := range events {
		if !microInbound(e) || e.ActorID != last.ActorID || e.Channel != last.Channel || e.ThreadID != last.ThreadID {
			return "source_skipped", nil
		}
		texts = append(texts, e.Text)
	}
	u, _, err := memoryWriter(ctx, store, last)
	if err != nil {
		var rejection toolruntime.WriteRejection
		if errors.As(err, &rejection) && rejection.ToolFailureCode() == "write_not_authorized" {
			return "source_skipped", nil
		}
		return "source", err
	}
	input, err := json.Marshal(texts)
	if err != nil {
		return "source", err
	}
	start := time.Now()
	resp, err := a.Reasoner.Generate(ctx, reasoner.Request{Purpose: "micro_extract", DisableThinking: true, MaxTokens: 256, System: "从本人私聊数组选一项长期事实或偏好。「别忘了」「记一下」是记事请求，提取同句或前条的事实。只输出 JSON，例：{\"key\":\"学习\",\"quote\":\"最近我在学 Go\"}。quote 必须逐字复制一条消息内连续原话，不含请求。忽略转述、猜测、问题、外部资料、敏感凭据。无事实返回 {}。", User: string(input)})
	a.recordReasonerUsage(ctx, "micro_extract", last.ID, "", resp, err, time.Since(start))
	if err != nil {
		return "model", err
	}

	raw := strings.TrimSpace(cognition.StripThinking(resp.Text))
	if body, ok := strings.CutPrefix(raw, "```"); ok && strings.HasSuffix(body, "```") {
		raw = strings.TrimSpace(strings.TrimSuffix(body, "```"))
		if len(raw) >= 4 && strings.EqualFold(raw[:4], "json") {
			raw = strings.TrimSpace(raw[4:])
		}
	}
	if reasoner.OutputTruncated(resp.FinishReason, resp.EffectiveUsage(), 256) {
		return "parse", cognition.ErrConflict
	}
	facts, err := parseMicroFacts(raw)
	if err != nil {
		return "parse", err
	}
	if len(facts) == 0 {
		if a.Metrics != nil {
			a.Metrics.AddMemoryExtract(0, 0, 1, 0)
		}
		return "empty", nil
	}
	for _, fact := range facts {
		key := strings.TrimSpace(fact.Key)
		if key == "" {
			key = strings.TrimSpace(fact.Topic)
		}
		quote := fact.Quote
		if quote == "" {
			quote = fact.Content
		}
		if key == "" || len(key) > 96 || strings.ContainsAny(key+quote, "<>\n\r\x00") || strings.Contains(key+quote, "://") || strings.Contains(key+quote, "rmf_data_") {
			continue
		}
		for i := len(events) - 1; i >= 0; i-- {
			e := events[i]
			source := microQuote(e.Text, quote)
			if source == "" {
				continue
			}
			rows, err := store.ListCoreMemory(ctx, u, 32)
			if err != nil {
				return "store", err
			}
			for _, row := range rows {
				if row.PersonID == u.PersonID && (row.Origin == "user_told" || row.Origin == "micro_extract") && sameMicroFact(row.Summary, source) {
					return "duplicate", nil
				}
			}
			vec := indexVector(ctx, a.Embedder, source)
			receipt, err := store.UpsertCoreMemory(ctx, u, memory.CoreMemoryInput{SourceEventID: e.ID, WriteKey: writeKey("micro", u.PersonID, e.ID, key, source), CanonicalKey: "micro:" + key, Summary: source, Origin: "micro_extract", Embedding: vec})
			if err != nil {
				return "store", err
			}
			if receipt.Status != "committed" {
				return "store", cognition.ErrConflict
			}
			if a.Metrics != nil {
				a.Metrics.AddMemoryExtract(1, 0, 0, 0)
			}
			return "store", nil
		}
	}
	// 模型合并或改写了消息，无法定位连续原文时不写入。
	return "quote_skipped", nil
}

// 仅折叠排版差异与常见主语、记事前缀，保留否定、数值和限定词。
func sameMicroFact(a, b string) bool {
	normalize := func(s string) string {
		s = strings.Trim(strings.Join(strings.Fields(s), ""), "。！!，,；;")
		for _, prefix := range []string{"请记住", "记住", "用户", "本人", "我"} {
			if rest, ok := strings.CutPrefix(s, prefix); ok && utf8.RuneCountInString(rest) >= 3 {
				s = strings.TrimLeft(rest, "：:，,")
			}
		}
		return s
	}
	return normalize(a) == normalize(b)
}

type microFact struct{ Key, Topic, Quote, Content string }

func parseMicroFacts(raw string) ([]microFact, error) {
	var obj struct {
		microFact
		Facts []microFact
	}
	if strings.HasPrefix(raw, "[") {
		if json.Unmarshal([]byte(raw), &obj.Facts) != nil {
			return nil, cognition.ErrConflict
		}
	} else if json.Unmarshal([]byte(raw), &obj) != nil {
		return nil, cognition.ErrConflict
	}
	if obj.microFact != (microFact{}) {
		return []microFact{obj.microFact}, nil
	}
	return obj.Facts, nil
}

// 仅忽略空白和句尾标点的差别，最终写回原文切片，避免保存模型改写。
func microQuote(text, quote string) string {
	if memory.IsQuestion(text) {
		return ""
	}
	quote = strings.TrimRight(strings.Join(strings.Fields(quote), ""), "。！!，,；;.")
	if len([]rune(quote)) < 3 || len(quote) > 384 {
		return ""
	}
	var compact strings.Builder
	var offsets []int
	for i, r := range text {
		if unicode.IsSpace(r) {
			continue
		}
		for j := 0; j < utf8.RuneLen(r); j++ {
			offsets = append(offsets, i+j)
		}
		compact.WriteRune(r)
	}
	start := strings.Index(compact.String(), quote)
	if start < 0 {
		return ""
	}
	// 即使逐字命中，也不能把否定句裁成相反的肯定事实。
	prefix := compact.String()[:start]
	for _, neg := range []string{"不", "没", "没有", "并非", "不是", "不再", "从未", "不太", "不怎么"} {
		if strings.HasSuffix(prefix, neg) {
			return ""
		}
	}
	source := text[offsets[start] : offsets[start+len(quote)-1]+1]
	if len(source) > 384 || strings.ContainsAny(source, "\r\n\x00") {
		return ""
	}
	return source
}

// 群成员变动继续留在群场景，不能扩大私聊记忆写入范围。
func microInbound(e event.Event) bool {
	return !event.IsQQPoke(e) && !event.IsQQRecall(e) && privateInbound(e)
}
