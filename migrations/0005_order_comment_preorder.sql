-- Комментарий к заказу и статус «Предзаказ».
-- Предзаказ: сумма не указывается (NULL), позиции не вычитаются из склада, в ОПиУ и итоги клиентов не входит.

ALTER TABLE orders ADD COLUMN comment text;
ALTER TABLE orders ALTER COLUMN amount DROP NOT NULL;
ALTER TABLE orders ADD CONSTRAINT orders_amount_required CHECK (amount IS NOT NULL OR status IN ('preorder', 'cancelled'));
COMMENT ON COLUMN orders.amount IS 'Сумма заказа целиком; 0 — подарок; NULL только у предзаказа (и отменённого предзаказа).';


-- Предзаказ не уменьшает остаток.
CREATE OR REPLACE VIEW v_stock AS
WITH sold AS (
    SELECT oi.lot_id, sum(oi.qty) AS qty
    FROM order_items oi
    JOIN orders o ON o.id = oi.order_id
    WHERE o.status NOT IN ('cancelled', 'preorder')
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

-- + comment (новые колонки — только в конце).
CREATE OR REPLACE VIEW v_order_totals AS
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
       o.amount = 0                              AS is_gift,
       o.comment
FROM orders o
LEFT JOIN customers cu ON cu.id = o.customer_id
LEFT JOIN items i      ON i.order_id = o.id
LEFT JOIN paid p       ON p.order_id = o.id;

CREATE OR REPLACE VIEW v_customers AS
SELECT cu.id AS customer_id,
       cu.name,
       cu.vk_url,
       cu.phone,
       cu.tg_username,
       count(t.order_id)         AS orders,
       COALESCE(sum(t.amount), 0) AS total_spent,
       max(t.ordered_on)          AS last_order_on
FROM customers cu
LEFT JOIN v_order_totals t ON t.customer_id = cu.id AND t.status NOT IN ('cancelled', 'preorder')
GROUP BY cu.id;

CREATE OR REPLACE VIEW v_pnl_monthly AS
WITH facts (month, line, amount) AS (
    SELECT date_trunc('month', ordered_on)::date, 'revenue', amount
    FROM v_order_totals
    WHERE status NOT IN ('cancelled', 'preorder')
    UNION ALL
    SELECT date_trunc('month', ordered_on)::date,
           CASE WHEN is_gift THEN 'gifts' ELSE 'cogs' END,
           cogs
    FROM v_order_totals
    WHERE status NOT IN ('cancelled', 'preorder')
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

CREATE OR REPLACE VIEW v_profit_daily AS
WITH recognized AS (
    SELECT t.amount,
           t.cogs,
           t.is_gift,
           CASE WHEN t.is_gift THEN t.ordered_on
                ELSE (SELECT min(p.paid_on)
                      FROM (SELECT paid_on,
                                   sum(amount) OVER (ORDER BY paid_on, id) AS running
                            FROM payments
                            WHERE order_id = t.order_id AND status = 'succeeded') p
                      WHERE p.running >= t.amount)
           END AS day
    FROM v_order_totals t
    WHERE t.status NOT IN ('cancelled', 'preorder')
), facts (day, revenue, cogs, gifts, stock_losses, opex, other_income) AS (
    SELECT day,
           CASE WHEN is_gift THEN 0 ELSE amount END,
           CASE WHEN is_gift THEN 0 ELSE cogs END,
           CASE WHEN is_gift THEN cogs ELSE 0 END,
           0, 0, 0
    FROM recognized
    WHERE day IS NOT NULL
    UNION ALL
    SELECT sa.adjusted_on, 0, 0, 0, -sa.qty * c.unit_cost, 0, 0
    FROM stock_adjustments sa
    JOIN v_lot_cost c ON c.lot_id = sa.lot_id
    UNION ALL
    SELECT tx_on, 0, 0, 0, 0,
           CASE direction WHEN 'out' THEN amount ELSE 0 END,
           CASE direction WHEN 'in' THEN amount ELSE 0 END
    FROM cash_tx
    WHERE activity = 'operating'
)
SELECT day,
       sum(revenue)      AS revenue,
       sum(cogs)         AS cogs,
       sum(gifts)        AS gifts,
       sum(stock_losses) AS stock_losses,
       sum(opex)         AS opex,
       sum(other_income) AS other_income,
       sum(revenue - cogs - gifts - stock_losses - opex + other_income) AS profit
FROM facts
GROUP BY day;
