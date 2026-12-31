package pluginhost

import (
	p "RaiseMyFish/internal/core/plugin"
	"context"
	"errors"
	"strconv"
	"strings"
	"time"
)

type job struct {
	args           string
	every          time.Duration
	fields         [5]map[int]bool
	bothRestricted bool
}

func parseJob(s p.ScheduleSpec) (job, error) {
	j := job{args: s.Args}
	bad := errors.New("定时表达式无效")
	if strings.HasPrefix(s.Cron, "@every ") {
		d, err := time.ParseDuration(strings.TrimPrefix(s.Cron, "@every "))
		if err != nil || d < time.Second {
			return j, bad
		}
		j.every = d
		return j, nil
	}
	fields := strings.Fields(s.Cron)
	if len(fields) != 5 {
		return j, bad
	}
	j.bothRestricted = fields[2] != "*" && fields[4] != "*"
	for i, field := range fields {
		min, max := [5]int{0, 0, 1, 1, 0}[i], [5]int{59, 23, 31, 12, 6}[i]
		j.fields[i] = map[int]bool{}
		for _, part := range strings.Split(field, ",") {
			span, stepText, ok := strings.Cut(part, "/")
			step := 1
			var err error
			if ok {
				step, err = strconv.Atoi(stepText)
				if err != nil || step < 1 || step > max+1 {
					return j, bad
				}
			}
			lo, hi := min, max
			if span != "*" {
				a, b, rng := strings.Cut(span, "-")
				lo, err = strconv.Atoi(a)
				if err != nil {
					return j, bad
				}
				hi = lo
				if rng {
					hi, err = strconv.Atoi(b)
					if err != nil {
						return j, bad
					}
				} else if ok {
					hi = max
				}
			}
			if lo < min || hi > max || lo > hi {
				return j, bad
			}
			for n := lo; n <= hi; n += step {
				j.fields[i][n] = true
			}
		}
	}
	return j, nil
}
func (j job) matches(t time.Time) bool {
	f := j.fields
	day, week := f[2][t.Day()], f[4][int(t.Weekday())]
	return f[0][t.Minute()] && f[1][t.Hour()] && f[3][int(t.Month())] && (day && week || j.bothRestricted && (day || week))
}
func (j job) start(ctx context.Context, id string, fn func(context.Context, string, string)) {
	for ctx.Err() == nil {
		d := j.every
		if d == 0 {
			d = time.Until(time.Now().Truncate(time.Minute).Add(time.Minute))
		}
		timer := time.NewTimer(d)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case t := <-timer.C:
			if ctx.Err() == nil && (j.every > 0 || j.matches(t)) {
				call, cancel := context.WithTimeout(ctx, time.Minute)
				fn(call, id, j.args)
				cancel()
			}
		}
	}
}
