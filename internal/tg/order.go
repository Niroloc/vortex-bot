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

const draftTitle = "🧾 Новый заказ"

func (a *App) startOrder(ctx context.Context, s *session, chatID int64) {
	if s.draft != nil {
		a.edit(ctx, s.chatID, s.cardID, s.draft.Text("🗑 Черновик заменён новым"), nil)
	}
	s.draft, s.chatID = order.NewDraft(), chatID
	if m := a.send(ctx, chatID, s.draft.Text(draftTitle), cardKeyboard(s.draft)); m != nil {
		s.cardID = m.ID
	}
}

func (a *App) renderCard(ctx context.Context, s *session, markup *models.InlineKeyboardMarkup) {
	if markup == nil {
		markup = cardKeyboard(s.draft)
	}
	a.edit(ctx, s.chatID, s.cardID, s.draft.Text(draftTitle), markup)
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
	case pickLot:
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
		a.edit(ctx, s.chatID, s.cardID, d.Text("✖️ Заказ отменён"), nil)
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
	number, err := a.store.CreateOrder(ctx, o)
	var noStock *store.ErrNoStock
	switch {
	case errors.As(err, &noStock):
		d.Notice = "⚠️ " + noStock.Error()
	case err != nil:
		slog.Error("create order", "err", err)
		d.Notice = "⚠️ Не удалось сохранить заказ, подробности в логах"
	default:
		a.edit(ctx, s.chatID, s.cardID, d.Text(fmt.Sprintf("✅ Заказ №%d сохранён", number)), nil)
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
		rows = append(rows, []models.InlineKeyboardButton{switchButton("➕ Позиция", pickLot+" "), cb(amount, "amount")})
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
	rows = append(rows,
		[]models.InlineKeyboardButton{cb("🚚 "+order.DeliveryLabel(d.Delivery), "dlv"), cb(paid, "paid")},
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
