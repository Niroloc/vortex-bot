-- Статьи расходов убираем: трата классифицируется только типом (activity), подробности — в комментарии.
-- Чтобы не потерять смысл, пустой комментарий заполняется названием бывшей статьи.

UPDATE cash_tx
SET comment = CASE category
        WHEN 'material' THEN 'Материал'
        WHEN 'casting'  THEN 'Литьё'
        WHEN 'printing' THEN 'Тампопечать'
        WHEN 'delivery' THEN 'Доставка'
        WHEN 'tooling'  THEN 'Оснастка'
        WHEN 'services' THEN 'Сервисы'
        ELSE 'Прочее'
    END
WHERE comment IS NULL OR btrim(comment) = '';

DROP VIEW v_balance_daily;
DROP VIEW v_cashflow;

ALTER TABLE cash_tx DROP COLUMN category;
DROP TYPE cash_category;

-- ОДДС: единая лента движения денег (оплаты заказов + cash_tx).
CREATE VIEW v_cashflow AS
SELECT p.paid_on                  AS day,
       'in'::cash_direction       AS direction,
       'operating'::cash_activity AS activity,
       p.amount,
       p.amount                   AS signed_amount,
       'Заказ ' || COALESCE('№' || o.number, 'id ' || o.id) AS comment,
       p.order_id
FROM payments p
JOIN orders o ON o.id = p.order_id
WHERE p.status = 'succeeded'
UNION ALL
SELECT tx_on,
       direction,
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

COMMENT ON COLUMN cash_tx.activity IS
    'operating — ОДДС и ОПиУ (операционные расходы); production — ОДДС, в ОПиУ через себестоимость партий; investing — только ОДДС';
