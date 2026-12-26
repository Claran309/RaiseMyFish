package context

import (
	"bytes"
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/scene"
)

func TestFourZonePromptTwentyTurnPrefixStabilityAndTimeIsolation(t *testing.T) {
	baseTime := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	sc := scene.New(scene.Thread{
		ID:        "dm:fish:azhe",
		Kind:      scene.KindDM,
		Channel:   event.ChannelDM,
		PeerID:    "u-azhe",
		Private:   true,
		CreatedAt: baseTime,
	})

	var turnIdx int
	providers := []Provider{
		ProviderFunc{Name: SectionSafety, Provider: func(context.Context, Request) (SectionData, error) {
			return SectionData{Text: "- 事实高于人格\n- 私密不外泄", Mandatory: true}, nil
		}},
		ProviderFunc{Name: SectionConstitution, Provider: func(context.Context, Request) (SectionData, error) {
			return SectionData{Text: "L0 核心底线：不编造离线经历。", Mandatory: true}, nil
		}},
		ProviderFunc{Name: SectionPersona, Provider: func(context.Context, Request) (SectionData, error) {
			return SectionData{Text: "你是一条记事的肥鱼。", Mandatory: true}, nil
		}},
		ProviderFunc{Name: SectionPersonaSnapshot, Provider: func(context.Context, Request) (SectionData, error) {
			snap := GrowthStaticSnapshot{
				SnapshotID:          "ps-static-1",
				ContentSHA256:       "1111111111111111111111111111111111111111111111111111111111111111",
				RenderedStaticBlock: "L0_CORE coreid \"保持真实陪伴\"\nL2_PREF tea \"喜欢桂花乌龙\"",
			}
			return SectionData{Text: snap.RenderedStaticBlock, Payload: snap}, nil
		}},
		ProviderFunc{Name: SectionChannelRules, Provider: func(context.Context, Request) (SectionData, error) {
			return SectionData{Text: "私信口径：自然简洁。"}, nil
		}},
		ProviderFunc{Name: SectionToolSchemas, Provider: func(_ context.Context, r Request) (SectionData, error) {
			return SectionData{Text: r.ToolSchemas}, nil
		}},
		ProviderFunc{Name: SectionSessionRelation, Provider: func(context.Context, Request) (SectionData, error) {
			return SectionData{
				Text: "- [user_private|rel.azhe] 阿哲是熟人，喜欢轻松聊天",
				Payload: SessionRelationPayload{
					Active:   true,
					Scope:    GrowthScopeState{VerifiedScope: event.ScopeUserPrivate, PersonID: "person:azhe", BindingVersion: 1, PrivateVerified: true, RelationVersion: "rel-v1"},
					CacheHit: turnIdx > 0,
				},
			}, nil
		}},
		ProviderFunc{Name: SectionSelf, Provider: func(_ context.Context, r Request) (SectionData, error) {
			line := fmt.Sprintf("状态：在线｜精力%.2f 心情0.7｜轮次%d", 0.90-float64(turnIdx)*0.02, turnIdx+1)
			return SectionData{Text: line, Lines: []string{line}}, nil
		}},
		ProviderFunc{Name: SectionL5State, Provider: func(context.Context, Request) (SectionData, error) {
			line := fmt.Sprintf("- [mood] 第%d轮心情小波动", turnIdx+1)
			return SectionData{Text: line, Lines: []string{line}}, nil
		}},
		ProviderFunc{Name: SectionScene, Provider: func(_ context.Context, r Request) (SectionData, error) {
			return SectionData{Text: fmt.Sprintf("当前会话时间：%s", r.Now.Format(time.RFC3339)), Mandatory: true}, nil
		}},
		ProviderFunc{Name: SectionMemory, Provider: func(context.Context, Request) (SectionData, error) {
			line := fmt.Sprintf("[claim] 第%d轮召回记忆片段", turnIdx+1)
			return SectionData{Text: line, Lines: []string{line}}, nil
		}},
		ProviderFunc{Name: SectionPinned, Provider: func(context.Context, Request) (SectionData, error) {
			return SectionData{Text: "阿哲希望被叫「阿哲」", Mandatory: true}, nil
		}},
		ProviderFunc{Name: SectionPolicy, Provider: func(context.Context, Request) (SectionData, error) {
			return SectionData{Text: "严禁泄露私密内容。"}, nil
		}},
		ProviderFunc{Name: SectionTrigger, Provider: func(_ context.Context, r Request) (SectionData, error) {
			return SectionData{Text: r.Opportunity.Triggers[0].Text, Mandatory: true}, nil
		}},
	}

	compiler, err := NewCompiler(providers, nil, 12000, func() time.Time { return baseTime })
	if err != nil {
		t.Fatal(err)
	}

	var firstBP1 []byte
	var firstZone2 string
	var prevBP2 []byte
	var prevPrefixMsgs []int
	var prevMsgs [][]byte

	for i := 0; i < 20; i++ {
		turnIdx = i
		turnNow := baseTime.Add(time.Duration(i*17+3) * time.Minute)
		evID := fmt.Sprintf("ev-user-%02d", i+1)
		userText := fmt.Sprintf("第%d轮问题：今天聊点什么？", i+1)

		sc = scene.Apply(sc, event.Event{
			ID:         evID,
			Seq:        int64(i*2 + 1),
			Channel:    event.ChannelDM,
			ThreadID:   sc.ThreadID,
			ActorID:    "u-azhe",
			ActorName:  "阿哲",
			Kind:       event.KindMessage,
			Text:       userText,
			Scope:      event.ScopeUserPrivate,
			OccurredAt: turnNow,
		}, "fish")

		snap, err := compiler.Compile(context.Background(), Request{
			ThreadID:    sc.ThreadID,
			Scene:       sc,
			Audience:    event.Audience{Channel: event.ChannelDM, ThreadID: sc.ThreadID, ActorID: "u-azhe", Private: true},
			SelfID:      "fish",
			ToolSchemas: "- recall_experiences：检索可见经历",
			Opportunity: &Opportunity{
				ID:       fmt.Sprintf("opp-%02d", i+1),
				EventIDs: []string{evID},
				Triggers: []Trigger{{EventID: evID, ActorID: "u-azhe", ActorName: "阿哲", Text: userText, OccurredAt: turnNow}},
			},
			Now: turnNow,
		})
		if err != nil {
			t.Fatalf("第 %d 轮编译失败：%v", i+1, err)
		}
		plan := snap.PromptPlan
		if plan == nil {
			t.Fatalf("第 %d 轮未生成 PromptPlan", i+1)
		}
		if plan.Zone4Tokens > MaxDynamicSuffixTokens || EstimateTokens(plan.Zone4Dynamic) > MaxDynamicSuffixTokens {
			t.Fatalf("第 %d 轮 Zone 4 超出 900 token 硬上限：tokens=%d", i+1, plan.Zone4Tokens)
		}
		if len(plan.Breakpoints) != 2 || plan.Breakpoints[0].Name != BreakpointStaticFrozen || plan.Breakpoints[1].Name != BreakpointHistoryAppendOnly {
			t.Fatalf("第 %d 轮缓存断点结构异常：%+v", i+1, plan.Breakpoints)
		}

		bp1 := plan.PrefixBytesBeforeBreakpoint1("fallback")
		bp2 := plan.PrefixBytesBeforeBreakpoint2("fallback")
		msgs, bps := plan.BuildMessages("fallback", "## 本次任务\n简短回复。")
		if len(bps) != 2 || bps[0] != 0 {
			t.Fatalf("第 %d 轮消息断点异常：%v", i+1, bps)
		}

		// 时间戳、M3.5、L5 与本轮召回绝不得出现在 Zone 1-3
		stamp := turnNow.In(utc8Location).Format("2006-01-02 15:04:05 -0700")
		if strings.Contains(string(bp2), stamp) || strings.Contains(string(bp2), fmt.Sprintf("轮次%d", i+1)) || strings.Contains(string(bp2), fmt.Sprintf("第%d轮召回", i+1)) {
			t.Fatalf("第 %d 轮动态时间/状态/召回污染了 Breakpoint 2 之前的前缀", i+1)
		}
		if !strings.Contains(plan.Zone4Dynamic, stamp) || !strings.Contains(plan.Zone4Dynamic, fmt.Sprintf("第%d轮心情", i+1)) {
			t.Fatalf("第 %d 轮 Zone 4 缺少当前时间或 L5_STATE：%s", i+1, plan.Zone4Dynamic)
		}

		if i == 0 {
			firstBP1 = bp1
			firstZone2 = plan.Zone2Session
		} else {
			if !bytes.Equal(firstBP1, bp1) {
				t.Fatalf("第 %d 轮 Zone 1 静态前缀发生变化", i+1)
			}
			if plan.Zone2Session != firstZone2 {
				t.Fatalf("第 %d 轮 Zone 2 会话冻结关系发生变化", i+1)
			}
			if !bytes.HasPrefix(bp2, prevBP2) {
				t.Fatalf("第 %d 轮截至 Breakpoint 2 的前缀破坏了严格追加性", i+1)
			}
			prevEnd := prevPrefixMsgs[len(prevPrefixMsgs)-1]
			if len(msgs) <= prevEnd {
				t.Fatalf("第 %d 轮消息长度异常：%d <= %d", i+1, len(msgs), prevEnd)
			}
			for mIdx := 0; mIdx <= prevEnd; mIdx++ {
				if !bytes.Equal(prevMsgs[mIdx], []byte(msgs[mIdx].Role+":"+msgs[mIdx].Content)) {
					t.Fatalf("第 %d 轮消息[%d]发生篡改：prev=%q cur=%q", i+1, mIdx, string(prevMsgs[mIdx]), msgs[mIdx].Role+":"+msgs[mIdx].Content)
				}
			}
		}

		if len(plan.Zone3History) != i*2 {
			t.Fatalf("第 %d 轮 Zone 3 历史条数应为 %d，实际 %d", i+1, i*2, len(plan.Zone3History))
		}
		prevBP2 = bp2
		prevPrefixMsgs = append(prevPrefixMsgs, bps[1])
		prevMsgs = make([][]byte, len(msgs))
		for mIdx, m := range msgs {
			prevMsgs[mIdx] = []byte(m.Role + ":" + m.Content)
		}

		// 模拟本轮已确认回复写入场景，进入下一轮 Zone 3 追加历史
		sc = scene.Apply(sc, event.Event{
			ID:          fmt.Sprintf("ev-bot-%02d", i+1),
			Seq:         int64(i*2 + 2),
			Channel:     event.ChannelDM,
			ThreadID:    sc.ThreadID,
			ActorID:     "fish",
			ActorName:   "肥鱼",
			AddresseeID: "u-azhe",
			Kind:        event.KindActionSent,
			Text:        fmt.Sprintf("第%d轮回复：好呀！", i+1),
			Scope:       event.ScopeUserPrivate,
			OccurredAt:  turnNow.Add(5 * time.Second),
		}, "fish")
	}
}

func TestFourZoneDynamicSuffixCapNeverTruncatesSafetyOrCurrentUserRequest(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	safetyText := "- SAFETY_HEAD_MARKER 严禁泄露私密内容；严禁伪造回执；SAFETY_TAIL_MARKER"
	constitutionText := "CONSTITUTION_HEAD_MARKER L0 不可篡改核心宪法 CONSTITUTION_TAIL_MARKER"
	pinnedText := "PINNED_HEAD_MARKER 阿哲边界：不聊工作隐私 PINNED_TAIL_MARKER"
	policyText := "POLICY_HEAD_MARKER 公开回复严禁泄露私聊证据 POLICY_TAIL_MARKER"
	triggerText := "TRIGGER_HEAD_MARKER " + strings.Repeat("这是当前用户的关键完整提问内容。", 35) + " TRIGGER_TAIL_MARKER"

	var hugeMemLines []string
	for i := 0; i < 60; i++ {
		hugeMemLines = append(hugeMemLines, fmt.Sprintf("[episode][mem-%02d] %s", i, strings.Repeat("这是一段非常长的历史记忆召回片段用于压测九百上限裁剪。", 3)))
	}

	providers := []Provider{
		ProviderFunc{Name: SectionSafety, Provider: func(context.Context, Request) (SectionData, error) {
			return SectionData{Text: safetyText, Mandatory: true}, nil
		}},
		ProviderFunc{Name: SectionConstitution, Provider: func(context.Context, Request) (SectionData, error) {
			return SectionData{Text: constitutionText, Mandatory: true}, nil
		}},
		ProviderFunc{Name: SectionPersona, Provider: func(context.Context, Request) (SectionData, error) {
			return SectionData{Text: "肥鱼核心人格", Mandatory: true}, nil
		}},
		ProviderFunc{Name: SectionSelf, Provider: func(context.Context, Request) (SectionData, error) {
			return SectionData{Text: "状态：在线｜精力0.8 心情0.7", Lines: []string{"状态：在线｜精力0.8 心情0.7"}}, nil
		}},
		ProviderFunc{Name: SectionL5State, Provider: func(context.Context, Request) (SectionData, error) {
			return SectionData{Text: "- [mood] 精神饱满", Lines: []string{"- [mood] 精神饱满"}}, nil
		}},
		ProviderFunc{Name: SectionScene, Provider: func(context.Context, Request) (SectionData, error) {
			return SectionData{Text: "当前房间：公开直播间", Mandatory: true}, nil
		}},
		ProviderFunc{Name: SectionMemory, Provider: func(context.Context, Request) (SectionData, error) {
			return SectionData{Text: strings.Join(hugeMemLines, "\n"), Lines: hugeMemLines}, nil
		}},
		ProviderFunc{Name: SectionKnowledge, Provider: func(context.Context, Request) (SectionData, error) {
			return SectionData{Text: strings.Repeat("补充静态知识条目用于占满动态尾注。", 80)}, nil
		}},
		ProviderFunc{Name: SectionPinned, Provider: func(context.Context, Request) (SectionData, error) {
			return SectionData{Text: pinnedText, Mandatory: true}, nil
		}},
		ProviderFunc{Name: SectionPolicy, Provider: func(context.Context, Request) (SectionData, error) {
			return SectionData{Text: policyText}, nil
		}},
		ProviderFunc{Name: SectionTrigger, Provider: func(context.Context, Request) (SectionData, error) {
			return SectionData{Text: triggerText, Mandatory: true}, nil
		}},
	}

	compiler, err := NewCompiler(providers, nil, 12000, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	snap, err := compiler.Compile(context.Background(), Request{
		ThreadID: "live:100",
		Scene:    scene.New(scene.Thread{ID: "live:100", Kind: scene.KindRoom, Channel: event.ChannelLive, CreatedAt: now}),
		Audience: event.Audience{Channel: event.ChannelLive, ThreadID: "live:100", ActorID: "u1"},
		Now:      now,
	})
	if err != nil {
		t.Fatal(err)
	}
	plan := snap.PromptPlan
	if plan == nil {
		t.Fatal("缺少 PromptPlan")
	}
	if !plan.Zone4Truncated {
		t.Fatal("超大动态召回应触发 Zone 4 裁剪标记")
	}
	if plan.Zone4Tokens > MaxDynamicSuffixTokens || EstimateTokens(plan.Zone4Dynamic) > MaxDynamicSuffixTokens {
		t.Fatalf("Zone 4 动态尾注超过 900 token 硬上限：plan=%d actual=%d", plan.Zone4Tokens, EstimateTokens(plan.Zone4Dynamic))
	}

	msgs, _ := plan.BuildMessages("fallback", "## 本次任务\n请完整回答。")
	fullSys := msgs[0].Content
	finalUser := msgs[len(msgs)-1].Content
	for _, want := range []string{"SAFETY_HEAD_MARKER", "SAFETY_TAIL_MARKER", "CONSTITUTION_HEAD_MARKER", "CONSTITUTION_TAIL_MARKER"} {
		if !strings.Contains(fullSys, want) {
			t.Fatalf("关键安全段被截断，缺少 %s", want)
		}
	}
	for _, want := range []string{"PINNED_HEAD_MARKER", "PINNED_TAIL_MARKER", "POLICY_HEAD_MARKER", "POLICY_TAIL_MARKER", "TRIGGER_HEAD_MARKER", "TRIGGER_TAIL_MARKER"} {
		if !strings.Contains(finalUser, want) {
			t.Fatalf("关键安全护栏或当前用户请求被截断，缺少 %s", want)
		}
	}
	if !strings.Contains(plan.Zone4Dynamic, "当前时间：") || !strings.Contains(plan.Zone4Dynamic, "精力0.8") || !strings.Contains(plan.Zone4Dynamic, "精神饱满") {
		t.Fatalf("Zone 4 应保留时间、M3.5 状态栏与 L5_STATE：%s", plan.Zone4Dynamic)
	}
}

func TestSessionRelationCacheBoundedAndInvalidation(t *testing.T) {
	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	cache := NewSessionRelationCache(SessionRelationCacheOptions{MaxEntries: 4, TTL: 10 * time.Minute})

	// 1. 严格有界容量验证（写入 20 个不同会话，驻留数恒 <= 4）
	for i := 0; i < 20; i++ {
		key := SessionRelationKey{Channel: event.ChannelDM, ThreadID: fmt.Sprintf("dm:%d", i), ActorID: fmt.Sprintf("u%d", i), Private: true}
		fp := SessionRelationFingerprint{VerifiedScope: event.ScopeUserPrivate, PersonID: fmt.Sprintf("p%d", i), BindingVersion: 1, PrivateVerified: true, RelationVersion: "v1"}
		_, _, _, _ = cache.Resolve(key, fp, now, func() (string, []ItemRef, []GrowthRelationItem) {
			return fmt.Sprintf("rel-%d", i), nil, nil
		})
		if cache.Len() > 4 {
			t.Fatalf("缓存超出有界上限：%d > 4", cache.Len())
		}
	}
	if cache.Len() != 4 {
		t.Fatalf("LRU 满载后长度应为 4，实际 %d", cache.Len())
	}

	// 2. 同会话冻结命中 + 隐私撤权/绑定版本变更/关系版本变更/跨用户隔离/TTL 立即失效
	azheKey := SessionRelationKey{Channel: event.ChannelDM, ThreadID: "dm:azhe", ActorID: "u-azhe", Private: true}
	azheFP := SessionRelationFingerprint{
		VerifiedScope:   event.ScopeUserPrivate,
		PersonID:        "person:azhe",
		BindingVersion:  2,
		PrivateVerified: true,
		RelationVersion: "rel-sha-1",
	}
	builds := 0
	text1, items1, _, hit1 := cache.Resolve(azheKey, azheFP, now, func() (string, []ItemRef, []GrowthRelationItem) {
		builds++
		return "私密关系：阿哲准备考研", []ItemRef{{Kind: "l3_relation", ID: "r1"}}, []GrowthRelationItem{{ID: "r1", Statement: "阿哲准备考研"}}
	})
	if hit1 || builds != 1 || text1 != "私密关系：阿哲准备考研" || len(items1) != 1 {
		t.Fatalf("首次构建结果异常：hit=%v builds=%d text=%q", hit1, builds, text1)
	}

	text2, items2, _, hit2 := cache.Resolve(azheKey, azheFP, now.Add(2*time.Minute), func() (string, []ItemRef, []GrowthRelationItem) {
		builds++
		return "不应覆盖冻结值", nil, nil
	})
	if !hit2 || builds != 1 || text2 != text1 || !reflect.DeepEqual(items2, items1) {
		t.Fatalf("会话冻结未命中：hit=%v builds=%d text=%q", hit2, builds, text2)
	}

	// 跨用户/公开通道绝对隔离
	pubKey := SessionRelationKey{Channel: event.ChannelLive, ThreadID: "live:100", ActorID: "u-azhe", Private: false}
	pubFP := SessionRelationFingerprint{VerifiedScope: event.ScopeRoom, PersonID: "person:azhe", BindingVersion: 2, PrivateVerified: false}
	pubText, _, _, pubHit := cache.Resolve(pubKey, pubFP, now.Add(3*time.Minute), func() (string, []ItemRef, []GrowthRelationItem) {
		builds++
		return "", nil, nil
	})
	if pubHit || pubText != "" {
		t.Fatalf("公开通道不得命中私聊冻结缓存：hit=%v text=%q", pubHit, pubText)
	}

	// 隐私撤权（PrivateVerified: true -> false）立即失效
	revokedFP := azheFP
	revokedFP.PrivateVerified = false
	revokedFP.VerifiedScope = event.ScopeRoom
	revokedFP.RelationVersion = ""
	revokedText, _, _, revokedHit := cache.Resolve(azheKey, revokedFP, now.Add(4*time.Minute), func() (string, []ItemRef, []GrowthRelationItem) {
		builds++
		return "", nil, nil
	})
	if revokedHit || revokedText != "" {
		t.Fatalf("隐私撤权后必须立即失效且清空私密内容：hit=%v text=%q", revokedHit, revokedText)
	}

	// 重新写入后验证 BindingVersion 变更立即失效
	reauthFP := azheFP
	reauthFP.BindingVersion = 3
	_, _, _, _ = cache.Resolve(azheKey, reauthFP, now.Add(5*time.Minute), func() (string, []ItemRef, []GrowthRelationItem) {
		builds++
		return "v3-rel", nil, nil
	})
	bumpedFP := reauthFP
	bumpedFP.BindingVersion = 4
	bumpedText, _, _, bumpedHit := cache.Resolve(azheKey, bumpedFP, now.Add(6*time.Minute), func() (string, []ItemRef, []GrowthRelationItem) {
		builds++
		return "v4-rel", nil, nil
	})
	if bumpedHit || bumpedText != "v4-rel" {
		t.Fatalf("绑定版本变更后必须立即失效：hit=%v text=%q", bumpedHit, bumpedText)
	}

	// RelationVersion 变更立即失效
	relChangedFP := bumpedFP
	relChangedFP.RelationVersion = "rel-sha-2"
	relChangedText, _, _, relChangedHit := cache.Resolve(azheKey, relChangedFP, now.Add(7*time.Minute), func() (string, []ItemRef, []GrowthRelationItem) {
		builds++
		return "rel-updated", nil, nil
	})
	if relChangedHit || relChangedText != "rel-updated" {
		t.Fatalf("关系版本变更后必须立即失效：hit=%v text=%q", relChangedHit, relChangedText)
	}

	// TTL 过期后失效
	expiredText, _, _, expiredHit := cache.Resolve(azheKey, relChangedFP, now.Add(25*time.Minute), func() (string, []ItemRef, []GrowthRelationItem) {
		builds++
		return "rel-refreshed", nil, nil
	})
	if expiredHit || expiredText != "rel-refreshed" {
		t.Fatalf("TTL 过期后必须失效：hit=%v text=%q", expiredHit, expiredText)
	}

	// 3. 关系删除即使外部未改 RelationVersion 也必须由 RelationsDigest 立即失效，绝不重放已删条目
	delKey := SessionRelationKey{Channel: event.ChannelDM, ThreadID: "dm:del", ActorID: "u-del", Private: true}
	delScope := GrowthScopeState{VerifiedScope: event.ScopeUserPrivate, PersonID: "person:del", BindingVersion: 1, PrivateVerified: true}
	relItem := []GrowthRelationItem{{ID: "r-del", Scope: event.ScopeUserPrivate, CanonicalKey: "rel.del", Statement: "即将被删除的私密关系", Version: 1}}
	delFP1 := FingerprintFromState(delScope, relItem)
	gotDel1, _, _, _ := cache.Resolve(delKey, delFP1, now, func() (string, []ItemRef, []GrowthRelationItem) {
		return "即将被删除的私密关系", nil, relItem
	})
	if gotDel1 != "即将被删除的私密关系" {
		t.Fatalf("写入删除测试缓存失败：%q", gotDel1)
	}
	delFP2 := FingerprintFromState(delScope, nil)
	gotDel2, _, _, delHit2 := cache.Resolve(delKey, delFP2, now.Add(time.Minute), func() (string, []ItemRef, []GrowthRelationItem) {
		return "", nil, nil
	})
	if delHit2 || gotDel2 != "" {
		t.Fatalf("关系删除后绝不得从缓存重放：hit=%v text=%q", delHit2, gotDel2)
	}

	// 4. 跨线程私聊撤权：同账号在另一个私聊线程的冻结缓存也必须一并清除
	th1 := SessionRelationKey{Channel: event.ChannelQQ, ThreadID: "qq:private:t1", ActorID: "u-multi", Private: true}
	th2 := SessionRelationKey{Channel: event.ChannelQQ, ThreadID: "qq:private:t2", ActorID: "u-multi", Private: true}
	multiFP := FingerprintFromState(GrowthScopeState{VerifiedScope: event.ScopeUserPrivate, PersonID: "person:multi", BindingVersion: 1, PrivateVerified: true}, relItem)
	_, _, _, _ = cache.Resolve(th1, multiFP, now, func() (string, []ItemRef, []GrowthRelationItem) {
		return "线程1私密", nil, relItem
	})
	_, _, _, _ = cache.Resolve(th2, multiFP, now, func() (string, []ItemRef, []GrowthRelationItem) {
		return "线程2私密", nil, relItem
	})
	revMultiFP := FingerprintFromState(GrowthScopeState{VerifiedScope: event.ScopeRoom, PersonID: "person:multi", BindingVersion: 2, PrivateVerified: false}, nil)
	_, _, _, _ = cache.Resolve(th1, revMultiFP, now.Add(time.Minute), func() (string, []ItemRef, []GrowthRelationItem) {
		return "", nil, nil
	})
	// 即使后续用旧指纹探测线程2，也必须已失效不再命中缓存
	_, _, _, th2StillCached := cache.Resolve(th2, multiFP, now.Add(2*time.Minute), func() (string, []ItemRef, []GrowthRelationItem) {
		return "rebuilt", nil, relItem
	})
	if th2StillCached {
		t.Fatal("同账号撤权后，其他私聊线程的冻结缓存必须同步驱逐")
	}
}

func TestFourZoneCannotBypassCompilerBudgetOrFiltering(t *testing.T) {
	now := time.Date(2026, 12, 27, 16, 0, 0, 0, time.UTC)
	sc := scene.New(scene.Thread{ID: "dm:budget", Kind: scene.KindDM, Channel: event.ChannelDM, PeerID: "u1", Private: true, CreatedAt: now})
	sc = scene.Apply(sc, event.Event{
		ID: "priv-old", Seq: 1, Channel: event.ChannelDM, ThreadID: sc.ThreadID,
		ActorID: "u1", ActorName: "甲", Kind: event.KindMessage, Text: "已撤权前的私聊旧话", Scope: event.ScopeUserPrivate, OccurredAt: now.Add(-time.Minute),
	}, "fish")

	memLines := []string{
		"记忆1高分保留：" + strings.Repeat("高分", 12),
		"记忆2超预算应裁：" + strings.Repeat("超限", 12),
		"记忆3超预算应裁：" + strings.Repeat("超限", 12),
		"记忆4超预算应裁：" + strings.Repeat("超限", 12),
	}
	providers := []Provider{
		ProviderFunc{Name: SectionSafety, Provider: func(context.Context, Request) (SectionData, error) {
			return SectionData{Text: "安全底线", Mandatory: true}, nil
		}},
		ProviderFunc{Name: SectionPersona, Provider: func(context.Context, Request) (SectionData, error) {
			return SectionData{Text: "肥鱼", Mandatory: true}, nil
		}},
		ProviderFunc{Name: SectionSessionRelation, Provider: func(context.Context, Request) (SectionData, error) {
			return SectionData{
				Text: "",
				Payload: SessionRelationPayload{
					Active: true,
					Scope:  GrowthScopeState{VerifiedScope: event.ScopeRoom, PersonID: "person:u1", BindingVersion: 2, PrivateVerified: false},
				},
			}, nil
		}},
		ProviderFunc{Name: SectionScene, Provider: func(context.Context, Request) (SectionData, error) {
			return SectionData{Text: "会话", Mandatory: true}, nil
		}},
		ProviderFunc{Name: SectionTrigger, Provider: func(context.Context, Request) (SectionData, error) {
			return SectionData{Text: "当前提问", Mandatory: true}, nil
		}},
		ProviderFunc{Name: SectionMemory, Provider: func(context.Context, Request) (SectionData, error) {
			return SectionData{
				Text:    strings.Join(memLines, "\n"),
				Lines:   memLines,
				Payload: memory.Brief{Items: make([]memory.BriefItem, len(memLines))},
				Items:   []ItemRef{{ID: "m1"}, {ID: "m2"}, {ID: "m3"}, {ID: "m4"}},
			}, nil
		}},
		ProviderFunc{Name: SectionKnowledge, Provider: func(context.Context, Request) (SectionData, error) {
			return SectionData{Text: "应被编译器丢弃的知识段" + strings.Repeat("冗长内容", 30)}, nil
		}},
	}

	// 严格受限预算：仅保留必需段 + 第 1 条记忆，丢弃第 2-4 条记忆与整个 SectionKnowledge
	compiler, err := NewCompiler(providers, nil, 30, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	snap, err := compiler.Compile(context.Background(), Request{
		ThreadID: sc.ThreadID,
		Scene:    sc,
		Audience: event.Audience{Channel: event.ChannelDM, ThreadID: sc.ThreadID, ActorID: "u1", Private: true},
		SelfID:   "fish",
		Now:      now,
	})
	if err != nil {
		t.Fatal(err)
	}
	plan := snap.PromptPlan
	if plan == nil || !plan.UseFourZone() {
		t.Fatalf("4-Zone 应处于激活态：%+v", plan)
	}
	if !strings.Contains(plan.Zone4Dynamic, "记忆1高分保留") {
		t.Fatalf("高分第 1 条记忆应被保留：%s", plan.Zone4Dynamic)
	}
	for _, forbidden := range []string{"应被编译器丢弃的知识段", "记忆2超预算应裁", "记忆3超预算应裁", "记忆4超预算应裁", "已撤权前的私聊旧话"} {
		if strings.Contains(plan.Zone4Dynamic, forbidden) || strings.Contains(snap.Rendered, forbidden) || strings.Contains(plan.BuildFlatUserPrompt(""), forbidden) {
			t.Fatalf("FourZonePrompt 绕过了编译器预算/过滤或重放了撤权私聊历史，命中 %q", forbidden)
		}
	}
	if snap.Rendered != plan.RenderCanonical() {
		t.Fatalf("4-Zone 激活时 Snapshot.Rendered 必须与规范四区输出一致")
	}
}
