// Package chart — PNG-графики по дням. График описывается SQL, возвращающим (date, float8).
package chart

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/golang/freetype/truetype"
	gochart "github.com/wcharczuk/go-chart/v2"
	"github.com/wcharczuk/go-chart/v2/drawing"
	"golang.org/x/image/font/gofont/goregular"

	"github.com/Niroloc/vortex-bot/internal/order"
	"github.com/Niroloc/vortex-bot/internal/report"
)

type Chart struct {
	Code, Title string
	// SQL: $1 — начало периода, $2 — конец (не включая); строки (день, значение) по возрастанию дня.
	SQL  string
	Note string // пояснение в подписи к картинке
}

// All — графики в порядке показа в боте.
var All = []Chart{
	{
		Code: "balance", Title: "Позиция ОДДС",
		SQL: `SELECT day, balance::float8 FROM v_balance_daily
			WHERE day >= $1 AND day < $2 AND day <= current_date ORDER BY day`,
		Note: "Доход минус расход нарастающим итогом с начала учёта, вложения включены.",
	},
	{
		Code: "profit", Title: "Накопленная прибыль",
		SQL: `WITH bounds AS (
				SELECT greatest($1::date, COALESCE((SELECT min(day) FROM v_profit_daily), current_date)) AS lo,
				       least($2::date - 1, current_date) AS hi
			)
			SELECT g.day::date, (sum(COALESCE(p.profit, 0)) OVER (ORDER BY g.day))::float8
			FROM bounds b
			CROSS JOIN generate_series(b.lo, b.hi, interval '1 day') AS g(day)
			LEFT JOIN v_profit_daily p ON p.day = g.day::date
			ORDER BY 1`,
		Note: "С начала периода. Заказ учитывается в день полной оплаты, подарок — в день заказа. " +
			"Вложения и амортизация не учтены.",
	},
}

// num — сумма без знака ₽: в шрифте Go его нет.
func num(v float64) string {
	return strings.TrimSuffix(order.Rub(v), " ₽")
}

// valueTicks — круглые деления с шагом 1, 2 или 5 × 10ⁿ, около шести штук.
// Ровную линию раздвигаем: на шкале нулевой ширины go-chart зацикливается.
func valueTicks(lo, hi float64) []gochart.Tick {
	if hi-lo < 1 {
		pad := math.Max(math.Abs(hi)*0.1, 100)
		lo, hi = lo-pad, hi+pad
	}
	raw := (hi - lo) / 6
	mag := math.Pow(10, math.Floor(math.Log10(raw)))
	step := 10 * mag
	for _, m := range []float64{1, 2, 5} {
		if m*mag >= raw {
			step = m * mag
			break
		}
	}
	var ticks []gochart.Tick
	for v := math.Floor(lo/step) * step; v < math.Ceil(hi/step)*step+step/2; v += step {
		ticks = append(ticks, gochart.Tick{Value: v, Label: num(v)})
	}
	return ticks
}

// dayTicks — не больше ~10 подписей дат, каждая не чаще раза в день.
func dayTicks(from, to time.Time) []gochart.Tick {
	days := int(to.Sub(from).Hours()/24 + 0.5)
	step := 1
	for _, s := range []int{1, 2, 3, 7, 14, 30, 61, 91} {
		if step = s; days/s <= 10 {
			break
		}
	}
	var ticks []gochart.Tick
	for d := from; !d.After(to); d = d.AddDate(0, 0, step) {
		ticks = append(ticks, gochart.Tick{Value: gochart.TimeToFloat64(d), Label: d.Format("02.01")})
	}
	return ticks
}

func Find(code string) (Chart, bool) {
	for _, c := range All {
		if c.Code == code {
			return c, true
		}
	}
	return Chart{}, false
}

var ErrNoData = errors.New("нет данных за период")

var font = func() *truetype.Font {
	f, err := truetype.Parse(goregular.TTF) // в шрифте go-chart по умолчанию нет кириллицы
	if err != nil {
		panic(err)
	}
	return f
}()

// Render рисует график и возвращает PNG и последнее значение.
func Render(ctx context.Context, q report.Querier, c Chart, p report.Period) (png []byte, last float64, err error) {
	rows, err := q.Rows(ctx, c.SQL, p.From, p.To)
	if err != nil {
		return nil, 0, fmt.Errorf("%s: %w", c.Title, err)
	}
	if len(rows) == 0 {
		return nil, 0, ErrNoData
	}
	xs := make([]time.Time, 0, len(rows))
	ys := make([]float64, 0, len(rows))
	for _, r := range rows {
		xs = append(xs, r[0].(time.Time))
		ys = append(ys, r[1].(float64))
	}
	if len(xs) == 1 { // одной точки go-chart не рисует
		xs, ys = append(xs, xs[0].AddDate(0, 0, 1)), append(ys, ys[0])
	}
	last = ys[len(ys)-1]

	lo, hi := ys[0], ys[0]
	for _, y := range ys {
		lo, hi = math.Min(lo, y), math.Max(hi, y)
	}
	yTicks := valueTicks(lo, hi)
	line, grey := drawing.ColorFromHex("2563eb"), drawing.ColorFromHex("9ca3af")
	series := []gochart.Series{}
	if lo < 0 && hi > 0 {
		series = append(series, gochart.TimeSeries{
			XValues: []time.Time{xs[0], xs[len(xs)-1]}, YValues: []float64{0, 0},
			Style: gochart.Style{StrokeColor: grey, StrokeWidth: 1, StrokeDashArray: []float64{4, 4}},
		})
	}
	series = append(series,
		gochart.TimeSeries{XValues: xs, YValues: ys, Style: gochart.Style{StrokeColor: line, StrokeWidth: 2.5}},
		gochart.AnnotationSeries{Annotations: []gochart.Value2{{
			XValue: gochart.TimeToFloat64(xs[len(xs)-1]), YValue: last, Label: num(last),
		}}},
	)
	ch := gochart.Chart{
		Title:      fmt.Sprintf("%s, руб. — %s", c.Title, p.Title),
		TitleStyle: gochart.Style{FontSize: 14},
		Font:       font,
		Width:      1200,
		Height:     600,
		Background: gochart.Style{Padding: gochart.Box{Top: 50, Left: 20, Right: 30, Bottom: 20}},
		XAxis:      gochart.XAxis{Ticks: dayTicks(xs[0], xs[len(xs)-1])},
		YAxis: gochart.YAxis{
			Ticks:          yTicks,
			Range:          &gochart.ContinuousRange{Min: yTicks[0].Value, Max: yTicks[len(yTicks)-1].Value},
			GridMajorStyle: gochart.Style{StrokeColor: drawing.ColorFromHex("e5e7eb"), StrokeWidth: 1},
		},
		Series: series,
	}
	var buf bytes.Buffer
	if err := ch.Render(gochart.PNG, &buf); err != nil {
		return nil, 0, fmt.Errorf("%s: %w", c.Title, err)
	}
	return buf.Bytes(), last, nil
}
