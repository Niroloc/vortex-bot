package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Adjustment — корректировка остатка лота: списание (qty < 0) или результат инвентаризации (±).
type Adjustment struct {
	ID             int
	LotID          int
	Product, Batch string
	On             time.Time
	Qty            int
	Reason, Note   string
	UnitCost       float64
}

var (
	ErrBadQty = errors.New("количество должно быть больше нуля")
	// ErrNoDifference — фактический остаток совпал с учётным, записывать нечего.
	ErrNoDifference = errors.New("расхождений нет")
)

// lockStock — корректировки и заказы меняют остатки по одному (тот же замок, что в CreateOrder).
func lockStock(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('orders'))`)
	return err
}

func noteArg(note string) *string {
	if n := strings.TrimSpace(note); n != "" {
		return &n
	}
	return nil
}

func (s *Store) insertAdjustment(ctx context.Context, tx pgx.Tx, lotID int, on time.Time, qty int, reason, note string) error {
	_, err := tx.Exec(ctx, `INSERT INTO stock_adjustments (lot_id, adjusted_on, qty, reason, note)
		VALUES ($1, $2, $3, $4, $5)`, lotID, on, qty, reason, noteArg(note))
	return err
}

// WriteOff списывает qty дисков лота; больше остатка списать нельзя.
func (s *Store) WriteOff(ctx context.Context, lotID int, on time.Time, qty int, note string) error {
	if qty <= 0 {
		return ErrBadQty
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockStock(ctx, tx); err != nil {
			return err
		}
		l, err := scanLot(tx.QueryRow(ctx, `SELECT `+lotColumns+` FROM v_stock WHERE lot_id = $1`, lotID))
		if err != nil {
			return fmt.Errorf("лот %d: %w", lotID, err)
		}
		if l.QtyLeft < qty {
			return &ErrNoStock{Lot: l, Want: qty}
		}
		return s.insertAdjustment(ctx, tx, lotID, on, -qty, "writeoff", note)
	})
}

// Inventory записывает разницу между фактическим и учётным остатком и возвращает её.
func (s *Store) Inventory(ctx context.Context, lotID int, on time.Time, actual int, note string) (delta int, err error) {
	if actual < 0 {
		return 0, errors.New("остаток не может быть отрицательным")
	}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockStock(ctx, tx); err != nil {
			return err
		}
		var left int
		if err := tx.QueryRow(ctx, `SELECT qty_left::int FROM v_stock WHERE lot_id = $1`, lotID).Scan(&left); err != nil {
			return fmt.Errorf("лот %d: %w", lotID, err)
		}
		if delta = actual - left; delta == 0 {
			return ErrNoDifference
		}
		return s.insertAdjustment(ctx, tx, lotID, on, delta, "inventory", note)
	})
	return delta, err
}

const adjustmentSQL = `SELECT sa.id, sa.lot_id, s.product, s.batch, sa.adjusted_on, sa.qty, sa.reason::text,
		COALESCE(sa.note, ''), s.unit_cost::float8`

const adjustmentFrom = ` FROM stock_adjustments sa JOIN v_stock s ON s.lot_id = sa.lot_id`

func scanAdjustment(r pgx.Row, extra ...any) (Adjustment, error) {
	var a Adjustment
	dest := append([]any{&a.ID, &a.LotID, &a.Product, &a.Batch, &a.On, &a.Qty, &a.Reason, &a.Note, &a.UnitCost}, extra...)
	return a, r.Scan(dest...)
}

// AdjustmentPage — страница корректировок, свежие сверху, и общее их число.
func (s *Store) AdjustmentPage(ctx context.Context, offset, limit int) (as []Adjustment, total int, err error) {
	rows, err := s.pool.Query(ctx, adjustmentSQL+`, count(*) OVER ()::int`+adjustmentFrom+`
		ORDER BY sa.adjusted_on DESC, sa.id DESC OFFSET $1 LIMIT $2`, offset, limit)
	if err != nil {
		return nil, 0, err
	}
	as, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Adjustment, error) { return scanAdjustment(r, &total) })
	if err == nil && len(as) == 0 && offset > 0 {
		err = s.pool.QueryRow(ctx, `SELECT count(*)::int FROM stock_adjustments`).Scan(&total)
	}
	return as, total, err
}

func (s *Store) AdjustmentByID(ctx context.Context, id int) (Adjustment, error) {
	return scanAdjustment(s.pool.QueryRow(ctx, adjustmentSQL+adjustmentFrom+` WHERE sa.id = $1`, id))
}

// DeleteAdjustment удаляет корректировку, если без неё остаток не уйдёт в минус
// (оприходованные инвентаризацией диски могли уже продать).
func (s *Store) DeleteAdjustment(ctx context.Context, id int) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockStock(ctx, tx); err != nil {
			return err
		}
		a, err := scanAdjustment(tx.QueryRow(ctx, adjustmentSQL+adjustmentFrom+` WHERE sa.id = $1`, id))
		if err != nil {
			return err
		}
		l, err := scanLot(tx.QueryRow(ctx, `SELECT `+lotColumns+` FROM v_stock WHERE lot_id = $1`, a.LotID))
		if err != nil {
			return err
		}
		if l.QtyLeft < a.Qty {
			return &ErrNoStock{Lot: l, Want: a.Qty}
		}
		_, err = tx.Exec(ctx, `DELETE FROM stock_adjustments WHERE id = $1`, id)
		return err
	})
}

// SearchAllLots — как SearchLots, но и с нулевым остатком: при инвентаризации диски могут найтись.
func (s *Store) SearchAllLots(ctx context.Context, q string, limit int) ([]Lot, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+lotColumns+`
		FROM v_stock
		WHERE $1 = '' OR product ILIKE '%' || $1 || '%' OR batch ILIKE '%' || $1 || '%'
		ORDER BY qty_left = 0, product, lot_id
		LIMIT $2`, likePattern(q), limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Lot, error) { return scanLot(r) })
}
