package order

import (
	"strings"
	"testing"

	"github.com/Niroloc/vortex-bot/internal/store"
)

func TestParseAmount(t *testing.T) {
	for _, tc := range []struct {
		in     string
		amount int64
		ok     bool
	}{
		{"5600", 5600, true},
		{" 5 600 ", 5600, true},
		{"0", 0, true},
		{"-5", 0, false},
		{"5600р", 0, false},
		{"", 0, false},
	} {
		amount, err := ParseAmount(tc.in)
		if (err == nil) != tc.ok || amount != tc.amount {
			t.Errorf("ParseAmount(%q) = %d, %v", tc.in, amount, err)
		}
	}
}

func TestRub(t *testing.T) {
	for in, want := range map[float64]string{0: "0 ₽", 999: "999 ₽", 1000: "1 000 ₽", 1234567.5: "1 234 568 ₽", -2500: "-2 500 ₽"} {
		if got := Rub(in); got != want {
			t.Errorf("Rub(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestDraftItemsMergeAndStockLimit(t *testing.T) {
	lot := store.Lot{ID: 7, Product: "INTRO RED", Batch: "INTRO", QtyLeft: 5, UnitCost: 182.53}
	d := NewDraft()
	d.Select(lot)
	if err := d.Input("3"); err != nil {
		t.Fatal(err)
	}
	d.Select(lot)
	if err := d.Input("3"); err == nil {
		t.Fatal("expected stock error: 3 already in draft, 5 left")
	}
	if !d.WaitsInput() {
		t.Fatal("lot must stay selected after a failed input")
	}
	if err := d.Input("3 2400"); err == nil {
		t.Fatal("quantity input must be a single number")
	}
	if err := d.Input("2"); err != nil {
		t.Fatal(err)
	}
	if len(d.Items) != 1 || d.Items[0].Qty != 5 {
		t.Fatalf("same lot must merge into one line: %+v", d.Items)
	}
	if Rub(d.Cost()) != "913 ₽" {
		t.Errorf("Cost = %v", d.Cost())
	}
	d.RemoveItem(0)
	if len(d.Items) != 0 {
		t.Errorf("RemoveItem: %+v", d.Items)
	}
}

func TestDraftAmountAndValidate(t *testing.T) {
	d := NewDraft()
	if d.Validate() == nil {
		t.Fatal("empty draft must not validate")
	}
	d.Items = []Item{{Lot: store.Lot{ID: 1, Product: "INTRO MIX", Batch: "INTRO", UnitCost: 100}, Qty: 2}}
	if err := d.Validate(); err == nil || !strings.Contains(err.Error(), "сумму") {
		t.Fatalf("draft without amount must not validate: %v", err)
	}
	d.AskAmount()
	if err := d.Input("abc"); err == nil || !d.AwaitAmount {
		t.Fatal("bad amount must keep waiting")
	}
	if err := d.Input("1 600"); err != nil || d.WaitsInput() || d.Validate() != nil {
		t.Fatalf("amount input: %v", err)
	}
	if o := d.ToNewOrder(); o.Amount != 1600 || len(o.Items) != 1 || o.Items[0].Qty != 2 {
		t.Errorf("ToNewOrder: %+v", o)
	}
	d.AskAmount()
	_ = d.Input("0")
	if !strings.Contains(d.Text("T"), "Сумма: 0 ₽ (подарок)") {
		t.Errorf("zero amount must be shown as gift:\n%s", d.Text("T"))
	}
}

func TestDraftCustomerAndText(t *testing.T) {
	d := NewDraft()
	if !strings.Contains(d.Text("T"), "розница") {
		t.Error("empty draft must be retail")
	}
	d.SetNewCustomer("  Анна Новая ")
	if o := d.ToNewOrder(); o.CustomerID != 0 || o.NewCustomerName != "Анна Новая" {
		t.Errorf("new customer: %+v", o)
	}
	d.SetCustomer(store.Customer{ID: 3, Name: "Анна Бокова"})
	if o := d.ToNewOrder(); o.CustomerID != 3 || o.NewCustomerName != "" {
		t.Errorf("existing customer: %+v", o)
	}
	d.Items = []Item{{Lot: store.Lot{Product: "INTRO MIX", Batch: "INTRO", UnitCost: 100}, Qty: 2}}
	amount := int64(1600)
	d.Amount = &amount
	text := d.Text("T")
	for _, want := range []string{"Анна Бокова", "1. INTRO MIX · INTRO × 2", "Доставка: Яндекс", "Дисков: 2 · Сумма: 1 600 ₽", "маржа ≈ 1 400 ₽"} {
		if !strings.Contains(text, want) {
			t.Errorf("Text() has no %q:\n%s", want, text)
		}
	}
}

func TestPreorderDraft(t *testing.T) {
	d := NewDraft()
	d.TogglePreorder()
	if err := d.Validate(); err == nil {
		t.Fatal("empty preorder must fail")
	}
	d.AskComment()
	if err := d.Input("хочет синий, когда будет"); err != nil || d.Comment != "хочет синий, когда будет" || d.WaitsInput() {
		t.Fatalf("comment: %v %q", err, d.Comment)
	}
	if err := d.Validate(); err != nil {
		t.Fatal("preorder with comment only:", err)
	}
	d.Select(store.Lot{ID: 7, Product: "CREAM", Batch: "NEXT", QtyLeft: 0})
	if err := d.Input("2"); err != nil || len(d.Items) != 1 {
		t.Fatalf("preorder ignores stock: %v", err)
	}
	o := d.ToNewOrder()
	if !o.Preorder || o.Amount != 0 || o.Comment == "" {
		t.Fatalf("to new order: %+v", o)
	}
	if !strings.Contains(d.Text("x"), "Предзаказ") || strings.Contains(d.Text("x"), "Оплата") {
		t.Fatal(d.Text("x"))
	}
	d.TogglePreorder()
	d.Select(store.Lot{ID: 8, QtyLeft: 0})
	if err := d.Input("1"); err == nil {
		t.Fatal("regular order must check stock")
	}
	d.AskComment()
	if _ = d.Input("-"); d.Comment != "" {
		t.Fatal("dash must clear comment")
	}
}
