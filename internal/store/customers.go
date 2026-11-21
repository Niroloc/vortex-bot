package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// CustomerInfo — клиент с контактами и итогами по неотменённым заказам.
type CustomerInfo struct {
	ID                  int
	Name                string
	VK, Phone, TG, Note string
	CreatedAt           time.Time
	Orders              int
	Spent               float64
	LastOrderOn         *time.Time
}

// CustomerFields — поля клиента, которые можно править; ключ — код поля в callback.
var CustomerFields = map[string]string{
	"name": "name", "vk": "vk_url", "phone": "phone", "tg": "tg_username", "note": "note",
}

const customerInfoSQL = `
	SELECT cu.id, cu.name, COALESCE(cu.vk_url, ''), COALESCE(cu.phone, ''), COALESCE(cu.tg_username, ''),
	       COALESCE(cu.note, ''), cu.created_at,
	       count(t.order_id)::int, COALESCE(sum(t.amount), 0)::float8, max(t.ordered_on)`

const customerInfoFrom = `
	FROM customers cu
	LEFT JOIN v_order_totals t ON t.customer_id = cu.id AND t.status NOT IN ('cancelled', 'preorder')`

func scanCustomerInfo(r pgx.Row, extra ...any) (CustomerInfo, error) {
	var c CustomerInfo
	dest := append([]any{&c.ID, &c.Name, &c.VK, &c.Phone, &c.TG, &c.Note, &c.CreatedAt,
		&c.Orders, &c.Spent, &c.LastOrderOn}, extra...)
	return c, r.Scan(dest...)
}

// CustomerPage — страница клиентов: недавно заказывавшие сверху, без заказов — в конце по имени.
func (s *Store) CustomerPage(ctx context.Context, offset, limit int) (cs []CustomerInfo, total int, err error) {
	rows, err := s.pool.Query(ctx, customerInfoSQL+`, count(*) OVER ()::int`+customerInfoFrom+`
		GROUP BY cu.id
		ORDER BY max(t.ordered_on) DESC NULLS LAST, cu.name, cu.id
		OFFSET $1 LIMIT $2`, offset, limit)
	if err != nil {
		return nil, 0, err
	}
	cs, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (CustomerInfo, error) {
		return scanCustomerInfo(r, &total)
	})
	if err == nil && len(cs) == 0 && offset > 0 {
		err = s.pool.QueryRow(ctx, `SELECT count(*)::int FROM customers`).Scan(&total)
	}
	return cs, total, err
}

func (s *Store) CustomerInfo(ctx context.Context, id int) (CustomerInfo, error) {
	return scanCustomerInfo(s.pool.QueryRow(ctx, customerInfoSQL+customerInfoFrom+`
		WHERE cu.id = $1 GROUP BY cu.id`, id))
}

// CustomerOrders — заказы клиента, свежие первыми (включая отменённые).
func (s *Store) CustomerOrders(ctx context.Context, id, limit int) ([]OrderSummary, error) {
	return s.queryOrders(ctx, `SELECT `+orderColumns+` FROM v_order_totals
		WHERE customer_id = $1
		ORDER BY ordered_on DESC, order_id DESC
		LIMIT $2`, id, limit)
}

// ErrEmptyName — имя клиента не задано.
var ErrEmptyName = errors.New("имя не может быть пустым")

// ErrCustomerExists — клиент с таким именем уже есть (без учёта регистра).
type ErrCustomerExists struct{ ID int }

func (e *ErrCustomerExists) Error() string {
	return "клиент с таким именем уже есть"
}

func (s *Store) checkCustomerName(ctx context.Context, name string, except int) error {
	var id int
	err := s.pool.QueryRow(ctx, `SELECT id FROM customers WHERE lower(name) = lower($1) AND id <> $2 LIMIT 1`,
		name, except).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err == nil {
		return &ErrCustomerExists{ID: id}
	}
	return err
}

func (s *Store) CreateCustomer(ctx context.Context, name string) (int, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return 0, ErrEmptyName
	}
	if err := s.checkCustomerName(ctx, name, 0); err != nil {
		return 0, err
	}
	var id int
	err := s.pool.QueryRow(ctx, `INSERT INTO customers (name) VALUES ($1) RETURNING id`, name).Scan(&id)
	return id, err
}

// SetCustomerField меняет поле (код из CustomerFields); пустое значение стирает его, имя стереть нельзя.
func (s *Store) SetCustomerField(ctx context.Context, id int, field, value string) error {
	col, ok := CustomerFields[field]
	if !ok {
		return fmt.Errorf("неизвестное поле %q", field)
	}
	value = strings.TrimSpace(value)
	var v *string
	if value != "" {
		v = &value
	}
	if col == "name" {
		if v == nil {
			return ErrEmptyName
		}
		if err := s.checkCustomerName(ctx, value, id); err != nil {
			return err
		}
	}
	_, err := s.pool.Exec(ctx, `UPDATE customers SET `+col+` = $2 WHERE id = $1`, id, v)
	return err
}
