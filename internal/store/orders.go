package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type OrderSummary struct {
	ID         int
	Number     *int
	OrderedOn  time.Time
	CustomerID *int
	Customer   *string // nil — розница
	Status     string
	Delivery   string
	Track      *string
	Qty        int
	Amount     float64
	Paid       float64
	Cost       float64
	NoAmount   bool // сумма не указана — предзаказ (или отменённый предзаказ)
	Comment    string
}

// IsPreorder — заказ в статусе «Предзаказ».
func (o OrderSummary) IsPreorder() bool { return o.Status == "preorder" }

type OrderItem struct {
	LotID          int
	Product, Batch string
	Qty            int
}

type OrderDetail struct {
	OrderSummary
	Items    []OrderItem
	Payments []Payment
}

var ErrNothingToPay = errors.New("заказ уже оплачен")

const orderColumns = `order_id, number, ordered_on, customer_id, customer, status::text, delivery_method::text,
	track_number, qty::int, COALESCE(amount, 0)::float8, paid::float8, cogs::float8, amount IS NULL, COALESCE(comment, '')`

func scanOrder(r pgx.Row) (OrderSummary, error) {
	var o OrderSummary
	return o, r.Scan(&o.ID, &o.Number, &o.OrderedOn, &o.CustomerID, &o.Customer, &o.Status, &o.Delivery, &o.Track,
		&o.Qty, &o.Amount, &o.Paid, &o.Cost, &o.NoAmount, &o.Comment)
}

func (s *Store) queryOrders(ctx context.Context, sql string, args ...any) ([]OrderSummary, error) {
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (OrderSummary, error) { return scanOrder(r) })
}

// OpenOrders — заказы в указанных статусах, старые первыми.
func (s *Store) OpenOrders(ctx context.Context, statuses []string, limit int) ([]OrderSummary, error) {
	return s.queryOrders(ctx, `SELECT `+orderColumns+` FROM v_order_totals
		WHERE status::text = ANY($1)
		ORDER BY ordered_on, number NULLS LAST, order_id
		LIMIT $2`, statuses, limit)
}

// SearchOrders ищет по началу номера или слова в имени клиента; свежие первыми.
func (s *Store) SearchOrders(ctx context.Context, q string, limit int) ([]OrderSummary, error) {
	return s.queryOrders(ctx, `SELECT `+orderColumns+` FROM v_order_totals
		WHERE $1 = '' OR number::text LIKE $1 || '%' OR customer ILIKE $1 || '%' OR customer ILIKE '% ' || $1 || '%'
		ORDER BY ordered_on DESC, order_id DESC
		LIMIT $2`, likePattern(q), limit)
}

func (s *Store) Order(ctx context.Context, id int) (OrderDetail, error) {
	sum, err := scanOrder(s.pool.QueryRow(ctx, `SELECT `+orderColumns+` FROM v_order_totals WHERE order_id = $1`, id))
	if err != nil {
		return OrderDetail{}, err
	}
	rows, err := s.pool.Query(ctx, `
		SELECT oi.lot_id, p.name, b.name, oi.qty
		FROM order_items oi
		JOIN lots l     ON l.id = oi.lot_id
		JOIN products p ON p.id = l.product_id
		JOIN batches b  ON b.id = l.batch_id
		WHERE oi.order_id = $1
		ORDER BY oi.id`, id)
	if err != nil {
		return OrderDetail{}, err
	}
	items, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (OrderItem, error) {
		var it OrderItem
		return it, r.Scan(&it.LotID, &it.Product, &it.Batch, &it.Qty)
	})
	if err != nil {
		return OrderDetail{}, err
	}
	pays, err := s.Payments(ctx, id)
	return OrderDetail{OrderSummary: sum, Items: items, Payments: pays}, err
}

// ErrStatusTransition — предзаказ нельзя превратить в обычный заказ сменой статуса (нет суммы,
// склад не проверен) и наоборот; предзаказ оформляется через CreateOrder с ReplaceID.
var ErrStatusTransition = errors.New("предзаказ оформляется кнопкой «Оформить заказ», а заказ с суммой предзаказом не становится")

// SetStatus меняет статус. Отменить можно любой заказ; иначе заказ без суммы остаётся предзаказом,
// а заказ с суммой не может стать предзаказом.
// Возврат из «Отменён» снова вычитает диски — проверяем остаток.
func (s *Store) SetStatus(ctx context.Context, id int, status string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockStock(ctx, tx); err != nil {
			return err
		}
		var old string
		if err := tx.QueryRow(ctx, `SELECT status::text FROM orders WHERE id = $1`, id).Scan(&old); err != nil {
			return err
		}
		if old == "cancelled" && status != "cancelled" && status != "preorder" {
			rows, err := tx.Query(ctx, `SELECT `+lotColumns+`, oi.qty FROM order_items oi JOIN v_stock USING (lot_id)
				WHERE oi.order_id = $1`, id)
			if err != nil {
				return err
			}
			var l Lot
			var want int
			if _, err := pgx.ForEachRow(rows, []any{&l.ID, &l.Product, &l.Batch, &l.QtyLeft, &l.UnitCost, &want}, func() error {
				if l.QtyLeft < want {
					return &ErrNoStock{Lot: l, Want: want}
				}
				return nil
			}); err != nil {
				return err
			}
		}
		tag, err := tx.Exec(ctx, `UPDATE orders SET status = $2::order_status
			WHERE id = $1 AND ($2::order_status = 'cancelled' OR ($2::order_status = 'preorder') = (amount IS NULL))`, id, status)
		if err == nil && tag.RowsAffected() == 0 {
			return ErrStatusTransition
		}
		return err
	})
}

// SetComment сохраняет комментарий к заказу; пустая строка стирает его.
func (s *Store) SetComment(ctx context.Context, id int, comment string) error {
	_, err := s.pool.Exec(ctx, `UPDATE orders SET comment = $2 WHERE id = $1`, id, noteArg(comment))
	return err
}

// SetTrack сохраняет трек-номер; пустая строка стирает его.
func (s *Store) SetTrack(ctx context.Context, id int, track string) error {
	var v *string
	if track = strings.TrimSpace(track); track != "" {
		v = &track
	}
	_, err := s.pool.Exec(ctx, `UPDATE orders SET track_number = $2 WHERE id = $1`, id, v)
	return err
}

// MarkPaid вносит платёж на неоплаченный остаток; «Ожидает оплаты» переходит в «Собирается».
func (s *Store) MarkPaid(ctx context.Context, id int, on time.Time) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('orders'))`); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `
			INSERT INTO payments (order_id, paid_on, amount)
			SELECT order_id, $2, amount - paid FROM v_order_totals WHERE order_id = $1 AND amount > paid`, id, on)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNothingToPay
		}
		_, err = tx.Exec(ctx, `UPDATE orders SET status = 'assembling' WHERE id = $1 AND status = 'awaiting_payment'`, id)
		return err
	})
}

// Rows выполняет запрос отчёта и возвращает строки как есть; типы задаются приведением в SQL.
func (s *Store) Rows(ctx context.Context, sql string, args ...any) ([][]any, error) {
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out [][]any
	for rows.Next() {
		v, err := rows.Values()
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
