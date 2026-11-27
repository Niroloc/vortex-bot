package tg

import (
	"context"
	"log/slog"
	"strings"
	"time"

	tgbot "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"github.com/Niroloc/vortex-bot/internal/report"
)

// Отчёты: «r:<отчёт>» — выбор периода (или сразу файл), «r:<отчёт>:<период>» — файл.

func (a *App) sendReportMenu(ctx context.Context, chatID int64) {
	var row []models.InlineKeyboardButton
	var rows [][]models.InlineKeyboardButton
	for _, r := range report.All {
		if row = append(row, models.InlineKeyboardButton{Text: r.Title, CallbackData: "r:" + r.Code}); len(row) == 3 {
			rows, row = append(rows, row), nil
		}
	}
	if row != nil {
		rows = append(rows, row)
	}
	a.send(ctx, chatID, "📊 Какой отчёт?", &models.InlineKeyboardMarkup{InlineKeyboard: rows})
}

func (a *App) onReportCallback(ctx context.Context, cq *models.CallbackQuery) {
	a.answerCallback(ctx, cq.ID, "")
	msg := cq.Message.Message
	code, periodCode, _ := strings.Cut(strings.TrimPrefix(cq.Data, "r:"), ":")
	r, ok := report.Find(code)
	if !ok {
		return
	}
	now := time.Now().In(a.loc)
	if r.Periodic && periodCode == "" {
		var rows [][]models.InlineKeyboardButton
		for _, p := range report.Periods(now) {
			rows = append(rows, []models.InlineKeyboardButton{{Text: p.Title, CallbackData: "r:" + r.Code + ":" + p.Code}})
		}
		a.edit(ctx, msg.Chat.ID, msg.ID, "📊 "+r.Title+": за какой период?", &models.InlineKeyboardMarkup{InlineKeyboard: rows})
		return
	}
	title := r.Title
	var p report.Period
	if r.Periodic {
		if p, ok = report.FindPeriod(periodCode, now); !ok {
			return
		}
		title += " — " + p.Title
	} else {
		title += " на " + now.Format("02.01.2006")
	}
	a.edit(ctx, msg.Chat.ID, msg.ID, "⏳ "+title, nil)
	buf, err := report.Build(ctx, a.store, r, p)
	if err != nil {
		slog.Error("build report", "report", r.Code, "err", err)
		a.edit(ctx, msg.Chat.ID, msg.ID, "⚠️ Не удалось сформировать отчёт "+title, nil)
		return
	}
	_, err = a.bot.SendDocument(ctx, &tgbot.SendDocumentParams{
		ChatID:      msg.Chat.ID,
		Document:    &models.InputFileUpload{Filename: title + ".xlsx", Data: buf},
		ReplyMarkup: a.menuMarkup(msg.Chat.ID, nil),
	})
	if err != nil {
		slog.Error("send report", "err", err)
		a.edit(ctx, msg.Chat.ID, msg.ID, "⚠️ Не удалось отправить отчёт "+title, nil)
		return
	}
	a.edit(ctx, msg.Chat.ID, msg.ID, "📊 "+title, nil)
}
