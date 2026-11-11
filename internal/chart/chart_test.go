package chart

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Niroloc/vortex-bot/internal/report"
)

type rowsQuerier [][]any

func (q rowsQuerier) Rows(context.Context, string, ...any) ([][]any, error) { return q, nil }

func day(d int) time.Time { return time.Date(2026, 11, d, 0, 0, 0, 0, time.UTC) }

func TestRender(t *testing.T) {
	p, _ := report.FindPeriod("m0", day(10))
	for name, rows := range map[string]rowsQuerier{
		"rising":       {{day(1), -1000.0}, {day(2), 500.0}, {day(3), 2500.5}},
		"single point": {{day(1), 1500.0}},
		"flat":         {{day(1), 0.0}, {day(2), 0.0}, {day(3), 0.0}},
	} {
		done := make(chan struct{})
		go func() {
			defer close(done)
			png, last, err := Render(context.Background(), rows, All[0], p)
			want := rows[len(rows)-1][1].(float64)
			if err != nil || len(png) < 1000 || last != want {
				t.Errorf("%s: len=%d last=%v err=%v", name, len(png), last, err)
			}
		}()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: render hangs", name)
		}
	}
	if _, _, err := Render(context.Background(), rowsQuerier{}, All[0], p); !errors.Is(err, ErrNoData) {
		t.Errorf("empty: %v", err)
	}
}
