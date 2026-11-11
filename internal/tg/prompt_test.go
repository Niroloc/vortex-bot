package tg

import (
	"context"
	"errors"
	"testing"
)

func TestPromptChain(t *testing.T) {
	a, s, ctx := &App{}, &session{}, context.Background()
	var rendered []string
	render := func(_ context.Context, notice string) { rendered = append(rendered, notice) }
	var name, cost string
	second := &prompt{question: "стоимость", render: render, apply: func(_ context.Context, text string) (string, error) {
		if text == "x" {
			return "", errors.New("не число")
		}
		cost = text
		return "готово", nil
	}}
	a.ask(ctx, s, &prompt{question: "название", render: render, apply: func(ctx context.Context, text string) (string, error) {
		name = text
		a.ask(ctx, s, second)
		return "", nil
	}})
	a.answer(ctx, s, "SPRING")
	a.answer(ctx, s, "x")
	if s.prompt != second {
		t.Fatal("failed answer must keep the question open")
	}
	a.answer(ctx, s, "1000")
	want := []string{"✏️ название", "✏️ стоимость", "⚠️ не число\n✏️ стоимость", "готово"}
	if name != "SPRING" || cost != "1000" || s.prompt != nil || len(rendered) != len(want) {
		t.Fatalf("name=%q cost=%q prompt=%v rendered=%q", name, cost, s.prompt, rendered)
	}
	for i := range want {
		if rendered[i] != want[i] {
			t.Errorf("render %d = %q, want %q", i, rendered[i], want[i])
		}
	}
}
