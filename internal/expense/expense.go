// Package expense — черновик расхода (движение денег вне заказов).
// Трата классифицируется только типом — он определяет, куда и как она попадёт в отчёты; подробности — в комментарии.
package expense

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Niroloc/vortex-bot/internal/input"
	"github.com/Niroloc/vortex-bot/internal/order"
	"github.com/Niroloc/vortex-bot/internal/store"
)

// Activities — типы расхода (enum cash_activity).
var Activities = []struct{ Code, Label, Hint string }{
	{"operating", "Операционный", "ОДДС и ОПиУ (операционные расходы) датой траты"},
	{"production", "Производственный", "ОДДС; в ОПиУ — через себестоимость проданных дисков, когда трата учтена в стоимости партии"},
	{"investing", "Инвестиционный", "только ОДДС; в ОПиУ не попадает, амортизация не считается"},
	{"marketing", "Маркетинг", "ОДДС и ОПиУ — разовая трата, отдельной строкой после операционной прибыли"},
	{"rnd", "R&D", "только ОДДС — исследования и разработка, не привязанные к партии; в ОПиУ не попадает (отдельный лист в отчёте)"},
}

func find(code string) (label, hint string) {
	for _, a := range Activities {
		if a.Code == code {
			return a.Label, a.Hint
		}
	}
	return code, ""
}

func ActivityLabel(code string) string { l, _ := find(code); return l }
func ActivityHint(code string) string  { _, h := find(code); return h }

// ActivityLabels — подписи для отчётов.
func ActivityLabels() map[string]string {
	m := map[string]string{}
	for _, a := range Activities {
		m[a.Code] = a.Label
	}
	return m
}

type Draft struct {
	On       time.Time
	Amount   string // десятичная строка; пусто — не указана
	AmountV  float64
	Activity string // пусто — тип не выбран
	Comment  string
}

func NewDraft(today time.Time) *Draft {
	return &Draft{On: input.Day(today)}
}

func (d *Draft) SetAmount(s string) error {
	dec, v, err := input.Money(s)
	if err != nil {
		return err
	}
	if v == 0 {
		return errors.New("сумма расхода должна быть больше нуля")
	}
	d.Amount, d.AmountV = dec, v
	return nil
}

func (d *Draft) Validate() error {
	switch {
	case d.Amount == "":
		return errors.New("укажите сумму")
	case d.Activity == "":
		return errors.New("выберите тип расхода")
	case strings.TrimSpace(d.Comment) == "":
		return errors.New("добавьте комментарий: на что потрачено")
	}
	return nil
}

func (d *Draft) ToNew() store.NewCashTx {
	return store.NewCashTx{On: d.On, Direction: "out", Activity: d.Activity, Amount: d.Amount, Comment: d.Comment}
}

// Text — текст карточки расхода.
func (d *Draft) Text(title, notice string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\nДата: %s\n", title, d.On.Format("02.01.2006"))
	amount := "не указана"
	if d.Amount != "" {
		amount = order.Rub(d.AmountV)
	}
	fmt.Fprintf(&b, "Сумма: %s\n", amount)
	if d.Activity == "" {
		b.WriteString("Тип: не выбран\n")
	} else {
		label, hint := find(d.Activity)
		fmt.Fprintf(&b, "Тип: %s — %s\n", label, hint)
	}
	comment := d.Comment
	if comment == "" {
		comment = "— (обязателен)"
	}
	fmt.Fprintf(&b, "Комментарий: %s\n", comment)
	if notice != "" {
		fmt.Fprintf(&b, "\n%s\n", notice)
	}
	return b.String()
}
