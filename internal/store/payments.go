package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Payment — оплата (Amount > 0) или возврат денег (Amount < 0) по заказу.
type Payment struct {
	ID     int
	On     time.Time
	Amount float64
}

var (
	ErrNoPayments = errors.New("по предзаказу платежей нет — сначала оформите заказ")
	ErrOverpay    = errors.New("платёж больше неоплаченного остатка")
	ErrOverRefund = errors.New("вернуть можно не больше оплаченного")
)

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

// AddPayment вносит оплату (amount > 0) или возврат (amount < 0), amount — десятичная строка.
// Оплата не больше неоплаченного остатка, возврат не больше оплаченного.
// Полная оплата переводит «Ожидает оплаты» в «Собирается».
func (s *Store) AddPayment(ctx context.Context, orderID int, on time.Time, amount string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockStock(ctx, tx); err != nil {
			return err
		}
		var noAmount, overpay, overRefund bool
		err := tx.QueryRow(ctx, `
			SELECT amount IS NULL, $2::numeric > 0 AND paid + $2::numeric > amount, paid + $2::numeric < 0
			FROM v_order_totals WHERE order_id = $1`, orderID, amount).Scan(&noAmount, &overpay, &overRefund)
		switch {
		case err != nil:
			return fmt.Errorf("заказ %d: %w", orderID, err)
		case noAmount:
			return ErrNoPayments
		case overpay:
			return ErrOverpay
		case overRefund:
			return ErrOverRefund
		}
		if _, err := tx.Exec(ctx, `INSERT INTO payments (order_id, paid_on, amount) VALUES ($1, $2, $3::numeric)`,
			orderID, on, amount); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE orders o SET status = 'assembling'
			FROM v_order_totals t WHERE o.id = $1 AND t.order_id = o.id AND o.status = 'awaiting_payment' AND t.paid >= t.amount`,
			orderID)
		return err
	})
}

// DeletePayment удаляет ошибочно внесённый платёж или возврат.
func (s *Store) DeletePayment(ctx context.Context, orderID, paymentID int) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM payments WHERE id = $2 AND order_id = $1`, orderID, paymentID)
	if err == nil && tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return err
}

// CancelOrder отменяет заказ; refund — вернуть всё оплаченное датой on (запись появится в ОДДС).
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
