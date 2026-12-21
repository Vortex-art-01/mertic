package configfile_test

import (
	"encoding/json"
	"errors"
	"flag"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Vortex-art-01/mertic/internal/configfile"
)

type testConfig struct {
	Address  *string              `json:"address"`
	Interval *configfile.Duration `json:"interval"`
	Enabled  *bool                `json:"enabled"`
	Limit    *int                 `json:"limit"`
}

func writeFile(t *testing.T, content string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("failed to write config file: %v", err)
	}

	return path
}

func TestLoad(t *testing.T) {
	t.Run("заданные параметры", func(t *testing.T) {
		path := writeFile(t, `{"address": "localhost:9090", "interval": "1m30s", "enabled": false}`)

		cfg, err := configfile.Load[testConfig](path)
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}

		if cfg.Address == nil || *cfg.Address != "localhost:9090" {
			t.Errorf("Address = %v, want localhost:9090", cfg.Address)
		}
		if cfg.Interval == nil || time.Duration(*cfg.Interval) != 90*time.Second {
			t.Errorf("Interval = %v, want 1m30s", cfg.Interval)
		}
		// false записан явно и должен отличаться от отсутствующего параметра.
		if cfg.Enabled == nil || *cfg.Enabled {
			t.Errorf("Enabled = %v, want false", cfg.Enabled)
		}
		if cfg.Limit != nil {
			t.Errorf("Limit = %d, параметра нет в файле, want nil", *cfg.Limit)
		}
	})

	// Windows PowerShell 5.1 сохраняет файлы в UTF-8 с меткой порядка байтов.
	t.Run("метка порядка байтов", func(t *testing.T) {
		path := writeFile(t, "\uFEFF"+`{"limit": 3}`)

		cfg, err := configfile.Load[testConfig](path)
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}

		if cfg.Limit == nil || *cfg.Limit != 3 {
			t.Errorf("Limit = %v, want 3", cfg.Limit)
		}
	})

	t.Run("null вместо значения", func(t *testing.T) {
		path := writeFile(t, `{"interval": null, "address": null}`)

		cfg, err := configfile.Load[testConfig](path)
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}

		if cfg.Interval != nil || cfg.Address != nil {
			t.Errorf("Load() = %+v, null должен означать, что параметра нет", cfg)
		}
	})
}

// Ошибка в файле останавливает приложение, поэтому из сообщения должно быть
// понятно, какой файл и что в нём не так.
func TestLoadErrors(t *testing.T) {
	tests := []struct {
		name    string
		content string
		wantErr string
	}{
		{name: "пустой файл", content: "", wantErr: "file is empty"},
		{name: "только пробелы", content: " \n", wantErr: "file is empty"},
		{name: "синтаксическая ошибка", content: `{"address": "localhost:8080",}`, wantErr: "invalid character"},
		{name: "комментарий", content: "{\n// адрес\n\"address\": \"localhost:8080\"}", wantErr: "invalid character '/'"},
		{name: "обрезанный файл", content: `{"address": "localhost:8080"`, wantErr: "unexpected EOF"},
		{name: "опечатка в ключе", content: `{"adress": "localhost:8080"}`, wantErr: `unknown field "adress"`},
		{name: "значение не того типа", content: `{"limit": "3"}`, wantErr: "limit"},
		{name: "второй объект", content: `{"limit": 3} {"limit": 4}`, wantErr: "unexpected data after the JSON object"},
		{name: "мусор после объекта", content: `{"limit": 3} limit`, wantErr: "unexpected data after the JSON object"},
		{name: "длительность числом", content: `{"interval": 300}`, wantErr: `duration must be a string such as "1s", got 300`},
		{name: "длительность без единиц", content: `{"interval": "300"}`, wantErr: `missing unit in duration "300"`},
		{name: "массив вместо объекта", content: `[]`, wantErr: "cannot unmarshal array"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writeFile(t, tt.content)

			cfg, err := configfile.Load[testConfig](path)
			if err == nil {
				t.Fatalf("Load() = %+v, ожидалась ошибка про %q", cfg, tt.wantErr)
			}

			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("Load() error = %q, в сообщении нет %q", err, tt.wantErr)
			}
			if !strings.Contains(err.Error(), path) {
				t.Errorf("Load() error = %q, в сообщении нет пути до файла", err)
			}
			if cfg != (testConfig{}) {
				t.Errorf("Load() = %+v, при ошибке ждали нулевое значение", cfg)
			}
		})
	}

	t.Run("файла нет", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "missing.json")

		_, err := configfile.Load[testConfig](path)
		if !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("Load() error = %v, want fs.ErrNotExist", err)
		}
		if !strings.Contains(err.Error(), path) {
			t.Errorf("Load() error = %q, в сообщении нет пути до файла", err)
		}
	})
}

func TestDurationUnmarshalJSON(t *testing.T) {
	tests := []struct {
		data string
		want time.Duration
	}{
		{`"1s"`, time.Second},
		{`"500ms"`, 500 * time.Millisecond},
		{`"1m30s"`, 90 * time.Second},
		{`"0s"`, 0},
		// Отрицательная длительность разбирается: допустима ли она, решает
		// приложение.
		{`"-1s"`, -time.Second},
	}

	for _, tt := range tests {
		t.Run(tt.data, func(t *testing.T) {
			var d configfile.Duration
			if err := json.Unmarshal([]byte(tt.data), &d); err != nil {
				t.Fatalf("Unmarshal(%s) error = %v", tt.data, err)
			}

			if time.Duration(d) != tt.want {
				t.Errorf("Unmarshal(%s) = %v, want %v", tt.data, time.Duration(d), tt.want)
			}
		})
	}

	t.Run("null не меняет значение", func(t *testing.T) {
		d := configfile.Duration(time.Minute)
		if err := d.UnmarshalJSON([]byte("null")); err != nil {
			t.Fatalf("UnmarshalJSON(null) error = %v", err)
		}

		if time.Duration(d) != time.Minute {
			t.Errorf("UnmarshalJSON(null) изменил значение на %v", time.Duration(d))
		}
	})

	for _, data := range []string{`300`, `1.5`, `true`, `"abc"`, `""`, `{}`} {
		t.Run("ошибка "+data, func(t *testing.T) {
			var d configfile.Duration
			if err := json.Unmarshal([]byte(data), &d); err == nil {
				t.Errorf("Unmarshal(%s) = %v, ожидалась ошибка", data, time.Duration(d))
			}
		})
	}
}

func TestApply(t *testing.T) {
	ptr := func(s string) *string { return &s }

	tests := []struct {
		name  string
		args  []string
		value *string
		want  string
	}{
		{name: "параметра нет ни в файле, ни во флагах", want: "default"},
		{name: "параметр только в файле", value: ptr("file"), want: "file"},
		{name: "пустая строка в файле", value: ptr(""), want: ""},
		{name: "параметр только во флаге", args: []string{"-a", "flag"}, want: "flag"},
		{name: "флаг важнее файла", args: []string{"-a", "flag"}, value: ptr("file"), want: "flag"},
		// Флаг, заданный явно, важнее файла, даже если его значение совпадает
		// со значением по умолчанию: по одному значению этого не отличить.
		{name: "флаг со значением по умолчанию", args: []string{"-a", "default"}, value: ptr("file"), want: "default"},
		{name: "задан другой флаг", args: []string{"-b", "other"}, value: ptr("file"), want: "file"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fs := flag.NewFlagSet("app", flag.ContinueOnError)
			got := fs.String("a", "default", "")
			fs.String("b", "", "")

			if err := fs.Parse(tt.args); err != nil {
				t.Fatalf("Parse(%q) error = %v", tt.args, err)
			}

			configfile.Apply(fs, "a", got, tt.value)

			if *got != tt.want {
				t.Errorf("Apply() = %q, want %q", *got, tt.want)
			}
		})
	}

	t.Run("неизвестный флаг", func(t *testing.T) {
		fs := flag.NewFlagSet("app", flag.ContinueOnError)
		dst, value := "default", "file"

		defer func() {
			if recover() == nil {
				t.Error("Apply() с неизвестным флагом должен паниковать")
			}
		}()

		configfile.Apply(fs, "missing", &dst, &value)
	})
}
