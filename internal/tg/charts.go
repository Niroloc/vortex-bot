package tg

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	tgbot "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"github.com/Niroloc/vortex-bot/internal/chart"
	"github.com/Niroloc/vortex-bot/internal/order"
	"github.com/Niroloc/vortex-bot/internal/report"
)

// Графики: «g:<график>» — выбор периода, «g:<график>:<период>» — картинка.

func (a *App) sendChartMenu(ctx context.Context, chatID int64) {
	var row []models.InlineKeyboardButton
	for _, c := range chart.All {
		row = append(row, models.InlineKeyboardButton{Text: c.Title, CallbackData: "g:" + c.Code})
	}
	a.send(ctx, chatID, "📈 Какой график?", &models.InlineKeyboardMarkup{InlineKeyboard: [][]models.InlineKeyboardButton{row}})
}

func (a *App) onChartCallback(ctx context.Context, cq *models.CallbackQuery) {
	a.answerCallback(ctx, cq.ID, "")
	msg := cq.Message.Message
	code, periodCode, _ := strings.Cut(strings.TrimPrefix(cq.Data, "g:"), ":")
	c, ok := chart.Find(code)
	if !ok {
		return
	}
	now := time.Now().In(a.loc)
	if periodCode == "" {
		var rows [][]models.InlineKeyboardButton
		for _, p := range report.Periods(now) {
			rows = append(rows, []models.InlineKeyboardButton{{Text: p.Title, CallbackData: "g:" + c.Code + ":" + p.Code}})
		}
		a.edit(ctx, msg.Chat.ID, msg.ID, "📈 "+c.Title+": за какой период?", &models.InlineKeyboardMarkup{InlineKeyboard: rows})
		return
	}
	p, ok := report.FindPeriod(periodCode, now)
	if !ok {
		return
	}
	title := c.Title + " — " + p.Title
	a.edit(ctx, msg.Chat.ID, msg.ID, "⏳ "+title, nil)
	png, last, err := chart.Render(ctx, a.store, c, p)
	switch {
	case errors.Is(err, chart.ErrNoData):
		a.edit(ctx, msg.Chat.ID, msg.ID, "📈 "+title+": нет данных", nil)
		return
	case err != nil:
		slog.Error("render chart", "chart", c.Code, "err", err)
		a.edit(ctx, msg.Chat.ID, msg.ID, "⚠️ Не удалось построить график "+title, nil)
		return
	}
	_, err = a.bot.SendPhoto(ctx, &tgbot.SendPhotoParams{
		ChatID:      msg.Chat.ID,
		Photo:       &models.InputFileUpload{Filename: c.Code + ".png", Data: bytes.NewReader(png)},
		Caption:     title + "\nИтог: " + order.Rub(last) + "\n\n" + c.Note,
		ReplyMarkup: a.menuMarkup(msg.Chat.ID, nil),
	})
	if err != nil {
		slog.Error("send chart", "err", err)
		a.edit(ctx, msg.Chat.ID, msg.ID, "⚠️ Не удалось отправить график "+title, nil)
		return
	}
	a.edit(ctx, msg.Chat.ID, msg.ID, "📈 "+title, nil)
}
