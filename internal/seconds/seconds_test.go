package seconds

import (
	"flag"
	"io"
	"strings"
	"testing"
	"time"
)

func TestDurationUnmarshalText(t *testing.T) {
	tests := []struct {
		text string
		want time.Duration
	}{
		{"0", 0},
		{"10", 10 * time.Second},
		{"-5", -5 * time.Second},
		// Самые большие числа секунд, которые ещё помещаются в time.Duration.
		{"9223372036", 9223372036 * time.Second},
		{"-9223372036", -9223372036 * time.Second},
	}

	for _, tt := range tests {
		t.Run(tt.text, func(t *testing.T) {
			var got Duration

			if err := got.UnmarshalText([]byte(tt.text)); err != nil {
				t.Fatalf("UnmarshalText(%q) error = %v", tt.text, err)
			}
			if time.Duration(got) != tt.want {
				t.Errorf("UnmarshalText(%q) = %v, want %v", tt.text, time.Duration(got), tt.want)
			}

			text, err := got.MarshalText()
			if err != nil {
				t.Fatalf("MarshalText() error = %v", err)
			}
			if string(text) != tt.text {
				t.Errorf("MarshalText() = %q, want %q", text, tt.text)
			}
		})
	}
}

// Число секунд, которое не помещается в time.Duration, — ошибка, каким бы
// получился результат умножения: отрицательным или правдоподобным
// положительным. После ошибки прежнее значение остаётся на месте.
func TestDurationUnmarshalTextErrors(t *testing.T) {
	tests := []struct {
		name    string
		text    string
		wantErr string
	}{
		{"умножение дало бы отрицательный интервал", "9223372037", "out of range, the limit is 9223372036"},
		{"умножение дало бы 290 миллисекунд", "18446744074", "out of range"},
		{"умножение дало бы положительный интервал из отрицательного", "-9223372037", "out of range"},
		{"не помещается в int64", "9223372036854775808", "out of range"},
		{"пустая строка", "", "whole number of seconds"},
		{"с единицей", "10s", `got "10s"`},
		{"дробное", "1.5", "whole number of seconds"},
		{"с пробелом", " 10", "whole number of seconds"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Duration(time.Minute)

			err := got.UnmarshalText([]byte(tt.text))
			if err == nil {
				t.Fatalf("UnmarshalText(%q) = %v, ожидалась ошибка", tt.text, time.Duration(got))
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("UnmarshalText(%q) error = %q, в сообщении нет %q", tt.text, err, tt.wantErr)
			}
			if time.Duration(got) != time.Minute {
				t.Errorf("после ошибки значение стало %v, должно остаться 1m", time.Duration(got))
			}
		})
	}
}

// Флаг принимает то же, что и переменная окружения, а справка показывает
// значение по умолчанию в секундах.
func TestDurationFlag(t *testing.T) {
	var (
		usage    strings.Builder
		interval time.Duration
	)

	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	fs.SetOutput(&usage)
	fs.TextVar((*Duration)(&interval), "i", Duration(300*time.Second), "интервал, `сек`")

	if interval != 300*time.Second {
		t.Errorf("значение по умолчанию = %v, want 5m", interval)
	}

	fs.PrintDefaults()
	for _, want := range []string{"-i сек", "интервал, сек (default 300)"} {
		if !strings.Contains(usage.String(), want) {
			t.Errorf("в справке нет %q:\n%s", want, &usage)
		}
	}

	if err := fs.Parse([]string{"-i", "7"}); err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if interval != 7*time.Second {
		t.Errorf("-i 7 = %v, want 7s", interval)
	}

	fs.SetOutput(io.Discard)

	if err := fs.Parse([]string{"-i", "18446744074"}); err == nil || !strings.Contains(err.Error(), "out of range") {
		t.Errorf("-i 18446744074: error = %v, want out of range", err)
	}
}
