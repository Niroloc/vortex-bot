-- Маркетинг и R&D в ОПиУ: строки после операционной прибыли, итог — прибыль после разовых трат (net_profit).
-- Новые колонки — в конце (CREATE OR REPLACE VIEW не меняет порядок существующих).
-- v_profit_daily.profit теперь учитывает и их: график накопленной прибыли — после всех статей ОПиУ.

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
    UNION ALL
    -- приход по этим типам (например, возврат от подрядчика) уменьшает строку
    SELECT date_trunc('month', tx_on)::date, activity::text,
           CASE direction WHEN 'out' THEN amount ELSE -amount END
    FROM cash_tx
    WHERE activity IN ('marketing', 'rnd')
), m AS (
    SELECT month,
           COALESCE(sum(amount) FILTER (WHERE line = 'revenue'), 0)      AS revenue,
           COALESCE(sum(amount) FILTER (WHERE line = 'cogs'), 0)         AS cogs,
           COALESCE(sum(amount) FILTER (WHERE line = 'gifts'), 0)        AS gifts,
           COALESCE(sum(amount) FILTER (WHERE line = 'stock_losses'), 0) AS stock_losses,
           COALESCE(sum(amount) FILTER (WHERE line = 'opex'), 0)         AS opex,
           COALESCE(sum(amount) FILTER (WHERE line = 'other_income'), 0) AS other_income,
           COALESCE(sum(amount) FILTER (WHERE line = 'marketing'), 0)    AS marketing,
           COALESCE(sum(amount) FILTER (WHERE line = 'rnd'), 0)          AS rnd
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
       revenue - cogs - gifts - stock_losses - opex + other_income AS operating_profit,
       marketing,
       rnd,
       revenue - cogs - gifts - stock_losses - opex + other_income - marketing - rnd AS net_profit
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
), facts (day, revenue, cogs, gifts, stock_losses, opex, other_income, marketing, rnd) AS (
    SELECT day,
           CASE WHEN is_gift THEN 0 ELSE amount END,
           CASE WHEN is_gift THEN 0 ELSE cogs END,
           CASE WHEN is_gift THEN cogs ELSE 0 END,
           0, 0, 0, 0, 0
    FROM recognized
    WHERE day IS NOT NULL
    UNION ALL
    SELECT sa.adjusted_on, 0, 0, 0, -sa.qty * c.unit_cost, 0, 0, 0, 0
    FROM stock_adjustments sa
    JOIN v_lot_cost c ON c.lot_id = sa.lot_id
    UNION ALL
    SELECT tx_on, 0, 0, 0, 0,
           CASE direction WHEN 'out' THEN amount ELSE 0 END,
           CASE direction WHEN 'in' THEN amount ELSE 0 END,
           0, 0
    FROM cash_tx
    WHERE activity = 'operating'
    UNION ALL
    SELECT tx_on, 0, 0, 0, 0, 0, 0,
           CASE WHEN activity = 'marketing' THEN signed ELSE 0 END,
           CASE WHEN activity = 'rnd' THEN signed ELSE 0 END
    FROM (SELECT tx_on, activity, CASE direction WHEN 'out' THEN amount ELSE -amount END AS signed
          FROM cash_tx WHERE activity IN ('marketing', 'rnd')) t
)
SELECT day,
       sum(revenue)      AS revenue,
       sum(cogs)         AS cogs,
       sum(gifts)        AS gifts,
       sum(stock_losses) AS stock_losses,
       sum(opex)         AS opex,
       sum(other_income) AS other_income,
       sum(revenue - cogs - gifts - stock_losses - opex + other_income - marketing - rnd) AS profit,
       sum(marketing)    AS marketing,
       sum(rnd)          AS rnd
FROM facts
GROUP BY day;

COMMENT ON COLUMN cash_tx.activity IS
    'operating — ОДДС и ОПиУ (операционные расходы); marketing, rnd — ОДДС и ОПиУ отдельными строками после '
    'операционной прибыли; production — ОДДС, в ОПиУ через себестоимость партий; investing — только ОДДС';

COMMENT ON VIEW v_profit_daily IS
    'Прибыль по дням после всех статей ОПиУ, включая маркетинг и R&D; оплаченный заказ и подарок — датой заказа. '
    'Вложения и амортизация не учтены.';
