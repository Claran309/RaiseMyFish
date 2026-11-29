package account_test

import (
	"errors"
	"testing"
	"time"

	coreaccount "RaiseMyFish/internal/core/account"
)

func TestAccountStateMachineLoginExpireRiskAndReauth(t *testing.T) {
	now := time.Date(2026, 11, 26, 11, 0, 0, 0, time.UTC)
	machine := coreaccount.NewMachine("bili-1", "bilibili", "credential_ref", now)
	if got := machine.Snapshot().State; got != coreaccount.StateLoggedOut {
		t.Fatalf("初始状态错误：%s", got)
	}
	steps := []struct {
		kind coreaccount.EventKind
		want coreaccount.State
	}{
		{coreaccount.EventLoginStarted, coreaccount.StateLoggingIn},
		{coreaccount.EventLoginSucceeded, coreaccount.StateActive},
		{coreaccount.EventSessionExpired, coreaccount.StateExpired},
		{coreaccount.EventReauthStarted, coreaccount.StateReauth},
		{coreaccount.EventReauthSucceeded, coreaccount.StateActive},
		{coreaccount.EventRiskControl, coreaccount.StateRiskControl},
		{coreaccount.EventReauthStarted, coreaccount.StateReauth},
		{coreaccount.EventReauthFailed, coreaccount.StateLoggedOut},
	}
	for i, step := range steps {
		snapshot, err := machine.Transition(step.kind, "fake", now.Add(time.Duration(i+1)*time.Second))
		if err != nil {
			t.Fatalf("第 %d 步失败：%v", i, err)
		}
		if snapshot.State != step.want {
			t.Fatalf("第 %d 步状态 %s，期望 %s", i, snapshot.State, step.want)
		}
	}
	snapshot := machine.Snapshot()
	if len(snapshot.History) != len(steps) {
		t.Fatalf("健康事件数量错误：%d", len(snapshot.History))
	}
	if _, err := machine.Transition(coreaccount.EventLoginSucceeded, "非法", now); !errors.Is(err, coreaccount.ErrInvalidTransition) {
		t.Fatalf("非法迁移应拒绝：%v", err)
	}
}

func TestHealthEventsAreBounded(t *testing.T) {
	now := time.Date(2026, 11, 26, 11, 10, 0, 0, time.UTC)
	machine := coreaccount.NewMachine("bili-1", "bilibili", "", now)
	if _, err := machine.Transition(coreaccount.EventLoginStarted, "", now); err != nil {
		t.Fatal(err)
	}
	if _, err := machine.Transition(coreaccount.EventLoginSucceeded, "", now); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 150; i++ {
		if _, err := machine.Transition(coreaccount.EventHealthChecked, "", now.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	if got := len(machine.Snapshot().History); got != 100 {
		t.Fatalf("健康事件应有界为 100，实际 %d", got)
	}
}
