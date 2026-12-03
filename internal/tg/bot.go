// Package tg — Telegram-интерфейс: меню, inline-поиск, сценарии.
package tg

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	tgbot "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"github.com/Niroloc/vortex-bot/internal/order"
	"github.com/Niroloc/vortex-bot/internal/store"
)

const (
	menuOrder   = "🧾 Новый заказ"
	menuOrders  = "📋 Заказы"
	menuStock   = "📦 Склад"
	menuReports = "📊 Отчёты"
	menuCharts  = "📈 Графики"
	menuBatches = "🏭 Партии"
	menuExpense = "💸 Расход"
	menuClients = "👥 Клиенты"
)

// session — состояние одного пользователя.
type session struct {
	mu     sync.Mutex
	chatID int64 // карточка черновика заказа
	cardID int
	draft  *order.Draft

	prompt  *prompt      // ждём ответ на вопрос бота
	batch   *cardRef     // открытая карточка партии: в неё добавляется товар из inline-поиска
	expense *expenseCard // черновик расхода
	adjust  *adjustCard  // черновик списания / инвентаризации
}

// cardRef — сообщение-карточка сущности id.
type cardRef struct {
	id     int
	chatID int64
	msgID  int
}

// prompt — вопрос, ответ на который придёт следующим текстовым сообщением.
type prompt struct {
	question string
	// apply разбирает и сохраняет ответ; ошибка оставляет вопрос открытым, notice показывается в карточке.
	apply func(ctx context.Context, text string) (notice string, err error)
	// render перерисовывает карточку, к которой относится вопрос.
	render func(ctx context.Context, notice string)
}

func (a *App) ask(ctx context.Context, s *session, p *prompt) {
	s.prompt = p
	p.render(ctx, "✏️ "+p.question)
}

func (a *App) answer(ctx context.Context, s *session, text string) {
	p := s.prompt
	s.prompt = nil
	notice, err := p.apply(ctx, text)
	if err != nil {
		s.prompt = p
		p.render(ctx, "⚠️ "+err.Error()+"\n✏️ "+p.question)
		return
	}
	if s.prompt == nil { // apply мог задать следующий вопрос — тогда карточку уже перерисовал он
		p.render(ctx, notice)
	}
}

type App struct {
	bot      *tgbot.Bot
	store    *store.Store
	loc      *time.Location
	admins   map[int64]bool
	pickers  map[string]Picker
	mu       sync.Mutex
	sessions map[int64]*session
	// sinceMenu — сколько сообщений бот отправил в чат после последнего с меню; нет ключа — меню ещё
	// не отправлялось с запуска. Клиенты Telegram берут клавиатуру из последнего сообщения с ней,
	// и если оно ушло далеко вверх, меню пропадает (особенно после перезапуска приложения).
	sinceMenu map[int64]int
}

// menuRefreshEvery — через сколько сообщений бота меню отправляется заново при нажатии кнопки меню.
const menuRefreshEvery = 10

func New(token string, st *store.Store, admins []int64, loc *time.Location) (*App, error) {
	a := &App{
		store:     st,
		loc:       loc,
		admins:    map[int64]bool{},
		sessions:  map[int64]*session{},
		sinceMenu: map[int64]int{},
		pickers: map[string]Picker{
			pickCustomer:     customerPicker{st},
			pickLot:          lotPicker{st},
			pickOrder:        orderPicker{st},
			pickProduct:      productPicker{st},
			pickCustomerCard: customerCardPicker{st},
			pickStockLot:     stockLotPicker{st},
			pickAnyLot:       stockLotPicker{st},
		},
	}
	for _, id := range admins {
		a.admins[id] = true
	}
	b, err := tgbot.New(token, tgbot.WithDefaultHandler(a.handle))
	if err != nil {
		return nil, err
	}
	a.bot = b
	return a, nil
}

func (a *App) Start(ctx context.Context) {
	// «/start» в списке команд — кнопка «Меню» у поля ввода вернёт клавиатуру одним нажатием
	if _, err := a.bot.SetMyCommands(ctx, &tgbot.SetMyCommandsParams{Commands: []models.BotCommand{
		{Command: "start", Description: "Показать меню"},
	}}); err != nil {
		slog.Warn("set commands", "err", err)
	}
	a.bot.Start(ctx)
}

// menuMarkup — меню, если сообщению не нужна своя клавиатура и чат свой; отмечает, что меню отправлено.
func (a *App) menuMarkup(chatID int64, markup models.ReplyMarkup) models.ReplyMarkup {
	a.mu.Lock()
	defer a.mu.Unlock()
	if markup == nil && a.admins[chatID] {
		a.sinceMenu[chatID] = 0
		return mainMenu()
	}
	if _, isMenu := markup.(*models.ReplyKeyboardMarkup); isMenu {
		a.sinceMenu[chatID] = 0
	} else if n, ok := a.sinceMenu[chatID]; ok {
		a.sinceMenu[chatID] = n + 1
	}
	return markup
}

// refreshMenu заново отправляет меню, если оно давно не приходило или ещё не отправлялось с запуска бота.
func (a *App) refreshMenu(ctx context.Context, chatID int64) {
	a.mu.Lock()
	n, ok := a.sinceMenu[chatID]
	a.mu.Unlock()
	if !ok || n >= menuRefreshEvery {
		a.send(ctx, chatID, "⌨️ Меню", mainMenu())
	}
}

func (a *App) session(userID int64) *session {
	a.mu.Lock()
	defer a.mu.Unlock()
	s, ok := a.sessions[userID]
	if !ok {
		s = &session{}
		a.sessions[userID] = s
	}
	return s
}

func (a *App) handle(ctx context.Context, _ *tgbot.Bot, u *models.Update) {
	switch {
	case u.InlineQuery != nil:
		if a.admins[u.InlineQuery.From.ID] {
			a.onInlineQuery(ctx, u.InlineQuery)
		} else {
			a.answerInline(ctx, u.InlineQuery.ID, nil)
		}
	case u.CallbackQuery != nil:
		cq := u.CallbackQuery
		if !a.admins[cq.From.ID] || cq.Message.Message == nil {
			a.answerCallback(ctx, cq.ID, "Нет доступа")
			return
		}
		s := a.session(cq.From.ID)
		s.mu.Lock()
		defer s.mu.Unlock()
		prefix, _, _ := strings.Cut(cq.Data, ":")
		switch prefix {
		case "o":
			a.onOrderCallback(ctx, s, cq)
		case "v":
			a.onViewCallback(ctx, s, cq)
		case "r":
			a.onReportCallback(ctx, cq)
		case "g":
			a.onChartCallback(ctx, cq)
		case "b":
			a.onBatchCallback(ctx, s, cq)
		case "e":
			a.onExpenseCallback(ctx, s, cq)
		case "s":
			a.onStockCallback(ctx, s, cq)
		case "c":
			a.onCustomerCallback(ctx, s, cq)
		default:
			a.answerCallback(ctx, cq.ID, "")
		}
	case u.Message != nil && u.Message.From != nil:
		m := u.Message
		if !a.admins[m.From.ID] {
			a.send(ctx, m.Chat.ID, fmt.Sprintf("Нет доступа. Ваш Telegram id: %d", m.From.ID), nil)
			return
		}
		s := a.session(m.From.ID)
		s.mu.Lock()
		defer s.mu.Unlock()
		a.onMessage(ctx, s, m)
	}
}

func (a *App) onMessage(ctx context.Context, s *session, m *models.Message) {
	text := strings.TrimSpace(m.Text)
	switch text {
	case menuOrder, menuOrders, menuStock, menuReports, menuCharts, menuBatches, menuExpense, menuClients:
		s.prompt = nil
		a.refreshMenu(ctx, m.Chat.ID)
	}
	switch {
	case text == menuOrder:
		a.startOrder(ctx, s, m.Chat.ID)
	case text == menuOrders:
		a.sendOpenOrders(ctx, m.Chat.ID)
	case text == menuStock:
		a.showStock(ctx, m.Chat.ID)
	case text == menuReports:
		a.sendReportMenu(ctx, m.Chat.ID)
	case text == menuCharts:
		a.sendChartMenu(ctx, m.Chat.ID)
	case text == menuBatches:
		a.sendBatches(ctx, m.Chat.ID)
	case text == menuClients:
		a.sendCustomers(ctx, m.Chat.ID)
	case text == menuExpense:
		a.startExpense(ctx, s, m.Chat.ID)
	case text == "/start" || strings.HasPrefix(text, "/start "):
		s.prompt = nil
		a.send(ctx, m.Chat.ID, "Выберите действие в меню", mainMenu())
	case strings.HasPrefix(text, pickCommand):
		a.deleteMessage(ctx, m)
		kind, id, rest := parsePick(text)
		switch kind {
		case pickOrder:
			a.sendOrderCard(ctx, m.Chat.ID, id)
		case pickCustomerCard:
			a.renderCustomer(ctx, m.Chat.ID, 0, id, 0, "")
		case pickStockLot:
			a.onAdjustPick(ctx, s, id)
		case pickProduct:
			a.onProductPick(ctx, s, id, rest)
		default:
			a.onOrderPick(ctx, s, kind, id, rest)
		}
	case s.prompt != nil:
		a.deleteMessage(ctx, m)
		a.answer(ctx, s, text)
	case s.draft != nil && s.draft.WaitsInput():
		a.deleteMessage(ctx, m)
		a.onOrderInput(ctx, s, text)
	default:
		a.send(ctx, m.Chat.ID, "Выберите действие в меню", mainMenu())
	}
}

func mainMenu() *models.ReplyKeyboardMarkup {
	return &models.ReplyKeyboardMarkup{
		Keyboard: [][]models.KeyboardButton{
			{{Text: menuOrder}, {Text: menuOrders}, {Text: menuExpense}},
			{{Text: menuStock}, {Text: menuBatches}, {Text: menuClients}},
			{{Text: menuReports}, {Text: menuCharts}},
		},
		ResizeKeyboard: true,
		IsPersistent:   true,
	}
}

func (a *App) showStock(ctx context.Context, chatID int64) {
	lots, err := a.store.Stock(ctx)
	if err != nil {
		slog.Error("stock", "err", err)
		a.send(ctx, chatID, "Не удалось получить остатки", nil)
		return
	}
	var b strings.Builder
	b.WriteString("Остатки:\n")
	total, value := 0, 0.0
	for _, l := range lots {
		v := float64(l.QtyLeft) * l.UnitCost
		fmt.Fprintf(&b, "%s · %s — %d шт · %s\n", l.Product, l.Batch, l.QtyLeft, order.Rub(v))
		total, value = total+l.QtyLeft, value+v
	}
	fmt.Fprintf(&b, "\nВсего %d шт. на %s по себестоимости", total, order.Rub(value))
	a.send(ctx, chatID, b.String(), stockKeyboard())
}

// --- обёртки над API: ошибки логируем, сценарии от них не ветвятся ---

func (a *App) send(ctx context.Context, chatID int64, text string, markup models.ReplyMarkup) *models.Message {
	m, err := a.bot.SendMessage(ctx, &tgbot.SendMessageParams{ChatID: chatID, Text: text, ReplyMarkup: a.menuMarkup(chatID, markup)})
	if err != nil {
		slog.Error("send message", "err", err)
	}
	return m
}

// sendHTML / editHTML — то же с разметкой HTML (<b>, <i>, <code>); пользовательский текст экранировать.
func (a *App) sendHTML(ctx context.Context, chatID int64, text string, markup models.ReplyMarkup) *models.Message {
	m, err := a.bot.SendMessage(ctx, &tgbot.SendMessageParams{ChatID: chatID, Text: text, ParseMode: models.ParseModeHTML,
		ReplyMarkup: a.menuMarkup(chatID, markup)})
	if err != nil {
		slog.Error("send message", "err", err)
	}
	return m
}

func (a *App) editHTML(ctx context.Context, chatID int64, msgID int, text string, markup models.ReplyMarkup) {
	_, err := a.bot.EditMessageText(ctx, &tgbot.EditMessageTextParams{
		ChatID: chatID, MessageID: msgID, Text: text, ParseMode: models.ParseModeHTML, ReplyMarkup: markup,
	})
	if err != nil && !strings.Contains(err.Error(), "message is not modified") {
		slog.Error("edit message", "err", err)
	}
}

func (a *App) edit(ctx context.Context, chatID int64, msgID int, text string, markup models.ReplyMarkup) {
	_, err := a.bot.EditMessageText(ctx, &tgbot.EditMessageTextParams{
		ChatID: chatID, MessageID: msgID, Text: text, ReplyMarkup: markup,
	})
	if err != nil && !strings.Contains(err.Error(), "message is not modified") {
		slog.Error("edit message", "err", err)
	}
}

func (a *App) deleteMessage(ctx context.Context, m *models.Message) {
	if _, err := a.bot.DeleteMessage(ctx, &tgbot.DeleteMessageParams{ChatID: m.Chat.ID, MessageID: m.ID}); err != nil {
		slog.Warn("delete message", "err", err)
	}
}

func (a *App) answerCallback(ctx context.Context, id, text string) {
	if _, err := a.bot.AnswerCallbackQuery(ctx, &tgbot.AnswerCallbackQueryParams{CallbackQueryID: id, Text: text}); err != nil {
		slog.Warn("answer callback", "err", err)
	}
}
