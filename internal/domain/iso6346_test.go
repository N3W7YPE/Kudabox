package domain

import (
	"errors"
	"strings"
	"testing"
)

func TestValidateContainerNumberValid(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want Normalized
	}{
		{
			name: "standard number",
			raw:  "CSQU3054383",
			want: Normalized{Number: "CSQU3054383", OwnerCode: "CSQU", Category: "U", Serial: "305438"},
		},
		{
			name: "lowercase with spaces",
			raw:  "  csqu 3054383  ",
			want: Normalized{Number: "CSQU3054383", OwnerCode: "CSQU", Category: "U", Serial: "305438"},
		},
		{
			name: "remainder ten maps to zero",
			raw:  "CSQU3050080",
			want: Normalized{Number: "CSQU3050080", OwnerCode: "CSQU", Category: "U", Serial: "305008"},
		},
		{
			name: "leading zeros in serial",
			raw:  "CSQU0001230",
			want: Normalized{Number: "CSQU0001230", OwnerCode: "CSQU", Category: "U", Serial: "000123"},
		},
		{
			name: "letter value after skipped 22",
			raw:  "CKQU3054387",
			want: Normalized{Number: "CKQU3054387", OwnerCode: "CKQU", Category: "U", Serial: "305438"},
		},
		{
			name: "letter value after skipped 33",
			raw:  "CVQU3054380",
			want: Normalized{Number: "CVQU3054380", OwnerCode: "CVQU", Category: "U", Serial: "305438"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ValidateContainerNumber(tc.raw)
			if err != nil {
				t.Fatalf("ValidateContainerNumber(%q) returned unexpected error: %v", tc.raw, err)
			}
			if got != tc.want {
				t.Errorf("ValidateContainerNumber(%q) = %+v, want %+v", tc.raw, got, tc.want)
			}
		})
	}
}

func TestValidateContainerNumberErrors(t *testing.T) {
	tests := []struct {
		name         string
		raw          string
		wantKind     string
		wantExpected int
	}{
		{name: "bad check digit", raw: "CSQU3054384", wantKind: "check", wantExpected: 3},
		{name: "bad check digit for remainder ten", raw: "CSQU3050081", wantKind: "check", wantExpected: 0},
		{name: "category J", raw: "CSQJ3054386", wantKind: "category"},
		{name: "category Z", raw: "CSQZ3054387", wantKind: "category"},
		{name: "category other letter", raw: "CSQA3054383", wantKind: "category"},
		// Кириллическая С (U+0421) в начале номера, не латинская C.
		{name: "cyrillic homoglyph", raw: "СSQU3054383", wantKind: "format"},
		{name: "short number", raw: "CSQU305438", wantKind: "format"},
		{name: "empty number", raw: "", wantKind: "format"},
		{name: "too long number", raw: "CSQU30543830", wantKind: "format"},
		{name: "digit in owner prefix", raw: "CS1U3054383", wantKind: "format"},
		{name: "letter in serial", raw: "CSQU30543A3", wantKind: "format"},
		{name: "non-ASCII letter in owner prefix", raw: "CSQÜ3054383", wantKind: "format"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ValidateContainerNumber(tc.raw)
			if err == nil {
				t.Fatalf("ValidateContainerNumber(%q) error = nil, want %s error", tc.raw, tc.wantKind)
			}
			if got != (Normalized{}) {
				t.Errorf("ValidateContainerNumber(%q) = %+v, want zero Normalized on error", tc.raw, got)
			}

			switch tc.wantKind {
			case "format":
				if !errors.Is(err, ErrFormat) {
					t.Errorf("error = %v, want ErrFormat", err)
				}
				if errors.Is(err, ErrCategory) {
					t.Errorf("error = %v, must not match ErrCategory", err)
				}
				var check ErrCheckDigit
				if errors.As(err, &check) {
					t.Errorf("error = %v, must not be ErrCheckDigit", err)
				}
			case "category":
				if !errors.Is(err, ErrCategory) {
					t.Errorf("error = %v, want ErrCategory", err)
				}
				if errors.Is(err, ErrFormat) {
					t.Errorf("error = %v, must not match ErrFormat", err)
				}
				var check ErrCheckDigit
				if errors.As(err, &check) {
					t.Errorf("error = %v, must not be ErrCheckDigit", err)
				}
			case "check":
				var check ErrCheckDigit
				if !errors.As(err, &check) {
					t.Fatalf("error = %v, want ErrCheckDigit", err)
				}
				if check.Expected != tc.wantExpected {
					t.Errorf("ErrCheckDigit.Expected = %d, want %d", check.Expected, tc.wantExpected)
				}
				if errors.Is(err, ErrFormat) {
					t.Errorf("error = %v, must not match ErrFormat", err)
				}
				if errors.Is(err, ErrCategory) {
					t.Errorf("error = %v, must not match ErrCategory", err)
				}
			default:
				t.Fatalf("unknown wantKind %q", tc.wantKind)
			}
		})
	}
}

func TestErrCheckDigit(t *testing.T) {
	var _ error = ErrCheckDigit{}

	_, err := ValidateContainerNumber("CSQU3054384")
	if err == nil {
		t.Fatal("ValidateContainerNumber(\"CSQU3054384\") error = nil, want ErrCheckDigit")
	}
	var got ErrCheckDigit
	if !errors.As(err, &got) {
		t.Fatalf("errors.As(%v, *ErrCheckDigit) = false, want true", err)
	}
	if got.Expected != 3 {
		t.Errorf("Expected = %d, want 3", got.Expected)
	}
	if got.Expected < 0 || got.Expected > 9 {
		t.Errorf("Expected = %d, want range 0..9", got.Expected)
	}
	if text := err.Error(); !strings.Contains(text, "3") || strings.TrimSpace(text) == "" {
		t.Errorf("Error() = %q, want a description mentioning expected digit 3", text)
	}

	direct := ErrCheckDigit{Expected: 0}.Error()
	if !strings.Contains(direct, "0") || strings.TrimSpace(direct) == "" {
		t.Errorf("ErrCheckDigit{Expected: 0}.Error() = %q, want a description mentioning 0", direct)
	}
}

func TestNormalize(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{name: "already normalized", raw: "CSQU3054383", want: "CSQU3054383"},
		{name: "lowercase with space", raw: "csqu 3054383", want: "CSQU3054383"},
		{name: "mixed case and extra spaces", raw: "  CsQu  305 4383  ", want: "CSQU3054383"},
		{name: "partial query", raw: "csqu 3054", want: "CSQU3054"},
		{name: "empty", raw: "", want: ""},
		{name: "cyrillic homoglyph not folded", raw: "СSQU3054383", want: "СSQU3054383"},
		{name: "lowercase cyrillic not uppercased", raw: "сsqu 3054", want: "сSQU3054"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := Normalize(tc.raw); got != tc.want {
				t.Errorf("Normalize(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestNormalizeForSearch(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{name: "partial query", raw: "csqu 3054", want: "CSQU3054"},
		{name: "full number", raw: "csqu 3054383", want: "CSQU3054383"},
		{name: "invalid check digit still normalized", raw: "csqu 3054384", want: "CSQU3054384"},
		{name: "cyrillic homoglyph not folded", raw: "СSQU 3054", want: "СSQU3054"},
		{name: "empty", raw: "", want: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := NormalizeForSearch(tc.raw); got != tc.want {
				t.Errorf("NormalizeForSearch(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestContainerNumberWhitespaceContract(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		want    string
		wantErr error
	}{
		{name: "ASCII spaces inside and at edges", raw: "  csqu  305  4383  ", want: "CSQU3054383"},
		{name: "outer tab newline and NBSP", raw: "\t\u00a0csqu3054383\u00a0\n", want: "CSQU3054383"},
		{name: "internal tab", raw: "csqu\t3054383", want: "CSQU\t3054383", wantErr: ErrFormat},
		{name: "internal newline", raw: "csqu\n3054383", want: "CSQU\n3054383", wantErr: ErrFormat},
		{name: "internal NBSP", raw: "csqu\u00a03054383", want: "CSQU\u00a03054383", wantErr: ErrFormat},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := Normalize(tc.raw); got != tc.want {
				t.Errorf("Normalize(%q) = %q, want %q", tc.raw, got, tc.want)
			}
			if got := NormalizeForSearch(tc.raw); got != tc.want {
				t.Errorf("NormalizeForSearch(%q) = %q, want %q", tc.raw, got, tc.want)
			}
			got, err := ValidateContainerNumber(tc.raw)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("ValidateContainerNumber(%q) error = %v, want %v", tc.raw, err, tc.wantErr)
			}
			if tc.wantErr == nil && got.Number != tc.want {
				t.Errorf("ValidateContainerNumber(%q).Number = %q, want %q", tc.raw, got.Number, tc.want)
			}
		})
	}
}
