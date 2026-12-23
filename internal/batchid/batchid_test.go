package batchid

import (
	"net/http"
	"strings"
	"testing"
)

// Новый идентификатор проходит проверку сервера и не повторяется.
func TestNew(t *testing.T) {
	seen := make(map[string]bool)

	for range 1000 {
		id := New()

		got, err := Parse([]string{id})
		if err != nil {
			t.Fatalf("Parse(%q) error = %v", id, err)
		}
		if got != id {
			t.Fatalf("Parse(%q) = %q", id, got)
		}
		if seen[id] {
			t.Fatalf("New() returned %q twice", id)
		}

		seen[id] = true
	}
}

func TestParse(t *testing.T) {
	longest := strings.Repeat("a", maxLen)

	tests := []struct {
		name    string
		values  []string
		want    string
		wantErr bool
	}{
		{name: "не задан"},
		{name: "UUID", values: []string{"0b5a1f0e-6f0c-4c5e-9d59-0f3f8d1f7c11"}, want: "0b5a1f0e-6f0c-4c5e-9d59-0f3f8d1f7c11"},
		{name: "буквы, цифры, подчёркивание", values: []string{"Batch_42"}, want: "Batch_42"},
		{name: "предельная длина", values: []string{longest}, want: longest},
		{name: "длиннее предела", values: []string{longest + "a"}, wantErr: true},
		{name: "пустой", values: []string{""}, wantErr: true},
		{name: "несколько значений", values: []string{"a", "b"}, wantErr: true},
		{name: "пробел", values: []string{"a b"}, wantErr: true},
		{name: "перевод строки", values: []string{"a\nb"}, wantErr: true},
		{name: "не ASCII", values: []string{"пакет"}, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Parse(tt.values)
			if (err != nil) != tt.wantErr {
				t.Fatalf("Parse(%q) error = %v, wantErr %v", tt.values, err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("Parse(%q) = %q, want %q", tt.values, got, tt.want)
			}
		})
	}
}

// http.Header хранит имена в канонической форме. Если константа уже в ней,
// чтение заголовка обходится без лишней аллокации.
func TestHeaderIsCanonical(t *testing.T) {
	if got := http.CanonicalHeaderKey(Header); got != Header {
		t.Errorf("Header = %q, canonical form is %q", Header, got)
	}
	if got := strings.ToLower(Header); got != MetadataKey {
		t.Errorf("MetadataKey = %q, want %q", MetadataKey, got)
	}
}
