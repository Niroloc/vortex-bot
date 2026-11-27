package tg

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/go-telegram/bot/models"

	"github.com/Niroloc/vortex-bot/internal/expense"
	"github.com/Niroloc/vortex-bot/internal/input"
	"github.com/Niroloc/vortex-bot/internal/order"
	"github.com/Niroloc/vortex-bot/internal/store"
)

// Расход: черновик-карточка «e:<поле>[:<значение>]», «e:save», «e:cancel»;
// список движений «e:recent» (новым сообщением), «e:list:<стр>»; запись «e:show|del|delok:<id>:<стр>»,
// «e:setact:<id>:<стр>:<тип>» — страница нужна, чтобы вернуться туда же.

const (
	expenseTitle = "💸 Новый расход"
	pageSize     = 15
)

type expenseCard struct {
	draft  *expense.Draft
	chatID int64
	msgID  int
}

func ecb(text, data string) models.InlineKeyboardButton {
	return models.InlineKeyboardButton{Text: text, CallbackData: "e:" + data}
}

func (a *App) startExpense(ctx context.Context, s *session, chatID int64) {
	if c := s.expense; c != nil {
		a.edit(ctx, c.chatID, c.msgID, c.draft.Text("🗑 Черновик расхода заменён новым", ""), nil)
	}
	d := expense.NewDraft(time.Now().In(a.loc))
	if m := a.send(ctx, chatID, d.Text(expenseTitle, activityHints()), expenseKeyboard(d)); m != nil {
		s.expense = &expenseCard{draft: d, chatID: chatID, msgID: m.ID}
	}
}

func (a *App) renderExpense(ctx context.Context, c *expenseCard, notice string, kb *models.InlineKeyboardMarkup) {
	if kb == nil {
		kb = expenseKeyboard(c.draft)
	}
	if notice == "" && c.draft.Activity == "" {
		notice = activityHints()
	}
	a.edit(ctx, c.chatID, c.msgID, c.draft.Text(expenseTitle, notice), kb)
}

// activityHints — подсказка, куда попадёт расход каждого типа; видна, пока тип не выбран.
func activityHints() string {
	var b strings.Builder
	b.WriteString("Тип расхода определяет, куда он попадёт:\n")
	for _, ac := range expense.Activities {
		fmt.Fprintf(&b, "• %s — %s\n", ac.Label, ac.Hint)
	}
	return b.String()
}

func expenseKeyboard(d *expense.Draft) *models.InlineKeyboardMarkup {
	amount := "💰 Сумма"
	if d.Amount != "" {
		amount = "💰 " + order.Rub(d.AmountV)
	}
	rows := [][]models.InlineKeyboardButton{
		{ecb("📅 Сегодня", "date:today"), ecb("Вчера", "date:yday"), ecb("Другая дата", "date")},
		{ecb(amount, "amount"), ecb("💬 Комментарий", "comment")},
	}
	rows = append(rows, activityRows(d.Activity, func(code string) string { return "act:" + code })...)
	return &models.InlineKeyboardMarkup{InlineKeyboard: append(rows,
		[]models.InlineKeyboardButton{ecb("✅ Сохранить", "save"), ecb("✖️ Отмена", "cancel")},
		[]models.InlineKeyboardButton{ecb("📜 Все расходы", "recent")},
	)}
}

// activityRows — кнопки типов расхода по три в ряд, выбранный отмечен ✓; data — callback без «e:».
func activityRows(current string, data func(code string) string) [][]models.InlineKeyboardButton {
	var rows [][]models.InlineKeyboardButton
	var row []models.InlineKeyboardButton
	for _, ac := range expense.Activities {
		label := ac.Label
		if ac.Code == current {
			label = "✓ " + label
		}
		if row = append(row, ecb(label, data(ac.Code))); len(row) == 3 {
			rows, row = append(rows, row), nil
		}
	}
	if row != nil {
		rows = append(rows, row)
	}
	return rows
}

func (a *App) onExpenseCallback(ctx context.Context, s *session, cq *models.CallbackQuery) {
	a.answerCallback(ctx, cq.ID, "")
	msg := cq.Message.Message
	cmd, arg, _ := strings.Cut(strings.TrimPrefix(cq.Data, "e:"), ":")
	switch cmd { // команды списка работают без черновика
	case "recent":
		text, kb := a.expensePage(ctx, 0)
		a.send(ctx, msg.Chat.ID, text, kb)
		return
	case "list":
		page, _ := strconv.Atoi(arg)
		text, kb := a.expensePage(ctx, page)
		a.edit(ctx, msg.Chat.ID, msg.ID, text, kb)
		return
	case "show", "del", "delok", "setact":
		f := strings.Split(arg, ":")
		if len(f) < 2 {
			return
		}
		id, _ := strconv.Atoi(f[0])
		page, _ := strconv.Atoi(f[1])
		if cmd == "setact" && len(f) == 3 {
			if err := a.store.SetCashActivity(ctx, id, f[2]); err != nil {
				slog.Error("set cash activity", "err", err)
			}
		}
		a.onExpenseItem(ctx, msg.Chat.ID, msg.ID, cmd, id, page)
		return
	}
	c := s.expense
	if c == nil || c.msgID != msg.ID {
		a.edit(ctx, msg.Chat.ID, msg.ID, "Черновик устарел — начните новый расход", nil)
		return
	}
	d := c.draft
	render := func(ctx context.Context, notice string) { a.renderExpense(ctx, c, notice, nil) }
	notice := ""
	switch cmd {
	case "date":
		now := time.Now().In(a.loc)
		switch arg {
		case "today":
			d.On = input.Day(now)
		case "yday":
			d.On = input.Day(now.AddDate(0, 0, -1))
		default:
			a.ask(ctx, s, &prompt{question: "Дата расхода: ДД.ММ или ДД.ММ.ГГГГ", render: render,
				apply: func(ctx context.Context, text string) (string, error) {
					day, err := input.Date(text, time.Now().In(a.loc))
					if err == nil {
						d.On = day
					}
					return "", err
				}})
			return
		}
	case "amount":
		a.ask(ctx, s, &prompt{question: "Сумма расхода, например 11875 или 1234,50", render: render,
			apply: func(_ context.Context, text string) (string, error) { return "", d.SetAmount(text) }})
		return
	case "comment":
		a.ask(ctx, s, &prompt{question: "На что потрачено (материал, литьё, доставка заказа №…, подписка…); «-» — стереть", render: render,
			apply: func(_ context.Context, text string) (string, error) {
				if text == "-" {
					text = ""
				}
				d.Comment = text
				return "", nil
			}})
		return
	case "act":
		d.Activity = arg
	case "cancel":
		a.edit(ctx, c.chatID, c.msgID, d.Text("✖️ Расход отменён", ""), nil)
		s.expense = nil
		return
	case "save":
		if err := d.Validate(); err != nil {
			notice = "⚠️ " + err.Error()
			break
		}
		if _, err := a.store.CreateCashTx(ctx, d.ToNew()); err != nil {
			slog.Error("create cash tx", "err", err)
			notice = "⚠️ Не удалось сохранить расход, подробности в логах"
			break
		}
		a.edit(ctx, c.chatID, c.msgID, d.Text("✅ Расход сохранён", ""), nil)
		s.expense = nil
		return
	}
	render(ctx, notice)
}

func expenseLine(t store.CashTx) string {
	sign := "−"
	if t.Direction == "in" {
		sign = "+"
	}
	line := fmt.Sprintf("%s · %s%s · %s", t.On.Format("02.01"), sign, order.Rub(t.Amount), expense.ActivityLabel(t.Activity))
	if t.Comment != "" {
		line += " · " + t.Comment
	}
	return line
}

// expensePage — страница списка движений вне заказов; page с нуля.
func (a *App) expensePage(ctx context.Context, page int) (string, *models.InlineKeyboardMarkup) {
	if page < 0 {
		page = 0
	}
	txs, total, err := a.store.CashTxPage(ctx, page*pageSize, pageSize)
	if err != nil {
		slog.Error("cash tx page", "err", err)
		return "⚠️ Не удалось получить расходы", nil
	}
	pages := max(1, (total+pageSize-1)/pageSize)
	if page >= pages { // запись удалили, и страница опустела
		return a.expensePage(ctx, pages-1)
	}
	var rows [][]models.InlineKeyboardButton
	for _, t := range txs {
		rows = append(rows, []models.InlineKeyboardButton{ecb(expenseLine(t), fmt.Sprintf("show:%d:%d", t.ID, page))})
	}
	var nav []models.InlineKeyboardButton
	if page > 0 {
		nav = append(nav, ecb("◀ Назад", fmt.Sprintf("list:%d", page-1)))
	}
	if page < pages-1 {
		nav = append(nav, ecb("Вперёд ▶", fmt.Sprintf("list:%d", page+1)))
	}
	if nav != nil {
		rows = append(rows, nav)
	}
	return fmt.Sprintf("📜 Движения вне заказов: %d · стр. %d из %d\nСвежие сверху", total, page+1, pages),
		&models.InlineKeyboardMarkup{InlineKeyboard: rows}
}

func (a *App) onExpenseItem(ctx context.Context, chatID int64, msgID int, cmd string, id, page int) {
	if cmd == "delok" {
		if err := a.store.DeleteCashTx(ctx, id); err != nil {
			slog.Error("delete cash tx", "err", err)
			a.edit(ctx, chatID, msgID, "⚠️ Не удалось удалить", nil)
			return
		}
		text, kb := a.expensePage(ctx, page)
		a.edit(ctx, chatID, msgID, "🗑 Удалено\n\n"+text, kb)
		return
	}
	t, err := a.store.CashTxByID(ctx, id)
	if err != nil {
		text, kb := a.expensePage(ctx, page)
		a.edit(ctx, chatID, msgID, "Запись не найдена — возможно, уже удалена\n\n"+text, kb)
		return
	}
	text := fmt.Sprintf("%s\nТип: %s — %s", expenseLine(t), expense.ActivityLabel(t.Activity), expense.ActivityHint(t.Activity))
	kb := append(activityRows(t.Activity, func(code string) string { return fmt.Sprintf("setact:%d:%d:%s", id, page, code) }),
		[]models.InlineKeyboardButton{ecb("🗑 Удалить", fmt.Sprintf("del:%d:%d", id, page))},
		[]models.InlineKeyboardButton{ecb("← К списку", fmt.Sprintf("list:%d", page))},
	)
	if cmd == "del" {
		text += "\n\nТочно удалить? Запись пропадёт из ОДДС и ОПиУ."
		kb = [][]models.InlineKeyboardButton{{
			ecb("Да, удалить", fmt.Sprintf("delok:%d:%d", id, page)),
			ecb("Нет", fmt.Sprintf("show:%d:%d", id, page)),
		}}
	}
	a.edit(ctx, chatID, msgID, text, &models.InlineKeyboardMarkup{InlineKeyboard: kb})
}
