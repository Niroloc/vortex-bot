package report

import (
	"context"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"
)

type fakeQuerier struct{ args [][]any }

func (f *fakeQuerier) Rows(_ context.Context, _ string, args ...any) ([][]any, error) {
	f.args = append(f.args, args)
	return [][]any{
		{time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), "in", 1000.5},
		{time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC), "out", -200.0},
	}, nil
}

func TestBuild(t *testing.T) {
	r := Report{Code: "t", Title: "Тест", Periodic: true, Sheets: []Sheet{
		{Name: "Данные", SQL: "-", Note: "пояснение", Columns: []Column{
			{Title: "Дата", Format: Date}, {Title: "Тип", Labels: directions}, {Title: "Сумма", Format: Money, Sum: true},
		}},
		{Name: "Всегда", SQL: "-", AllTime: true, Columns: []Column{{Title: "A"}}},
	}}
	q := &fakeQuerier{}
	p, _ := FindPeriod("m0", time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC))
	buf, err := Build(context.Background(), q, r, p)
	if err != nil {
		t.Fatal(err)
	}
	if len(q.args[0]) != 2 || !q.args[0][0].(time.Time).Equal(time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)) ||
		!q.args[0][1].(time.Time).Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)) || len(q.args[1]) != 0 {
		t.Errorf("period args: %v", q.args)
	}
	f, err := excelize.OpenReader(buf)
	if err != nil {
		t.Fatal(err)
	}
	if got := f.GetSheetList(); len(got) != 2 || got[0] != "Данные" {
		t.Errorf("sheets: %v", got)
	}
	for cell, want := range map[string]string{"A1": "Дата", "B2": "Приход", "B3": "Расход", "A4": "Итого", "A6": "пояснение"} {
		if v, _ := f.GetCellValue("Данные", cell); v != want {
			t.Errorf("%s = %q, want %q", cell, v, want)
		}
	}
	if formula, _ := f.GetCellFormula("Данные", "C4"); formula != "SUM(C2:C3)" {
		t.Errorf("total formula = %q", formula)
	}
}

func TestPeriods(t *testing.T) {
	now := time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)
	p, _ := FindPeriod("m1", now)
	if p.Title != "декабрь 2025" || p.From.Month() != 12 || p.To.Month() != 1 {
		t.Errorf("last month across year boundary: %+v", p)
	}
	if _, ok := FindPeriod("nope", now); ok {
		t.Error("unknown period must not be found")
	}
}
