-- Оплата заказа следует за статусом: «Собирается», «Ждёт трек», «Отправлен», «Доставлен» — один приход
-- на сумму заказа датой заказа; «Ожидает оплаты» и «Предзаказ» — без платежей. Отменённые не трогаем
-- (их приход и возможный возврат — уже случившиеся движения). Бот поддерживает это правило сам;
-- здесь выравниваем то, что было внесено раньше (например, «Отметить оплату» датой нажатия).
DELETE FROM payments p USING orders o
WHERE o.id = p.order_id AND o.status <> 'cancelled';

INSERT INTO payments (order_id, paid_on, amount)
SELECT id, ordered_on, amount
FROM orders
WHERE status IN ('assembling', 'waiting_customer', 'shipped', 'delivered') AND amount > 0;
