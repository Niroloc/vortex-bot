-- Исходная схема: склад, клиенты и заказы, деньги, представления для отчётов.
-- Все текущие состояния (остатки, себестоимость, ОДДС, ОПиУ) считаются во view из истории.
-- Соглашение: *_on — дата бизнес-события, *_at — служебная отметка времени.
-- Транзакцию открывает раннер миграций.


-- =====================================================================
-- Справочные типы
-- =====================================================================

CREATE TYPE order_status AS ENUM (
    'awaiting_payment',   -- ожидает оплаты
    'assembling',         -- собирается
    'waiting_customer',   -- ждём, пока клиент оформит доставку (трек)
    'shipped',            -- отправлен / передан
    'delivered',          -- доставлен
    'cancelled'           -- отменён
);
CREATE TYPE delivery_method   AS ENUM ('pickup', 'yandex', 'ozon', 'wb');
CREATE TYPE payment_status    AS ENUM ('pending', 'succeeded', 'refunded');
CREATE TYPE adjustment_reason AS ENUM ('writeoff', 'inventory');
CREATE TYPE cash_direction    AS ENUM ('in', 'out');
CREATE TYPE cash_category     AS ENUM (
    'material', 'casting', 'printing', 'delivery', 'tooling', 'services', 'other'
);
CREATE TYPE cash_activity AS ENUM (
    'operating',          -- текущие расходы/доходы, идут в ОПиУ
    'production',         -- производство, в ОПиУ через себестоимость партий
    'investing'           -- вложения, в ОПиУ не идут (амортизация не считается)
);

-- =====================================================================
-- Склад
-- =====================================================================

CREATE TABLE products (
    id   int GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name text NOT NULL UNIQUE
);

CREATE TABLE batches (
    id          int GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name        text NOT NULL UNIQUE,
    produced_on date,
    cost        numeric(12,2) NOT NULL CHECK (cost >= 0),   -- вводится руками
    note        text
);

-- Лот: товар из конкретной партии. Единица складского учёта и себестоимости.
CREATE TABLE lots (
    id           int GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    batch_id     int NOT NULL REFERENCES batches,
    product_id   int NOT NULL REFERENCES products,
    qty_produced int NOT NULL CHECK (qty_produced > 0),
    UNIQUE (batch_id, product_id)
);
CREATE INDEX ON lots (product_id);

CREATE TABLE stock_adjustments (
    id          int GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    lot_id      int NOT NULL REFERENCES lots,
    adjusted_on date NOT NULL,
    qty         int NOT NULL CHECK (qty <> 0),               -- ± к остатку
    reason      adjustment_reason NOT NULL,
    note        text
);
CREATE INDEX ON stock_adjustments (lot_id);

-- =====================================================================
-- Клиенты и заказы
-- =====================================================================

CREATE TABLE customers (
    id          int GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name        text NOT NULL,                               -- ФИ как в ВК
    vk_url      text,
    phone       text,
    tg_username text,
    note        text,
    created_at  timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE orders (
    id              int GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    number          int UNIQUE,                              -- номер для клиента; у розницы NULL
    customer_id     int REFERENCES customers,                -- NULL = розница
    ordered_on      date NOT NULL,
    status          order_status NOT NULL DEFAULT 'awaiting_payment',
    delivery_method delivery_method NOT NULL,
    track_number    text,
    amount          numeric(12,2) NOT NULL CHECK (amount >= 0),  -- сумма заказа целиком; 0 = подарок
    note            text,
    created_at      timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ON orders (customer_id);
CREATE INDEX ON orders (ordered_on);

CREATE TABLE order_items (
    id       int GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    order_id int NOT NULL REFERENCES orders ON DELETE CASCADE,
    lot_id   int NOT NULL REFERENCES lots,
    qty      int NOT NULL CHECK (qty > 0),
    note     text
);
CREATE INDEX ON order_items (order_id);
CREATE INDEX ON order_items (lot_id);

CREATE TABLE order_files (
    id         int GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    order_id   int NOT NULL REFERENCES orders ON DELETE CASCADE,
    path       text NOT NULL,
    tg_file_id text,                                         -- для повторной отправки ботом
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ON order_files (order_id);

-- =====================================================================
-- Деньги
-- =====================================================================

CREATE TABLE payments (
    id          int GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    order_id    int NOT NULL REFERENCES orders,
    paid_on     date NOT NULL,
    amount      numeric(12,2) NOT NULL CHECK (amount > 0),
    status      payment_status NOT NULL DEFAULT 'succeeded',
    method      text,
    external_id text UNIQUE                                  -- id в эквайринге
);
CREATE INDEX ON payments (order_id);

-- Все движения денег, кроме оплат заказов.
CREATE TABLE cash_tx (
    id        int GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tx_on     date NOT NULL,
    direction cash_direction NOT NULL,
    category  cash_category NOT NULL,
    activity  cash_activity NOT NULL,
    amount    numeric(12,2) NOT NULL CHECK (amount > 0),    -- знак задаёт direction
    comment   text
);
CREATE INDEX ON cash_tx (tx_on);

-- =====================================================================
-- Представления
-- =====================================================================

-- Себестоимость единицы: стоимость партии поровну на все её диски.
CREATE VIEW v_lot_cost AS
SELECT l.id AS lot_id,
       l.batch_id,
       l.product_id,
       b.cost / sum(l.qty_produced) OVER (PARTITION BY l.batch_id) AS unit_cost
FROM lots l
JOIN batches b ON b.id = l.batch_id;

-- Остатки по лотам. Неотменённые заказы (в т.ч. неоплаченные) уменьшают остаток.
CREATE VIEW v_stock AS
WITH sold AS (
    SELECT oi.lot_id, sum(oi.qty) AS qty
    FROM order_items oi
    JOIN orders o ON o.id = oi.order_id
    WHERE o.status <> 'cancelled'
    GROUP BY oi.lot_id
), adjusted AS (
    SELECT lot_id, sum(qty) AS qty
    FROM stock_adjustments
    GROUP BY lot_id
), stock AS (
    SELECT l.id AS lot_id,
           l.qty_produced,
           COALESCE(s.qty, 0) AS qty_sold,
           COALESCE(a.qty, 0) AS qty_adjusted,
           l.qty_produced - COALESCE(s.qty, 0) + COALESCE(a.qty, 0) AS qty_left
    FROM lots l
    LEFT JOIN sold s     ON s.lot_id = l.id
    LEFT JOIN adjusted a ON a.lot_id = l.id
)
SELECT st.lot_id,
       p.name AS product,
       b.name AS batch,
       st.qty_produced,
       st.qty_sold,
       st.qty_adjusted,
       st.qty_left,
       c.unit_cost,
       st.qty_left * c.unit_cost AS value_left
FROM stock st
JOIN v_lot_cost c ON c.lot_id = st.lot_id
JOIN products p   ON p.id = c.product_id
JOIN batches b    ON b.id = c.batch_id;

-- Итоги по заказам. Заказ с нулевой суммой считается подарком.
CREATE VIEW v_order_totals AS
WITH items AS (
    SELECT oi.order_id,
           sum(oi.qty)               AS qty,
           sum(oi.qty * c.unit_cost) AS cogs
    FROM order_items oi
    JOIN v_lot_cost c ON c.lot_id = oi.lot_id
    GROUP BY oi.order_id
), paid AS (
    SELECT order_id, sum(amount) AS amount
    FROM payments
    WHERE status = 'succeeded'
    GROUP BY order_id
)
SELECT o.id AS order_id,
       o.number,
       o.ordered_on,
       o.customer_id,
       cu.name AS customer,
       o.status,
       o.delivery_method,
       o.track_number,
       COALESCE(i.qty, 0)                        AS qty,
       o.amount,
       COALESCE(i.cogs, 0)                       AS cogs,
       o.amount - COALESCE(i.cogs, 0)            AS profit,
       COALESCE(p.amount, 0)                     AS paid,
       o.amount = 0                              AS is_gift
FROM orders o
LEFT JOIN customers cu ON cu.id = o.customer_id
LEFT JOIN items i      ON i.order_id = o.id
LEFT JOIN paid p       ON p.order_id = o.id;

-- Клиентская база с суммой покупок.
CREATE VIEW v_customers AS
SELECT cu.id AS customer_id,
       cu.name,
       cu.vk_url,
       cu.phone,
       cu.tg_username,
       count(t.order_id)         AS orders,
       COALESCE(sum(t.amount), 0) AS total_spent,
       max(t.ordered_on)          AS last_order_on
FROM customers cu
LEFT JOIN v_order_totals t ON t.customer_id = cu.id AND t.status <> 'cancelled'
GROUP BY cu.id;

-- ОДДС: единая лента движения денег (оплаты заказов + cash_tx).
CREATE VIEW v_cashflow AS
SELECT p.paid_on                AS day,
       'in'::cash_direction     AS direction,
       'sales'                  AS category,
       'operating'::cash_activity AS activity,
       p.amount,
       p.amount                 AS signed_amount,
       'Заказ ' || COALESCE('№' || o.number, 'id ' || o.id) AS comment,
       p.order_id
FROM payments p
JOIN orders o ON o.id = p.order_id
WHERE p.status = 'succeeded'
UNION ALL
SELECT tx_on,
       direction,
       category::text,
       activity,
       amount,
       CASE direction WHEN 'in' THEN amount ELSE -amount END,
       comment,
       NULL
FROM cash_tx;

-- Баланс (доход − расход нарастающим итогом) на каждый день: график окупаемости.
CREATE VIEW v_balance_daily AS
WITH daily AS (
    SELECT day,
           sum(signed_amount) FILTER (WHERE signed_amount > 0)  AS inflow,
           -sum(signed_amount) FILTER (WHERE signed_amount < 0) AS outflow,
           sum(signed_amount)                                   AS net
    FROM v_cashflow
    GROUP BY day
), bounds AS (
    SELECT min(day) AS lo, greatest(max(day), current_date) AS hi
    FROM v_cashflow
)
SELECT g.day::date                                   AS day,
       COALESCE(d.inflow, 0)                         AS inflow,
       COALESCE(d.outflow, 0)                        AS outflow,
       COALESCE(d.net, 0)                            AS net,
       sum(COALESCE(d.net, 0)) OVER (ORDER BY g.day) AS balance
FROM bounds b
CROSS JOIN generate_series(b.lo, b.hi, interval '1 day') AS g(day)
LEFT JOIN daily d ON d.day = g.day::date;

-- ОПиУ по месяцам, по дате заказа. Вложения (investing) не входят, амортизация не считается.
CREATE VIEW v_pnl_monthly AS
WITH facts (month, line, amount) AS (
    SELECT date_trunc('month', ordered_on)::date, 'revenue', amount
    FROM v_order_totals
    WHERE status <> 'cancelled'
    UNION ALL
    SELECT date_trunc('month', ordered_on)::date,
           CASE WHEN is_gift THEN 'gifts' ELSE 'cogs' END,
           cogs
    FROM v_order_totals
    WHERE status <> 'cancelled'
    UNION ALL
    SELECT date_trunc('month', sa.adjusted_on)::date, 'stock_losses', -sa.qty * c.unit_cost
    FROM stock_adjustments sa
    JOIN v_lot_cost c ON c.lot_id = sa.lot_id
    UNION ALL
    SELECT date_trunc('month', tx_on)::date,
           CASE direction WHEN 'out' THEN 'opex' ELSE 'other_income' END,
           amount
    FROM cash_tx
    WHERE activity = 'operating'
), m AS (
    SELECT month,
           COALESCE(sum(amount) FILTER (WHERE line = 'revenue'), 0)      AS revenue,
           COALESCE(sum(amount) FILTER (WHERE line = 'cogs'), 0)         AS cogs,
           COALESCE(sum(amount) FILTER (WHERE line = 'gifts'), 0)        AS gifts,
           COALESCE(sum(amount) FILTER (WHERE line = 'stock_losses'), 0) AS stock_losses,
           COALESCE(sum(amount) FILTER (WHERE line = 'opex'), 0)         AS opex,
           COALESCE(sum(amount) FILTER (WHERE line = 'other_income'), 0) AS other_income
    FROM facts
    GROUP BY month
)
SELECT month,
       revenue,
       cogs,
       revenue - cogs AS gross_profit,
       gifts,
       stock_losses,
       opex,
       other_income,
       revenue - cogs - gifts - stock_losses - opex + other_income AS operating_profit
FROM m;

-- Контроль ручной себестоимости партий: производственные траты, ещё не разнесённые по партиям.
-- Минус — партии оценены дороже, чем реально потрачено.
CREATE VIEW v_unallocated_production AS
SELECT spent,
       allocated,
       spent - allocated AS unallocated
FROM (SELECT COALESCE(sum(amount), 0) AS spent
      FROM cash_tx
      WHERE activity = 'production' AND direction = 'out') s,
     (SELECT COALESCE(sum(cost), 0) AS allocated
      FROM batches) a;

COMMENT ON VIEW v_pnl_monthly IS
    'ОПиУ по дате заказа. Вложения (cash_tx.activity = investing) не входят; амортизация не учтена.';

