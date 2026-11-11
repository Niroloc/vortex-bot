// Package report — xlsx-отчёты. Отчёт описывается декларативно: листы из SQL и колонки с форматами.
package report

import (
	"bytes"
	"context"
	"fmt"
	"time"

	"github.com/xuri/excelize/v2"
)

type Format int

const (
	Text Format = iota
	Int
	Money
	Date
	Month
)

var numFmt = map[Format]string{
	Int:   "#,##0",
	Money: "#,##0.00",
	Date:  "dd.mm.yyyy",
	Month: "[$-419]mmmm yyyy",
}

type Column struct {
	Title  string
	Format Format
	Width  float64           // 0 — по умолчанию
	Labels map[string]string // код из БД → подпись
	Sum    bool              // итог по колонке в последней строке
}

type Sheet struct {
	Name string
	// SQL листа. У отчёта с периодом $1 — начало периода, $2 — конец (не включая).
	SQL     string
	AllTime bool // лист без параметров периода даже в отчёте с периодом
	Columns []Column
	Note    string // пояснение под таблицей
}

type Report struct {
	Code, Title string
	Periodic    bool
	Sheets      []Sheet
}

type Querier interface {
	Rows(ctx context.Context, sql string, args ...any) ([][]any, error)
}

func Find(code string) (Report, bool) {
	for _, r := range All {
		if r.Code == code {
			return r, true
		}
	}
	return Report{}, false
}

// Build формирует xlsx-файл отчёта.
func Build(ctx context.Context, q Querier, r Report, p Period) (*bytes.Buffer, error) {
	f := excelize.NewFile()
	defer f.Close()
	w := writer{f: f}
	for i, sh := range r.Sheets {
		var args []any
		if r.Periodic && !sh.AllTime {
			args = []any{p.From, p.To}
		}
		rows, err := q.Rows(ctx, sh.SQL, args...)
		if err != nil {
			return nil, fmt.Errorf("%s / %s: %w", r.Title, sh.Name, err)
		}
		if i == 0 {
			err = f.SetSheetName("Sheet1", sh.Name)
		} else {
			_, err = f.NewSheet(sh.Name)
		}
		if err != nil {
			return nil, err
		}
		if err := w.sheet(sh, rows); err != nil {
			return nil, fmt.Errorf("%s / %s: %w", r.Title, sh.Name, err)
		}
	}
	return f.WriteToBuffer()
}

type writer struct {
	f      *excelize.File
	styles map[string]int
}

func (w *writer) style(format Format, bold bool) (int, error) {
	key := fmt.Sprint(format, bold)
	if id, ok := w.styles[key]; ok {
		return id, nil
	}
	st := &excelize.Style{}
	if nf, ok := numFmt[format]; ok {
		st.CustomNumFmt = &nf
	}
	if bold {
		st.Font = &excelize.Font{Bold: true}
		st.Fill = excelize.Fill{Type: "pattern", Pattern: 1, Color: []string{"EFEFEF"}}
	}
	id, err := w.f.NewStyle(st)
	if w.styles == nil {
		w.styles = map[string]int{}
	}
	w.styles[key] = id
	return id, err
}

func cell(col, row int) string {
	name, _ := excelize.CoordinatesToCellName(col, row)
	return name
}

func (w *writer) sheet(sh Sheet, rows [][]any) error {
	f, name := w.f, sh.Name
	last := len(rows) + 1 // последняя строка данных
	for c, col := range sh.Columns {
		n := c + 1
		if err := f.SetCellValue(name, cell(n, 1), col.Title); err != nil {
			return err
		}
		colName, _ := excelize.ColumnNumberToName(n)
		width := col.Width
		if width == 0 {
			width = 14
		}
		if err := f.SetColWidth(name, colName, colName, width); err != nil {
			return err
		}
		header, err := w.style(Text, true)
		if err != nil {
			return err
		}
		if err := f.SetCellStyle(name, cell(n, 1), cell(n, 1), header); err != nil {
			return err
		}
		if len(rows) > 0 {
			body, err := w.style(col.Format, false)
			if err != nil {
				return err
			}
			if err := f.SetCellStyle(name, cell(n, 2), cell(n, last), body); err != nil {
				return err
			}
		}
	}
	for r, row := range rows {
		for c, v := range row {
			if c >= len(sh.Columns) {
				break
			}
			if s, ok := v.(string); ok && sh.Columns[c].Labels != nil {
				if label, ok := sh.Columns[c].Labels[s]; ok {
					v = label
				}
			}
			if err := f.SetCellValue(name, cell(c+1, r+2), v); err != nil {
				return err
			}
		}
	}
	next := last + 1
	if len(rows) > 0 && hasSum(sh.Columns) {
		if err := w.totals(sh, last); err != nil {
			return err
		}
		next++
	}
	if sh.Note != "" {
		if err := f.SetCellValue(name, cell(1, next+1), sh.Note); err != nil {
			return err
		}
	}
	if err := f.SetPanes(name, &excelize.Panes{Freeze: true, YSplit: 1, TopLeftCell: "A2", ActivePane: "bottomLeft"}); err != nil {
		return err
	}
	if len(rows) > 0 {
		return f.AutoFilter(name, cell(1, 1)+":"+cell(len(sh.Columns), last), nil)
	}
	return nil
}

func hasSum(cols []Column) bool {
	for _, c := range cols {
		if c.Sum {
			return true
		}
	}
	return false
}

func (w *writer) totals(sh Sheet, last int) error {
	f, name, row := w.f, sh.Name, last+1
	if !sh.Columns[0].Sum {
		if err := f.SetCellValue(name, cell(1, row), "Итого"); err != nil {
			return err
		}
	}
	for c, col := range sh.Columns {
		n := c + 1
		if col.Sum {
			if err := f.SetCellFormula(name, cell(n, row), fmt.Sprintf("SUM(%s:%s)", cell(n, 2), cell(n, last))); err != nil {
				return err
			}
		}
		st, err := w.style(col.Format, true)
		if err != nil {
			return err
		}
		if err := f.SetCellStyle(name, cell(n, row), cell(n, row), st); err != nil {
			return err
		}
	}
	return nil
}

// --- периоды ---

type Period struct {
	Code, Title string
	From, To    time.Time // [From, To)
}

var months = []string{"январь", "февраль", "март", "апрель", "май", "июнь",
	"июль", "август", "сентябрь", "октябрь", "ноябрь", "декабрь"}

func monthPeriod(code string, start time.Time) Period {
	return Period{Code: code, Title: fmt.Sprintf("%s %d", months[start.Month()-1], start.Year()),
		From: start, To: start.AddDate(0, 1, 0)}
}

// Periods — варианты периода относительно now.
func Periods(now time.Time) []Period {
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	year := time.Date(now.Year(), 1, 1, 0, 0, 0, 0, time.UTC)
	return []Period{
		monthPeriod("m0", month),
		monthPeriod("m1", month.AddDate(0, -1, 0)),
		{Code: "y", Title: fmt.Sprintf("%d год", now.Year()), From: year, To: year.AddDate(1, 0, 0)},
		{Code: "all", Title: "всё время",
			From: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC), To: time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)},
	}
}

func FindPeriod(code string, now time.Time) (Period, bool) {
	for _, p := range Periods(now) {
		if p.Code == code {
			return p, true
		}
	}
	return Period{}, false
}
