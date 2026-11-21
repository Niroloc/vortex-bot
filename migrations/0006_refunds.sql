-- Возврат денег по заказу — платёж с отрицательной суммой. В ОДДС это расход «Возврат по заказу №…»,
-- оплачено по заказу = сумма платежей с возвратами.
ALTER TABLE payments DROP CONSTRAINT payments_amount_check;
ALTER TABLE payments ADD CONSTRAINT payments_amount_check CHECK (amount <> 0);
COMMENT ON COLUMN payments.amount IS 'Плюс — оплата, минус — возврат денег клиенту.';

CREATE OR REPLACE VIEW v_cashflow AS
SELECT p.paid_on                  AS day,
       CASE WHEN p.amount > 0 THEN 'in' ELSE 'out' END::cash_direction AS direction,
       'operating'::cash_activity AS activity,
       abs(p.amount)::numeric(12,2) AS amount,
       p.amount                   AS signed_amount,
       CASE WHEN p.amount > 0 THEN 'Заказ ' ELSE 'Возврат по заказу ' END
           || COALESCE('№' || o.number, 'id ' || o.id) AS comment,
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
