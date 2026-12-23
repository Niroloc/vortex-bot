package report

import (
	"github.com/Niroloc/vortex-bot/internal/expense"
	"github.com/Niroloc/vortex-bot/internal/order"
)

var (
	directions    = map[string]string{"in": "Приход", "out": "Расход"}
	activities    = expense.ActivityLabels()
	statuses      = order.StatusLabels()
	deliveries    = order.DeliveryLabels()
	adjustReasons = map[string]string{"writeoff": "Списание", "inventory": "Инвентаризация"}
)

// All — отчёты в порядке показа в боте.
var All = []Report{
	{
		Code: "cash", Title: "ОДДС", Periodic: true,
		Sheets: []Sheet{
			{
				Name: "Движение денег",
				SQL: `SELECT day, direction::text, activity::text, signed_amount::float8, comment
					FROM v_cashflow WHERE day >= $1 AND day < $2
					ORDER BY day, direction`,
				Columns: []Column{
					{Title: "Дата", Format: Date, Width: 12},
					{Title: "Движение", Labels: directions, Width: 10},
					{Title: "Тип", Labels: activities, Width: 17},
					{Title: "Сумма", Format: Money, Sum: true},
					{Title: "Комментарий", Width: 44},
				},
			},
			{
				Name: "Баланс по дням",
				SQL: `SELECT day, inflow::float8, outflow::float8, net::float8, balance::float8
					FROM v_balance_daily WHERE day >= $1 AND day < $2 AND day <= current_date
					ORDER BY day`,
				Columns: []Column{
					{Title: "Дата", Format: Date, Width: 12},
					{Title: "Приход", Format: Money, Sum: true},
					{Title: "Расход", Format: Money, Sum: true},
					{Title: "Итог дня", Format: Money, Sum: true},
					{Title: "Баланс", Format: Money},
				},
				Note: "Баланс — доход минус расход нарастающим итогом с начала учёта.",
			},
		},
	},
	{
		Code: "pnl", Title: "ОПиУ", Periodic: true,
		Sheets: []Sheet{
			{
				Name: "ОПиУ по месяцам",
				SQL: `SELECT month, revenue::float8, cogs::float8, gross_profit::float8, gifts::float8,
						stock_losses::float8, opex::float8, other_income::float8, operating_profit::float8,
						marketing::float8, net_profit::float8
					FROM v_pnl_monthly WHERE month >= date_trunc('month', $1::date) AND month < $2
					ORDER BY month`,
				Columns: []Column{
					{Title: "Месяц", Format: Month},
					{Title: "Выручка", Format: Money, Sum: true},
					{Title: "Себестоимость", Format: Money, Sum: true},
					{Title: "Валовая прибыль", Format: Money, Sum: true, Width: 16},
					{Title: "Подарки", Format: Money, Sum: true},
					{Title: "Списания и недостачи", Format: Money, Sum: true, Width: 20},
					{Title: "Операционные расходы", Format: Money, Sum: true, Width: 20},
					{Title: "Прочие доходы", Format: Money, Sum: true},
					{Title: "Операционная прибыль", Format: Money, Sum: true, Width: 20},
					{Title: "Маркетинг", Format: Money, Sum: true},
					{Title: "Прибыль после маркетинга", Format: Money, Sum: true, Width: 24},
				},
				Note: "Операционная прибыль — регулярная деятельность; маркетинг — разовые траты ниже неё. " +
					"Всё до амортизации: вложения (пресс-форма и пр.) и R&D в ОПиУ не входят, см. листы «Вложения» и «R&D».",
			},
			{
				Name: "Прибыль по заказам",
				SQL: `SELECT number, ordered_on, COALESCE(customer, 'Розница'), status::text,
						qty::int, amount::float8, cogs::float8, profit::float8
					FROM v_order_totals
					WHERE status NOT IN ('cancelled', 'preorder') AND ordered_on >= $1 AND ordered_on < $2
					ORDER BY ordered_on, number NULLS LAST, order_id`,
				Columns: []Column{
					{Title: "№", Format: Int, Width: 6},
					{Title: "Дата", Format: Date, Width: 12},
					{Title: "Клиент", Width: 26},
					{Title: "Статус", Labels: statuses, Width: 22},
					{Title: "Дисков", Format: Int, Sum: true, Width: 8},
					{Title: "Сумма", Format: Money, Sum: true},
					{Title: "Себестоимость", Format: Money, Sum: true},
					{Title: "Прибыль", Format: Money, Sum: true},
				},
			},
			{
				Name: "Прибыль по дням",
				SQL: `SELECT day, revenue::float8, cogs::float8, gifts::float8, stock_losses::float8, opex::float8,
						other_income::float8, marketing::float8, profit::float8,
						(sum(profit) OVER (ORDER BY day))::float8
					FROM v_profit_daily WHERE day >= $1 AND day < $2
					ORDER BY day`,
				Columns: []Column{
					{Title: "Дата", Format: Date, Width: 12},
					{Title: "Выручка", Format: Money, Sum: true},
					{Title: "Себестоимость", Format: Money, Sum: true},
					{Title: "Подарки", Format: Money, Sum: true},
					{Title: "Списания и недостачи", Format: Money, Sum: true, Width: 20},
					{Title: "Операционные расходы", Format: Money, Sum: true, Width: 20},
					{Title: "Прочие доходы", Format: Money, Sum: true},
					{Title: "Маркетинг", Format: Money, Sum: true},
					{Title: "Прибыль дня", Format: Money, Sum: true},
					{Title: "Накопленная", Format: Money},
				},
				Note: "Оплаченный заказ и подарок — датой заказа. Только дни с движением; накопленная — с начала периода.",
			},
			{
				Name: "Вложения", AllTime: true,
				SQL: `SELECT tx_on, comment, amount::float8 FROM cash_tx
					WHERE activity = 'investing' AND direction = 'out' ORDER BY tx_on, id`,
				Columns: []Column{
					{Title: "Дата", Format: Date, Width: 12},
					{Title: "Вложение", Width: 34},
					{Title: "Сумма", Format: Money, Sum: true},
				},
				Note: "За всё время, независимо от периода отчёта.",
			},
			{
				Name: "R&D", AllTime: true,
				SQL: `SELECT tx_on, comment, (CASE direction WHEN 'out' THEN amount ELSE -amount END)::float8
					FROM cash_tx WHERE activity = 'rnd' ORDER BY tx_on, id`,
				Columns: []Column{
					{Title: "Дата", Format: Date, Width: 12},
					{Title: "Трата", Width: 34},
					{Title: "Сумма", Format: Money, Sum: true},
				},
				Note: "За всё время, независимо от периода отчёта. Приход (возврат) — с минусом. В ОПиУ не входит.",
			},
		},
	},
	{
		Code: "orders", Title: "Заказы", Periodic: true,
		Sheets: []Sheet{{
			Name: "Заказы",
			SQL: `SELECT t.number, t.ordered_on, COALESCE(t.customer, 'Розница'), t.status::text,
					t.delivery_method::text, t.track_number,
					(SELECT string_agg(p.name || ' · ' || b.name || ' × ' || oi.qty, '; ' ORDER BY oi.id)
					 FROM order_items oi
					 JOIN lots l     ON l.id = oi.lot_id
					 JOIN products p ON p.id = l.product_id
					 JOIN batches b  ON b.id = l.batch_id
					 WHERE oi.order_id = t.order_id),
					t.qty::int, t.amount::float8, t.paid::float8, t.comment
				FROM v_order_totals t
				WHERE t.ordered_on >= $1 AND t.ordered_on < $2
				ORDER BY t.ordered_on, t.number NULLS LAST, t.order_id`,
			Columns: []Column{
				{Title: "№", Format: Int, Width: 6},
				{Title: "Дата", Format: Date, Width: 12},
				{Title: "Клиент", Width: 26},
				{Title: "Статус", Labels: statuses, Width: 22},
				{Title: "Доставка", Labels: deliveries, Width: 11},
				{Title: "Трек", Width: 18},
				{Title: "Позиции", Width: 50},
				{Title: "Дисков", Format: Int, Sum: true, Width: 8},
				{Title: "Сумма", Format: Money, Sum: true},
				{Title: "Оплачено", Format: Money, Sum: true},
				{Title: "Комментарий", Width: 40},
			},
			Note: "Предзаказы — без суммы, со склада не списываются и в ОПиУ не входят.",
		}},
	},
	{
		Code: "stock", Title: "Склад",
		Sheets: []Sheet{
			{
				Name: "Остатки",
				SQL: `SELECT product, batch, qty_produced, qty_sold::int, qty_adjusted::int, qty_left::int,
						unit_cost::float8, value_left::float8
					FROM v_stock ORDER BY product, lot_id`,
				Columns: []Column{
					{Title: "Товар", Width: 30},
					{Title: "Партия", Width: 16},
					{Title: "Выпущено", Format: Int, Sum: true, Width: 10},
					{Title: "Продано", Format: Int, Sum: true, Width: 10},
					{Title: "Корректировки", Format: Int, Sum: true},
					{Title: "Остаток", Format: Int, Sum: true, Width: 10},
					{Title: "Себестоимость, шт", Format: Money, Width: 17},
					{Title: "Стоимость остатка", Format: Money, Sum: true, Width: 17},
				},
				Note: "«Продано» включает подарки и неоплаченные заказы; отменённые не учитываются.",
			},
			{
				Name: "Корректировки",
				SQL: `SELECT sa.adjusted_on, s.product, s.batch, sa.reason::text, sa.qty,
						(sa.qty * s.unit_cost)::float8, COALESCE(sa.note, '')
					FROM stock_adjustments sa JOIN v_stock s ON s.lot_id = sa.lot_id
					ORDER BY sa.adjusted_on, sa.id`,
				Columns: []Column{
					{Title: "Дата", Format: Date, Width: 12},
					{Title: "Товар", Width: 30},
					{Title: "Партия", Width: 16},
					{Title: "Причина", Labels: adjustReasons, Width: 16},
					{Title: "Штук", Format: Int, Sum: true, Width: 8},
					{Title: "По себестоимости", Format: Money, Sum: true, Width: 17},
					{Title: "Комментарий", Width: 40},
				},
				Note: "Списания и итоги инвентаризаций за всё время. В ОПиУ попадают как «потери запасов».",
			},
			{
				Name: "Производство",
				SQL:  `SELECT spent::float8, allocated::float8, unallocated::float8 FROM v_unallocated_production`,
				Columns: []Column{
					{Title: "Потрачено на производство", Format: Money, Width: 26},
					{Title: "Разнесено по партиям", Format: Money, Width: 22},
					{Title: "Не разнесено", Format: Money, Width: 16},
				},
				Note: "«Не разнесено» — материал и работы, ещё не вошедшие в себестоимость партий.",
			},
		},
	},
	{
		Code: "customers", Title: "Клиенты",
		Sheets: []Sheet{{
			Name: "Клиенты",
			SQL: `SELECT name, vk_url, phone, tg_username, orders::int, total_spent::float8, last_order_on
				FROM v_customers ORDER BY total_spent DESC, name`,
			Columns: []Column{
				{Title: "Клиент", Width: 28},
				{Title: "ВК", Width: 24},
				{Title: "Телефон", Width: 16},
				{Title: "Telegram", Width: 16},
				{Title: "Заказов", Format: Int, Sum: true, Width: 9},
				{Title: "Сумма покупок", Format: Money, Sum: true, Width: 15},
				{Title: "Последний заказ", Format: Date, Width: 15},
			},
		}},
	},
}
