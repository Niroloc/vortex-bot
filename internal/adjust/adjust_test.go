package adjust

import (
	"errors"
	"testing"
	"time"

	"github.com/Niroloc/vortex-bot/internal/store"
)

func TestDraft(t *testing.T) {
	today := time.Date(2026, 11, 11, 15, 0, 0, 0, time.UTC)
	w := NewDraft(WriteOff, today)
	if err := w.Validate(); err == nil {
		t.Fatal("no lot must fail")
	}
	w.Lot = &store.Lot{ID: 1, Product: "CREAM", Batch: "TEST", QtyLeft: 3, UnitCost: 600}
	if err := w.SetQty("0"); !errors.Is(err, store.ErrBadQty) {
		t.Fatalf("zero writeoff: %v", err)
	}
	if err := w.SetQty("abc"); err == nil {
		t.Fatal("non-number must fail")
	}
	if err := w.SetQty("5"); err != nil {
		t.Fatal(err)
	}
	if err := w.Validate(); err == nil {
		t.Fatal("more than left must fail")
	}
	if err := w.SetQty("2 шт"); err != nil {
		t.Fatal(err)
	}
	if err := w.Validate(); err == nil {
		t.Fatal("writeoff without note must fail")
	}
	w.Note = "брак"
	if d, ok := w.Delta(); !ok || d != -2 || w.Validate() != nil {
		t.Fatalf("delta %d %v %v", d, ok, w.Validate())
	}

	inv := NewDraft(Inventory, today)
	inv.Lot = w.Lot
	if err := inv.SetQty("3"); err != nil {
		t.Fatal(err)
	}
	if err := inv.Validate(); !errors.Is(err, store.ErrNoDifference) {
		t.Fatalf("same count: %v", err)
	}
	if err := inv.SetQty("0"); err != nil {
		t.Fatal("inventory may find zero:", err)
	}
	if d, _ := inv.Delta(); d != -3 || inv.Validate() != nil {
		t.Fatalf("inventory delta %d %v", d, inv.Validate())
	}
	if s := Signed(2) + Signed(-3); s != "+2−3" {
		t.Fatal(s)
	}
}
