package input

import (
	"testing"
	"time"
)

func TestMoney(t *testing.T) {
	for in, want := range map[string]string{"5600": "5600", "5 600": "5600", "1234,5": "1234.5", "0.99": "0.99", "11 875,00": "11875.00"} {
		if dec, _, err := Money(in); err != nil || dec != want {
			t.Errorf("Money(%q) = %q, %v", in, dec, err)
		}
	}
	for _, bad := range []string{"", "-5", "12р", "1.234", "1,2,3"} {
		if _, _, err := Money(bad); err == nil {
			t.Errorf("Money(%q) must fail", bad)
		}
	}
}

func TestDate(t *testing.T) {
	now := time.Date(2026, 11, 10, 15, 0, 0, 0, time.UTC)
	for in, want := range map[string]string{"27.10": "2026-10-27", "1.11": "2026-11-01", "31.12.2025": "2025-12-31", "05.01.26": "2026-01-05"} {
		if d, err := Date(in, now); err != nil || d.Format("2006-01-02") != want {
			t.Errorf("Date(%q) = %v, %v", in, d, err)
		}
	}
	for _, bad := range []string{"32.10", "завтра", "2026-10-27"} {
		if _, err := Date(bad, now); err == nil {
			t.Errorf("Date(%q) must fail", bad)
		}
	}
}
