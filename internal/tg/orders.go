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

// Работа с сохранёнными заказами: список открытых, карточка, статус, оплата, трек.
// Callback: «v:list», «v:<id>», «v:<id>:st:<статус>», «v:<id>:paid», «v:<id>:track», «v:<id>:comment»,
// «v:<id>:convert» — открыть черновик для оформления предзаказа.

const openOrdersLimit = 50

func orderName(o store.OrderSummary) string {
	name := "без номера"
	if o.Number != nil {
		name = fmt.Sprintf("№%d", *o.Number)
	}
	if o.Customer != nil {
		return name + " · " + *o.Customer
	}
	return name + " · розница"
}

// amountText — сумма заказа или «без суммы» у предзаказа.
func amountText(o store.OrderSummary) string {
	if o.NoAmount {
		return "без суммы"
	}
	return order.Rub(o.Amount)
}

func statusIcon(code string) string {
	return strings.Fields(order.StatusLabel(code))[0]
}

func viewCb(text string, id int, cmd string) models.InlineKeyboardButton {
	data := fmt.Sprintf("v:%d", id)
	if cmd != "" {
		data += ":" + cmd
	}
	return models.InlineKeyboardButton{Text: text, CallbackData: data}
}

func (a *App) openOrders(ctx context.Context) (string, *models.InlineKeyboardMarkup) {
	search := []models.InlineKeyboardButton{switchButton("🔍 Найти заказ", pickOrder+" ")}
	orders, err := a.store.OpenOrders(ctx, order.OpenStatuses, openOrdersLimit)
	if err != nil {
		slog.Error("open orders", "err", err)
		return "⚠️ Не удалось получить заказы", &models.InlineKeyboardMarkup{InlineKeyboard: [][]models.InlineKeyboardButton{search}}
	}
	if len(orders) == 0 {
		return "Открытых заказов нет 🎉", &models.InlineKeyboardMarkup{InlineKeyboard: [][]models.InlineKeyboardButton{search}}
	}
	count := map[string]int{}
	var rows [][]models.InlineKeyboardButton
	for _, o := range orders {
		count[o.Status]++
		rows = append(rows, []models.InlineKeyboardButton{viewCb(
			fmt.Sprintf("%s %s · %s", statusIcon(o.Status), orderName(o), amountText(o)), o.ID, "")})
	}
	var b strings.Builder
	fmt.Fprintf(&b, "📋 Открытые заказы: %d\n", len(orders))
	for _, st := range order.OpenStatuses {
		if count[st] > 0 {
			fmt.Fprintf(&b, "%s: %d\n", order.StatusLabel(st), count[st])
		}
	}
	if len(orders) == openOrdersLimit {
		fmt.Fprintf(&b, "\nПоказаны первые %d — остальные через поиск.\n", openOrdersLimit)
	}
	return b.String(), &models.InlineKeyboardMarkup{InlineKeyboard: append(rows, search)}
}

func (a *App) sendOpenOrders(ctx context.Context, chatID int64) {
	text, kb := a.openOrders(ctx)
	a.send(ctx, chatID, text, kb)
}

func orderCardText(o store.OrderDetail, notice string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "📦 Заказ %s\nот %s\n\n", orderName(o.OrderSummary), o.OrderedOn.Format("02.01.2006"))
	for i, it := range o.Items {
		fmt.Fprintf(&b, "%d. %s · %s × %d\n", i+1, it.Product, it.Batch, it.Qty)
	}
	track := "—"
	if o.Track != nil {
		track = *o.Track
	}
	fmt.Fprintf(&b, "\nДоставка: %s · трек: %s\n", order.DeliveryLabel(o.Delivery), track)
	if o.Comment != "" {
		fmt.Fprintf(&b, "Комментарий: %s\n", o.Comment)
	}
	if o.NoAmount {
		b.WriteString("Сумма: не указана · со склада не списывается\n")
	} else {
		fmt.Fprintf(&b, "Сумма: %s · оплачено: %s\n", order.Rub(o.Amount), order.Rub(o.Paid))
		fmt.Fprintf(&b, "Себестоимость ≈ %s · маржа ≈ %s\n", order.Rub(o.Cost), order.Rub(o.Amount-o.Cost))
	}
	fmt.Fprintf(&b, "\nСтатус: %s\n", order.StatusLabel(o.Status))
	if notice != "" {
		fmt.Fprintf(&b, "\n%s\n", notice)
	}
	return b.String()
}

func orderCardKeyboard(o store.OrderDetail) *models.InlineKeyboardMarkup {
	var rows [][]models.InlineKeyboardButton
	var row []models.InlineKeyboardButton
	for _, st := range order.Statuses {
		// без суммы — только предзаказ или отмена; с суммой — всё, кроме предзаказа
		if st.Code == o.Status || st.Code != "cancelled" && (st.Code == "preorder") != o.NoAmount {
			continue
		}
		if row = append(row, viewCb(st.Label, o.ID, "st:"+st.Code)); len(row) == 2 {
			rows, row = append(rows, row), nil
		}
	}
	if row != nil {
		rows = append(rows, row)
	}
	if o.IsPreorder() {
		rows = append([][]models.InlineKeyboardButton{{viewCb("📝 Оформить заказ", o.ID, "convert")}}, rows...)
	}
	actions := []models.InlineKeyboardButton{viewCb("🔢 Трек", o.ID, "track"), viewCb("💬 Комментарий", o.ID, "comment")}
	if !o.NoAmount && o.Paid < o.Amount {
		actions = append([]models.InlineKeyboardButton{viewCb("💳 Отметить оплату", o.ID, "paid")}, actions...)
	}
	rows = append(rows, actions, []models.InlineKeyboardButton{{Text: "← Открытые заказы", CallbackData: "v:list"}})
	return &models.InlineKeyboardMarkup{InlineKeyboard: rows}
}

// renderOrderCard показывает карточку: новым сообщением (msgID == 0) или правкой существующего.
func (a *App) renderOrderCard(ctx context.Context, chatID int64, msgID, id int, notice string) {
	o, err := a.store.Order(ctx, id)
	if err != nil {
		slog.Error("order", "id", id, "err", err)
		if msgID == 0 {
			a.send(ctx, chatID, "⚠️ Заказ не найден", nil)
		} else {
			a.edit(ctx, chatID, msgID, "⚠️ Заказ не найден", nil)
		}
		return
	}
	text, kb := orderCardText(o, notice), orderCardKeyboard(o)
	if msgID == 0 {
		a.send(ctx, chatID, text, kb)
	} else {
		a.edit(ctx, chatID, msgID, text, kb)
	}
}

func (a *App) sendOrderCard(ctx context.Context, chatID int64, id int) {
	a.renderOrderCard(ctx, chatID, 0, id, "")
}

func (a *App) onViewCallback(ctx context.Context, s *session, cq *models.CallbackQuery) {
	a.answerCallback(ctx, cq.ID, "")
	msg := cq.Message.Message
	chatID, msgID := msg.Chat.ID, msg.ID
	parts := strings.SplitN(strings.TrimPrefix(cq.Data, "v:"), ":", 3)
	if parts[0] == "list" {
		text, kb := a.openOrders(ctx)
		a.edit(ctx, chatID, msgID, text, kb)
		return
	}
	id, err := strconv.Atoi(parts[0])
	if err != nil {
		return
	}
	cmd := ""
	if len(parts) > 1 {
		cmd = parts[1]
	}
	notice := ""
	switch cmd {
	case "st":
		if len(parts) < 3 {
			return
		}
		if err := a.store.SetStatus(ctx, id, parts[2]); errors.Is(err, store.ErrStatusTransition) {
			notice = "⚠️ " + err.Error()
		} else if err != nil {
			slog.Error("set status", "err", err)
			notice = "⚠️ Не удалось сменить статус"
		} else if parts[2] == "cancelled" {
			notice = "Диски вернулись в остаток. Платежи не тронуты — возврат денег пока не учитывается."
		}
	case "paid":
		err := a.store.MarkPaid(ctx, id, time.Now().In(a.loc))
		switch {
		case errors.Is(err, store.ErrNothingToPay):
			notice = "Заказ уже оплачен"
		case err != nil:
			slog.Error("mark paid", "err", err)
			notice = "⚠️ Не удалось отметить оплату"
		default:
			notice = "💳 Оплата внесена"
		}
	case "convert":
		a.convertPreorder(ctx, s, chatID, id)
		return
	case "comment":
		a.ask(ctx, s, &prompt{
			question: "Комментарий к заказу; «-» — стереть",
			apply: func(ctx context.Context, text string) (string, error) {
				if text == "-" {
					text = ""
				}
				return "💬 Комментарий сохранён", a.store.SetComment(ctx, id, text)
			},
			render: func(ctx context.Context, notice string) { a.renderOrderCard(ctx, chatID, msgID, id, notice) },
		})
		return
	case "track":
		a.ask(ctx, s, &prompt{
			question: "Отправьте трек-номер; «-» — стереть",
			apply: func(ctx context.Context, text string) (string, error) {
				if text == "-" {
					text = ""
				}
				return "🔢 Трек сохранён", a.store.SetTrack(ctx, id, text)
			},
			render: func(ctx context.Context, notice string) { a.renderOrderCard(ctx, chatID, msgID, id, notice) },
		})
		return
	}
	a.renderOrderCard(ctx, chatID, msgID, id, notice)
}

type orderPicker struct{ st *store.Store }

func (p orderPicker) Search(ctx context.Context, q string) ([]Option, error) {
	orders, err := p.st.SearchOrders(ctx, strings.TrimLeft(q, "№# "), searchLimit)
	opts := make([]Option, 0, len(orders))
	for _, o := range orders {
		opts = append(opts, Option{
			Title: orderName(o),
			Description: fmt.Sprintf("%s · %s · %s", order.StatusLabel(o.Status), amountText(o),
				o.OrderedOn.Format("02.01.2006")),
			ID: o.ID,
		})
	}
	return opts, err
}

// convertPreorder открывает черновик, заполненный из предзаказа: можно поправить позиции, указать сумму
// и оплату; при сохранении предзаказ становится обычным заказом с тем же номером.
func (a *App) convertPreorder(ctx context.Context, s *session, chatID int64, id int) {
	o, err := a.store.Order(ctx, id)
	if err != nil || !o.IsPreorder() {
		a.send(ctx, chatID, "⚠️ Это уже не предзаказ", nil)
		return
	}
	d := order.NewDraft()
	d.ReplaceID, d.ReplaceNumber, d.Delivery, d.Comment = o.ID, o.Number, o.Delivery, o.Comment
	if o.CustomerID != nil {
		d.SetCustomer(store.Customer{ID: *o.CustomerID, Name: *o.Customer})
	}
	var missing []string
	for _, it := range o.Items {
		l, err := a.store.Lot(ctx, it.LotID)
		if err != nil {
			missing = append(missing, it.Product)
			continue
		}
		d.Items = append(d.Items, order.Item{Lot: l, Qty: it.Qty})
		if it.Qty > l.QtyLeft {
			missing = append(missing, fmt.Sprintf("%s · %s: нужно %d, в наличии %d", l.Product, l.Batch, it.Qty, l.QtyLeft))
		}
	}
	d.Notice = "Укажите сумму и оплату; позиции можно поправить. Дата заказа станет сегодняшней."
	if len(missing) > 0 {
		d.Notice += "\n⚠️ Не хватает на складе:\n" + strings.Join(missing, "\n")
	}
	a.openDraft(ctx, s, chatID, d)
}
