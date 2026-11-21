// Package store — доступ к данным учёта. Вся бизнес-арифметика остаётся во view БД.
package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Store struct {
	pool *pgxpool.Pool
}

func New(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

type Customer struct {
	ID          int
	Name        string
	Orders      int
	LastOrderOn *time.Time
}

type Lot struct {
	ID       int
	Product  string
	Batch    string
	QtyLeft  int
	UnitCost float64 // только для отображения маржи
}

type NewItem struct {
	LotID int
	Qty   int
}

type NewOrder struct {
	CustomerID      int    // 0 — розница или новый клиент
	NewCustomerName string // не пусто — создать клиента в той же транзакции
	OrderedOn       time.Time
	Delivery        string // значение enum delivery_method
	Paid            bool
	Amount          int64 // сумма заказа целиком, рубли; 0 — подарок
	Items           []NewItem
	Comment         string
	// Preorder — предзаказ: без суммы и оплаты, остаток не проверяется и не уменьшается, позиции необязательны.
	Preorder bool
	// ReplaceID — изменить существующий заказ: номер и платежи сохраняются, позиции и поля заменяются.
	// Статус остаётся прежним; предзаказ с Preorder = false оформляется в обычный заказ (Paid — оплачен сразу).
	ReplaceID int
}

var ErrNotEditable = errors.New("заказ отменён или удалён — изменить нельзя")

// ErrNoStock — в лоте не хватает дисков.
type ErrNoStock struct {
	Lot  Lot
	Want int
}

func (e *ErrNoStock) Error() string {
	return fmt.Sprintf("%s · %s: в наличии %d, нужно %d", e.Lot.Product, e.Lot.Batch, e.Lot.QtyLeft, e.Want)
}

// likePattern экранирует спецсимволы LIKE.
func likePattern(q string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(strings.TrimSpace(q))
}

// SearchCustomers ищет по началу любого слова имени; без запроса — недавние клиенты.
func (s *Store) SearchCustomers(ctx context.Context, q string, limit int) ([]Customer, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT c.id, c.name, count(o.id)::int, max(o.ordered_on)
		FROM customers c
		LEFT JOIN orders o ON o.customer_id = c.id AND o.status NOT IN ('cancelled', 'preorder')
		WHERE $1 = '' OR c.name ILIKE $1 || '%' OR c.name ILIKE '% ' || $1 || '%'
		GROUP BY c.id
		ORDER BY max(o.ordered_on) DESC NULLS LAST, c.name
		LIMIT $2`, likePattern(q), limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Customer, error) {
		var c Customer
		return c, r.Scan(&c.ID, &c.Name, &c.Orders, &c.LastOrderOn)
	})
}

func (s *Store) Customer(ctx context.Context, id int) (Customer, error) {
	var c Customer
	err := s.pool.QueryRow(ctx, `SELECT id, name FROM customers WHERE id = $1`, id).Scan(&c.ID, &c.Name)
	return c, err
}

const lotColumns = `lot_id, product, batch, qty_left, unit_cost::float8`

func scanLot(r pgx.Row) (Lot, error) {
	var l Lot
	return l, r.Scan(&l.ID, &l.Product, &l.Batch, &l.QtyLeft, &l.UnitCost)
}

// SearchLots — лоты с остатком; старые партии первыми (FIFO).
func (s *Store) SearchLots(ctx context.Context, q string, limit int) ([]Lot, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+lotColumns+`
		FROM v_stock
		WHERE qty_left > 0 AND ($1 = '' OR product ILIKE '%' || $1 || '%')
		ORDER BY product, lot_id
		LIMIT $2`, likePattern(q), limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Lot, error) { return scanLot(r) })
}

func (s *Store) Lot(ctx context.Context, id int) (Lot, error) {
	return scanLot(s.pool.QueryRow(ctx, `SELECT `+lotColumns+` FROM v_stock WHERE lot_id = $1`, id))
}

// Stock — все лоты с остатком.
func (s *Store) Stock(ctx context.Context) ([]Lot, error) {
	return s.SearchLots(ctx, "", 1000)
}

// CreateOrder сохраняет заказ целиком и возвращает присвоенный номер.
func (s *Store) CreateOrder(ctx context.Context, o NewOrder) (number int, err error) {
	if len(o.Items) == 0 && !o.Preorder {
		return 0, errors.New("в заказе нет позиций")
	}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// Заказы создаются по одному: проверка остатков и номер не гоняются
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('orders'))`); err != nil {
			return err
		}
		oldStatus, own := "", map[int]int{} // own — позиции изменяемого заказа, уже вычтенные из остатка
		if o.ReplaceID != 0 {
			err := tx.QueryRow(ctx, `SELECT status::text FROM orders WHERE id = $1`, o.ReplaceID).Scan(&oldStatus)
			if errors.Is(err, pgx.ErrNoRows) || oldStatus == "cancelled" {
				return ErrNotEditable
			}
			if err != nil {
				return err
			}
			if o.Preorder && oldStatus != "preorder" {
				return ErrStatusTransition
			}
			if oldStatus != "preorder" {
				rows, err := tx.Query(ctx, `SELECT lot_id, qty FROM order_items WHERE order_id = $1`, o.ReplaceID)
				if err != nil {
					return err
				}
				var lot, qty int
				if _, err := pgx.ForEachRow(rows, []any{&lot, &qty}, func() error { own[lot] += qty; return nil }); err != nil {
					return err
				}
			}
		}
		want := map[int]int{}
		for _, it := range o.Items {
			want[it.LotID] += it.Qty
		}
		for lotID, qty := range want {
			if o.Preorder {
				break
			}
			l, err := scanLot(tx.QueryRow(ctx, `SELECT `+lotColumns+` FROM v_stock WHERE lot_id = $1`, lotID))
			if err != nil {
				return fmt.Errorf("лот %d: %w", lotID, err)
			}
			if l.QtyLeft += own[lotID]; l.QtyLeft < qty {
				return &ErrNoStock{Lot: l, Want: qty}
			}
		}

		var customerID *int
		if o.CustomerID != 0 {
			customerID = &o.CustomerID
		} else if name := strings.TrimSpace(o.NewCustomerName); name != "" {
			var id int
			if err := tx.QueryRow(ctx, `INSERT INTO customers (name) VALUES ($1) RETURNING id`, name).Scan(&id); err != nil {
				return err
			}
			customerID = &id
		}

		status, amount := "awaiting_payment", &o.Amount
		switch {
		case o.Preorder:
			status, amount, o.Paid = "preorder", nil, false
		case oldStatus != "" && oldStatus != "preorder": // правка заказа: статус и платежи не трогаем
			status, o.Paid = oldStatus, false
		case o.Paid || o.Amount == 0:
			status = "assembling"
		}
		var orderID int
		if o.ReplaceID != 0 {
			err := tx.QueryRow(ctx, `
				UPDATE orders SET customer_id = $2, ordered_on = $3, status = $4, delivery_method = $5,
				                  amount = $6, comment = $7
				WHERE id = $1 RETURNING id, number`,
				o.ReplaceID, customerID, o.OrderedOn, status, o.Delivery, amount, noteArg(o.Comment),
			).Scan(&orderID, &number)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `DELETE FROM order_items WHERE order_id = $1`, orderID); err != nil {
				return err
			}
		} else {
			if err := tx.QueryRow(ctx, `SELECT COALESCE(max(number), 0) + 1 FROM orders`).Scan(&number); err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, `
				INSERT INTO orders (number, customer_id, ordered_on, status, delivery_method, amount, comment)
				VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING id`,
				number, customerID, o.OrderedOn, status, o.Delivery, amount, noteArg(o.Comment),
			).Scan(&orderID); err != nil {
				return err
			}
		}
		for _, it := range o.Items {
			if _, err := tx.Exec(ctx, `INSERT INTO order_items (order_id, lot_id, qty) VALUES ($1, $2, $3)`,
				orderID, it.LotID, it.Qty); err != nil {
				return err
			}
		}
		if o.Paid && o.Amount > 0 {
			if _, err := tx.Exec(ctx, `INSERT INTO payments (order_id, paid_on, amount) VALUES ($1, $2, $3)`,
				orderID, o.OrderedOn, o.Amount); err != nil {
				return err
			}
		}
		return nil
	})
	return number, err
}
