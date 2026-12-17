package web

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

const maxInt64Minor = int64(^uint64(0) >> 1)

func parseRubleAmount(raw string) (int64, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, errors.New("empty ruble amount")
	}

	wholeRaw := trimmed
	fracRaw := ""
	if sep := strings.IndexAny(trimmed, ",."); sep >= 0 {
		if strings.ContainsAny(trimmed[sep+1:], ",.") {
			return 0, errors.New("multiple decimal separators")
		}
		wholeRaw = trimmed[:sep]
		fracRaw = trimmed[sep+1:]
		if len(fracRaw) < 1 || len(fracRaw) > 2 {
			return 0, errors.New("ruble amount has more than 2 decimal digits or no digits after separator")
		}
		for i := 0; i < len(fracRaw); i++ {
			if fracRaw[i] < '0' || fracRaw[i] > '9' {
				return 0, errors.New("invalid decimal digits")
			}
		}
	}

	digits, err := parseGroupedWholeRubles(wholeRaw)
	if err != nil {
		return 0, err
	}
	whole, err := strconv.ParseInt(digits, 10, 64)
	if err != nil {
		return 0, errors.New("ruble amount overflow")
	}

	var frac int64
	switch len(fracRaw) {
	case 0:
		frac = 0
	case 1:
		frac = int64(fracRaw[0]-'0') * 10
	case 2:
		frac = int64(fracRaw[0]-'0')*10 + int64(fracRaw[1]-'0')
	default:
		return 0, errors.New("invalid decimal digits")
	}
	if whole > (maxInt64Minor-frac)/100 {
		return 0, errors.New("ruble amount overflow")
	}
	return whole*100 + frac, nil
}

func parseGroupedWholeRubles(raw string) (string, error) {
	if raw == "" {
		return "", errors.New("missing ruble whole part")
	}
	var digits strings.Builder
	groupLen := 0
	groups := 0
	for _, r := range raw {
		switch {
		case r >= '0' && r <= '9':
			digits.WriteRune(r)
			groupLen++
		case isGroupSpace(r):
			if groupLen == 0 {
				return "", errors.New("invalid group separator")
			}
			if groups == 0 {
				if groupLen > 3 {
					return "", errors.New("invalid group separator")
				}
			} else if groupLen != 3 {
				return "", errors.New("invalid group separator")
			}
			groups++
			groupLen = 0
		default:
			return "", errors.New("invalid ruble amount character")
		}
	}
	if groupLen == 0 {
		return "", errors.New("invalid group separator")
	}
	if groups > 0 && groupLen != 3 {
		return "", errors.New("invalid group separator")
	}
	return digits.String(), nil
}

func isGroupSpace(r rune) bool {
	return r == ' ' || r == '\u00a0' || r == '\u202f'
}

func parseMoneyInput(rubRaw string, rubPresent bool, minorRaw string, required bool) (int64, error) {
	if rubPresent {
		trimmed := strings.TrimSpace(rubRaw)
		if trimmed != "" {
			return parseRubleAmount(trimmed)
		}
		if required {
			return 0, errors.New("ruble amount is required")
		}
		return 0, nil
	}

	legacy := strings.TrimSpace(minorRaw)
	if legacy == "" {
		if required {
			return 0, errors.New("legacy minor amount is required")
		}
		return 0, nil
	}
	for i := 0; i < len(legacy); i++ {
		if legacy[i] < '0' || legacy[i] > '9' {
			return 0, errors.New("legacy minor amount must be a non-negative integer")
		}
	}
	value, err := strconv.ParseInt(legacy, 10, 64)
	if err != nil {
		return 0, errors.New("legacy minor amount overflow")
	}
	return value, nil
}

func formatRubInput(minor int64) string {
	sign := ""
	var value uint64
	if minor < 0 {
		sign = "-"
		value = uint64(-(minor + 1)) + 1
	} else {
		value = uint64(minor)
	}
	whole := strconv.FormatUint(value/100, 10)
	return fmt.Sprintf("%s%s,%02d", sign, groupThousands(whole), value%100)
}

func groupThousands(digits string) string {
	var grouped strings.Builder
	for i, r := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			grouped.WriteByte(' ')
		}
		grouped.WriteRune(r)
	}
	return grouped.String()
}
