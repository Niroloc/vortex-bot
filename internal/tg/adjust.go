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

	"github.com/Niroloc/vortex-bot/internal/adjust"
	"github.com/Niroloc/vortex-bot/internal/input"
	"github.com/Niroloc/vortex-bot/internal/order"
	"github.com/Niroloc/vortex-bot/internal/store"
)

// Корректировки склада (prefix «s:»): черновик «s:new:<причина>», «s:date[:today|yday]», «s:qty», «s:note»,
// «s:save», «s:cancel»; диск выбирается inline-поиском «лот». История «s:list:<стр>» (из «📦 Склад» — новым
// сообщением «s:history»), запись «s:show|del|delok:<id>:<стр>».

type adjustCard struct {
	draft  *adjust.Draft
	chatID int64
	msgID  int
}

func scb(text, data string) models.InlineKeyboardButton {
	return models.InlineKeyboardButton{Text: text, CallbackData: "s:" + data}
}

func stockKeyboard() *models.InlineKeyboardMarkup {
	return &models.InlineKeyboardMarkup{InlineKeyboard: [][]models.InlineKeyboardButton{
		{scb("➖ Списание", "new:"+adjust.WriteOff), scb("📋 Инвентаризация", "new:"+adjust.Inventory)},
		{scb("📜 Корректировки", "history")},
	}}
}

func adjustKeyboard(d *adjust.Draft) *models.InlineKeyboardMarkup {
	lot := "🔍 Выбрать диск"
	if d.Lot != nil {
		lot = "🔍 Другой диск"
	}
	qty := "🔢 Количество"
	if d.Reason == adjust.Inventory {
		qty = "🔢 По факту"
	}
	return &models.InlineKeyboardMarkup{InlineKeyboard: [][]models.InlineKeyboardButton{
		{switchButton(lot, pickStockLot+" ")},
		{scb("📅 Сегодня", "date:today"), scb("Вчера", "date:yday"), scb("Другая дата", "date")},
		{scb(qty, "qty"), scb("💬 Комментарий", "note")},
		{scb("✅ Сохранить", "save"), scb("✖️ Отмена", "cancel")},
	}}
}

func (a *App) renderAdjust(ctx context.Context, c *adjustCard, notice string) {
	a.edit(ctx, c.chatID, c.msgID, c.draft.Text(notice), adjustKeyboard(c.draft))
}

func (a *App) startAdjust(ctx context.Context, s *session, chatID int64, reason string) {
	if c := s.adjust; c != nil {
		a.edit(ctx, c.chatID, c.msgID, c.draft.Text("🗑 Черновик заменён новым"), nil)
	}
	d := adjust.NewDraft(reason, time.Now().In(a.loc))
	if m := a.send(ctx, chatID, d.Text(""), adjustKeyboard(d)); m != nil {
		s.adjust = &adjustCard{draft: d, chatID: chatID, msgID: m.ID}
	}
}

func (a *App) onAdjustPick(ctx context.Context, s *session, lotID int) {
	c := s.adjust
	if c == nil {
		return
	}
	l, err := a.store.Lot(ctx, lotID)
	if err != nil {
		a.renderAdjust(ctx, c, "⚠️ Лот не найден")
		return
	}
	c.draft.Lot = &l
	a.renderAdjust(ctx, c, "")
}

func (a *App) onStockCallback(ctx context.Context, s *session, cq *models.CallbackQuery) {
	a.answerCallback(ctx, cq.ID, "")
	msg := cq.Message.Message
	cmd, arg, _ := strings.Cut(strings.TrimPrefix(cq.Data, "s:"), ":")
	switch cmd { // команды без черновика
	case "new":
		a.startAdjust(ctx, s, msg.Chat.ID, arg)
		return
	case "history":
		text, kb := a.adjustPage(ctx, 0)
		a.send(ctx, msg.Chat.ID, text, kb)
		return
	case "list":
		page, _ := strconv.Atoi(arg)
		text, kb := a.adjustPage(ctx, page)
		a.edit(ctx, msg.Chat.ID, msg.ID, text, kb)
		return
	case "show", "del", "delok":
		f := strings.Split(arg, ":")
		if len(f) < 2 {
			return
		}
		id, _ := strconv.Atoi(f[0])
		page, _ := strconv.Atoi(f[1])
		a.onAdjustItem(ctx, msg.Chat.ID, msg.ID, cmd, id, page)
		return
	}
	c := s.adjust
	if c == nil || c.msgID != msg.ID {
		a.edit(ctx, msg.Chat.ID, msg.ID, "Черновик устарел — начните заново из «📦 Склад»", nil)
		return
	}
	d := c.draft
	render := func(ctx context.Context, notice string) { a.renderAdjust(ctx, c, notice) }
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
			a.ask(ctx, s, &prompt{question: "Дата: ДД.ММ или ДД.ММ.ГГГГ", render: render,
				apply: func(ctx context.Context, text string) (string, error) {
					day, err := input.Date(text, time.Now().In(a.loc))
					if err == nil {
						d.On = day
					}
					return "", err
				}})
			return
		}
	case "qty":
		a.ask(ctx, s, &prompt{question: d.QtyQuestion(), render: render,
			apply: func(_ context.Context, text string) (string, error) { return "", d.SetQty(text) }})
		return
	case "note":
		a.ask(ctx, s, &prompt{question: "Комментарий: брак, потерян, отдан на тест, пересчёт…; «-» — стереть", render: render,
			apply: func(_ context.Context, text string) (string, error) {
				if text == "-" {
					text = ""
				}
				d.Note = text
				return "", nil
			}})
		return
	case "cancel":
		a.edit(ctx, c.chatID, c.msgID, d.Text("✖️ Отменено"), nil)
		s.adjust = nil
		return
	case "save":
		if err := d.Validate(); err != nil {
			notice = "⚠️ " + err.Error()
			break
		}
		var err error
		delta, _ := d.Delta()
		if d.Reason == adjust.Inventory {
			delta, err = a.store.Inventory(ctx, d.Lot.ID, d.On, *d.Qty, d.Note)
		} else {
			err = a.store.WriteOff(ctx, d.Lot.ID, d.On, *d.Qty, d.Note)
		}
		var noStock *store.ErrNoStock
		switch {
		case errors.As(err, &noStock):
			d.Lot = &noStock.Lot // остаток успел измениться
			notice = "⚠️ " + err.Error()
		case errors.Is(err, store.ErrNoDifference):
			notice = "Остаток уже совпадает с учётом — записывать нечего"
		case err != nil:
			slog.Error("stock adjustment", "err", err)
			notice = "⚠️ Не удалось сохранить, подробности в логах"
		default:
			a.edit(ctx, c.chatID, c.msgID, d.Text(fmt.Sprintf("✅ Сохранено: остаток %s шт", adjust.Signed(delta))), nil)
			s.adjust = nil
			return
		}
	}
	render(ctx, notice)
}

func adjustLine(t store.Adjustment) string {
	line := fmt.Sprintf("%s · %s · %s · %s · %s", t.On.Format("02.01"), adjust.Signed(t.Qty), t.Product, t.Batch,
		adjust.ReasonLabel(t.Reason))
	if t.Note != "" {
		line += " · " + t.Note
	}
	return line
}

func (a *App) adjustPage(ctx context.Context, page int) (string, *models.InlineKeyboardMarkup) {
	if page < 0 {
		page = 0
	}
	as, total, err := a.store.AdjustmentPage(ctx, page*pageSize, pageSize)
	if err != nil {
		slog.Error("adjustment page", "err", err)
		return "⚠️ Не удалось получить корректировки", nil
	}
	if total == 0 {
		return "📜 Корректировок склада пока нет", nil
	}
	pages := max(1, (total+pageSize-1)/pageSize)
	if page >= pages {
		return a.adjustPage(ctx, pages-1)
	}
	var rows [][]models.InlineKeyboardButton
	for _, t := range as {
		rows = append(rows, []models.InlineKeyboardButton{scb(adjustLine(t), fmt.Sprintf("show:%d:%d", t.ID, page))})
	}
	var nav []models.InlineKeyboardButton
	if page > 0 {
		nav = append(nav, scb("◀ Назад", fmt.Sprintf("list:%d", page-1)))
	}
	if page < pages-1 {
		nav = append(nav, scb("Вперёд ▶", fmt.Sprintf("list:%d", page+1)))
	}
	if nav != nil {
		rows = append(rows, nav)
	}
	return fmt.Sprintf("📜 Корректировки склада: %d · стр. %d из %d\nСвежие сверху", total, page+1, pages),
		&models.InlineKeyboardMarkup{InlineKeyboard: rows}
}

func (a *App) onAdjustItem(ctx context.Context, chatID int64, msgID int, cmd string, id, page int) {
	if cmd == "delok" {
		err := a.store.DeleteAdjustment(ctx, id)
		var noStock *store.ErrNoStock
		switch {
		case errors.As(err, &noStock):
			a.onAdjustItem(ctx, chatID, msgID, "blocked", id, page)
			return
		case err != nil:
			slog.Error("delete adjustment", "err", err)
			a.edit(ctx, chatID, msgID, "⚠️ Не удалось удалить", nil)
			return
		}
		text, kb := a.adjustPage(ctx, page)
		a.edit(ctx, chatID, msgID, "🗑 Удалено\n\n"+text, kb)
		return
	}
	t, err := a.store.AdjustmentByID(ctx, id)
	if err != nil {
		text, kb := a.adjustPage(ctx, page)
		a.edit(ctx, chatID, msgID, "Запись не найдена — возможно, уже удалена\n\n"+text, kb)
		return
	}
	text := fmt.Sprintf("%s\n%s шт · %s по себестоимости", adjustLine(t), adjust.Signed(t.Qty),
		order.Rub(float64(t.Qty)*t.UnitCost))
	kb := [][]models.InlineKeyboardButton{
		{scb("🗑 Удалить", fmt.Sprintf("del:%d:%d", id, page))},
		{scb("← К списку", fmt.Sprintf("list:%d", page))},
	}
	switch cmd {
	case "del":
		text += "\n\nТочно удалить? Остаток и ОПиУ пересчитаются."
		kb = [][]models.InlineKeyboardButton{{
			scb("Да, удалить", fmt.Sprintf("delok:%d:%d", id, page)),
			scb("Нет", fmt.Sprintf("show:%d:%d", id, page)),
		}}
	case "blocked":
		text += "\n\n⚠️ Нельзя удалить: оприходованные диски уже ушли, остаток стал бы отрицательным."
	}
	a.edit(ctx, chatID, msgID, text, &models.InlineKeyboardMarkup{InlineKeyboard: kb})
}

// stockLotPicker — все лоты, включая нулевой остаток.
type stockLotPicker struct{ st *store.Store }

func (p stockLotPicker) Search(ctx context.Context, q string) ([]Option, error) {
	lots, err := p.st.SearchAllLots(ctx, q, searchLimit)
	opts := make([]Option, 0, len(lots))
	for _, l := range lots {
		opts = append(opts, Option{
			Title:       l.Product + " · " + l.Batch,
			Description: fmt.Sprintf("по учёту %d · себестоимость %s", l.QtyLeft, order.Rub(l.UnitCost)),
			ID:          l.ID,
		})
	}
	return opts, err
}
