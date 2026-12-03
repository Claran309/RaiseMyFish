package inmem

import (
	"context"
	"maps"
	"testing"

	"RaiseMyFish/internal/core/perception"
)

func TestWatchPreferencesAreIndependent(t *testing.T) {
	ctx := context.Background()
	store := New().Perception
	if got, err := store.LoadWatchPreferences(ctx); err != nil || len(got) != 0 {
		t.Fatalf("新实例读到偏好 %v，%v", got, err)
	}
	if err := store.SaveWatchPreference(ctx, perception.ModalityVideo, false); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveWatchPreference(ctx, perception.ModalityAudio, false); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveWatchPreference(ctx, perception.ModalityAudio, true); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveWatchPreference(ctx, perception.ModalityText, true); err == nil {
		t.Fatal("不支持的模态不应写入")
	}
	snapshot, err := store.LoadWatchPreferences(ctx)
	if err != nil {
		t.Fatal(err)
	}
	snapshot[perception.ModalityVideo] = true
	got, err := store.LoadWatchPreferences(ctx)
	want := map[perception.Modality]bool{perception.ModalityVideo: false, perception.ModalityAudio: true}
	if err != nil || !maps.Equal(got, want) {
		t.Fatalf("独立开关应保留最后一次选择，读到 %v，%v", got, err)
	}
}
