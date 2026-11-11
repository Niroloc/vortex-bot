package expense

import (
	"strings"
	"testing"
	"time"
)

func TestDraft(t *testing.T) {
	d := NewDraft(time.Date(2026, 11, 10, 18, 30, 0, 0, time.Local))
	if d.On.Format("2006-01-02 15:04") != "2026-11-10 00:00" {
		t.Errorf("date must be truncated to the day: %v", d.On)
	}
	if err := d.SetAmount("0"); err == nil {
		t.Error("zero expense must be rejected")
	}
	if err := d.SetAmount("11 875,50"); err != nil || d.Amount != "11875.50" {
		t.Fatalf("SetAmount: %q %v", d.Amount, err)
	}
	if err := d.Validate(); err == nil || !strings.Contains(err.Error(), "тип") {
		t.Fatalf("type must be chosen explicitly: %v", err)
	}
	d.Activity = "investing"
	if err := d.Validate(); err == nil || !strings.Contains(err.Error(), "комментарий") {
		t.Fatalf("comment is required: %v", err)
	}
	d.Comment = "запчасти для пресс-формы"
	if n := d.ToNew(); n.Direction != "out" || n.Activity != "investing" || n.Amount != "11875.50" || d.Validate() != nil {
		t.Errorf("ToNew: %+v", n)
	}
	text := d.Text("T", "")
	for _, want := range []string{"Дата: 10.11.2026", "Сумма: 11 876 ₽", "Тип: Инвестиционный — только ОДДС", "Комментарий: запчасти"} {
		if !strings.Contains(text, want) {
			t.Errorf("Text() has no %q:\n%s", want, text)
		}
	}
	if ActivityLabel("production") != "Производственный" || ActivityLabels()["operating"] != "Операционный" {
		t.Error("labels")
	}
}
