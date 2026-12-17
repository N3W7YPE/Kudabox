package web

import "testing"

func TestParseRubleAmount(t *testing.T) {
	valid := []struct {
		name string
		raw  string
		want int64
	}{
		{"whole rubles", "1200", 120000},
		{"grouped with comma", "1 200,50", 120050},
		{"dot decimal", "1200.5", 120050},
		{"zero", "0", 0},
		{"outer whitespace trimmed", "  1200  ", 120000},
		{"two decimals", "1200,05", 120005},
		{"dot two decimals", "1200.00", 120000},
		{"multiple groups", "1 200 000,99", 120000099},
		{"max int64 minor", "92233720368547758,07", 9223372036854775807},
	}
	for _, tc := range valid {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseRubleAmount(tc.raw)
			if err != nil {
				t.Fatalf("parseRubleAmount(%q) error = %v, want nil", tc.raw, err)
			}
			if got != tc.want {
				t.Fatalf("parseRubleAmount(%q) = %d, want %d", tc.raw, got, tc.want)
			}
		})
	}

	invalid := []struct {
		name string
		raw  string
	}{
		{"empty", ""},
		{"whitespace only", "   "},
		{"garbage", "abc"},
		{"negative", "-1"},
		{"three decimal digits", "1,234"},
		{"three decimal digits dot", "1.234"},
		{"double comma", "1,2,3"},
		{"double dot", "1.2.3"},
		{"comma and dot", "1,2.3"},
		{"trailing comma", "1 200,"},
		{"trailing dot", "1 200."},
		{"leading comma", ",50"},
		{"bad grouping middle", "1 20 0"},
		{"bad grouping tail", "12 34"},
		{"double space", "1  200"},
		{"space in fraction", "1 200,5 0"},
		{"letter in fraction", "1200,5a"},
		{"plus sign", "+1200"},
		{"overflow", "92233720368547758,08"},
		{"huge", "999999999999999999999"},
	}
	for _, tc := range invalid {
		t.Run("invalid "+tc.name, func(t *testing.T) {
			if got, err := parseRubleAmount(tc.raw); err == nil {
				t.Fatalf("parseRubleAmount(%q) = %d, want error", tc.raw, got)
			}
		})
	}
}

func TestParseMoneyInput(t *testing.T) {
	valid := []struct {
		name       string
		rubRaw     string
		rubPresent bool
		minorRaw   string
		required   bool
		want       int64
	}{
		{
			name:       "visible rub required",
			rubRaw:     "1200",
			rubPresent: true,
			required:   true,
			want:       120000,
		},
		{
			name:     "legacy minor required",
			minorRaw: "120000",
			required: true,
			want:     120000,
		},
		{
			name:       "visible rub wins over legacy",
			rubRaw:     "1200",
			rubPresent: true,
			minorRaw:   "999999",
			required:   true,
			want:       120000,
		},
		{
			name:       "empty visible optional ignores legacy",
			rubPresent: true,
			minorRaw:   "120000",
			required:   false,
			want:       0,
		},
		{
			name:     "empty legacy optional",
			required: false,
			want:     0,
		},
		{
			name:       "blank visible optional ignores legacy",
			rubRaw:     "   ",
			rubPresent: true,
			minorRaw:   "120000",
			required:   false,
			want:       0,
		},
		{
			name:       "visible zero optional ignores legacy",
			rubRaw:     "0",
			rubPresent: true,
			minorRaw:   "999999",
			required:   false,
			want:       0,
		},
		{
			name:     "trimmed legacy minor",
			minorRaw: " 120000 ",
			required: true,
			want:     120000,
		},
		{
			name:     "legacy zero required",
			minorRaw: "0",
			required: true,
			want:     0,
		},
	}
	for _, tc := range valid {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseMoneyInput(tc.rubRaw, tc.rubPresent, tc.minorRaw, tc.required)
			if err != nil {
				t.Fatalf("parseMoneyInput(%q, %v, %q, %v) error = %v, want nil",
					tc.rubRaw, tc.rubPresent, tc.minorRaw, tc.required, err)
			}
			if got != tc.want {
				t.Fatalf("parseMoneyInput(%q, %v, %q, %v) = %d, want %d",
					tc.rubRaw, tc.rubPresent, tc.minorRaw, tc.required, got, tc.want)
			}
		})
	}

	invalid := []struct {
		name       string
		rubRaw     string
		rubPresent bool
		minorRaw   string
		required   bool
	}{
		{
			name:       "empty required visible does not fall back to legacy",
			rubRaw:     "",
			rubPresent: true,
			minorRaw:   "999999",
			required:   true,
		},
		{
			name:       "empty required legacy",
			rubRaw:     "",
			rubPresent: false,
			minorRaw:   "",
			required:   true,
		},
		{
			name:       "invalid visible rub",
			rubRaw:     "-1",
			rubPresent: true,
			required:   true,
		},
		{
			name:     "invalid legacy minor",
			minorRaw: "abc",
			required: false,
		},
		{
			name:     "negative legacy minor",
			minorRaw: "-1",
			required: true,
		},
		{
			name:     "fraction legacy minor",
			minorRaw: "120000.5",
			required: true,
		},
		{
			name:     "overflow legacy minor",
			minorRaw: "999999999999999999999999",
			required: true,
		},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := parseMoneyInput(tc.rubRaw, tc.rubPresent, tc.minorRaw, tc.required); err == nil {
				t.Fatalf("parseMoneyInput(%q, %v, %q, %v) = %d, want error",
					tc.rubRaw, tc.rubPresent, tc.minorRaw, tc.required, got)
			}
		})
	}
}

func TestFormatRubInput(t *testing.T) {
	cases := []struct {
		minor int64
		want  string
	}{
		{120000, "1 200,00"},
		{600000, "6 000,00"},
		{480000, "4 800,00"},
		{120050, "1 200,50"},
		{108197, "1 081,97"},
		{1000000, "10 000,00"},
		{0, "0,00"},
		{-120000, "-1 200,00"},
	}
	for _, tc := range cases {
		if got := formatRubInput(tc.minor); got != tc.want {
			t.Errorf("formatRubInput(%d) = %q, want %q", tc.minor, got, tc.want)
		}
	}
}
