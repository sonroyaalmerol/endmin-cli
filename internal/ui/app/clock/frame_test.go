package clock_test

import (
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/clock"
)

func TestWaitsReadFinerAsTheyShorten(t *testing.T) {
	for d, want := range map[time.Duration]string{
		42 * time.Second:               "42s",
		12*time.Minute + 5*time.Second: "12m 05s",
		2*time.Hour + 13*time.Minute:   "2h 13m",
		3*24*time.Hour + 4*time.Hour:   "3 days 4h",
		24*time.Hour + 30*time.Minute:  "1 day",
		-5 * time.Second:               "0s",
	} {
		c := clock.Frame{Now: time.Now()}
		if got := c.Until(c.Now.Add(d)); got != want {
			t.Errorf("Until(%s) = %q, want %q", d, got, want)
		}
	}
}

func TestCountdownChangesPrecisionAtTheHour(t *testing.T) {
	now := time.Now()
	c := clock.Frame{Now: now}
	must.Equal(t, c.Until(now.Add(time.Hour)), "1h 00m")
	if got := c.Next.Sub(now); got != time.Second {
		t.Fatalf("next update in %s, want one second for 59m 59s", got)
	}
}
