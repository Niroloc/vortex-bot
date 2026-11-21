package tg

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/go-telegram/bot/models"

	"github.com/Niroloc/vortex-bot/internal/order"
	"github.com/Niroloc/vortex-bot/internal/store"
)

// Сценарий «Новый заказ»: одно сообщение-карточка, которое правится на месте.

func draftTitle(d *order.Draft) string {
	number := ""
	if d.ReplaceNumber != nil {
		number = fmt.Sprintf(" №%d", *d.ReplaceNumber)
	}
	switch {
	case d.Converting():
		return "📝 Оформление предзаказа" + number
	case d.ReplaceID != 0 && d.Preorder:
		return "✏️ Изменение предзаказа" + number
	case d.ReplaceID != 0:
		return "✏️ Изменение заказа" + number
	case d.Preorder:
		return "🕐 Новый предзаказ"
	}
	return "🧾 Новый заказ"
}

func (a *App) startOrder(ctx context.Context, s *session, chatID int64) {
	a.openDraft(ctx, s, chatID, order.NewDraft())
}

// openDraft показывает черновик новым сообщением-карточкой.
func (a *App) openDraft(ctx context.Context, s *session, chatID int64, d *order.Draft) {
	if s.draft != nil {
		a.edit(ctx, s.chatID, s.cardID, s.draft.Text("🗑 Черновик заменён новым"), nil)
	}
	s.draft, s.chatID = d, chatID
	if m := a.send(ctx, chatID, d.Text(draftTitle(d)), cardKeyboard(d)); m != nil {
		s.cardID = m.ID
	}
}

func (a *App) renderCard(ctx context.Context, s *session, markup *models.InlineKeyboardMarkup) {
	if markup == nil {
		markup = cardKeyboard(s.draft)
	}
	a.edit(ctx, s.chatID, s.cardID, s.draft.Text(draftTitle(s.draft)), markup)
}

func (a *App) onOrderPick(ctx context.Context, s *session, kind string, id int, rest string) {
	if s.draft == nil {
		return
	}
	d := s.draft
	d.Notice = ""
	switch kind {
	case pickCustomer:
		if id == 0 {
			d.SetNewCustomer(rest)
			break
		}
		c, err := a.store.Customer(ctx, id)
		if err != nil {
			d.Notice = "⚠️ Клиент не найден"
			break
		}
		d.SetCustomer(c)
	case pickLot, pickAnyLot:
		l, err := a.store.Lot(ctx, id)
		if err != nil {
			d.Notice = "⚠️ Лот не найден"
			break
		}
		d.Select(l)
	}
	a.renderCard(ctx, s, nil)
}

func (a *App) onOrderInput(ctx context.Context, s *session, text string) {
	s.draft.Notice = ""
	if err := s.draft.Input(text); err != nil {
		s.draft.Notice = "⚠️ " + err.Error()
	}
	a.renderCard(ctx, s, nil)
}

func (a *App) onOrderCallback(ctx context.Context, s *session, cq *models.CallbackQuery) {
	if s.draft == nil || cq.Message.Message.ID != s.cardID {
		a.answerCallback(ctx, cq.ID, "Черновик устарел — начните новый заказ")
		return
	}
	a.answerCallback(ctx, cq.ID, "")
	d := s.draft
	d.Notice = ""
	cmd, arg, _ := strings.Cut(strings.TrimPrefix(cq.Data, "o:"), ":")
	switch cmd {
	case "retail":
		d.SetRetail()
	case "paid":
		d.Paid = !d.Paid
	case "pre":
		d.TogglePreorder()
	case "comment":
		d.AskComment()
	case "dlv":
		if arg == "" {
			a.renderCard(ctx, s, deliveryKeyboard())
			return
		}
		d.Delivery = arg
	case "rm":
		i, _ := strconv.Atoi(arg)
		d.RemoveItem(i)
	case "amount":
		d.AskAmount()
	case "unpend":
		d.CancelInput()
	case "cancel":
		if d.ReplaceID != 0 {
			a.renderOrderCard(ctx, s.chatID, s.cardID, d.ReplaceID, "Изменения не сохранены")
		} else {
			a.edit(ctx, s.chatID, s.cardID, d.Text("✖️ Заказ отменён"), nil)
		}
		s.draft = nil
		return
	case "save":
		a.saveOrder(ctx, s)
		return
	}
	a.renderCard(ctx, s, nil)
}

func (a *App) saveOrder(ctx context.Context, s *session) {
	d := s.draft
	if err := d.Validate(); err != nil {
		d.Notice = "⚠️ " + err.Error()
		a.renderCard(ctx, s, nil)
		return
	}
	o := d.ToNewOrder()
	o.OrderedOn = time.Now().In(a.loc)
	if d.OrderedOn != nil {
		o.OrderedOn = *d.OrderedOn
	}
	number, err := a.store.CreateOrder(ctx, o)
	var noStock *store.ErrNoStock
	switch {
	case errors.As(err, &noStock):
		d.Notice = "⚠️ " + noStock.Error()
	case errors.Is(err, store.ErrNotEditable), errors.Is(err, store.ErrStatusTransition):
		d.Notice = "⚠️ " + err.Error()
	case err != nil:
		slog.Error("create order", "err", err)
		d.Notice = "⚠️ Не удалось сохранить заказ, подробности в логах"
	default:
		done := fmt.Sprintf("✅ Заказ №%d сохранён", number)
		switch {
		case d.Preorder:
			done = fmt.Sprintf("✅ Предзаказ №%d сохранён", number)
		case d.Converting():
			done = fmt.Sprintf("✅ Предзаказ №%d оформлен как заказ", number)
		case d.ReplaceID != 0:
			done = "✅ Изменения сохранены"
		}
		if d.ReplaceID != 0 { // черновик превращается в обновлённую карточку заказа
			a.renderOrderCard(ctx, s.chatID, s.cardID, d.ReplaceID, done)
			s.draft = nil
			return
		}
		a.edit(ctx, s.chatID, s.cardID, d.Text(done), nil)
		s.draft = nil
		return
	}
	a.renderCard(ctx, s, nil)
}

func switchButton(text, query string) models.InlineKeyboardButton {
	return models.InlineKeyboardButton{Text: text, SwitchInlineQueryCurrentChat: &query}
}

func cb(text, data string) models.InlineKeyboardButton {
	return models.InlineKeyboardButton{Text: text, CallbackData: "o:" + data}
}

func cardKeyboard(d *order.Draft) *models.InlineKeyboardMarkup {
	customer := []models.InlineKeyboardButton{switchButton("👤 Клиент", pickCustomer+" ")}
	if d.CustomerID != 0 || d.NewCustomerName != "" {
		customer = append(customer, cb("🏪 Розница", "retail"))
	}
	rows := [][]models.InlineKeyboardButton{customer}
	if d.WaitsInput() {
		rows = append(rows, []models.InlineKeyboardButton{cb("↩️ Отменить ввод", "unpend")})
	} else {
		amount := "💰 Указать сумму"
		if d.Amount != nil {
			amount = "💰 " + order.Rub(float64(*d.Amount))
		}
		if d.Preorder {
			rows = append(rows, []models.InlineKeyboardButton{switchButton("➕ Позиция (любой диск)", pickAnyLot+" ")})
		} else {
			rows = append(rows, []models.InlineKeyboardButton{switchButton("➕ Позиция", pickLot+" "), cb(amount, "amount")})
		}
	}
	var rm []models.InlineKeyboardButton
	for i := range d.Items {
		rm = append(rm, cb(fmt.Sprintf("✕ %d", i+1), fmt.Sprintf("rm:%d", i)))
		if len(rm) == 4 || i == len(d.Items)-1 {
			rows, rm = append(rows, rm), nil
		}
	}
	paid := "💳 Не оплачен"
	if d.Paid {
		paid = "💳 Оплачен ✓"
	}
	options := []models.InlineKeyboardButton{cb("🚚 "+order.DeliveryLabel(d.Delivery), "dlv")}
	if d.PaidToggle() {
		options = append(options, cb(paid, "paid"))
	}
	pre := []models.InlineKeyboardButton{cb("💬 Комментарий", "comment")}
	if d.ReplaceID == 0 { // оформляемый предзаказ обратно в предзаказ не переключаем
		label := "🕐 Предзаказ"
		if d.Preorder {
			label += " ✓"
		}
		pre = append(pre, cb(label, "pre"))
	}
	rows = append(rows, options, pre,
		[]models.InlineKeyboardButton{cb("✅ Сохранить", "save"), cb("✖️ Отмена", "cancel")},
	)
	return &models.InlineKeyboardMarkup{InlineKeyboard: rows}
}

func deliveryKeyboard() *models.InlineKeyboardMarkup {
	var row []models.InlineKeyboardButton
	for _, dl := range order.Deliveries {
		row = append(row, cb(dl.Label, "dlv:"+dl.Code))
	}
	return &models.InlineKeyboardMarkup{InlineKeyboard: [][]models.InlineKeyboardButton{row}}
}
