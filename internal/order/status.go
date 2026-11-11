package order

// Statuses — статусы заказа в порядке жизненного цикла (значения enum order_status).
var Statuses = []struct{ Code, Label string }{
	{"awaiting_payment", "⏳ Ожидает оплаты"},
	{"assembling", "📦 Собирается"},
	{"waiting_customer", "🕓 Ждёт трек от клиента"},
	{"shipped", "🚚 Отправлен"},
	{"delivered", "✅ Доставлен"},
	{"cancelled", "✖️ Отменён"},
}

// OpenStatuses — заказы, по которым ещё есть работа.
var OpenStatuses = []string{"awaiting_payment", "assembling", "waiting_customer"}

func StatusLabel(code string) string {
	for _, s := range Statuses {
		if s.Code == code {
			return s.Label
		}
	}
	return code
}

// StatusLabels и DeliveryLabels — подписи для отчётов.
func StatusLabels() map[string]string {
	m := map[string]string{}
	for _, s := range Statuses {
		m[s.Code] = s.Label
	}
	return m
}

func DeliveryLabels() map[string]string {
	m := map[string]string{}
	for _, d := range Deliveries {
		m[d.Code] = d.Label
	}
	return m
}
