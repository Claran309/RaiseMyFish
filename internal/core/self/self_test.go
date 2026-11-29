package self

import (
	"testing"
	"time"
)

func TestCurrentAliasAndBoundaries(t *testing.T) {
	now := time.Date(2026, 11, 25, 20, 0, 0, 0, time.UTC)
	bindings := []AliasBinding{
		{ID: "a1", ThreadID: "r1", OwnerID: "u1", Alias: "旧名", Status: AliasActive, EffectiveAt: now.Add(-time.Hour)},
		{ID: "a2", ThreadID: "r1", OwnerID: "u1", Alias: "A", Status: AliasActive, EffectiveAt: now},
		{ID: "a3", ThreadID: "r1", OwnerID: "u1", Alias: "围观名", Status: AliasRevoked, EffectiveAt: now},
	}
	got, ok := Current(bindings, "r1", "u1", now)
	if !ok || got.Alias != "A" {
		t.Fatalf("最新有效称呼应为 A，得到 %+v", got)
	}
	bs := []Boundary{
		{ID: "b1", ThreadID: "r1", OwnerID: "u1", Text: "别问年龄", Status: BoundaryActive},
		{ID: "b2", ThreadID: "r1", OwnerID: "u1", Text: "已撤回", Status: BoundaryRevoked},
	}
	active := ActiveBoundaries(bs, "r1")
	if len(active) != 1 || active[0].ID != "b1" {
		t.Fatalf("边界过滤错误：%+v", active)
	}
}

func TestStateDecayIsBounded(t *testing.T) {
	now := time.Now().UTC()
	s := State{Energy: 2, Mood: -1, UpdatedAt: now.Add(-time.Hour)}
	got := s.Decay(now, DefaultState(now))
	if got.Energy < 0 || got.Energy > 1 || got.Mood < 0 || got.Mood > 1 {
		t.Fatalf("状态未落在有界区间：%+v", got)
	}
}

func TestPrivateAliasBeatsNewerGlobalAlias(t *testing.T) {
	now := time.Date(2026, 11, 27, 11, 0, 0, 0, time.UTC)
	bindings := []AliasBinding{
		{ID: "private-b", ThreadID: "dm:u1", OwnerID: "u1", Alias: "私密B", Status: AliasActive, EffectiveAt: now},
		{ID: "global-c", ThreadID: "", OwnerID: "u1", Alias: "公开C", Status: AliasActive, EffectiveAt: now.Add(time.Hour)},
	}
	got, ok := Current(bindings, "dm:u1", "u1", now.Add(2*time.Hour))
	if !ok || got.Alias != "私密B" {
		t.Fatalf("线程精确称呼必须优先于较新的全局称呼，得到 %+v", got)
	}
	global, ok := Current(bindings, "live:other", "u1", now.Add(2*time.Hour))
	if !ok || global.Alias != "公开C" {
		t.Fatalf("其他线程应使用全局称呼，得到 %+v", global)
	}
}
