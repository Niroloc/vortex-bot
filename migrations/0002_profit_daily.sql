-- Прибыль по дням для графика накопленной прибыли.
-- Заказ учитывается в день, когда он оплачен полностью (сумма платежей достигла суммы заказа);
-- подарок (сумма 0) — в день заказа. Неоплаченные и отменённые не учитываются.
-- Остальные статьи как в v_pnl_monthly: списания по дате корректировки, операционные расходы по дате платежа.

CREATE VIEW v_profit_daily AS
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
    WHERE t.status <> 'cancelled'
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

COMMENT ON VIEW v_profit_daily IS
    'Прибыль по дням; заказ — в день полной оплаты, подарок — в день заказа. Вложения и амортизация не учтены.';
