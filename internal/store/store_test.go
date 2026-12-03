package store_test

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Niroloc/vortex-bot/internal/chart"
	"github.com/Niroloc/vortex-bot/internal/db"
	"github.com/Niroloc/vortex-bot/internal/report"
	"github.com/Niroloc/vortex-bot/internal/store"
	"github.com/Niroloc/vortex-bot/migrations"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Интеграционный тест. Пересоздаёт схему public, поэтому требует отдельную базу с «test» в имени:
// VORTEX_TEST_DATABASE_URL=postgresql://postgres:x@127.0.0.1:55433/vortex_test go test ./...
func testStore(t *testing.T) (*store.Store, *pgxpool.Pool) {
	url := os.Getenv("VORTEX_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("VORTEX_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	pool, err := db.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	var name string
	if err := pool.QueryRow(ctx, `SELECT current_database()`).Scan(&name); err != nil || !strings.Contains(name, "test") {
		t.Fatalf("refusing to wipe database %q: name must contain \"test\"", name)
	}
	if _, err := pool.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public`); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(ctx, pool, migrations.FS); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO products (name) VALUES ('INTRO RED'), ('INTRO BLUE');
		INSERT INTO batches (name, cost) VALUES ('INTRO', 1000), ('ICE CREAM', 300);
		INSERT INTO lots (batch_id, product_id, qty_produced) VALUES (1, 1, 6), (1, 2, 4), (2, 1, 3);
		INSERT INTO customers (name) VALUES ('Анна Бокова'), ('Мария Анисимова'), ('Ирина 100%');
		INSERT INTO orders (number, customer_id, ordered_on, status, delivery_method, amount)
			VALUES (5, 2, '2026-10-20', 'shipped', 'yandex', 1600);
		INSERT INTO order_items (order_id, lot_id, qty) VALUES (1, 1, 2);
	`); err != nil {
		t.Fatal(err)
	}
	return store.New(pool), pool
}

func names(cs []store.Customer) string {
	var s []string
	for _, c := range cs {
		s = append(s, c.Name)
	}
	return strings.Join(s, ",")
}

func TestSearchCustomers(t *testing.T) {
	st, _ := testStore(t)
	ctx := context.Background()
	for q, want := range map[string]string{
		"":     "Мария Анисимова,Анна Бокова,Ирина 100%", // сначала с недавними заказами
		"ан":   "Мария Анисимова,Анна Бокова",            // начало любого слова, без учёта регистра
		"бок":  "Анна Бокова",
		"нна":  "", // не с начала слова
		"100%": "Ирина 100%",
		"%":    "", // спецсимволы LIKE экранированы
	} {
		cs, err := st.SearchCustomers(ctx, q, 10)
		if err != nil {
			t.Fatal(err)
		}
		if got := names(cs); got != want {
			t.Errorf("SearchCustomers(%q) = %q, want %q", q, got, want)
		}
	}
}

func TestSearchLots(t *testing.T) {
	st, _ := testStore(t)
	lots, err := st.SearchLots(context.Background(), "red", 10)
	if err != nil {
		t.Fatal(err)
	}
	// FIFO: сначала лот первой партии; себестоимость 1000/10 и 300/3
	if len(lots) != 2 || lots[0].Batch != "INTRO" || lots[0].QtyLeft != 4 || lots[0].UnitCost != 100 || lots[1].QtyLeft != 3 {
		t.Errorf("SearchLots = %+v", lots)
	}
}

func TestCreateOrder(t *testing.T) {
	st, pool := testStore(t)
	ctx := context.Background()
	day := time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)

	n, err := st.CreateOrder(ctx, store.NewOrder{
		NewCustomerName: "Новая Клиентка", OrderedOn: day, Delivery: "ozon", Paid: true, Amount: 3200,
		Items: []store.NewItem{{LotID: 1, Qty: 3}, {LotID: 2, Qty: 1}},
	})
	if err != nil || n != 6 {
		t.Fatalf("CreateOrder = %d, %v; want number 6", n, err)
	}
	var status, customer string
	var paid, profit float64
	var qty int
	if err := pool.QueryRow(ctx, `SELECT status, customer, paid::float8, qty::int, profit::float8 FROM v_order_totals WHERE number = 6`).
		Scan(&status, &customer, &paid, &qty, &profit); err != nil {
		t.Fatal(err)
	}
	// себестоимость лотов партии INTRO: 1000 / 10 = 100 за диск
	if status != "assembling" || customer != "Новая Клиентка" || paid != 3200 || qty != 4 || profit != 2800 {
		t.Errorf("order 6: %s %s paid=%v qty=%d profit=%v", status, customer, paid, qty, profit)
	}

	// Розница без оплаты: без клиента, ждёт оплаты, платежа нет
	n, err = st.CreateOrder(ctx, store.NewOrder{OrderedOn: day, Delivery: "pickup", Amount: 500,
		Items: []store.NewItem{{LotID: 3, Qty: 1}}})
	if err != nil || n != 7 {
		t.Fatalf("retail CreateOrder = %d, %v", n, err)
	}
	var customerID *int
	var payments int
	if err := pool.QueryRow(ctx, `SELECT customer_id, status, (SELECT count(*) FROM payments p WHERE p.order_id = o.id)::int
		FROM orders o WHERE number = 7`).Scan(&customerID, &status, &payments); err != nil {
		t.Fatal(err)
	}
	if customerID != nil || status != "awaiting_payment" || payments != 0 {
		t.Errorf("retail order: %v %s %d", customerID, status, payments)
	}

	// Остаток лота 1 теперь 1: две строки по одному лоту суммируются, заказ целиком откатывается
	_, err = st.CreateOrder(ctx, store.NewOrder{OrderedOn: day, Delivery: "pickup", NewCustomerName: "Откат",
		Items: []store.NewItem{{LotID: 1, Qty: 1}, {LotID: 1, Qty: 1}}})
	var noStock *store.ErrNoStock
	if !errors.As(err, &noStock) || noStock.Want != 2 || noStock.Lot.QtyLeft != 1 {
		t.Fatalf("expected ErrNoStock, got %v", err)
	}
	var rolledBack int
	if err := pool.QueryRow(ctx, `SELECT count(*)::int FROM customers WHERE name = 'Откат'`).Scan(&rolledBack); err != nil || rolledBack != 0 {
		t.Errorf("customer from failed order must be rolled back: %d %v", rolledBack, err)
	}
}

func TestOrderLifecycle(t *testing.T) {
	st, _ := testStore(t)
	ctx := context.Background()
	day := time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)
	n, err := st.CreateOrder(ctx, store.NewOrder{CustomerID: 1, OrderedOn: day, Delivery: "yandex", Amount: 2000,
		Items: []store.NewItem{{LotID: 2, Qty: 2}}})
	if err != nil {
		t.Fatal(err)
	}
	found, err := st.SearchOrders(ctx, strconv.Itoa(n), 5)
	if err != nil || len(found) != 1 || found[0].Status != "awaiting_payment" {
		t.Fatalf("SearchOrders by number: %+v %v", found, err)
	}
	id := found[0].ID
	if byName, _ := st.SearchOrders(ctx, "бок", 5); len(byName) != 1 || byName[0].ID != id {
		t.Errorf("SearchOrders by name: %+v", byName)
	}

	open, _ := st.OpenOrders(ctx, []string{"awaiting_payment", "assembling"}, 10)
	if len(open) != 1 || open[0].ID != id {
		t.Errorf("OpenOrders: %+v (shipped seed order must be excluded)", open)
	}

	if err := st.MarkPaid(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := st.MarkPaid(ctx, id); !errors.Is(err, store.ErrNothingToPay) {
		t.Errorf("second MarkPaid = %v", err)
	}
	if err := st.SetTrack(ctx, id, "  YA123 "); err != nil {
		t.Fatal(err)
	}
	o, err := st.Order(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if o.Status != "assembling" || o.Paid != 2000 || o.Track == nil || *o.Track != "YA123" ||
		len(o.Items) != 1 || o.Items[0].Product != "INTRO BLUE" || o.Cost != 200 {
		t.Errorf("after paid+track: %+v %+v", o.OrderSummary, o.Items)
	}
	if err := st.SetTrack(ctx, id, ""); err != nil {
		t.Fatal(err)
	}
	if err := st.SetStatus(ctx, id, "cancelled"); err != nil {
		t.Fatal(err)
	}
	if o, _ = st.Order(ctx, id); o.Track != nil || o.Status != "cancelled" {
		t.Errorf("after clear+cancel: %+v", o.OrderSummary)
	}
	lot, _ := st.Lot(ctx, 2)
	if lot.QtyLeft != 4 {
		t.Errorf("cancelled order must return stock, left %d", lot.QtyLeft)
	}
}

// Все отчёты собираются на реальной схеме: ловит опечатки в SQL отчётов.
func TestReportsBuild(t *testing.T) {
	st, _ := testStore(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)
	for _, r := range report.All {
		for _, p := range report.Periods(now) {
			if _, err := report.Build(ctx, st, r, p); err != nil {
				t.Errorf("%s / %s: %v", r.Title, p.Title, err)
			}
			if !r.Periodic {
				break
			}
		}
	}
}

// Все графики строятся на реальной схеме.
func TestChartsRender(t *testing.T) {
	st, _ := testStore(t)
	ctx := context.Background()
	day := time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)
	if _, err := st.CreateOrder(ctx, store.NewOrder{CustomerID: 1, OrderedOn: day, Delivery: "pickup", Paid: true, Amount: 900,
		Items: []store.NewItem{{LotID: 2, Qty: 1}}}); err != nil {
		t.Fatal(err)
	}
	for _, c := range chart.All {
		for _, p := range report.Periods(time.Now()) {
			png, _, err := chart.Render(ctx, st, c, p)
			if err != nil && !errors.Is(err, chart.ErrNoData) {
				t.Errorf("%s / %s: %v", c.Title, p.Title, err)
			}
			if err == nil && len(png) < 1000 {
				t.Errorf("%s / %s: png too small", c.Title, p.Title)
			}
		}
	}
}

// Прибыль по дням: заказ учитывается в день полной оплаты.
func TestProfitDaily(t *testing.T) {
	st, pool := testStore(t)
	ctx := context.Background()
	d1 := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	n, err := st.CreateOrder(ctx, store.NewOrder{CustomerID: 1, OrderedOn: d1, Delivery: "pickup", Amount: 1000,
		Items: []store.NewItem{{LotID: 2, Qty: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	var id int
	if err := pool.QueryRow(ctx, `SELECT id FROM orders WHERE number = $1`, n).Scan(&id); err != nil {
		t.Fatal(err)
	}
	profitOn := func(day string) (v float64) {
		_ = pool.QueryRow(ctx, `SELECT COALESCE(sum(profit), 0)::float8 FROM v_profit_daily WHERE day = $1`, day).Scan(&v)
		return v
	}
	if v := profitOn("2026-11-01"); v != 0 {
		t.Errorf("unpaid order must not count, got %v", v)
	}
	// оплата — сменой статуса, в любой день: деньги и прибыль — датой заказа (себестоимость INTRO BLUE — 100)
	if err := st.SetStatus(ctx, id, "shipped"); err != nil {
		t.Fatal(err)
	}
	if v := profitOn("2026-11-01"); v != 900 {
		t.Errorf("paid order on order date: %v", v)
	}
	if err := st.SetStatus(ctx, id, "awaiting_payment"); err != nil {
		t.Fatal(err)
	}
	if v := profitOn("2026-11-01"); v != 0 {
		t.Errorf("back to awaiting payment must drop income: %v", v)
	}
}

func TestBatches(t *testing.T) {
	st, pool := testStore(t)
	ctx := context.Background()
	day := time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)
	if _, err := st.CreateBatch(ctx, " INTRO ", "1", day); !errors.Is(err, store.ErrDuplicate) {
		t.Errorf("duplicate batch name: %v", err)
	}
	id, err := st.CreateBatch(ctx, "SPRING", "1000", day)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddLot(ctx, id, 0, "SPRING GREEN", 6); err != nil {
		t.Fatal(err)
	}
	if err := st.AddLot(ctx, id, 1, "", 4); err != nil { // INTRO RED
		t.Fatal(err)
	}
	if err := st.AddLot(ctx, id, 1, "", 1); err == nil {
		t.Error("same product twice in a batch must fail")
	}
	if err := st.AddLot(ctx, id, 0, "INTRO BLUE", 1); !errors.Is(err, store.ErrDuplicate) {
		t.Errorf("new product with existing name: %v", err)
	}
	b, err := st.Batch(ctx, id)
	if err != nil || len(b.Lots) != 2 || b.QtyProduced != 10 || b.Cost != 1000 {
		t.Fatalf("Batch: %+v %v", b, err)
	}
	var green, red int
	for _, l := range b.Lots {
		if l.Product == "SPRING GREEN" {
			green = l.ID
		} else {
			red = l.ID
		}
	}
	if _, err := st.CreateOrder(ctx, store.NewOrder{OrderedOn: day, Delivery: "pickup", Amount: 500,
		Items: []store.NewItem{{LotID: green, Qty: 3}}}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetLotQty(ctx, green, 2); err == nil {
		t.Error("qty below sold must fail")
	}
	if err := st.SetLotQty(ctx, green, 0); err == nil {
		t.Error("deleting a lot with sales must fail")
	}
	if err := st.SetLotQty(ctx, red, 0); err != nil {
		t.Errorf("deleting a clean lot: %v", err)
	}
	if err := st.SetBatchCost(ctx, id, "1200.50"); err != nil {
		t.Fatal(err)
	}
	l, _ := st.Lot(ctx, green)
	if l.QtyLeft != 3 || l.UnitCost < 200.08 || l.UnitCost > 200.09 { // 1200.50 / 6
		t.Errorf("after cost change and lot delete: %+v", l)
	}
	if err := st.SetBatchName(ctx, id, "ICE CREAM"); !errors.Is(err, store.ErrDuplicate) {
		t.Errorf("rename to existing: %v", err)
	}
	list, _ := st.Batches(ctx)
	if len(list) != 3 || list[0].Name != "SPRING" || list[0].QtyLeft != 3 {
		t.Errorf("Batches: %+v", list)
	}
	var unalloc float64
	_ = pool.QueryRow(ctx, `SELECT unallocated::float8 FROM v_unallocated_production`).Scan(&unalloc)
	if v, err := st.UnallocatedProduction(ctx); err != nil || v != unalloc || v != -2500.5 {
		t.Errorf("UnallocatedProduction = %v, %v (no production cash in seed, batches 1000+300+1200.50)", v, err)
	}
}

func TestCashTx(t *testing.T) {
	st, pool := testStore(t)
	ctx := context.Background()
	day := time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)
	opex, err := st.CreateCashTx(ctx, store.NewCashTx{On: day, Direction: "out", Activity: "operating",
		Amount: "6000.50", Comment: " тильда "})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateCashTx(ctx, store.NewCashTx{On: day, Direction: "out", Activity: "production",
		Amount: "11875"}); err != nil {
		t.Fatal(err)
	}
	var pnlOpex, unalloc float64
	_ = pool.QueryRow(ctx, `SELECT opex::float8 FROM v_pnl_monthly WHERE month = '2026-11-01'`).Scan(&pnlOpex)
	_ = pool.QueryRow(ctx, `SELECT unallocated::float8 FROM v_unallocated_production`).Scan(&unalloc)
	if pnlOpex != 6000.5 || unalloc != 11875-1300 {
		t.Errorf("operating must reach ОПиУ, production only unallocated: opex=%v unalloc=%v", pnlOpex, unalloc)
	}
	recent, _ := st.RecentCashTx(ctx, 10)
	if len(recent) != 2 || recent[1].ID != opex || recent[1].Comment != "тильда" || recent[1].Amount != 6000.5 {
		t.Errorf("RecentCashTx: %+v", recent)
	}
	if err := st.DeleteCashTx(ctx, opex); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CashTxByID(ctx, opex); err == nil {
		t.Error("deleted tx must be gone")
	}
}

func TestSetCashActivity(t *testing.T) {
	st, _ := testStore(t)
	ctx := context.Background()
	id, err := st.CreateCashTx(ctx, store.NewCashTx{On: time.Date(2026, 10, 30, 0, 0, 0, 0, time.UTC),
		Direction: "out", Activity: "operating", Amount: "3614", Comment: "пресс для тиснения"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetCashActivity(ctx, id, "investing"); err != nil {
		t.Fatal(err)
	}
	if tx, _ := st.CashTxByID(ctx, id); tx.Activity != "investing" {
		t.Errorf("activity = %s", tx.Activity)
	}
}

func TestCashTxPage(t *testing.T) {
	st, _ := testStore(t)
	ctx := context.Background()
	for i := 1; i <= 7; i++ {
		if _, err := st.CreateCashTx(ctx, store.NewCashTx{On: time.Date(2026, 11, i, 0, 0, 0, 0, time.UTC),
			Direction: "out", Activity: "operating", Amount: strconv.Itoa(i * 100), Comment: "т" + strconv.Itoa(i)}); err != nil {
			t.Fatal(err)
		}
	}
	p1, total, err := st.CashTxPage(ctx, 0, 3)
	if err != nil || total != 7 || len(p1) != 3 || p1[0].Comment != "т7" {
		t.Fatalf("page 1: %+v total=%d %v", p1, total, err)
	}
	p3, total, _ := st.CashTxPage(ctx, 6, 3)
	if total != 7 || len(p3) != 1 || p3[0].Comment != "т1" {
		t.Errorf("last page: %+v total=%d", p3, total)
	}
	if p, total, _ := st.CashTxPage(ctx, 30, 3); len(p) != 0 || total != 7 {
		t.Errorf("past the end: %+v total=%d", p, total)
	}
}

func TestCustomers(t *testing.T) {
	st, _ := testStore(t)
	ctx := context.Background()
	cs, total, err := st.CustomerPage(ctx, 0, 2)
	if err != nil || total != 3 || len(cs) != 2 {
		t.Fatalf("page: %v %d %d", err, total, len(cs))
	}
	if cs[0].Name != "Мария Анисимова" || cs[0].Orders != 1 || cs[0].Spent != 1600 {
		t.Fatalf("first must be the one with orders: %+v", cs[0])
	}
	if cs, total, err = st.CustomerPage(ctx, 30, 2); err != nil || total != 3 || len(cs) != 0 {
		t.Fatalf("past end: %v %d %d", err, total, len(cs))
	}
	id, err := st.CreateCustomer(ctx, " Ольга Петрова ")
	if err != nil {
		t.Fatal(err)
	}
	var dup *store.ErrCustomerExists
	if _, err := st.CreateCustomer(ctx, "ольга петрова"); !errors.As(err, &dup) || dup.ID != id {
		t.Fatalf("duplicate: %v", err)
	}
	if err := st.SetCustomerField(ctx, id, "name", "Анна Бокова"); !errors.As(err, &dup) {
		t.Fatalf("rename to existing: %v", err)
	}
	if err := st.SetCustomerField(ctx, id, "name", " "); !errors.Is(err, store.ErrEmptyName) {
		t.Fatalf("empty name: %v", err)
	}
	if err := st.SetCustomerField(ctx, id, "id", "1"); err == nil {
		t.Fatal("unknown field must fail")
	}
	for f, v := range map[string]string{"phone": "+79990001122", "vk": "vk.com/olga", "tg": "olga", "note": "бордер"} {
		if err := st.SetCustomerField(ctx, id, f, v); err != nil {
			t.Fatal(f, err)
		}
	}
	c, err := st.CustomerInfo(ctx, id)
	if err != nil || c.Phone != "+79990001122" || c.VK != "vk.com/olga" || c.TG != "olga" || c.Note != "бордер" || c.Orders != 0 {
		t.Fatalf("info: %v %+v", err, c)
	}
	if err := st.SetCustomerField(ctx, id, "note", ""); err != nil {
		t.Fatal(err)
	}
	if c, _ = st.CustomerInfo(ctx, id); c.Note != "" {
		t.Fatalf("note not cleared: %q", c.Note)
	}
	orders, err := st.CustomerOrders(ctx, 2, 10)
	if err != nil || len(orders) != 1 || *orders[0].Number != 5 {
		t.Fatalf("orders: %v %+v", err, orders)
	}
}

func TestStockAdjustments(t *testing.T) {
	st, pool := testStore(t)
	ctx := context.Background()
	day := time.Date(2026, 11, 11, 0, 0, 0, 0, time.UTC)
	left := func(lot int) int {
		l, err := st.Lot(ctx, lot)
		if err != nil {
			t.Fatal(err)
		}
		return l.QtyLeft
	}
	// лот 1: выпущено 6, в заказе 2 → остаток 4
	var noStock *store.ErrNoStock
	if err := st.WriteOff(ctx, 1, day, 5, "брак"); !errors.As(err, &noStock) {
		t.Fatalf("writeoff over stock: %v", err)
	}
	if err := st.WriteOff(ctx, 1, day, 0, ""); !errors.Is(err, store.ErrBadQty) {
		t.Fatalf("zero writeoff: %v", err)
	}
	if err := st.WriteOff(ctx, 1, day, 1, "брак"); err != nil || left(1) != 3 {
		t.Fatalf("writeoff: %v, left %d", err, left(1))
	}
	if _, err := st.Inventory(ctx, 1, day, 3, ""); !errors.Is(err, store.ErrNoDifference) {
		t.Fatalf("no difference: %v", err)
	}
	if d, err := st.Inventory(ctx, 1, day, 5, "нашлись"); err != nil || d != 2 || left(1) != 5 {
		t.Fatalf("inventory +: %v %d left %d", err, d, left(1))
	}
	as, total, err := st.AdjustmentPage(ctx, 0, 10)
	if err != nil || total != 2 || as[0].Qty != 2 || as[0].Reason != "inventory" || as[1].Qty != -1 || as[1].Note != "брак" {
		t.Fatalf("page: %v %d %+v", err, total, as)
	}
	// найденные диски продали — удалить оприходование нельзя
	if _, err := st.CreateOrder(ctx, store.NewOrder{OrderedOn: day, Delivery: "pickup", Amount: 3000,
		Items: []store.NewItem{{LotID: 1, Qty: 4}}}); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteAdjustment(ctx, as[0].ID); !errors.As(err, &noStock) {
		t.Fatalf("delete must be blocked: %v", err)
	}
	if err := st.DeleteAdjustment(ctx, as[1].ID); err != nil || left(1) != 2 {
		t.Fatalf("delete writeoff: %v, left %d", err, left(1))
	}
	// лот с нулевым остатком находится для инвентаризации
	if _, err := st.Inventory(ctx, 3, day, 0, ""); err != nil {
		t.Fatal(err)
	}
	lots, err := st.SearchAllLots(ctx, "ICE", 10)
	if err != nil || len(lots) != 1 || lots[0].QtyLeft != 0 {
		t.Fatalf("all lots: %v %+v", err, lots)
	}
	// корректировки — в прибыли по дням по себестоимости: +2 × 100 по лоту 1, −3 × 100 по лоту 3
	var profit float64
	if err := pool.QueryRow(ctx, `SELECT COALESCE(sum(profit), 0)::float8 FROM v_profit_daily WHERE day = $1`, day).
		Scan(&profit); err != nil || profit != -100 {
		t.Fatalf("profit: %v %v", err, profit)
	}
}

func TestPreorder(t *testing.T) {
	st, pool := testStore(t)
	ctx := context.Background()
	day := time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC)
	left := func() int {
		l, err := st.Lot(ctx, 3) // ICE CREAM: выпущено 3
		if err != nil {
			t.Fatal(err)
		}
		return l.QtyLeft
	}
	// больше, чем есть, и без суммы — предзаказ можно
	n, err := st.CreateOrder(ctx, store.NewOrder{CustomerID: 1, OrderedOn: day, Delivery: "yandex", Preorder: true,
		Amount: 999, Paid: true, Comment: "ждёт новую партию", Items: []store.NewItem{{LotID: 3, Qty: 5}}})
	if err != nil || left() != 3 {
		t.Fatalf("preorder: %v, left %d", err, left())
	}
	var id int
	var amount *float64
	if err := pool.QueryRow(ctx, `SELECT id, amount::float8 FROM orders WHERE number = $1 AND status = 'preorder'`, n).
		Scan(&id, &amount); err != nil || amount != nil {
		t.Fatalf("stored: %v %v", err, amount)
	}
	o, err := st.Order(ctx, id)
	if err != nil || !o.IsPreorder() || !o.NoAmount || o.Comment != "ждёт новую партию" || o.Items[0].LotID != 3 {
		t.Fatalf("order: %v %+v", err, o)
	}
	var paid float64
	_ = pool.QueryRow(ctx, `SELECT COALESCE(sum(amount), 0)::float8 FROM payments WHERE order_id = $1`, id).Scan(&paid)
	if paid != 0 {
		t.Fatal("preorder must not be paid")
	}
	// клиенту и в ОПиУ не считается
	c, _ := st.CustomerInfo(ctx, 1)
	var revenue float64
	_ = pool.QueryRow(ctx, `SELECT COALESCE(sum(revenue), 0)::float8 FROM v_pnl_monthly WHERE month = '2026-11-01'`).Scan(&revenue)
	if c.Orders != 0 || revenue != 0 {
		t.Fatalf("counted: orders %d revenue %v", c.Orders, revenue)
	}
	// сменой статуса предзаказ не оформить
	if err := st.SetStatus(ctx, id, "shipped"); !errors.Is(err, store.ErrStatusTransition) {
		t.Fatalf("status transition: %v", err)
	}
	if err := st.SetStatus(ctx, 1, "preorder"); !errors.Is(err, store.ErrStatusTransition) {
		t.Fatalf("regular to preorder: %v", err)
	}
	// оформление: склад проверяется, номер сохраняется
	conv := store.NewOrder{CustomerID: 1, OrderedOn: day, Delivery: "yandex", Amount: 2400, Paid: true,
		Comment: "оформлен", ReplaceID: id, Items: []store.NewItem{{LotID: 3, Qty: 5}}}
	var noStock *store.ErrNoStock
	if _, err := st.CreateOrder(ctx, conv); !errors.As(err, &noStock) {
		t.Fatalf("convert must check stock: %v", err)
	}
	conv.Items[0].Qty = 2
	if m, err := st.CreateOrder(ctx, conv); err != nil || m != n || left() != 1 {
		t.Fatalf("convert: %v number %d (want %d), left %d", err, m, n, left())
	}
	if o, _ = st.Order(ctx, id); o.Status != "assembling" || o.Amount != 2400 || o.Paid != 2400 || len(o.Items) != 1 {
		t.Fatalf("converted: %+v", o)
	}
	// повторное сохранение — уже правка: статус и платежи не меняются, свои 2 диска не мешают
	if _, err := st.CreateOrder(ctx, conv); err != nil {
		t.Fatalf("edit after convert: %v", err)
	}
	if o, _ = st.Order(ctx, id); o.Status != "assembling" || o.Paid != 2400 || left() != 1 {
		t.Fatalf("after edit: %+v left %d", o, left())
	}
	conv.Preorder = true
	if _, err := st.CreateOrder(ctx, conv); !errors.Is(err, store.ErrStatusTransition) {
		t.Fatalf("order back to preorder: %v", err)
	}
	// отменённый предзаказ можно вернуть в предзаказ
	n2, _ := st.CreateOrder(ctx, store.NewOrder{OrderedOn: day, Delivery: "pickup", Preorder: true, Comment: "x"})
	var id2 int
	_ = pool.QueryRow(ctx, `SELECT id FROM orders WHERE number = $1`, n2).Scan(&id2)
	if err := st.SetStatus(ctx, id2, "cancelled"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetStatus(ctx, id2, "preorder"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetComment(ctx, id2, " "); err != nil {
		t.Fatal(err)
	}
	if o, _ = st.Order(ctx, id2); o.Comment != "" {
		t.Fatalf("comment not cleared: %q", o.Comment)
	}
}

func TestEditPaymentsRefunds(t *testing.T) {
	st, pool := testStore(t)
	ctx := context.Background()
	day := time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC)
	left := func(lot int) int {
		l, _ := st.Lot(ctx, lot)
		return l.QtyLeft
	}
	// лот 1: выпущено 6, заказ №5 (id 1, сумма 1600) держит 2 → остаток 4
	edit := store.NewOrder{CustomerID: 2, OrderedOn: time.Date(2026, 10, 20, 0, 0, 0, 0, time.UTC), Delivery: "yandex",
		Amount: 2500, ReplaceID: 1, Comment: "доп. диск", Items: []store.NewItem{{LotID: 1, Qty: 6}}}
	if _, err := st.CreateOrder(ctx, edit); err != nil { // 4 свободных + 2 своих
		t.Fatalf("edit within own stock: %v", err)
	}
	edit.Items[0].Qty = 7
	var noStock *store.ErrNoStock
	if _, err := st.CreateOrder(ctx, edit); !errors.As(err, &noStock) {
		t.Fatalf("edit over stock: %v", err)
	}
	o, _ := st.Order(ctx, 1)
	if n := *o.Number; n != 5 || o.Status != "shipped" || o.Amount != 2500 || left(1) != 0 || o.Comment != "доп. диск" {
		t.Fatalf("edited: %+v left %d", o, left(1))
	}
	// статус «Отправлен» — приход на всю сумму датой заказа; правка суммы пересчитывает приход
	if o.Paid != 2500 || len(o.Payments) != 1 || !o.Payments[0].On.Equal(o.OrderedOn) {
		t.Fatalf("paid by status: %+v", o)
	}
	edit.Amount, edit.Items[0].Qty = 1800, 2
	if _, err := st.CreateOrder(ctx, edit); err != nil {
		t.Fatal(err)
	}
	if o, _ = st.Order(ctx, 1); o.Paid != 1800 || len(o.Payments) != 1 || left(1) != 4 {
		t.Fatalf("re-synced: %+v left %d", o, left(1))
	}
	// отмена с возвратом: остаток вернулся, по ОДДС заказ в ноль
	if err := st.CancelOrder(ctx, 1, true, day); err != nil {
		t.Fatal(err)
	}
	var net, refund float64
	var dir string
	_ = pool.QueryRow(ctx, `SELECT sum(signed_amount)::float8 FROM v_cashflow WHERE order_id = 1`).Scan(&net)
	if err := pool.QueryRow(ctx, `SELECT direction::text, amount::float8 FROM v_cashflow WHERE comment = 'Возврат по заказу №5'`).
		Scan(&dir, &refund); err != nil || dir != "out" || refund != 1800 {
		t.Fatalf("refund in cashflow: %v %s %v", err, dir, refund)
	}
	if o, _ = st.Order(ctx, 1); o.Status != "cancelled" || o.Paid != 0 || net != 0 || left(1) != 6 {
		t.Fatalf("cancel+refund: %+v net %v left %d", o, net, left(1))
	}
	// из отмены не вернуть, если диски ушли
	if _, err := st.CreateOrder(ctx, store.NewOrder{OrderedOn: day, Delivery: "pickup", Amount: 100,
		Items: []store.NewItem{{LotID: 1, Qty: 5}}}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetStatus(ctx, 1, "assembling"); !errors.As(err, &noStock) {
		t.Fatalf("uncancel over stock: %v", err)
	}
	if _, err := st.CreateOrder(ctx, edit); !errors.Is(err, store.ErrNotEditable) {
		t.Fatalf("edit cancelled: %v", err)
	}
	if err := st.DeleteOrder(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Order(ctx, 1); err == nil {
		t.Fatal("order must be gone")
	}
}

func TestReadOnlyRole(t *testing.T) {
	_, pool := testStore(t)
	ctx := context.Background()
	if err := db.EnsureReadOnlyRole(ctx, pool, "ro'pass"); err != nil { // кавычка — проверка экранирования
		t.Fatal(err)
	}
	cfg := pool.Config().ConnConfig.Copy()
	cfg.User, cfg.Password = "vortex_ro", "ro'pass"
	pc := pool.Config()
	pc.ConnConfig = cfg
	ro, err := pgxpool.NewWithConfig(ctx, pc)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	var n int
	if err := ro.QueryRow(ctx, `SELECT count(*) FROM v_order_totals`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("read: %v %d", err, n)
	}
	conn, err := ro.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `SET default_transaction_read_only = off`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `DELETE FROM payments`); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("write must be denied even without read-only session: %v", err)
	}
	if err := db.EnsureReadOnlyRole(ctx, pool, ""); err != nil {
		t.Fatal(err)
	}
	var can bool
	_ = pool.QueryRow(ctx, `SELECT rolcanlogin FROM pg_roles WHERE rolname = 'vortex_ro'`).Scan(&can)
	if can {
		t.Fatal("empty password must disable login")
	}
}

func TestMarketingRnD(t *testing.T) {
	st, pool := testStore(t)
	ctx := context.Background()
	day := time.Date(2026, 10, 20, 0, 0, 0, 0, time.UTC) // в этот день в сиде оплаченный заказ №5
	pnl := func() (op, mk, rnd, net float64) {
		if err := pool.QueryRow(ctx, `SELECT operating_profit::float8, marketing::float8, rnd::float8, net_profit::float8
			FROM v_pnl_monthly WHERE month = '2026-10-01'`).Scan(&op, &mk, &rnd, &net); err != nil {
			t.Fatal(err)
		}
		return
	}
	daily := func() (v float64) {
		_ = pool.QueryRow(ctx, `SELECT COALESCE(sum(profit), 0)::float8 FROM v_profit_daily WHERE day = $1`, day).Scan(&v)
		return v
	}
	op0, _, _, net0 := pnl()
	d0 := daily()
	for _, tx := range []store.NewCashTx{
		{On: day, Direction: "out", Activity: "marketing", Amount: "1000", Comment: "реклама у блогера"},
		{On: day, Direction: "out", Activity: "rnd", Amount: "700", Comment: "пробы материала"},
		{On: day, Direction: "in", Activity: "rnd", Amount: "200", Comment: "вернули за пробы"},
	} {
		if _, err := st.CreateCashTx(ctx, tx); err != nil {
			t.Fatal(err)
		}
	}
	op, mk, rnd, net := pnl()
	if op != op0 || mk != 1000 || rnd != 500 || net != net0-1500 || net != op-1500 {
		t.Fatalf("pnl: op %v→%v marketing %v rnd %v net %v→%v", op0, op, mk, rnd, net0, net)
	}
	if d := daily(); d != d0-1500 {
		t.Fatalf("daily profit %v → %v", d0, d)
	}
	var bal float64
	_ = pool.QueryRow(ctx, `SELECT sum(signed_amount)::float8 FROM v_cashflow WHERE activity IN ('marketing', 'rnd')`).Scan(&bal)
	if bal != -1500 {
		t.Fatalf("cashflow: %v", bal)
	}
}

func TestItemsOf(t *testing.T) {
	st, _ := testStore(t)
	ctx := context.Background()
	m, err := st.ItemsOf(ctx, []int{1, 99})
	if err != nil || len(m) != 1 || len(m[1]) != 1 || m[1][0].Product != "INTRO RED" || m[1][0].Batch != "INTRO" || m[1][0].Qty != 2 {
		t.Fatalf("%v %+v", err, m)
	}
}
