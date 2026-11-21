package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Payment — оплата (Amount > 0) или возврат денег (Amount < 0) по заказу.
type Payment struct {
	ID     int
	On     time.Time
	Amount float64
}

// PaidStatuses — статусы, у которых заказ считается оплаченным: приход на всю сумму датой заказа.
// «Ожидает оплаты» и «Предзаказ» денег не дают.
var PaidStatuses = []string{"assembling", "waiting_customer", "shipped", "delivered"}

// syncPayments приводит платежи неотменённого заказа к правилу: оплаченный статус — один приход
// на сумму заказа датой заказа, иначе платежей нет. Отменённый заказ не трогаем: его платёж и возврат —
// уже случившиеся движения денег.
func syncPayments(ctx context.Context, tx pgx.Tx, orderID int) error {
	if _, err := tx.Exec(ctx, `DELETE FROM payments p USING orders o
		WHERE p.order_id = $1 AND o.id = p.order_id AND o.status <> 'cancelled'`, orderID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO payments (order_id, paid_on, amount)
		SELECT id, ordered_on, amount FROM orders
		WHERE id = $1 AND status::text = ANY($2) AND amount > 0`, orderID, PaidStatuses)
	return err
}

func (s *Store) Payments(ctx context.Context, orderID int) ([]Payment, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, paid_on, amount::float8 FROM payments
		WHERE order_id = $1 AND status = 'succeeded' ORDER BY paid_on, id`, orderID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Payment, error) {
		var p Payment
		return p, r.Scan(&p.ID, &p.On, &p.Amount)
	})
}

// CancelOrder отменяет заказ; refund — вернуть всё оплаченное датой on (в ОДДС — расход «Возврат по заказу»).
func (s *Store) CancelOrder(ctx context.Context, id int, refund bool, on time.Time) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockStock(ctx, tx); err != nil {
			return err
		}
		if refund {
			if _, err := tx.Exec(ctx, `INSERT INTO payments (order_id, paid_on, amount)
				SELECT order_id, $2, -paid FROM v_order_totals WHERE order_id = $1 AND paid > 0`, id, on); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `UPDATE orders SET status = 'cancelled' WHERE id = $1`, id)
		return err
	})
}

// DeleteOrder удаляет заказ целиком вместе с платежами — для ошибочно созданных.
// Настоящий возврат денег — CancelOrder с refund.
func (s *Store) DeleteOrder(ctx context.Context, id int) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		for _, q := range []string{
			`DELETE FROM payments WHERE order_id = $1`,
			`DELETE FROM order_files WHERE order_id = $1`,
			`DELETE FROM order_items WHERE order_id = $1`,
		} {
			if _, err := tx.Exec(ctx, q, id); err != nil {
				return err
			}
		}
		tag, err := tx.Exec(ctx, `DELETE FROM orders WHERE id = $1`, id)
		if err == nil && tag.RowsAffected() == 0 {
			return pgx.ErrNoRows
		}
		return err
	})
}
