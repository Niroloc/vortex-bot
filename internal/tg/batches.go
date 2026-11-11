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

	"github.com/Niroloc/vortex-bot/internal/input"
	"github.com/Niroloc/vortex-bot/internal/order"
	"github.com/Niroloc/vortex-bot/internal/store"
)

// Партии: «b:list», «b:new», «b:<id>», «b:<id>:name|cost|date», «b:<id>:lot:<lotID>».
// Товар в партию добавляется inline-поиском «товар» в открытую карточку (session.batch).

func batchCb(text string, id int, cmd string) models.InlineKeyboardButton {
	data := fmt.Sprintf("b:%d", id)
	if cmd != "" {
		data += ":" + cmd
	}
	return models.InlineKeyboardButton{Text: text, CallbackData: data}
}

func (a *App) batchList(ctx context.Context) (string, *models.InlineKeyboardMarkup) {
	rows := [][]models.InlineKeyboardButton{{{Text: "➕ Новая партия", CallbackData: "b:new"}}}
	batches, err := a.store.Batches(ctx)
	if err != nil {
		slog.Error("batches", "err", err)
		return "⚠️ Не удалось получить партии", &models.InlineKeyboardMarkup{InlineKeyboard: rows}
	}
	for _, b := range batches {
		rows = append(rows, []models.InlineKeyboardButton{batchCb(
			fmt.Sprintf("%s · %s · остаток %d из %d", b.Name, order.Rub(b.Cost), b.QtyLeft, b.QtyProduced), b.ID, "")})
	}
	return fmt.Sprintf("🏭 Партии: %d", len(batches)), &models.InlineKeyboardMarkup{InlineKeyboard: rows}
}

func (a *App) sendBatches(ctx context.Context, chatID int64) {
	text, kb := a.batchList(ctx)
	a.send(ctx, chatID, text, kb)
}

func (a *App) batchCardText(ctx context.Context, b store.BatchDetail, notice string) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "🏭 Партия %s\n\n", b.Name)
	date := "—"
	if b.ProducedOn != nil {
		date = b.ProducedOn.Format("02.01.2006")
	}
	fmt.Fprintf(&sb, "Дата: %s\nСтоимость: %s", date, order.Rub(b.Cost))
	if b.QtyProduced > 0 {
		unit := strings.Replace(fmt.Sprintf("%.2f", b.Cost/float64(b.QtyProduced)), ".", ",", 1)
		fmt.Fprintf(&sb, " · дисков %d · себестоимость диска ≈ %s ₽", b.QtyProduced, unit)
	}
	sb.WriteString("\n\n")
	if len(b.Lots) == 0 {
		sb.WriteString("Товаров пока нет — добавьте кнопкой «➕ Товар»\n")
	}
	for i, l := range b.Lots {
		fmt.Fprintf(&sb, "%d. %s — выпущено %d, ушло %d, остаток %d\n", i+1, l.Product, l.Produced, l.Sold-l.Adjusted, l.Left)
	}
	if v, err := a.store.UnallocatedProduction(ctx); err == nil {
		fmt.Fprintf(&sb, "\nНе разнесено по партиям: %s\n", order.Rub(v))
	}
	sb.WriteString("ℹ️ Стоимость и выпуск пересчитывают себестоимость всех продаж партии.\n")
	if notice != "" {
		fmt.Fprintf(&sb, "\n%s\n", notice)
	}
	return sb.String()
}

func batchKeyboard(b store.BatchDetail) *models.InlineKeyboardMarkup {
	rows := [][]models.InlineKeyboardButton{
		{batchCb("✏️ Название", b.ID, "name"), batchCb("💰 Стоимость", b.ID, "cost"), batchCb("📅 Дата", b.ID, "date")},
		{switchButton("➕ Товар", pickProduct+" ")},
	}
	var row []models.InlineKeyboardButton
	for i, l := range b.Lots {
		if row = append(row, batchCb(fmt.Sprintf("✏️ %d", i+1), b.ID, fmt.Sprintf("lot:%d", l.ID))); len(row) == 5 {
			rows, row = append(rows, row), nil
		}
	}
	if row != nil {
		rows = append(rows, row)
	}
	rows = append(rows, []models.InlineKeyboardButton{{Text: "← Партии", CallbackData: "b:list"}})
	return &models.InlineKeyboardMarkup{InlineKeyboard: rows}
}

// renderBatch перерисовывает карточку партии и запоминает её как открытую.
func (a *App) renderBatch(ctx context.Context, s *session, ref cardRef, notice string) {
	b, err := a.store.Batch(ctx, ref.id)
	if err != nil {
		slog.Error("batch", "id", ref.id, "err", err)
		a.edit(ctx, ref.chatID, ref.msgID, "⚠️ Партия не найдена", nil)
		return
	}
	s.batch = &ref
	a.edit(ctx, ref.chatID, ref.msgID, a.batchCardText(ctx, b, notice), batchKeyboard(b))
}

func (a *App) onBatchCallback(ctx context.Context, s *session, cq *models.CallbackQuery) {
	a.answerCallback(ctx, cq.ID, "")
	msg := cq.Message.Message
	parts := strings.SplitN(strings.TrimPrefix(cq.Data, "b:"), ":", 3)
	switch parts[0] {
	case "list":
		text, kb := a.batchList(ctx)
		a.edit(ctx, msg.Chat.ID, msg.ID, text, kb)
		return
	case "new":
		a.newBatch(ctx, s, msg.Chat.ID, msg.ID)
		return
	}
	id, err := strconv.Atoi(parts[0])
	if err != nil {
		return
	}
	ref := cardRef{id: id, chatID: msg.Chat.ID, msgID: msg.ID}
	render := func(ctx context.Context, notice string) { a.renderBatch(ctx, s, ref, notice) }
	cmd := ""
	if len(parts) > 1 {
		cmd = parts[1]
	}
	switch cmd {
	case "name":
		a.ask(ctx, s, &prompt{question: "Новое название партии", render: render,
			apply: func(ctx context.Context, text string) (string, error) {
				if text == "" {
					return "", errors.New("название не может быть пустым")
				}
				return "✏️ Название сохранено", a.store.SetBatchName(ctx, id, text)
			}})
	case "cost":
		a.ask(ctx, s, &prompt{question: "Стоимость партии целиком, например 48000", render: render,
			apply: func(ctx context.Context, text string) (string, error) {
				dec, _, err := input.Money(text)
				if err != nil {
					return "", err
				}
				return "💰 Стоимость сохранена", a.store.SetBatchCost(ctx, id, dec)
			}})
	case "date":
		a.ask(ctx, s, &prompt{question: "Дата партии: ДД.ММ или ДД.ММ.ГГГГ", render: render,
			apply: func(ctx context.Context, text string) (string, error) {
				d, err := input.Date(text, time.Now().In(a.loc))
				if err != nil {
					return "", err
				}
				return "📅 Дата сохранена", a.store.SetBatchDate(ctx, id, d)
			}})
	case "lot":
		if len(parts) < 3 {
			return
		}
		lotID, _ := strconv.Atoi(parts[2])
		a.ask(ctx, s, &prompt{question: "Сколько дисков выпущено в этом лоте? 0 — удалить лот без продаж", render: render,
			apply: func(ctx context.Context, text string) (string, error) {
				qty, err := strconv.Atoi(strings.TrimSpace(text))
				if err != nil || qty < 0 {
					return "", errors.New("нужно целое число, 0 или больше")
				}
				return "✏️ Выпуск сохранён", a.store.SetLotQty(ctx, lotID, qty)
			}})
	default:
		render(ctx, "")
	}
}

// newBatch спрашивает название, затем стоимость, создаёт партию и открывает её карточку в том же сообщении.
func (a *App) newBatch(ctx context.Context, s *session, chatID int64, msgID int) {
	var name string
	var created *cardRef
	render := func(ctx context.Context, notice string) {
		if created != nil {
			a.renderBatch(ctx, s, *created, notice)
			return
		}
		text := "🏭 Новая партия"
		if name != "" {
			text += "\nНазвание: " + name
		}
		a.edit(ctx, chatID, msgID, text+"\n\n"+notice, &models.InlineKeyboardMarkup{
			InlineKeyboard: [][]models.InlineKeyboardButton{{{Text: "← Партии", CallbackData: "b:list"}}}})
	}
	var askName *prompt
	askCost := &prompt{question: "Стоимость партии целиком, например 48000; 0 — указать позже", render: render,
		apply: func(ctx context.Context, text string) (string, error) {
			dec, _, err := input.Money(text)
			if err != nil {
				return "", err
			}
			id, err := a.store.CreateBatch(ctx, name, dec, input.Day(time.Now().In(a.loc)))
			if errors.Is(err, store.ErrDuplicate) { // возвращаемся к вопросу о названии
				dup := name
				name, s.prompt = "", askName
				render(ctx, fmt.Sprintf("⚠️ Партия «%s» уже есть\n✏️ %s", dup, askName.question))
				return "", nil
			}
			if err != nil {
				return "", err
			}
			created = &cardRef{id: id, chatID: chatID, msgID: msgID}
			return "✅ Партия создана — добавьте товары кнопкой «➕ Товар»", nil
		}}
	askName = &prompt{question: "Название новой партии", render: render,
		apply: func(ctx context.Context, text string) (string, error) {
			if text == "" {
				return "", errors.New("название не может быть пустым")
			}
			name = text
			a.ask(ctx, s, askCost)
			return "", nil
		}}
	a.ask(ctx, s, askName)
}

func (a *App) onProductPick(ctx context.Context, s *session, productID int, newName string) {
	if s.batch == nil {
		return
	}
	ref := *s.batch
	name := newName
	if productID != 0 {
		p, err := a.store.Product(ctx, productID)
		if err != nil {
			a.renderBatch(ctx, s, ref, "⚠️ Товар не найден")
			return
		}
		name = p.Name
	}
	a.ask(ctx, s, &prompt{
		question: fmt.Sprintf("Сколько дисков «%s» выпущено в партии?", name),
		render:   func(ctx context.Context, notice string) { a.renderBatch(ctx, s, ref, notice) },
		apply: func(ctx context.Context, text string) (string, error) {
			qty, err := strconv.Atoi(strings.TrimSpace(text))
			if err != nil || qty <= 0 {
				return "", errors.New("нужно целое положительное число")
			}
			return "➕ Товар добавлен", a.store.AddLot(ctx, ref.id, productID, newName, qty)
		},
	})
}

type productPicker struct{ st *store.Store }

func (p productPicker) Search(ctx context.Context, q string) ([]Option, error) {
	products, err := p.st.SearchProducts(ctx, q, searchLimit)
	opts := make([]Option, 0, len(products)+1)
	exact := false
	for _, pr := range products {
		opts = append(opts, Option{Title: pr.Name, ID: pr.ID})
		exact = exact || strings.EqualFold(pr.Name, q)
	}
	if q != "" && !exact {
		opts = append(opts, Option{Title: "➕ Новый товар: " + q, Description: "будет создан вместе с лотом", Text: q})
	}
	return opts, err
}
