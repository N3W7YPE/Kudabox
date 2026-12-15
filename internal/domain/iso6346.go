// Package domain содержит доменные типы и правила Kudabox.
package domain

import (
	"errors"
	"fmt"
	"strings"
)

const containerNumberLength = 11

// ErrFormat сообщает, что номер контейнера не соответствует формату ISO 6346.
var ErrFormat = errors.New("invalid container number format")

// ErrCategory сообщает, что категория контейнера не равна U.
var ErrCategory = errors.New("container category must be U")

// ErrCheckDigit сообщает о несовпадении контрольной цифры номера контейнера.
type ErrCheckDigit struct {
	// Expected - ожидаемая контрольная цифра в диапазоне 0..9.
	Expected int
}

// Error возвращает описание ошибки контрольной цифры.
func (e ErrCheckDigit) Error() string {
	return fmt.Sprintf("check digit mismatch: expected %d", e.Expected)
}

// Normalized содержит разобранный нормализованный номер контейнера ISO 6346.
type Normalized struct {
	// Number - полный нормализованный номер из 11 символов.
	Number string
	// OwnerCode - четырехбуквенный префикс владельца и категории, например "CSQU".
	//
	// По ISO 6346 код владельца занимает три буквы, а четвертая буква задает
	// категорию; контракт T2 хранит здесь общий префикс из четырех символов.
	OwnerCode string
	// Category - буква категории контейнера; для грузовых контейнеров это "U".
	Category string
	// Serial - шестизначный серийный номер с сохранением ведущих нулей.
	Serial string
}

// ValidateContainerNumber нормализует номер контейнера и проверяет его по ISO 6346.
//
// Проверяются формат [A-Z]{3}U[0-9]{7}, категория U и контрольная цифра.
// Ошибки формата (ErrFormat), категории (ErrCategory) и контрольной цифры
// (ErrCheckDigit) различаются через errors.Is и errors.As.
func ValidateContainerNumber(raw string) (Normalized, error) {
	number := Normalize(raw)
	if len(number) != containerNumberLength {
		return Normalized{}, ErrFormat
	}
	for i := 0; i < 4; i++ {
		if number[i] < 'A' || number[i] > 'Z' {
			return Normalized{}, ErrFormat
		}
	}
	for i := 4; i < containerNumberLength; i++ {
		if number[i] < '0' || number[i] > '9' {
			return Normalized{}, ErrFormat
		}
	}
	category := number[3:4]
	if category != "U" {
		return Normalized{}, ErrCategory
	}
	expected := checkDigit(number[:10])
	actual := int(number[10] - '0')
	if actual != expected {
		return Normalized{}, ErrCheckDigit{Expected: expected}
	}
	return Normalized{
		Number:    number,
		OwnerCode: number[:4],
		Category:  category,
		Serial:    number[4:10],
	}, nil
}

// Normalize приводит номер контейнера к виду для хранения и сравнения:
// обрезает внешние Unicode-пробелы через strings.TrimSpace, удаляет внутренние
// ASCII-пробелы (0x20) и переводит ASCII-буквы a-z в A-Z.
//
// Внутренние табуляции, переводы строк и NBSP не удаляются и при
// ValidateContainerNumber приводят к ErrFormat. Не-ASCII символы, включая
// кириллические омоглифы, не транслитерируются и не изменяются.
func Normalize(raw string) string {
	trimmed := strings.TrimSpace(raw)
	var b strings.Builder
	b.Grow(len(trimmed))
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		switch {
		case c == ' ':
			continue
		case 'a' <= c && c <= 'z':
			c -= 'a' - 'A'
		}
		b.WriteByte(c)
	}
	return b.String()
}

// NormalizeForSearch нормализует поисковый запрос без проверки формата,
// категории и контрольной цифры, чтобы искать по части номера.
func NormalizeForSearch(raw string) string {
	return Normalize(raw)
}

// checkDigit вычисляет контрольную цифру ISO 6346 для первых десяти символов номера.
func checkDigit(prefix string) int {
	sum := 0
	for i := 0; i < 10; i++ {
		sum += symbolValue(prefix[i]) << i
	}
	remainder := sum % 11
	if remainder == 10 {
		return 0
	}
	return remainder
}

// symbolValue возвращает значение символа по ISO 6346: цифра 0..9,
// буква A=10..Z=38 с пропуском кратных 11 (11, 22, 33).
func symbolValue(c byte) int {
	if c >= '0' && c <= '9' {
		return int(c - '0')
	}
	value := 10
	for letter := byte('A'); letter <= c; letter++ {
		if value%11 == 0 {
			value++
		}
		if letter == c {
			return value
		}
		value++
	}
	return 0
}
