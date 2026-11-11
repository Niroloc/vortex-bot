package store

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type CashTx struct {
	ID        int
	On        time.Time
	Direction string
	Activity  string
	Amount    float64
	Comment   string
}

// NewCashTx — движение денег вне заказов. Amount — десятичная строка, например «1234.50».
type NewCashTx struct {
	On                  time.Time
	Direction, Activity string
	Amount              string
	Comment             string
}

func (s *Store) CreateCashTx(ctx context.Context, t NewCashTx) (int, error) {
	var comment *string
	if c := strings.TrimSpace(t.Comment); c != "" {
		comment = &c
	}
	var id int
	err := s.pool.QueryRow(ctx, `
		INSERT INTO cash_tx (tx_on, direction, activity, amount, comment)
		VALUES ($1, $2, $3, $4::numeric, $5) RETURNING id`,
		t.On, t.Direction, t.Activity, t.Amount, comment).Scan(&id)
	return id, err
}

const cashColumns = `id, tx_on, direction::text, activity::text, amount::float8, COALESCE(comment, '')`

func scanCash(r pgx.Row) (CashTx, error) {
	var t CashTx
	return t, r.Scan(&t.ID, &t.On, &t.Direction, &t.Activity, &t.Amount, &t.Comment)
}

// RecentCashTx — последние движения: свежие по дате, при равной дате — последние введённые.
func (s *Store) RecentCashTx(ctx context.Context, limit int) ([]CashTx, error) {
	txs, _, err := s.CashTxPage(ctx, 0, limit)
	return txs, err
}

// CashTxPage — страница движений в том же порядке и общее их число.
func (s *Store) CashTxPage(ctx context.Context, offset, limit int) (txs []CashTx, total int, err error) {
	rows, err := s.pool.Query(ctx, `SELECT `+cashColumns+`, count(*) OVER ()::int
		FROM cash_tx ORDER BY tx_on DESC, id DESC OFFSET $1 LIMIT $2`, offset, limit)
	if err != nil {
		return nil, 0, err
	}
	txs, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (CashTx, error) {
		var t CashTx
		return t, r.Scan(&t.ID, &t.On, &t.Direction, &t.Activity, &t.Amount, &t.Comment, &total)
	})
	if err == nil && len(txs) == 0 && offset > 0 { // страница за концом списка: total всё равно нужен
		err = s.pool.QueryRow(ctx, `SELECT count(*)::int FROM cash_tx`).Scan(&total)
	}
	return txs, total, err
}

func (s *Store) CashTxByID(ctx context.Context, id int) (CashTx, error) {
	return scanCash(s.pool.QueryRow(ctx, `SELECT `+cashColumns+` FROM cash_tx WHERE id = $1`, id))
}

func (s *Store) DeleteCashTx(ctx context.Context, id int) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM cash_tx WHERE id = $1`, id)
	return err
}

func (s *Store) SetCashActivity(ctx context.Context, id int, activity string) error {
	_, err := s.pool.Exec(ctx, `UPDATE cash_tx SET activity = $2 WHERE id = $1`, id, activity)
	return err
}
