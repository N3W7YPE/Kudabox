package ai

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode"
)

// BriefFact — один агрегированный факт для детерминированного шаблона сводки.
type BriefFact struct {
	Key   string
	Label string
	Count int
}

// TemplateBrief строит детерминированный русский текст из переданных фактов.
func TemplateBrief(facts []BriefFact) string {
	if len(facts) == 0 {
		return "Срочных пунктов нет."
	}
	parts := make([]string, 0, len(facts))
	for _, fact := range facts {
		parts = append(parts, fmt.Sprintf("%s — %d", fact.Label, fact.Count))
	}
	return "Требуют внимания: " + strings.Join(parts, ", ") + "."
}

type canonicalBriefFact struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Count int    `json:"count"`
}

// canonicalFactsJSON возвращает канонический JSON фактов для хэша аудита и запроса провайдеру.
func canonicalFactsJSON(facts []BriefFact) []byte {
	sorted := append([]BriefFact(nil), facts...)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].Key != sorted[j].Key {
			return sorted[i].Key < sorted[j].Key
		}
		if sorted[i].Label != sorted[j].Label {
			return sorted[i].Label < sorted[j].Label
		}
		return sorted[i].Count < sorted[j].Count
	})
	canonical := make([]canonicalBriefFact, 0, len(sorted))
	for _, fact := range sorted {
		canonical = append(canonical, canonicalBriefFact{
			Key:   fact.Key,
			Label: fact.Label,
			Count: fact.Count,
		})
	}
	raw, err := json.Marshal(canonical)
	if err != nil {
		return []byte("[]")
	}
	return raw
}

var (
	currencySymbols = map[rune]bool{
		'₽': true, '$': true, '€': true, '£': true, '¥': true, '¢': true,
	}
	dateLikePattern = regexp.MustCompile(`\b[0-9]{1,4}[./-][0-9]{1,2}[./-][0-9]{1,4}\b`)
	idLikePattern   = regexp.MustCompile(`(?:#|№)\S*|\b[0-9]{4,}\b`)
)

// validateBriefText запрещает в ответе провайдера любые цифры, валюты, даты и ID.
func validateBriefText(text string) error {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return errors.New("brief text is empty")
	}
	for _, r := range trimmed {
		if unicode.IsDigit(r) || unicode.Is(unicode.Nd, r) {
			return errors.New("brief text contains a digit")
		}
		if currencySymbols[r] || unicode.Is(unicode.Sc, r) {
			return errors.New("brief text contains a currency symbol")
		}
		if r == '#' || r == '№' {
			return errors.New("brief text contains an id marker")
		}
	}
	if dateLikePattern.MatchString(trimmed) {
		return errors.New("brief text contains a date")
	}
	if idLikePattern.MatchString(trimmed) {
		return errors.New("brief text contains an id")
	}
	return nil
}
