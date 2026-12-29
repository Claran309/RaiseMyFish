package postgres_test

import (
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/core/self"
)

func TestPG17SelfStateCompatibility(t *testing.T) {
	pg, _ := openSingleConnIsolatedPGForRLS(t)
	want := self.DefaultState(time.Unix(123, 0).UTC())
	want.Version, want.Arousal, want.Boredom, want.Energy = 1, 0.91, 0.07, 1.2
	for _, store := range []self.StateStore{inmem.New().Self, pg.Self} {
		if err := store.SaveState(t.Context(), want, 0); err != nil {
			t.Fatal(err)
		}
		got, err := store.LoadState(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		got.UpdatedAt = got.UpdatedAt.UTC()
		if got != self.NormalizeState(want) {
			t.Errorf("%T: %+v", store, got)
		}
	}
}
