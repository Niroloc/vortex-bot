// Package order — черновик заказа: состояние, правка и текст карточки. Без Telegram и БД.
package order

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/Niroloc/vortex-bot/internal/store"
)

// Deliveries — способы доставки в порядке показа (значения enum delivery_method).
var Deliveries = []struct{ Code, Label string }{
	{"yandex", "Яндекс"},
	{"pickup", "Самовывоз"},
	{"ozon", "Озон"},
	{"wb", "ВБ"},
}

func DeliveryLabel(code string) string {
	for _, d := range Deliveries {
		if d.Code == code {
			return d.Label
		}
	}
	return code
}

type Item struct {
	Lot store.Lot
	Qty int
}

type Draft struct {
	CustomerID      int
	CustomerName    string
	NewCustomerName string // клиент будет создан при сохранении
	Items           []Item
	Amount          *int64 // сумма заказа целиком; nil — ещё не указана
	Delivery        string
	Paid            bool
	Comment         string
	Preorder        bool // предзаказ: без суммы и оплаты, склад не проверяется
	ReplaceID       int  // меняем существующий заказ (или оформляем предзаказ)
	ReplaceNumber   *int
	OldStatus       string      // статус изменяемого заказа
	OrderedOn       *time.Time  // дата изменяемого заказа; nil — сегодня
	Own             map[int]int // позиции изменяемого заказа, уже вычтенные из остатка: лот → шт

	Pending      *store.Lot // лот выбран, ждём количество
	AwaitAmount  bool       // ждём сумму заказа
	AwaitComment bool       // ждём комментарий
	Notice       string     // подсказка или ошибка последнего действия
}

func NewDraft() *Draft {
	return &Draft{Delivery: Deliveries[0].Code}
}

func (d *Draft) SetCustomer(c store.Customer) {
	d.CustomerID, d.CustomerName, d.NewCustomerName = c.ID, c.Name, ""
}

func (d *Draft) SetNewCustomer(name string) {
	d.CustomerID, d.CustomerName, d.NewCustomerName = 0, "", strings.TrimSpace(name)
}

func (d *Draft) SetRetail() {
	d.CustomerID, d.CustomerName, d.NewCustomerName = 0, "", ""
}

// Select выбирает лот, для которого следующим сообщением придёт количество.
func (d *Draft) Select(l store.Lot) {
	d.CancelInput()
	d.Pending = &l
}

func (d *Draft) AskAmount() {
	d.CancelInput()
	d.AwaitAmount = true
}

func (d *Draft) AskComment() {
	d.CancelInput()
	d.AwaitComment = true
}

func (d *Draft) CancelInput() {
	d.Pending, d.AwaitAmount, d.AwaitComment = nil, false, false
}

// TogglePreorder переключает предзаказ; у предзаказа нет суммы и оплаты.
func (d *Draft) TogglePreorder() {
	d.Preorder = !d.Preorder
	if d.Preorder {
		d.Amount, d.Paid, d.AwaitAmount = nil, false, false
	}
}

// WaitsInput — следующее текстовое сообщение предназначено черновику.
func (d *Draft) WaitsInput() bool {
	return d.Pending != nil || d.AwaitAmount || d.AwaitComment
}

// Input применяет текстовый ввод: количество для выбранного лота или сумму заказа.
func (d *Draft) Input(text string) error {
	switch {
	case d.Pending != nil:
		return d.addPending(text)
	case d.AwaitAmount:
		amount, err := ParseAmount(text)
		if err != nil {
			return err
		}
		d.Amount, d.AwaitAmount = &amount, false
		return nil
	case d.AwaitComment:
		if text = strings.TrimSpace(text); text == "-" {
			text = ""
		}
		d.Comment, d.AwaitComment = text, false
		return nil
	}
	return errors.New("сначала выберите позицию или сумму")
}

func (d *Draft) addPending(text string) error {
	qty, err := strconv.Atoi(strings.TrimSpace(text))
	if err != nil || qty <= 0 {
		return fmt.Errorf("количество «%s» — не целое положительное число", strings.TrimSpace(text))
	}
	i := d.itemIndex(d.Pending.ID)
	inDraft := 0
	if i >= 0 {
		inDraft = d.Items[i].Qty
	}
	if left := d.Pending.QtyLeft + d.Own[d.Pending.ID] - inDraft; qty > left && !d.Preorder {
		return fmt.Errorf("в наличии только %d", left)
	}
	if i >= 0 {
		d.Items[i].Qty += qty // тот же лот повторно — увеличиваем строку
	} else {
		d.Items = append(d.Items, Item{Lot: *d.Pending, Qty: qty})
	}
	d.Pending = nil
	return nil
}

func (d *Draft) itemIndex(lotID int) int {
	for i, it := range d.Items {
		if it.Lot.ID == lotID {
			return i
		}
	}
	return -1
}

func (d *Draft) RemoveItem(i int) {
	if i >= 0 && i < len(d.Items) {
		d.Items = append(d.Items[:i], d.Items[i+1:]...)
	}
}

func (d *Draft) Cost() (cost float64) {
	for _, it := range d.Items {
		cost += float64(it.Qty) * it.Lot.UnitCost
	}
	return cost
}

// Validate — можно ли сохранять.
func (d *Draft) Validate() error {
	if d.Preorder {
		if len(d.Items) == 0 && strings.TrimSpace(d.Comment) == "" {
			return errors.New("добавьте позицию или комментарий: что хочет клиент")
		}
		return nil
	}
	if len(d.Items) == 0 {
		return errors.New("добавьте хотя бы одну позицию")
	}
	if d.Amount == nil {
		return errors.New("укажите сумму заказа (0 — подарок)")
	}
	return nil
}

func (d *Draft) ToNewOrder() store.NewOrder {
	o := store.NewOrder{
		CustomerID:      d.CustomerID,
		NewCustomerName: d.NewCustomerName,
		Delivery:        d.Delivery,
		Paid:            d.Paid,
		Comment:         d.Comment,
		Preorder:        d.Preorder,
		ReplaceID:       d.ReplaceID,
	}
	if d.Amount != nil && !d.Preorder {
		o.Amount = *d.Amount
	}
	for _, it := range d.Items {
		o.Items = append(o.Items, store.NewItem{LotID: it.Lot.ID, Qty: it.Qty})
	}
	return o
}

// ParseAmount разбирает сумму в рублях: «5600», «5 600».
func ParseAmount(s string) (int64, error) {
	amount, err := strconv.ParseInt(strings.Join(strings.Fields(s), ""), 10, 64)
	if err != nil || amount < 0 {
		return 0, fmt.Errorf("сумма «%s» — не целое число рублей", strings.TrimSpace(s))
	}
	return amount, nil
}

// Rub форматирует сумму: 12345.6 → «12 346 ₽».
func Rub(v float64) string {
	s := strconv.FormatInt(int64(math.Round(v)), 10)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + " " + s[i:]
	}
	if neg {
		s = "-" + s
	}
	return s + " ₽"
}

func (d *Draft) customerLine() string {
	switch {
	case d.CustomerName != "":
		return d.CustomerName
	case d.NewCustomerName != "":
		return d.NewCustomerName + " (новый)"
	default:
		return "— (розница)"
	}
}

func (it Item) Line() string {
	return fmt.Sprintf("%s · %s × %d", it.Lot.Product, it.Lot.Batch, it.Qty)
}

// Text — текст карточки заказа.
func (d *Draft) Text(title string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\nКлиент: %s\n", title, d.customerLine())
	if len(d.Items) == 0 {
		b.WriteString("Позиции: пока нет\n")
	}
	qty := 0
	for i, it := range d.Items {
		fmt.Fprintf(&b, "%d. %s\n", i+1, it.Line())
		qty += it.Qty
	}
	if !d.PaidToggle() {
		fmt.Fprintf(&b, "Доставка: %s\n", DeliveryLabel(d.Delivery))
	} else {
		paid := "не оплачен"
		if d.Paid {
			paid = "оплачен"
		}
		fmt.Fprintf(&b, "Доставка: %s\nОплата: %s\n", DeliveryLabel(d.Delivery), paid)
	}
	if d.Comment != "" {
		fmt.Fprintf(&b, "Комментарий: %s\n", d.Comment)
	}

	b.WriteString("\n")
	if qty > 0 {
		fmt.Fprintf(&b, "Дисков: %d · ", qty)
	}
	switch {
	case d.Preorder:
		b.WriteString("🕐 Предзаказ: без суммы, со склада не списывается\n")
	case d.Amount == nil:
		b.WriteString("Сумма: не указана\n")
	default:
		fmt.Fprintf(&b, "Сумма: %s", Rub(float64(*d.Amount)))
		if *d.Amount == 0 {
			b.WriteString(" (подарок)")
		}
		b.WriteString("\n")
	}
	if len(d.Items) > 0 {
		cost := d.Cost()
		fmt.Fprintf(&b, "Себестоимость ≈ %s", Rub(cost))
		if d.Amount != nil {
			fmt.Fprintf(&b, " · маржа ≈ %s", Rub(float64(*d.Amount)-cost))
		}
		b.WriteString("\n")
	}

	switch {
	case d.Pending != nil:
		left := d.Pending.QtyLeft + d.Own[d.Pending.ID]
		if i := d.itemIndex(d.Pending.ID); i >= 0 {
			left -= d.Items[i].Qty
		}
		fmt.Fprintf(&b, "\n✏️ %s · %s (в наличии %d): отправьте количество\n", d.Pending.Product, d.Pending.Batch, left)
	case d.AwaitAmount:
		b.WriteString("\n✏️ Отправьте сумму заказа целиком, например «5600»; 0 — подарок\n")
	case d.AwaitComment:
		b.WriteString("\n✏️ Отправьте комментарий к заказу; «-» — стереть\n")
	}
	if d.Notice != "" {
		fmt.Fprintf(&b, "\n%s\n", d.Notice)
	}
	return b.String()
}

// Converting — оформляем предзаказ в обычный заказ.
func (d *Draft) Converting() bool {
	return d.ReplaceID != 0 && d.OldStatus == "preorder" && !d.Preorder
}

// PaidToggle — показывать ли отметку оплаты: у новых и оформляемых предзаказов. У изменяемого заказа
// оплата вносится платежами из карточки.
func (d *Draft) PaidToggle() bool {
	return !d.Preorder && (d.ReplaceID == 0 || d.Converting())
}
