package ui

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// A minimal cron (5 fields, plus @every and the @daily-style descriptors,
// and an optional CRON_TZ=/TZ= prefix): enough to tell when a schedule
// should last have run.

type cronSpec struct {
	every                      time.Duration
	min, hour, dom, month, dow [64]bool
	domStar, dowStar           bool
	loc                        *time.Location
}

var cronNames = map[string]int{
	"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6,
	"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6, "jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12,
}

var cronDescriptors = map[string]string{
	"@yearly": "0 0 1 1 *", "@annually": "0 0 1 1 *", "@monthly": "0 0 1 * *",
	"@weekly": "0 0 * * 0", "@daily": "0 0 * * *", "@midnight": "0 0 * * *", "@hourly": "0 * * * *",
}

func parseCron(s string) (*cronSpec, error) {
	c := &cronSpec{loc: time.UTC}
	s = strings.TrimSpace(s)
	for _, p := range []string{"CRON_TZ=", "TZ="} {
		if rest, ok := strings.CutPrefix(s, p); ok {
			tz, expr, _ := strings.Cut(rest, " ")
			loc, err := time.LoadLocation(tz)
			if err != nil {
				return nil, err
			}
			c.loc, s = loc, strings.TrimSpace(expr)
		}
	}
	if d, ok := strings.CutPrefix(s, "@every "); ok {
		dur, err := time.ParseDuration(strings.TrimSpace(d))
		if err != nil || dur <= 0 {
			return nil, fmt.Errorf("bad @every %q", d)
		}
		c.every = dur
		return c, nil
	}
	if e, ok := cronDescriptors[s]; ok {
		s = e
	}
	f := strings.Fields(s)
	if len(f) == 6 { // with seconds
		f = f[1:]
	}
	if len(f) != 5 {
		return nil, fmt.Errorf("cron %q: want 5 fields", s)
	}
	fields := []struct {
		set    *[64]bool
		lo, hi int
	}{{&c.min, 0, 59}, {&c.hour, 0, 23}, {&c.dom, 1, 31}, {&c.month, 1, 12}, {&c.dow, 0, 7}}
	for i, fl := range fields {
		if err := cronField(f[i], fl.set, fl.lo, fl.hi); err != nil {
			return nil, fmt.Errorf("cron %q: %w", s, err)
		}
	}
	if c.dow[7] {
		c.dow[0] = true
	}
	c.domStar = f[2] == "*" || f[2] == "?"
	c.dowStar = f[4] == "*" || f[4] == "?"
	return c, nil
}

func cronValue(s string) (int, error) {
	if v, ok := cronNames[strings.ToLower(s)]; ok {
		return v, nil
	}
	return strconv.Atoi(s)
}

func cronField(s string, set *[64]bool, lo, hi int) error {
	for _, part := range strings.Split(s, ",") {
		rng, stepS, hasStep := strings.Cut(part, "/")
		step := 1
		if hasStep {
			n, err := strconv.Atoi(stepS)
			if err != nil || n <= 0 {
				return fmt.Errorf("bad step %q", part)
			}
			step = n
		}
		a, b := lo, hi
		switch {
		case rng == "*" || rng == "?":
		case strings.Contains(rng, "-"):
			x, y, _ := strings.Cut(rng, "-")
			var err1, err2 error
			a, err1 = cronValue(x)
			b, err2 = cronValue(y)
			if err1 != nil || err2 != nil {
				return fmt.Errorf("bad range %q", part)
			}
		default:
			v, err := cronValue(rng)
			if err != nil {
				return fmt.Errorf("bad value %q", part)
			}
			a, b = v, v
			if hasStep {
				b = hi
			}
		}
		if a < lo || b > hi || a > b {
			return fmt.Errorf("%q out of range %d-%d", part, lo, hi)
		}
		for v := a; v <= b; v += step {
			set[v] = true
		}
	}
	return nil
}

func (c *cronSpec) matches(t time.Time) bool {
	if !c.min[t.Minute()] || !c.hour[t.Hour()] || !c.month[int(t.Month())] {
		return false
	}
	dom, dow := c.dom[t.Day()], c.dow[int(t.Weekday())]
	switch {
	case c.domStar && c.dowStar:
		return true
	case c.domStar:
		return dow
	case c.dowStar:
		return dom
	}
	return dom || dow // both restricted: either matches (standard cron)
}

// prev returns the last scheduled time at or before now (zero if none in
// the last 62 days). For @every it is relative to since (the last run).
func (c *cronSpec) prev(now, since time.Time) time.Time {
	if c.every > 0 {
		if since.IsZero() {
			return time.Time{}
		}
		n := now.Sub(since) / c.every
		return since.Add(n * c.every)
	}
	t := now.In(c.loc).Truncate(time.Minute)
	for i := 0; i < 62*24*60; i++ {
		if c.matches(t) {
			return t
		}
		t = t.Add(-time.Minute)
	}
	return time.Time{}
}
