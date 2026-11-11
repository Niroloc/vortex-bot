package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type BatchSummary struct {
	ID          int
	Name        string
	ProducedOn  *time.Time
	Cost        float64
	Lots        int
	QtyProduced int
	QtyLeft     int
}

type BatchLot struct {
	ID, ProductID int
	Product       string
	Produced      int
	Sold          int
	Adjusted      int
	Left          int
}

type BatchDetail struct {
	BatchSummary
	Note string
	Lots []BatchLot
}

type Product struct {
	ID   int
	Name string
}

// ErrDuplicate — имя уже занято (партия или товар).
var ErrDuplicate = errors.New("такое название уже есть")

func duplicate(err error) error {
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" {
		return ErrDuplicate
	}
	return err
}

const batchColumns = `b.id, b.name, b.produced_on, b.cost::float8,
	count(l.id)::int, COALESCE(sum(s.qty_produced), 0)::int, COALESCE(sum(s.qty_left), 0)::int`

func scanBatch(r pgx.Row, b *BatchSummary) error {
	return r.Scan(&b.ID, &b.Name, &b.ProducedOn, &b.Cost, &b.Lots, &b.QtyProduced, &b.QtyLeft)
}

// Batches — партии, новые первыми.
func (s *Store) Batches(ctx context.Context) ([]BatchSummary, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+batchColumns+`
		FROM batches b
		LEFT JOIN lots l    ON l.batch_id = b.id
		LEFT JOIN v_stock s ON s.lot_id = l.id
		GROUP BY b.id ORDER BY b.produced_on DESC NULLS LAST, b.id DESC`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (BatchSummary, error) {
		var b BatchSummary
		return b, scanBatch(r, &b)
	})
}

func (s *Store) Batch(ctx context.Context, id int) (BatchDetail, error) {
	var d BatchDetail
	var note *string
	err := s.pool.QueryRow(ctx, `SELECT `+batchColumns+`, b.note
		FROM batches b
		LEFT JOIN lots l    ON l.batch_id = b.id
		LEFT JOIN v_stock s ON s.lot_id = l.id
		WHERE b.id = $1 GROUP BY b.id`, id).
		Scan(&d.ID, &d.Name, &d.ProducedOn, &d.Cost, &d.BatchSummary.Lots, &d.QtyProduced, &d.QtyLeft, &note)
	if err != nil {
		return d, err
	}
	if note != nil {
		d.Note = *note
	}
	rows, err := s.pool.Query(ctx, `
		SELECT l.id, l.product_id, s.product, s.qty_produced, s.qty_sold::int, s.qty_adjusted::int, s.qty_left::int
		FROM lots l JOIN v_stock s ON s.lot_id = l.id
		WHERE l.batch_id = $1 ORDER BY s.product`, id)
	if err != nil {
		return d, err
	}
	d.Lots, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (BatchLot, error) {
		var l BatchLot
		return l, r.Scan(&l.ID, &l.ProductID, &l.Product, &l.Produced, &l.Sold, &l.Adjusted, &l.Left)
	})
	return d, err
}

// CreateBatch — cost десятичной строкой, например «48000» или «1234.50».
func (s *Store) CreateBatch(ctx context.Context, name, cost string, producedOn time.Time) (int, error) {
	var id int
	err := s.pool.QueryRow(ctx, `INSERT INTO batches (name, cost, produced_on) VALUES ($1, $2::numeric, $3) RETURNING id`,
		strings.TrimSpace(name), cost, producedOn).Scan(&id)
	return id, duplicate(err)
}

func (s *Store) SetBatchName(ctx context.Context, id int, name string) error {
	_, err := s.pool.Exec(ctx, `UPDATE batches SET name = $2 WHERE id = $1`, id, strings.TrimSpace(name))
	return duplicate(err)
}

func (s *Store) SetBatchCost(ctx context.Context, id int, cost string) error {
	_, err := s.pool.Exec(ctx, `UPDATE batches SET cost = $2::numeric WHERE id = $1`, id, cost)
	return err
}

func (s *Store) SetBatchDate(ctx context.Context, id int, on time.Time) error {
	_, err := s.pool.Exec(ctx, `UPDATE batches SET produced_on = $2 WHERE id = $1`, id, on)
	return err
}

// SearchProducts — товары по подстроке названия.
func (s *Store) SearchProducts(ctx context.Context, q string, limit int) ([]Product, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, name FROM products
		WHERE $1 = '' OR name ILIKE '%' || $1 || '%' ORDER BY name LIMIT $2`, likePattern(q), limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Product, error) {
		var p Product
		return p, r.Scan(&p.ID, &p.Name)
	})
}

func (s *Store) Product(ctx context.Context, id int) (Product, error) {
	var p Product
	err := s.pool.QueryRow(ctx, `SELECT id, name FROM products WHERE id = $1`, id).Scan(&p.ID, &p.Name)
	return p, err
}

// AddLot добавляет товар в партию; productID == 0 — создать товар newProduct.
func (s *Store) AddLot(ctx context.Context, batchID, productID int, newProduct string, qty int) error {
	if qty <= 0 {
		return errors.New("количество должно быть больше нуля")
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if productID == 0 {
			err := tx.QueryRow(ctx, `INSERT INTO products (name) VALUES ($1) RETURNING id`,
				strings.TrimSpace(newProduct)).Scan(&productID)
			if err = duplicate(err); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `INSERT INTO lots (batch_id, product_id, qty_produced) VALUES ($1, $2, $3)`,
			batchID, productID, qty)
		if errors.Is(duplicate(err), ErrDuplicate) {
			return errors.New("этот товар уже есть в партии — поправьте его количество")
		}
		return err
	})
}

// SetLotQty меняет выпуск лота; 0 удаляет лот, если по нему не было движений.
// Выпуск нельзя опустить ниже уже ушедшего: остаток не может стать отрицательным.
func (s *Store) SetLotQty(ctx context.Context, lotID, qty int) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('orders'))`); err != nil {
			return err
		}
		var sold, adjusted int
		var moves bool
		if err := tx.QueryRow(ctx, `
			SELECT qty_sold::int, qty_adjusted::int,
			       EXISTS (SELECT 1 FROM order_items WHERE lot_id = $1) OR EXISTS (SELECT 1 FROM stock_adjustments WHERE lot_id = $1)
			FROM v_stock WHERE lot_id = $1`, lotID).Scan(&sold, &adjusted, &moves); err != nil {
			return err
		}
		if qty == 0 {
			if moves {
				return errors.New("по лоту уже были продажи или корректировки — удалить нельзя")
			}
			_, err := tx.Exec(ctx, `DELETE FROM lots WHERE id = $1`, lotID)
			return err
		}
		if gone := sold - adjusted; qty < gone {
			return fmt.Errorf("уже ушло %d шт. (продажи и корректировки) — меньше поставить нельзя", gone)
		}
		_, err := tx.Exec(ctx, `UPDATE lots SET qty_produced = $2 WHERE id = $1`, lotID, qty)
		return err
	})
}

// UnallocatedProduction — производственные траты, ещё не разнесённые по партиям.
func (s *Store) UnallocatedProduction(ctx context.Context) (float64, error) {
	var v float64
	err := s.pool.QueryRow(ctx, `SELECT unallocated::float8 FROM v_unallocated_production`).Scan(&v)
	return v, err
}
