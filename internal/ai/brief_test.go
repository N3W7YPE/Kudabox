package ai

import "testing"

func TestTemplateBriefDeterministicRussian(t *testing.T) {
	facts := []BriefFact{
		{Key: "on_review", Label: "контейнеры на сверке/конфликте", Count: 2},
		{Key: "awaiting_survey", Label: "контейнеры, ждущие осмотра", Count: 5},
		{Key: "damaged", Label: "повреждённые контейнеры", Count: 1},
	}

	got := TemplateBrief(facts)
	want := "Требуют внимания: контейнеры на сверке/конфликте — 2, контейнеры, ждущие осмотра — 5, повреждённые контейнеры — 1."
	if got != want {
		t.Fatalf("TemplateBrief() = %q, want %q", got, want)
	}
	if again := TemplateBrief(facts); again != got {
		t.Errorf("TemplateBrief() not deterministic: %q vs %q", got, again)
	}
	if empty := TemplateBrief(nil); empty != "Срочных пунктов нет." {
		t.Errorf("TemplateBrief(nil) = %q, want %q", empty, "Срочных пунктов нет.")
	}
	if empty := TemplateBrief([]BriefFact{}); empty != "Срочных пунктов нет." {
		t.Errorf("TemplateBrief(empty) = %q, want %q", empty, "Срочных пунктов нет.")
	}
}

func TestValidateBriefTextRejectsDigitsCurrencyDatesAndIDs(t *testing.T) {
	valid := []string{
		"На сверке есть спорные записи, часть контейнеров ждёт осмотра.",
		"Срочных пунктов нет.",
	}
	for _, text := range valid {
		if err := validateBriefText(text); err != nil {
			t.Errorf("validateBriefText(%q) error = %v, want nil", text, err)
		}
	}

	invalid := map[string]string{
		"new digit":           "На сверке три? нет, 3 контейнера.",
		"swapped numbers":     "На сверке 5 контейнеров, а осмотра ждут 2.",
		"arabic-indic digit":  "На сверке ٢ контейнера.",
		"ruble currency":      "Два контейнера, 2 ₽.",
		"dollar currency":     "Проверка обойдётся в $ пять.",
		"euro currency":       "Проверка обойдётся в € пять.",
		"dotted date":         "Проверка назначена на 17.12.2026.",
		"iso date":            "Проверка назначена на 2026-12-17.",
		"hash id":             "Проверьте контейнер #42.",
		"numero id":           "Проверьте контейнер № сорок два.",
		"long numeric seq":    "Идентификатор 123456789012.",
		"empty and spaces":    "   ",
		"digit inside a word": "Код3 проверен.",
	}
	for name, text := range invalid {
		t.Run(name, func(t *testing.T) {
			if err := validateBriefText(text); err == nil {
				t.Errorf("validateBriefText(%q) error = nil, want rejection", text)
			}
		})
	}
}
