package main

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Vortex-art-01/mertic/internal/seconds"
)

// agentEnv — переменные окружения, которые читает агент. На время разбора
// конфигурации в тесте они убираются, чтобы окружение, в котором запущены
// тесты, не влияло на результат.
var agentEnv = []string{
	"CONFIG", "ADDRESS", "REPORT_INTERVAL", "POLL_INTERVAL", "KEY", "RATE_LIMIT", "CRYPTO_KEY", "GRPC_ADDRESS",
}

// parseArgs разбирает конфигурацию так, будто агента запустили с аргументами
// args и переменными окружения env.
func parseArgs(t *testing.T, args []string, env map[string]string) (config, error) {
	t.Helper()

	// parseFlags регистрирует флаги в общем наборе, а повторная регистрация —
	// это паника, поэтому у каждого разбора набор свой.
	oldArgs, oldFlags := os.Args, flag.CommandLine
	t.Cleanup(func() { os.Args, flag.CommandLine = oldArgs, oldFlags })

	os.Args = append([]string{"agent"}, args...)
	flag.CommandLine = flag.NewFlagSet("agent", flag.ContinueOnError)

	// Setenv вернёт исходные значения после теста, а Unsetenv убирает то, что
	// могло достаться из окружения самого теста.
	for _, name := range agentEnv {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatalf("failed to unset %s: %v", name, err)
		}
	}
	for name, value := range env {
		t.Setenv(name, value)
	}

	return parseFlags()
}

func mustParseArgs(t *testing.T, args []string, env map[string]string) config {
	t.Helper()

	cfg, err := parseArgs(t, args, env)
	if err != nil {
		t.Fatalf("parseFlags() error = %v", err)
	}

	return cfg
}

func writeConfig(t *testing.T, content string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("failed to write config file: %v", err)
	}

	return path
}

func TestParseFlagsDefaults(t *testing.T) {
	want := config{
		runAddr:        "localhost:8080",
		pollInterval:   2 * time.Second,
		reportInterval: 10 * time.Second,
		rateLimit:      1,
	}

	if got := mustParseArgs(t, nil, nil); got != want {
		t.Errorf("parseFlags() = %+v, want %+v", got, want)
	}
}

// Любой параметр можно задать в файле конфигурации, и файл слабее и флагов,
// и переменных окружения. У каждого параметра в трёх источниках разные
// значения, так что по результату видно, откуда он взят.
func TestParseFlagsConfigFile(t *testing.T) {
	path := writeConfig(t, `{
		"address": "file:8080",
		"report_interval": "1m",
		"poll_interval": "500ms",
		"key": "file-key",
		"rate_limit": 4,
		"crypto_key": "file.pem"
	}`)

	// -r и -l совпадают со значениями по умолчанию: явно заданный флаг всё
	// равно важнее файла.
	flags := []string{
		"-c", path,
		"-a", "flag:8080",
		"-r", "10",
		"-p", "3",
		"-k", "flag-key",
		"-l", "1",
		"-crypto-key", "flag.pem",
	}

	env := map[string]string{
		"ADDRESS":         "env:8080",
		"REPORT_INTERVAL": "20",
		"POLL_INTERVAL":   "5",
		"KEY":             "env-key",
		"RATE_LIMIT":      "6",
		"CRYPTO_KEY":      "env.pem",
	}

	fromEnv := config{
		runAddr:        "env:8080",
		reportInterval: 20 * time.Second,
		pollInterval:   5 * time.Second,
		key:            "env-key",
		rateLimit:      6,
		cryptoKey:      "env.pem",
	}

	tests := []struct {
		name string
		args []string
		env  map[string]string
		want config
	}{
		{
			name: "файл важнее значений по умолчанию",
			args: []string{"-c", path},
			want: config{
				runAddr:        "file:8080",
				reportInterval: time.Minute,
				pollInterval:   500 * time.Millisecond,
				key:            "file-key",
				rateLimit:      4,
				cryptoKey:      "file.pem",
			},
		},
		{
			name: "флаги важнее файла",
			args: flags,
			want: config{
				runAddr:        "flag:8080",
				reportInterval: 10 * time.Second,
				pollInterval:   3 * time.Second,
				key:            "flag-key",
				rateLimit:      1,
				cryptoKey:      "flag.pem",
			},
		},
		{
			name: "переменные окружения важнее файла",
			args: []string{"-c", path},
			env:  env,
			want: fromEnv,
		},
		{
			name: "переменные окружения важнее флагов и файла",
			args: flags,
			env:  env,
			want: fromEnv,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := mustParseArgs(t, tt.args, tt.env); got != tt.want {
				t.Errorf("parseFlags() =\n%+v\nwant\n%+v", got, tt.want)
			}
		})
	}
}

// Файл меняет только те параметры, что в нём записаны.
func TestParseFlagsPartialConfigFile(t *testing.T) {
	path := writeConfig(t, `{"poll_interval": "1s"}`)

	want := config{
		runAddr:        "localhost:8080",
		pollInterval:   time.Second,
		reportInterval: 10 * time.Second,
		rateLimit:      1,
	}

	if got := mustParseArgs(t, []string{"-c", path}, nil); got != want {
		t.Errorf("parseFlags() = %+v, want %+v", got, want)
	}
}

// Самый длинный период, который помещается в time.Duration, агент принимает —
// и во флаге, и в переменной окружения.
func TestParseFlagsLongestInterval(t *testing.T) {
	const longest = 9223372036 * time.Second

	fromFlags := mustParseArgs(t, []string{"-r", "9223372036", "-p", "9223372036"}, nil)
	fromEnv := mustParseArgs(t, nil, map[string]string{
		"REPORT_INTERVAL": "9223372036", "POLL_INTERVAL": "9223372036",
	})

	for name, cfg := range map[string]config{"флаги": fromFlags, "переменные окружения": fromEnv} {
		if cfg.reportInterval != longest || cfg.pollInterval != longest {
			t.Errorf("%s: reportInterval = %v, pollInterval = %v, want %v",
				name, cfg.reportInterval, cfg.pollInterval, longest)
		}
	}
}

// Путь до файла задаётся флагом -c, его длинной формой -config или
// переменной CONFIG, и переменная, как и для остальных параметров, важнее.
func TestParseFlagsConfigPath(t *testing.T) {
	flagFile := writeConfig(t, `{"address": "flag-file:8080"}`)
	envFile := writeConfig(t, `{"address": "env-file:8080"}`)

	tests := []struct {
		name string
		args []string
		env  map[string]string
		want string
	}{
		{name: "без файла", want: "localhost:8080"},
		{name: "-c", args: []string{"-c", flagFile}, want: "flag-file:8080"},
		{name: "-config", args: []string{"-config", flagFile}, want: "flag-file:8080"},
		{name: "--config=", args: []string{"--config=" + flagFile}, want: "flag-file:8080"},
		{name: "CONFIG", env: map[string]string{"CONFIG": envFile}, want: "env-file:8080"},
		{
			name: "CONFIG важнее флага",
			args: []string{"-c", flagFile},
			env:  map[string]string{"CONFIG": envFile},
			want: "env-file:8080",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := mustParseArgs(t, tt.args, tt.env).runAddr; got != tt.want {
				t.Errorf("runAddr = %q, want %q", got, tt.want)
			}
		})
	}
}

// Опечатка в конфигурации должна останавливать агента на старте, а не
// превращаться в молчаливое значение по умолчанию — в каком бы источнике она
// ни была.
func TestParseFlagsErrors(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		env     map[string]string
		wantErr string
	}{
		{name: "нет файла", args: []string{"-c", filepath.Join(t.TempDir(), "missing.json")}, wantErr: "missing.json"},
		{
			name:    "опечатка в ключе",
			args:    []string{"-c", writeConfig(t, `{"poll_intreval": "1s"}`)},
			wantErr: `unknown field "poll_intreval"`,
		},
		{
			name:    "период числом",
			args:    []string{"-c", writeConfig(t, `{"report_interval": 10}`)},
			wantErr: `duration must be a string such as "1s", got 10`,
		},
		{
			name:    "нулевой период в файле",
			args:    []string{"-c", writeConfig(t, `{"poll_interval": "0s"}`)},
			wantErr: "poll_interval",
		},
		{
			name:    "нулевой лимит в файле",
			args:    []string{"-c", writeConfig(t, `{"rate_limit": 0}`)},
			wantErr: "rate_limit",
		},
		{name: "нулевой период во флаге", args: []string{"-r", "0"}, wantErr: "REPORT_INTERVAL"},
		{name: "период в переменной не число", env: map[string]string{"POLL_INTERVAL": "2s"}, wantErr: "POLL_INTERVAL"},
		{name: "период во флаге не число", args: []string{"-p", "2s"}, wantErr: "-p"},
		// Оба числа секунд не помещаются в time.Duration. Первое при умножении
		// на time.Second превратилось бы в 290 миллисекунд — период, с которым
		// агент запустился бы как ни в чём не бывало.
		{name: "переполнение в -r", args: []string{"-r", "18446744074"}, wantErr: "out of range"},
		{name: "переполнение в -p", args: []string{"-p", "9223372037"}, wantErr: "out of range"},
		{
			name:    "переполнение в REPORT_INTERVAL",
			env:     map[string]string{"REPORT_INTERVAL": "18446744074"},
			wantErr: "REPORT_INTERVAL: interval of 18446744074 seconds is out of range",
		},
		{
			name:    "переполнение в POLL_INTERVAL",
			env:     map[string]string{"POLL_INTERVAL": "9223372037"},
			wantErr: "POLL_INTERVAL: interval of 9223372037 seconds is out of range",
		},
		{
			name:    "подпись по gRPC",
			args:    []string{"--grpc-addr", "localhost:3200", "-k", "secret"},
			wantErr: "подпись (-k / KEY / key) по gRPC не поддерживается",
		},
		{
			name:    "шифрование по gRPC",
			env:     map[string]string{"GRPC_ADDRESS": "localhost:3200", "CRYPTO_KEY": "public.pem"},
			wantErr: "шифрование (--crypto-key / CRYPTO_KEY / crypto_key) по gRPC не поддерживается",
		},
		{
			name:    "подпись по gRPC из файла",
			args:    []string{"-c", writeConfig(t, `{"grpc_address": "localhost:3200", "key": "secret"}`)},
			wantErr: "подпись (-k / KEY / key) по gRPC не поддерживается",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := parseArgs(t, tt.args, tt.env)
			if err == nil {
				t.Fatalf("parseFlags() = %+v, ожидалась ошибка про %q", cfg, tt.wantErr)
			}

			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("parseFlags() error = %q, в сообщении нет %q", err, tt.wantErr)
			}
		})
	}
}

// Опечатка в конфигурации должна останавливать агента на старте, а не
// превращаться в молчаливое значение по умолчанию.
func TestConfigValidate(t *testing.T) {
	tests := []struct {
		name           string
		reportInterval time.Duration
		pollInterval   time.Duration
		rateLimit      int
		wantErr        string
	}{
		{"значения по умолчанию", 10 * time.Second, 2 * time.Second, 1, ""},
		{"периоды меньше секунды", 500 * time.Millisecond, 100 * time.Millisecond, 1, ""},
		{"нулевая частота отправки", 0, 2 * time.Second, 1, "REPORT_INTERVAL"},
		{"отрицательная частота отправки", -time.Second, 2 * time.Second, 1, "report_interval"},
		{"нулевая частота опроса", 10 * time.Second, 0, 1, "POLL_INTERVAL"},
		{"нулевой лимит запросов", 10 * time.Second, 2 * time.Second, 0, "RATE_LIMIT"},
		{"отрицательный лимит запросов", 10 * time.Second, 2 * time.Second, -1, "RATE_LIMIT"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config{reportInterval: tt.reportInterval, pollInterval: tt.pollInterval, rateLimit: tt.rateLimit}

			err := cfg.validate()

			switch {
			case tt.wantErr == "" && err != nil:
				t.Fatalf("validate() = %v, ошибки быть не должно", err)
			case tt.wantErr != "" && err == nil:
				t.Fatalf("validate() = nil, ожидалась ошибка про %s", tt.wantErr)
			case tt.wantErr != "" && !strings.Contains(err.Error(), tt.wantErr):
				t.Errorf("validate() = %q, в сообщении нет %s", err, tt.wantErr)
			}
		})
	}
}

// Переменная окружения перекрывает значение флага, а мусор в ней
// возвращает ошибку с именем переменной.
func TestEnvHelpers(t *testing.T) {
	t.Run("строка", func(t *testing.T) {
		got := "localhost:8080"

		envString("TEST_ADDRESS", &got)
		if got != "localhost:8080" {
			t.Errorf("незаданная переменная изменила значение на %q", got)
		}

		t.Setenv("TEST_ADDRESS", "example.com:9090")

		envString("TEST_ADDRESS", &got)
		if got != "example.com:9090" {
			t.Errorf("envString() = %q, want %q", got, "example.com:9090")
		}
	})

	t.Run("число", func(t *testing.T) {
		got := 1

		if err := envInt("TEST_RATE_LIMIT", &got); err != nil || got != 1 {
			t.Errorf("незаданная переменная: got = %d, err = %v", got, err)
		}

		t.Setenv("TEST_RATE_LIMIT", "5")

		if err := envInt("TEST_RATE_LIMIT", &got); err != nil || got != 5 {
			t.Errorf("envInt() = %d, err = %v, want 5 без ошибки", got, err)
		}

		t.Setenv("TEST_RATE_LIMIT", "пять")

		err := envInt("TEST_RATE_LIMIT", &got)
		if err == nil {
			t.Fatal("envInt() = nil, ожидалась ошибка разбора")
		}
		if !strings.Contains(err.Error(), "TEST_RATE_LIMIT") {
			t.Errorf("envInt() = %q, в сообщении нет имени переменной", err)
		}
		if got != 5 {
			t.Errorf("после ошибки значение стало %d, должно остаться 5", got)
		}
	})

	t.Run("секунды", func(t *testing.T) {
		got := time.Minute
		dst := (*seconds.Duration)(&got)

		if err := envText("TEST_POLL_INTERVAL", dst); err != nil || got != time.Minute {
			t.Errorf("незаданная переменная: got = %v, err = %v", got, err)
		}

		t.Setenv("TEST_POLL_INTERVAL", "3")

		if err := envText("TEST_POLL_INTERVAL", dst); err != nil || got != 3*time.Second {
			t.Errorf("envText() = %v, err = %v, want 3s без ошибки", got, err)
		}

		// В переменной — целые секунды, как во флаге, а не длительность, как
		// в файле.
		t.Setenv("TEST_POLL_INTERVAL", "3s")

		err := envText("TEST_POLL_INTERVAL", dst)
		if err == nil {
			t.Fatal("envText() = nil, ожидалась ошибка разбора")
		}
		if !strings.Contains(err.Error(), "TEST_POLL_INTERVAL") {
			t.Errorf("envText() = %q, в сообщении нет имени переменной", err)
		}
		if got != 3*time.Second {
			t.Errorf("после ошибки значение стало %v, должно остаться 3s", got)
		}
	})
}

// Путь до открытого ключа задаётся флагом -crypto-key или переменной
// CRYPTO_KEY, и переменная важнее. Без него агент не шифрует.
func TestParseFlagsCryptoKey(t *testing.T) {
	tests := []struct {
		name string
		args []string
		env  string
		want string
	}{
		{name: "по умолчанию не задан"},
		{name: "флаг", args: []string{"-crypto-key", "flag.pem"}, want: "flag.pem"},
		{name: "флаг с двумя дефисами", args: []string{"--crypto-key", "flag.pem"}, want: "flag.pem"},
		{name: "переменная окружения", env: "env.pem", want: "env.pem"},
		{
			name: "переменная окружения важнее флага",
			args: []string{"-crypto-key", "flag.pem"},
			env:  "env.pem",
			want: "env.pem",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := map[string]string{}
			if tt.env != "" {
				env["CRYPTO_KEY"] = tt.env
			}

			if got := mustParseArgs(t, tt.args, env).cryptoKey; got != tt.want {
				t.Errorf("cryptoKey = %q, want %q", got, tt.want)
			}
		})
	}
}

// Адрес gRPC-сервера, как и остальные параметры, берётся из файла, флага и
// переменной окружения — в таком порядке старшинства. Без него агент
// отправляет метрики по HTTP на адрес из -a, и адрес gRPC его не меняет.
func TestParseFlagsGRPCAddress(t *testing.T) {
	path := writeConfig(t, `{"grpc_address": "file:3200"}`)

	tests := []struct {
		name string
		args []string
		env  string
		want string
	}{
		{name: "по умолчанию не задан"},
		{name: "файл", args: []string{"-c", path}, want: "file:3200"},
		{name: "флаг", args: []string{"--grpc-addr", "flag:3200"}, want: "flag:3200"},
		{name: "флаг с одним дефисом", args: []string{"-grpc-addr", "flag:3200"}, want: "flag:3200"},
		{name: "флаг важнее файла", args: []string{"-c", path, "--grpc-addr", "flag:3200"}, want: "flag:3200"},
		{name: "переменная окружения", env: "env:3200", want: "env:3200"},
		{
			name: "переменная окружения важнее флага и файла",
			args: []string{"-c", path, "--grpc-addr", "flag:3200"},
			env:  "env:3200",
			want: "env:3200",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := map[string]string{}
			if tt.env != "" {
				env["GRPC_ADDRESS"] = tt.env
			}

			cfg := mustParseArgs(t, tt.args, env)
			if cfg.grpcAddr != tt.want {
				t.Errorf("grpcAddr = %q, want %q", cfg.grpcAddr, tt.want)
			}
			if cfg.runAddr != "localhost:8080" {
				t.Errorf("runAddr = %q, want the default %q", cfg.runAddr, "localhost:8080")
			}
		})
	}
}

// Подписи и шифрования у gRPC нет. Агент, которому велели отправлять по gRPC
// подписанные или зашифрованные метрики, должен остановиться на старте, а не
// молча отправлять их без подписи и в открытом виде.
func TestConfigValidateGRPC(t *testing.T) {
	tests := []struct {
		name    string
		cfg     config
		wantErr []string
	}{
		{name: "gRPC без подписи и шифрования", cfg: config{grpcAddr: "localhost:3200"}},
		{name: "HTTP с подписью и шифрованием", cfg: config{key: "secret", cryptoKey: "public.pem"}},
		{
			name:    "gRPC с подписью",
			cfg:     config{grpcAddr: "localhost:3200", key: "secret"},
			wantErr: []string{"-k / KEY / key", "--grpc-addr / GRPC_ADDRESS / grpc_address"},
		},
		{
			name:    "gRPC с шифрованием",
			cfg:     config{grpcAddr: "localhost:3200", cryptoKey: "public.pem"},
			wantErr: []string{"--crypto-key / CRYPTO_KEY / crypto_key", "--grpc-addr / GRPC_ADDRESS / grpc_address"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := tt.cfg
			cfg.reportInterval, cfg.pollInterval, cfg.rateLimit = 10*time.Second, 2*time.Second, 1

			err := cfg.validate()

			if tt.wantErr == nil {
				if err != nil {
					t.Fatalf("validate() = %v, ошибки быть не должно", err)
				}
				return
			}

			if err == nil {
				t.Fatalf("validate() = nil, ожидалась ошибка про %v", tt.wantErr)
			}
			for _, want := range tt.wantErr {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("validate() = %q, в сообщении нет %s", err, want)
				}
			}
		})
	}
}
