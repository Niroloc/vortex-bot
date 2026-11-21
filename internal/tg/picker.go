package tg

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	"github.com/go-telegram/bot/models"

	tgbot "github.com/go-telegram/bot"

	"github.com/Niroloc/vortex-bot/internal/order"
	"github.com/Niroloc/vortex-bot/internal/store"
)

// Выбор сущности через inline-режим: кнопка подставляет в поле ввода «@бот <вид> »,
// пользователь печатает запрос, выбранный результат приходит сообщением «/pick <вид> <id> [текст]».
const (
	pickCommand      = "/pick "
	pickCustomer     = "клиент"
	pickCustomerCard = "клиенты"
	pickStockLot     = "лот"
	pickAnyLot       = "диски" // все лоты, включая нулевой остаток, — для предзаказа
	pickLot          = "диск"
	pickOrder        = "заказ"
	pickProduct      = "товар"
	searchLimit      = 20
)

type Option struct {
	Title, Description string
	ID                 int
	Text               string // доп. данные, например имя нового клиента
}

type Picker interface {
	Search(ctx context.Context, q string) ([]Option, error)
}

func parsePick(text string) (kind string, id int, rest string) {
	f := strings.SplitN(strings.TrimPrefix(text, pickCommand), " ", 3)
	if len(f) < 2 {
		return "", 0, ""
	}
	id, _ = strconv.Atoi(f[1])
	if len(f) == 3 {
		rest = f[2]
	}
	return f[0], id, rest
}

func (a *App) onInlineQuery(ctx context.Context, q *models.InlineQuery) {
	kind, query, _ := strings.Cut(strings.TrimSpace(q.Query), " ")
	p, ok := a.pickers[kind]
	if !ok {
		a.answerInline(ctx, q.ID, nil)
		return
	}
	opts, err := p.Search(ctx, strings.TrimSpace(query))
	if err != nil {
		slog.Error("inline search", "kind", kind, "err", err)
	}
	results := make([]models.InlineQueryResult, 0, len(opts))
	for i, o := range opts {
		msg := fmt.Sprintf("%s%s %d", pickCommand, kind, o.ID)
		if o.Text != "" {
			msg += " " + o.Text
		}
		results = append(results, &models.InlineQueryResultArticle{
			ID:                  strconv.Itoa(i),
			Title:               o.Title,
			Description:         o.Description,
			InputMessageContent: &models.InputTextMessageContent{MessageText: msg},
		})
	}
	a.answerInline(ctx, q.ID, results)
}

func (a *App) answerInline(ctx context.Context, id string, results []models.InlineQueryResult) {
	if results == nil {
		results = []models.InlineQueryResult{}
	}
	_, err := a.bot.AnswerInlineQuery(ctx, &tgbot.AnswerInlineQueryParams{
		InlineQueryID: id, Results: results, CacheTime: 1, IsPersonal: true,
	})
	if err != nil {
		slog.Warn("answer inline", "err", err)
	}
}

type customerPicker struct{ st *store.Store }

func (p customerPicker) Search(ctx context.Context, q string) ([]Option, error) {
	cs, err := p.st.SearchCustomers(ctx, q, searchLimit)
	var opts []Option
	exact := false
	for _, c := range cs {
		desc := "заказов не было"
		if c.LastOrderOn != nil {
			desc = fmt.Sprintf("заказов: %d · последний %s", c.Orders, c.LastOrderOn.Format("02.01.2006"))
		}
		opts = append(opts, Option{Title: c.Name, Description: desc, ID: c.ID})
		exact = exact || strings.EqualFold(c.Name, q)
	}
	if q != "" && !exact {
		opts = append(opts, Option{Title: "➕ Новый клиент: " + q, Description: "будет создан при сохранении заказа", Text: q})
	}
	return opts, err
}

type lotPicker struct{ st *store.Store }

func (p lotPicker) Search(ctx context.Context, q string) ([]Option, error) {
	lots, err := p.st.SearchLots(ctx, q, searchLimit)
	opts := make([]Option, 0, len(lots))
	for _, l := range lots {
		opts = append(opts, Option{
			Title:       l.Product + " · " + l.Batch,
			Description: fmt.Sprintf("в наличии %d · себестоимость %s", l.QtyLeft, order.Rub(l.UnitCost)),
			ID:          l.ID,
		})
	}
	return opts, err
}
