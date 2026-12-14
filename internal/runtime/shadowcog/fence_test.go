package shadowcog

import (
	"context"
	"errors"
	"testing"
	"time"

	"RaiseMyFish/internal/config"
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/runtime/jobs"
)

type proofFixture struct {
	Store
	jobsQueue
	mark    c.WatermarkState
	xmin    uint64
	samples int
	fail    string
}
type jobsQueue struct{ jobs.Store }

func (jobsQueue) Claim(context.Context, string, int, time.Time) ([]jobs.Job, error) { return nil, nil }
func (s *proofFixture) Queue() jobs.Store                                           { return s.jobsQueue }
func (s *proofFixture) Watermark(context.Context) (c.WatermarkState, error)         { return s.mark, nil }
func (*proofFixture) SequenceOK(context.Context) (bool, error)                      { return true, nil }
func (s *proofFixture) Fence(context.Context) (uint64, error) {
	s.samples++
	if s.fail == "commit" {
		return 0, errors.New("commit")
	}
	return 1<<32 + 2, nil
}
func (s *proofFixture) XMin(context.Context) (uint64, error) {
	if s.fail == "snapshot" {
		return 0, errors.New("snapshot")
	}
	return s.xmin, nil
}
func (s *proofFixture) Page(_ context.Context, after, through int64, _ int) ([]Row, error) {
	if s.fail == "page" && after == 0 {
		return nil, errors.New("page")
	}
	if after == 0 && through == 1 {
		return []Row{{Seq: 1, Projected: true}}, nil
	}
	return nil, nil
}
func (s *proofFixture) AdvanceSafeSeq(_ context.Context, n int64) error {
	s.mark.SafeSeq = n
	return nil
}

func TestFenceFailuresAndEpoch(t *testing.T) {
	s := &proofFixture{}
	w := New(s, config.Default().ShadowMemory, nil, nil)
	if err := w.Step(t.Context()); err != nil || s.samples != 0 {
		t.Fatal("空闲取号", err)
	}
	s.mark.FastSeq = 1
	s.xmin = 1<<32 - 1
	for _, failure := range []string{"commit", "snapshot", ""} {
		s.fail = failure
		if err := w.Step(t.Context()); (err != nil) != (failure != "") || s.mark.SafeSeq != 0 {
			t.Fatal("误推水位", failure)
		}
	}
	s.xmin = 1<<32 + 2
	s.fail = "page"
	if w.Step(t.Context()) == nil || s.mark.SafeSeq != 0 {
		t.Fatal("分页失败仍推进")
	}
	s.fail = ""
	if err := w.Step(t.Context()); err != nil || s.mark.SafeSeq != 1 || s.samples != 2 {
		t.Fatal("栅栏重用异常", err)
	}
}
