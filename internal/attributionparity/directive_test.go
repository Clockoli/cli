package attributionparity

import "testing"

func TestSingleReferenceDirective(t *testing.T) {
	const u = "https://github.com/example/editor/issues/37"
	for _, c := range []struct {
		text string
		want string
	}{
		{u + "\nТвоя задача изучить причину сбоя.", "direct_review_or_investigation"},
		{"Ваша задача — реализовать поддержку импорта в " + u, "direct_implementation"},
		{"Изменения в " + u + "\nТвоя задача посмотреть логи", "direct_review_or_investigation"},
		{u + " Твоя задача не менять редактор", "mention_or_ambiguous"},
		{u + " Не твоя задача посмотреть код", "mention_or_ambiguous"},
		{u + " Пример, твоя задача изучить другое изменение", "mention_or_ambiguous"},
		{u + " Задача посмотреть логи", "mention_or_ambiguous"},
		{u + " Твоя задача изучить похожий случай", "mention_or_ambiguous"},
		{u + " Твоя задача посмотреться в зеркало", "mention_or_ambiguous"},
		{u, "mention_or_ambiguous"},
	} {
		if got := referenceDecision(c.text, u, []string{u}, true); got != c.want {
			t.Errorf("%q got %s, want %s", c.text, got, c.want)
		}
	}
	text := u + " Твоя задача посмотреть код"
	if exactDecision(text, u, []string{u}) != "mention_or_ambiguous" {
		t.Fatal("frozen policy changed")
	}
	if referenceDecision(text, u, []string{u, "another"}, true) != "no_strong_exact_instruction" {
		t.Fatal("multiple subjects cannot resolve directly")
	}
}
