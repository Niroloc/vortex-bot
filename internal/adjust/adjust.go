// Package adjust — черновик корректировки остатка: списание или инвентаризация одного лота.
package adjust

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Niroloc/vortex-bot/internal/input"
	"github.com/Niroloc/vortex-bot/internal/order"
	"github.com/Niroloc/vortex-bot/internal/store"
)

const (
	WriteOff  = "writeoff"
	Inventory = "inventory"
)

func ReasonLabel(code string) string {
	if code == Inventory {
		return "Инвентаризация"
	}
	return "Списание"
}

type Draft struct {
	Reason string
	Lot    *store.Lot // nil — диск не выбран
	On     time.Time
	Qty    *int // списание — сколько списать; инвентаризация — сколько по факту
	Note   string
}

func NewDraft(reason string, today time.Time) *Draft {
	return &Draft{Reason: reason, On: input.Day(today)}
}

func (d *Draft) Title() string {
	if d.Reason == Inventory {
		return "📋 Инвентаризация"
	}
	return "➖ Списание"
}

// QtyQuestion — вопрос для ввода количества.
func (d *Draft) QtyQuestion() string {
	if d.Reason == Inventory {
		return "Сколько штук этого диска по факту на складе?"
	}
	return "Сколько штук списать?"
}

func (d *Draft) SetQty(s string) error {
	n, err := strconv.Atoi(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(s), "шт")))
	switch {
	case err != nil:
		return errors.New("нужно целое число, например 2")
	case n < 0, n == 0 && d.Reason == WriteOff:
		return store.ErrBadQty
	}
	d.Qty = &n
	return nil
}

// Delta — изменение остатка по черновику; ok=false, пока не выбраны диск и количество.
func (d *Draft) Delta() (delta int, ok bool) {
	if d.Lot == nil || d.Qty == nil {
		return 0, false
	}
	if d.Reason == Inventory {
		return *d.Qty - d.Lot.QtyLeft, true
	}
	return -*d.Qty, true
}

func (d *Draft) Validate() error {
	switch {
	case d.Lot == nil:
		return errors.New("выберите диск")
	case d.Qty == nil && d.Reason == Inventory:
		return errors.New("укажите фактический остаток")
	case d.Qty == nil:
		return errors.New("укажите количество")
	case d.Reason == WriteOff && *d.Qty > d.Lot.QtyLeft:
		return fmt.Errorf("в остатке только %d шт", d.Lot.QtyLeft)
	case d.Reason == WriteOff && strings.TrimSpace(d.Note) == "":
		return errors.New("добавьте комментарий: почему списываем")
	}
	if delta, _ := d.Delta(); delta == 0 {
		return store.ErrNoDifference
	}
	return nil
}

// Signed — «+2» / «−3».
func Signed(n int) string {
	if n > 0 {
		return fmt.Sprintf("+%d", n)
	}
	return fmt.Sprintf("−%d", -n)
}

func (d *Draft) Text(notice string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\n", d.Title())
	if d.Lot == nil {
		b.WriteString("Диск: не выбран\n")
	} else {
		fmt.Fprintf(&b, "Диск: %s · %s\nПо учёту: %d шт · себестоимость %s\n",
			d.Lot.Product, d.Lot.Batch, d.Lot.QtyLeft, order.Rub(d.Lot.UnitCost))
	}
	fmt.Fprintf(&b, "Дата: %s\n", d.On.Format("02.01.2006"))
	label := "Списать"
	if d.Reason == Inventory {
		label = "По факту"
	}
	qty := "не указано"
	if d.Qty != nil {
		qty = fmt.Sprintf("%d шт", *d.Qty)
	}
	fmt.Fprintf(&b, "%s: %s\n", label, qty)
	note := d.Note
	switch {
	case note != "":
	case d.Reason == WriteOff:
		note = "— (обязателен)"
	default:
		note = "—"
	}
	fmt.Fprintf(&b, "Комментарий: %s\n", note)
	if delta, ok := d.Delta(); ok {
		if delta == 0 {
			b.WriteString("\nРасхождений нет — записывать нечего\n")
		} else {
			fmt.Fprintf(&b, "\nОстаток изменится на %s шт · %s по себестоимости\n",
				Signed(delta), order.Rub(float64(delta)*d.Lot.UnitCost))
		}
	}
	if notice != "" {
		fmt.Fprintf(&b, "\n%s\n", notice)
	}
	return b.String()
}
