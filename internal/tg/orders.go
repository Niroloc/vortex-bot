package tg

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/go-telegram/bot/models"

	"github.com/Niroloc/vortex-bot/internal/input"
	"github.com/Niroloc/vortex-bot/internal/order"
	"github.com/Niroloc/vortex-bot/internal/store"
)

// Работа с сохранёнными заказами: список открытых, карточка, статус, оплата, трек.
// Callback: «v:list», «v:<id>», «v:<id>:st:<статус>», «v:<id>:paid» (оплачено полностью сегодня),
// «v:<id>:pay|refund» (сумма и дата), «v:<id>:pays», «v:<id>:paydel|paydelok:<платёж>», «v:<id>:cancel|cancelref»,
// «v:<id>:del|delok», «v:<id>:track|comment», «v:<id>:edit|convert» — черновик правки / оформления предзаказа.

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
	if len(o.Payments) > 0 {
		var ps []string
		for _, p := range o.Payments {
			ps = append(ps, paymentLine(p))
		}
		fmt.Fprintf(&b, "Платежи: %s\n", strings.Join(ps, "; "))
	}
	if !o.NoAmount && o.Paid > o.Amount {
		fmt.Fprintf(&b, "⚠️ Переплата %s — оформите возврат\n", order.Rub(o.Paid-o.Amount))
	}
	fmt.Fprintf(&b, "\nСтатус: %s\n", order.StatusLabel(o.Status))
	if notice != "" {
		fmt.Fprintf(&b, "\n%s\n", notice)
	}
	return b.String()
}

func paymentLine(p store.Payment) string {
	if p.Amount < 0 {
		return fmt.Sprintf("%s возврат %s", p.On.Format("02.01"), order.Rub(-p.Amount))
	}
	return fmt.Sprintf("%s +%s", p.On.Format("02.01"), order.Rub(p.Amount))
}

func orderCardKeyboard(o store.OrderDetail) *models.InlineKeyboardMarkup {
	var rows [][]models.InlineKeyboardButton
	var row []models.InlineKeyboardButton
	for _, st := range order.Statuses {
		// без суммы — только предзаказ или отмена; с суммой — всё, кроме предзаказа
		if st.Code == o.Status || st.Code != "cancelled" && (st.Code == "preorder") != o.NoAmount {
			continue
		}
		cmd := "st:" + st.Code
		if st.Code == "cancelled" && o.Paid > 0 {
			cmd = "cancel" // спросить про возврат денег
		}
		if row = append(row, viewCb(st.Label, o.ID, cmd)); len(row) == 2 {
			rows, row = append(rows, row), nil
		}
	}
	if row != nil {
		rows = append(rows, row)
	}
	if o.IsPreorder() {
		rows = append([][]models.InlineKeyboardButton{{viewCb("📝 Оформить заказ", o.ID, "convert")}}, rows...)
	}
	var money []models.InlineKeyboardButton
	if !o.NoAmount && o.Paid < o.Amount && o.Status != "cancelled" {
		money = append(money, viewCb("💳 Оплачено полностью", o.ID, "paid"), viewCb("💳 Платёж", o.ID, "pay"))
	}
	if o.Paid > 0 {
		money = append(money, viewCb("↩️ Возврат", o.ID, "refund"))
	}
	if money != nil {
		rows = append(rows, money)
	}
	actions := []models.InlineKeyboardButton{viewCb("🔢 Трек", o.ID, "track"), viewCb("💬 Комментарий", o.ID, "comment")}
	if o.Status != "cancelled" {
		actions = append([]models.InlineKeyboardButton{viewCb("✏️ Изменить", o.ID, "edit")}, actions...)
	}
	rows = append(rows, actions)
	more := []models.InlineKeyboardButton{viewCb("🗑 Удалить", o.ID, "del")}
	if len(o.Payments) > 0 {
		more = append([]models.InlineKeyboardButton{viewCb("🧾 Платежи", o.ID, "pays")}, more...)
	}
	rows = append(rows, more, []models.InlineKeyboardButton{{Text: "← Открытые заказы", CallbackData: "v:list"}})
	return &models.InlineKeyboardMarkup{InlineKeyboard: rows}
}

// renderOrderCard показывает карточку: новым сообщением (msgID == 0) или правкой существующего.
func (a *App) renderOrderCard(ctx context.Context, chatID int64, msgID, id int, notice string) {
	a.renderOrderScreen(ctx, chatID, msgID, id, "", notice)
}

// renderOrderScreen — карточка заказа или её экран-подтверждение: «cancel» (вернуть ли деньги), «del»,
// «pays» (платежи с удалением), «paydel:<id платежа>».
func (a *App) renderOrderScreen(ctx context.Context, chatID int64, msgID, id int, screen, notice string) {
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
	back := []models.InlineKeyboardButton{viewCb("← К заказу", o.ID, "")}
	text, kb := orderCardText(o, notice), orderCardKeyboard(o)
	screenCmd, arg, _ := strings.Cut(screen, ":")
	switch screenCmd {
	case "cancel":
		text += fmt.Sprintf("\nОтменить заказ? Диски вернутся в остаток. Оплачено %s — вернуть клиенту?\n"+
			"Возврат сегодняшней датой появится в ОДДС расходом «Возврат по заказу».", order.Rub(o.Paid))
		kb = &models.InlineKeyboardMarkup{InlineKeyboard: [][]models.InlineKeyboardButton{
			{viewCb("↩️ Отменить и вернуть "+order.Rub(o.Paid), o.ID, "cancelref")},
			{viewCb("✖️ Отменить, деньги не возвращать", o.ID, "st:cancelled")},
			back,
		}}
	case "del":
		text += "\n🗑 Удалить заказ полностью? Пропадут позиции и все платежи — из ОДДС и ОПиУ тоже, как будто " +
			"заказа не было. Это для ошибочно созданных; если клиент отказался — лучше «Отменён» с возвратом."
		kb = &models.InlineKeyboardMarkup{InlineKeyboard: [][]models.InlineKeyboardButton{
			{viewCb("Да, удалить", o.ID, "delok")}, back,
		}}
	case "pays", "paydel":
		var rows [][]models.InlineKeyboardButton
		for _, p := range o.Payments {
			if screenCmd == "paydel" && strconv.Itoa(p.ID) == arg {
				text += "\nУдалить платёж " + paymentLine(p) + "? Он пропадёт из ОДДС. Ошибочный платёж удаляют, " +
					"а настоящий возврат денег оформляют кнопкой «↩️ Возврат»."
				rows = [][]models.InlineKeyboardButton{
					{viewCb("Да, удалить платёж", o.ID, fmt.Sprintf("paydelok:%d", p.ID))},
					{viewCb("Нет", o.ID, "pays")},
				}
				break
			}
			rows = append(rows, []models.InlineKeyboardButton{viewCb("✕ "+paymentLine(p), o.ID, fmt.Sprintf("paydel:%d", p.ID))})
		}
		if screenCmd == "pays" {
			text += "\nНажмите на платёж, чтобы удалить ошибочный."
			rows = append(rows, back)
		}
		kb = &models.InlineKeyboardMarkup{InlineKeyboard: rows}
	}
	if msgID == 0 {
		a.send(ctx, chatID, text, kb)
	} else {
		a.edit(ctx, chatID, msgID, text, kb)
	}
}

func (a *App) sendOrderCard(ctx context.Context, chatID int64, id int) {
	a.renderOrderCard(ctx, chatID, 0, id, "")
}

// parseMoneyDate разбирает «1500» или «1500 20.11»: сумма и необязательная дата (по умолчанию сегодня).
func parseMoneyDate(text string, now time.Time) (dec string, v float64, on time.Time, err error) {
	on = input.Day(now)
	f := strings.Fields(text)
	if len(f) > 1 && strings.Contains(f[len(f)-1], ".") && !strings.Contains(f[len(f)-1], ",") {
		if on, err = input.Date(f[len(f)-1], now); err != nil {
			return "", 0, on, err
		}
		f = f[:len(f)-1]
	}
	if dec, v, err = input.Money(strings.Join(f, "")); err == nil && v == 0 {
		err = errors.New("сумма должна быть больше нуля")
	}
	return dec, v, on, err
}

func paymentError(err error) error {
	switch {
	case errors.Is(err, store.ErrOverpay), errors.Is(err, store.ErrOverRefund), errors.Is(err, store.ErrNoPayments):
		return err
	case err != nil:
		slog.Error("payment", "err", err)
		return errors.New("не удалось сохранить, подробности в логах")
	}
	return nil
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
	cmd, arg := "", ""
	if len(parts) > 1 {
		cmd = parts[1]
	}
	if len(parts) > 2 {
		arg = parts[2]
	}
	now := time.Now().In(a.loc)
	render := func(ctx context.Context, notice string) { a.renderOrderCard(ctx, chatID, msgID, id, notice) }
	notice := ""
	switch cmd {
	case "cancel", "del", "pays":
		a.renderOrderScreen(ctx, chatID, msgID, id, cmd, "")
		return
	case "paydel":
		a.renderOrderScreen(ctx, chatID, msgID, id, "paydel:"+arg, "")
		return
	case "paydelok":
		pid, _ := strconv.Atoi(arg)
		if err := a.store.DeletePayment(ctx, id, pid); err != nil {
			slog.Error("delete payment", "err", err)
			notice = "⚠️ Не удалось удалить платёж"
		} else {
			notice = "🗑 Платёж удалён"
		}
	case "delok":
		if err := a.store.DeleteOrder(ctx, id); err != nil {
			slog.Error("delete order", "err", err)
			notice = "⚠️ Не удалось удалить заказ"
			break
		}
		text, kb := a.openOrders(ctx)
		a.edit(ctx, chatID, msgID, "🗑 Заказ удалён\n\n"+text, kb)
		return
	case "cancelref":
		if err := a.store.CancelOrder(ctx, id, true, now); err != nil {
			slog.Error("cancel order", "err", err)
			notice = "⚠️ Не удалось отменить заказ"
		} else {
			notice = "Заказ отменён, диски вернулись в остаток, возврат денег записан в ОДДС."
		}
	case "st":
		var noStock *store.ErrNoStock
		switch err := a.store.SetStatus(ctx, id, arg); {
		case errors.Is(err, store.ErrStatusTransition):
			notice = "⚠️ " + err.Error()
		case errors.As(err, &noStock):
			notice = "⚠️ Не вернуть из отмены — диски уже ушли: " + noStock.Error()
		case err != nil:
			slog.Error("set status", "err", err)
			notice = "⚠️ Не удалось сменить статус"
		case arg == "cancelled":
			notice = "Диски вернулись в остаток. Деньги клиенту не возвращались — если нужно, «↩️ Возврат»."
		}
	case "paid":
		err := a.store.MarkPaid(ctx, id, now)
		switch {
		case errors.Is(err, store.ErrNothingToPay):
			notice = "Заказ уже оплачен"
		case err != nil:
			slog.Error("mark paid", "err", err)
			notice = "⚠️ Не удалось отметить оплату"
		default:
			notice = "💳 Оплата внесена сегодняшней датой"
		}
	case "pay":
		a.ask(ctx, s, &prompt{question: "Сумма платежа и, если не сегодня, дата: «1500» или «1500 20.11»", render: render,
			apply: func(ctx context.Context, text string) (string, error) {
				dec, _, on, err := parseMoneyDate(text, time.Now().In(a.loc))
				if err != nil {
					return "", err
				}
				return "💳 Платёж внесён", paymentError(a.store.AddPayment(ctx, id, on, dec))
			}})
		return
	case "refund":
		a.ask(ctx, s, &prompt{question: "Сколько вернуть клиенту и, если не сегодня, дата: «500» или «500 20.11»; " +
			"«все» — всё оплаченное. Возврат появится в ОДДС расходом", render: render,
			apply: func(ctx context.Context, text string) (string, error) {
				if f := strings.Fields(text); len(f) > 0 && strings.EqualFold(f[0], "все") {
					o, err := a.store.Order(ctx, id)
					if err != nil {
						return "", paymentError(err)
					}
					text = strings.Replace(text, f[0], strconv.FormatFloat(o.Paid, 'f', 2, 64), 1)
				}
				dec, _, on, err := parseMoneyDate(text, time.Now().In(a.loc))
				if err != nil {
					return "", err
				}
				return "↩️ Возврат записан", paymentError(a.store.AddPayment(ctx, id, on, "-"+dec))
			}})
		return
	case "edit", "convert":
		a.editOrder(ctx, s, chatID, id, cmd == "convert")
		return
	case "comment":
		a.ask(ctx, s, &prompt{question: "Комментарий к заказу; «-» — стереть", render: render,
			apply: func(ctx context.Context, text string) (string, error) {
				if text == "-" {
					text = ""
				}
				return "💬 Комментарий сохранён", a.store.SetComment(ctx, id, text)
			}})
		return
	case "track":
		a.ask(ctx, s, &prompt{question: "Отправьте трек-номер; «-» — стереть", render: render,
			apply: func(ctx context.Context, text string) (string, error) {
				if text == "-" {
					text = ""
				}
				return "🔢 Трек сохранён", a.store.SetTrack(ctx, id, text)
			}})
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

// editOrder открывает черновик, заполненный из заказа. convert — оформить предзаказ в обычный заказ:
// дата станет сегодняшней, можно сразу отметить оплату. Иначе правка: номер, дата, статус и платежи
// сохраняются, меняются клиент, позиции, сумма, доставка, комментарий.
func (a *App) editOrder(ctx context.Context, s *session, chatID int64, id int, convert bool) {
	o, err := a.store.Order(ctx, id)
	switch {
	case err != nil:
		a.send(ctx, chatID, "⚠️ Заказ не найден", nil)
		return
	case o.Status == "cancelled":
		a.send(ctx, chatID, "⚠️ Отменённый заказ не изменить — сначала верните ему статус", nil)
		return
	case convert && !o.IsPreorder():
		a.send(ctx, chatID, "⚠️ Это уже не предзаказ", nil)
		return
	}
	d := order.NewDraft()
	d.ReplaceID, d.ReplaceNumber, d.OldStatus = o.ID, o.Number, o.Status
	d.Delivery, d.Comment, d.Preorder = o.Delivery, o.Comment, o.IsPreorder() && !convert
	if !convert {
		on := o.OrderedOn
		d.OrderedOn = &on
	}
	if !o.NoAmount {
		amount := int64(math.Round(o.Amount))
		d.Amount = &amount
	}
	if o.CustomerID != nil {
		d.SetCustomer(store.Customer{ID: *o.CustomerID, Name: *o.Customer})
	}
	if !o.IsPreorder() {
		d.Own = map[int]int{}
	}
	var missing []string
	for _, it := range o.Items {
		l, err := a.store.Lot(ctx, it.LotID)
		if err != nil {
			missing = append(missing, it.Product)
			continue
		}
		if d.Own != nil {
			d.Own[l.ID] += it.Qty
		}
		d.Items = append(d.Items, order.Item{Lot: l, Qty: it.Qty})
		if left := l.QtyLeft + d.Own[l.ID]; it.Qty > left && !d.Preorder {
			missing = append(missing, fmt.Sprintf("%s · %s: нужно %d, в наличии %d", l.Product, l.Batch, it.Qty, left))
		}
	}
	switch {
	case convert:
		d.Notice = "Укажите сумму и оплату; позиции можно поправить. Дата заказа станет сегодняшней."
	case o.IsPreorder():
		d.Notice = "Правка предзаказа."
	default:
		d.Notice = fmt.Sprintf("Правка заказа: статус и платежи (%s) не меняются. Если сумма станет меньше оплаченного — "+
			"оформите возврат в карточке.", order.Rub(o.Paid))
	}
	if len(missing) > 0 {
		d.Notice += "\n⚠️ Не хватает на складе:\n" + strings.Join(missing, "\n")
	}
	a.openDraft(ctx, s, chatID, d)
}
