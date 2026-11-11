package tg

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	"github.com/go-telegram/bot/models"

	"github.com/Niroloc/vortex-bot/internal/order"
	"github.com/Niroloc/vortex-bot/internal/store"
)

// Клиенты: список «c:list:<стр>», карточка «c:show:<id>:<стр>», правка поля «c:set:<id>:<стр>:<поле>»,
// заказ клиента новым сообщением «c:order:<id заказа>», новый клиент «c:new:<стр>».

const customerOrdersShown = 10

func ccb(text, data string) models.InlineKeyboardButton {
	return models.InlineKeyboardButton{Text: text, CallbackData: "c:" + data}
}

var customerFieldPrompts = []struct{ code, button, question string }{
	{"name", "✏️ Имя", "Имя клиента (как в ВК)"},
	{"phone", "📱 Телефон", "Телефон; «-» — стереть"},
	{"vk", "🔗 ВК", "Ссылка на ВК; «-» — стереть"},
	{"tg", "✈️ Telegram", "Ник в Telegram (@ник или ссылка t.me/…); «-» — стереть"},
	{"note", "📝 Заметка", "Заметка: размер собаки, адрес ПВЗ, предпочтения…; «-» — стереть"},
}

// normalizeTG приводит «https://t.me/nick», «@nick» к «nick».
func normalizeTG(s string) string {
	s = strings.TrimSpace(s)
	for _, p := range []string{"https://", "http://", "t.me/", "@"} {
		s = strings.TrimPrefix(s, p)
	}
	return s
}

func customerLine(c store.CustomerInfo) string {
	if c.Orders == 0 {
		return c.Name + " · без заказов"
	}
	return fmt.Sprintf("%s · %d зак. · %s", c.Name, c.Orders, order.Rub(c.Spent))
}

func (a *App) customerPage(ctx context.Context, page int, notice string) (string, *models.InlineKeyboardMarkup) {
	if page < 0 {
		page = 0
	}
	cs, total, err := a.store.CustomerPage(ctx, page*pageSize, pageSize)
	if err != nil {
		slog.Error("customer page", "err", err)
		return "⚠️ Не удалось получить клиентов", nil
	}
	pages := max(1, (total+pageSize-1)/pageSize)
	if page >= pages {
		return a.customerPage(ctx, pages-1, notice)
	}
	var rows [][]models.InlineKeyboardButton
	for _, c := range cs {
		rows = append(rows, []models.InlineKeyboardButton{ccb(customerLine(c), fmt.Sprintf("show:%d:%d", c.ID, page))})
	}
	var nav []models.InlineKeyboardButton
	if page > 0 {
		nav = append(nav, ccb("◀ Назад", fmt.Sprintf("list:%d", page-1)))
	}
	if page < pages-1 {
		nav = append(nav, ccb("Вперёд ▶", fmt.Sprintf("list:%d", page+1)))
	}
	if nav != nil {
		rows = append(rows, nav)
	}
	rows = append(rows, []models.InlineKeyboardButton{
		switchButton("🔍 Найти", pickCustomerCard+" "), ccb("➕ Новый клиент", fmt.Sprintf("new:%d", page)),
	})
	text := fmt.Sprintf("👥 Клиенты: %d · стр. %d из %d\nНедавно заказывавшие сверху", total, page+1, pages)
	if notice != "" {
		text += "\n\n" + notice
	}
	return text, &models.InlineKeyboardMarkup{InlineKeyboard: rows}
}

func (a *App) sendCustomers(ctx context.Context, chatID int64) {
	text, kb := a.customerPage(ctx, 0, "")
	a.send(ctx, chatID, text, kb)
}

func customerCardText(c store.CustomerInfo, orders []store.OrderSummary, notice string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "👤 %s\n\n", c.Name)
	field := func(label, v string) {
		if v == "" {
			v = "—"
		}
		fmt.Fprintf(&b, "%s: %s\n", label, v)
	}
	field("Телефон", c.Phone)
	field("ВК", c.VK)
	tg := c.TG
	if tg != "" {
		tg = "@" + tg
	}
	field("Telegram", tg)
	field("Заметка", c.Note)
	if c.Orders == 0 {
		b.WriteString("\nЗаказов не было\n")
	} else {
		fmt.Fprintf(&b, "\nЗаказов: %d на %s · последний %s\n", c.Orders, order.Rub(c.Spent), c.LastOrderOn.Format("02.01.2006"))
	}
	if len(orders) == customerOrdersShown {
		fmt.Fprintf(&b, "Ниже последние %d заказов\n", customerOrdersShown)
	}
	if notice != "" {
		fmt.Fprintf(&b, "\n%s\n", notice)
	}
	return b.String()
}

func customerCardKeyboard(c store.CustomerInfo, orders []store.OrderSummary, page int) *models.InlineKeyboardMarkup {
	var rows [][]models.InlineKeyboardButton
	var row []models.InlineKeyboardButton
	for _, f := range customerFieldPrompts {
		if row = append(row, ccb(f.button, fmt.Sprintf("set:%d:%d:%s", c.ID, page, f.code))); len(row) == 3 {
			rows, row = append(rows, row), nil
		}
	}
	if row != nil {
		rows = append(rows, row)
	}
	for _, o := range orders {
		rows = append(rows, []models.InlineKeyboardButton{ccb(
			fmt.Sprintf("%s %s · %s · %s", statusIcon(o.Status), orderName(o), o.OrderedOn.Format("02.01.06"), order.Rub(o.Amount)),
			fmt.Sprintf("order:%d", o.ID))})
	}
	rows = append(rows, []models.InlineKeyboardButton{ccb("← К списку", fmt.Sprintf("list:%d", page))})
	return &models.InlineKeyboardMarkup{InlineKeyboard: rows}
}

// renderCustomer показывает карточку: новым сообщением (msgID == 0) или правкой существующего.
func (a *App) renderCustomer(ctx context.Context, chatID int64, msgID, id, page int, notice string) {
	c, err := a.store.CustomerInfo(ctx, id)
	var orders []store.OrderSummary
	if err == nil {
		orders, err = a.store.CustomerOrders(ctx, id, customerOrdersShown)
	}
	if err != nil {
		slog.Error("customer", "id", id, "err", err)
		text, kb := a.customerPage(ctx, page, "⚠️ Клиент не найден")
		if msgID == 0 {
			a.send(ctx, chatID, text, kb)
		} else {
			a.edit(ctx, chatID, msgID, text, kb)
		}
		return
	}
	text, kb := customerCardText(c, orders, notice), customerCardKeyboard(c, orders, page)
	if msgID == 0 {
		a.send(ctx, chatID, text, kb)
	} else {
		a.edit(ctx, chatID, msgID, text, kb)
	}
}

func (a *App) onCustomerCallback(ctx context.Context, s *session, cq *models.CallbackQuery) {
	a.answerCallback(ctx, cq.ID, "")
	msg := cq.Message.Message
	chatID, msgID := msg.Chat.ID, msg.ID
	cmd, arg, _ := strings.Cut(strings.TrimPrefix(cq.Data, "c:"), ":")
	f := strings.Split(arg, ":")
	num := func(i int) int {
		if i >= len(f) {
			return 0
		}
		n, _ := strconv.Atoi(f[i])
		return n
	}
	switch cmd {
	case "list":
		text, kb := a.customerPage(ctx, num(0), "")
		a.edit(ctx, chatID, msgID, text, kb)
	case "show":
		a.renderCustomer(ctx, chatID, msgID, num(0), num(1), "")
	case "order":
		a.sendOrderCard(ctx, chatID, num(0))
	case "new":
		page, created := num(0), 0
		a.ask(ctx, s, &prompt{question: "Имя нового клиента (как в ВК)",
			apply: func(ctx context.Context, text string) (string, error) {
				id, err := a.store.CreateCustomer(ctx, text)
				var dup *store.ErrCustomerExists
				if errors.As(err, &dup) {
					created = dup.ID
					return "Такой клиент уже есть — открыл его карточку", nil
				}
				if err != nil {
					return "", err
				}
				created = id
				return "✅ Клиент добавлен", nil
			},
			render: func(ctx context.Context, notice string) {
				if created != 0 {
					a.renderCustomer(ctx, chatID, msgID, created, page, notice)
					return
				}
				text, kb := a.customerPage(ctx, page, notice)
				a.edit(ctx, chatID, msgID, text, kb)
			}})
	case "set":
		id, page := num(0), num(1)
		if len(f) < 3 {
			return
		}
		for _, fp := range customerFieldPrompts {
			if fp.code != f[2] {
				continue
			}
			a.ask(ctx, s, &prompt{question: fp.question,
				apply: func(ctx context.Context, text string) (string, error) {
					if text == "-" && fp.code != "name" {
						text = ""
					}
					if fp.code == "tg" {
						text = normalizeTG(text)
					}
					if err := a.store.SetCustomerField(ctx, id, fp.code, text); err != nil {
						var dup *store.ErrCustomerExists
						if errors.As(err, &dup) || errors.Is(err, store.ErrEmptyName) {
							return "", err
						}
						slog.Error("set customer field", "err", err)
						return "", errors.New("не удалось сохранить")
					}
					return "✅ Сохранено", nil
				},
				render: func(ctx context.Context, notice string) { a.renderCustomer(ctx, chatID, msgID, id, page, notice) },
			})
		}
	}
}

// customerCardPicker — поиск клиента для открытия карточки, без пункта «новый клиент».
type customerCardPicker struct{ st *store.Store }

func (p customerCardPicker) Search(ctx context.Context, q string) ([]Option, error) {
	opts, err := customerPicker{p.st}.Search(ctx, q)
	if n := len(opts); n > 0 && opts[n-1].ID == 0 {
		opts = opts[:n-1]
	}
	return opts, err
}
