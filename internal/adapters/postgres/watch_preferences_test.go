package postgres

import (
	"context"
	"fmt"
	"maps"
	"os"
	"testing"
	"time"

	"RaiseMyFish/internal/core/perception"
)

func TestPostgresWatchPreferencesSurviveReopen(t *testing.T) {
	ctx := context.Background()
	admin := integrationStore(t)
	defer admin.Close()
	schema := fmt.Sprintf("watch_preferences_%d", time.Now().UnixNano())
	if err := admin.DB.WithContext(ctx).Exec("CREATE SCHEMA " + schema).Error; err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := admin.DB.WithContext(ctx).Exec("DROP SCHEMA " + schema + " CASCADE").Error; err != nil {
			t.Errorf("清理临时 schema：%v", err)
		}
	}()
	dsn := dsnWithSearchPath(t, os.Getenv("FISH_REFACTOR_DSN"), schema)
	openStore := func() *Store {
		t.Helper()
		store, err := Open(ctx, dsn, 5*time.Second, PoolOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return store
	}

	func() {
		first := openStore()
		defer first.Close()
		if err := Migrate(ctx, first.DB); err != nil {
			t.Fatal(err)
		}
		prefs := first.Perception
		if got, err := prefs.LoadWatchPreferences(ctx); err != nil || len(got) != 0 {
			t.Fatalf("空库应让各路沿用配置，读到 %v，%v", got, err)
		}
		if err := prefs.SaveWatchPreference(ctx, perception.ModalityAudio, false); err != nil {
			t.Fatal(err)
		}
		if err := prefs.SaveWatchPreference(ctx, perception.ModalityVideo, false); err != nil {
			t.Fatal(err)
		}
		if err := prefs.SaveWatchPreference(ctx, perception.ModalityVideo, true); err != nil {
			t.Fatal(err)
		}
		if err := prefs.SaveWatchPreference(ctx, perception.ModalityText, true); err == nil {
			t.Fatal("不支持的模态不应写入")
		}
	}()

	second := openStore()
	defer second.Close()
	if err := Migrate(ctx, second.DB); err != nil {
		t.Fatal(err)
	}
	got, err := second.Perception.LoadWatchPreferences(ctx)
	want := map[perception.Modality]bool{perception.ModalityVideo: true, perception.ModalityAudio: false}
	if err != nil || !maps.Equal(got, want) {
		t.Fatalf("重连后应恢复各路最后一次选择，读到 %v，%v", got, err)
	}
}
