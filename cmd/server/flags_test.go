package main

import (
	"errors"
	"flag"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// serverEnv — переменные окружения, которые читает сервер. На время разбора
// конфигурации в тесте они убираются, чтобы окружение, в котором запущены
// тесты, не влияло на результат.
var serverEnv = []string{
	"CONFIG", "ADDRESS", "STORE_INTERVAL", "FILE_STORAGE_PATH", "RESTORE", "DATABASE_DSN",
	"KEY", "AUDIT_FILE", "AUDIT_URL", "PPROF_ADDRESS", "CRYPTO_KEY", "TRUSTED_SUBNET", "GRPC_ADDRESS",
}

// parseArgs разбирает конфигурацию так, будто сервер запустили с аргументами
// args и переменными окружения env.
func parseArgs(t *testing.T, args []string, env map[string]string) (config, error) {
	t.Helper()

	// parseFlags регистрирует флаги в общем наборе, а повторная регистрация —
	// это паника, поэтому у каждого разбора набор свой.
	oldArgs, oldFlags := os.Args, flag.CommandLine
	t.Cleanup(func() { os.Args, flag.CommandLine = oldArgs, oldFlags })

	os.Args = append([]string{"server"}, args...)
	flag.CommandLine = flag.NewFlagSet("server", flag.ContinueOnError)

	// Setenv вернёт исходные значения после теста, а Unsetenv убирает то, что
	// могло достаться из окружения самого теста.
	for _, name := range serverEnv {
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
		runAddr:       "localhost:8080",
		storeInterval: 300 * time.Second,
		fileStorage:   "/tmp/metrics-db.json",
		restore:       true,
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
		"grpc_address": "file:3200",
		"restore": false,
		"store_interval": "1m30s",
		"store_file": "file-metrics.json",
		"database_dsn": "postgres://file",
		"key": "file-key",
		"audit_file": "file-audit.log",
		"audit_url": "http://file/audit",
		"pprof_address": "file:6060",
		"crypto_key": "file.pem",
		"trusted_subnet": "10.0.0.0/8"
	}`)

	flags := []string{
		"-c", path,
		"-a", "flag:8080",
		"--grpc-addr", "flag:3200",
		// Явно заданный флаг важнее файла, даже если совпадает со значением по
		// умолчанию.
		"-r=true",
		"-i", "5",
		"-f", "flag-metrics.json",
		"-d", "postgres://flag",
		"-k", "flag-key",
		"-audit-file", "flag-audit.log",
		"-audit-url", "http://flag/audit",
		"-pprof-addr", "flag:6060",
		"-crypto-key", "flag.pem",
		"-t", "172.16.0.0/12",
	}

	env := map[string]string{
		"ADDRESS":           "env:8080",
		"GRPC_ADDRESS":      "env:3200",
		"RESTORE":           "false",
		"STORE_INTERVAL":    "7",
		"FILE_STORAGE_PATH": "env-metrics.json",
		"DATABASE_DSN":      "postgres://env",
		"KEY":               "env-key",
		"AUDIT_FILE":        "env-audit.log",
		"AUDIT_URL":         "http://env/audit",
		"PPROF_ADDRESS":     "env:6060",
		"CRYPTO_KEY":        "env.pem",
		"TRUSTED_SUBNET":    "192.168.0.0/16",
	}

	fromEnv := config{
		runAddr:       "env:8080",
		grpcAddr:      "env:3200",
		restore:       false,
		storeInterval: 7 * time.Second,
		fileStorage:   "env-metrics.json",
		databaseDSN:   "postgres://env",
		key:           "env-key",
		auditFile:     "env-audit.log",
		auditURL:      "http://env/audit",
		pprofAddr:     "env:6060",
		cryptoKey:     "env.pem",
		trustedSubnet: netip.MustParsePrefix("192.168.0.0/16"),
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
				runAddr:       "file:8080",
				grpcAddr:      "file:3200",
				restore:       false,
				storeInterval: 90 * time.Second,
				fileStorage:   "file-metrics.json",
				databaseDSN:   "postgres://file",
				key:           "file-key",
				auditFile:     "file-audit.log",
				auditURL:      "http://file/audit",
				pprofAddr:     "file:6060",
				cryptoKey:     "file.pem",
				trustedSubnet: netip.MustParsePrefix("10.0.0.0/8"),
			},
		},
		{
			name: "флаги важнее файла",
			args: flags,
			want: config{
				runAddr:       "flag:8080",
				grpcAddr:      "flag:3200",
				restore:       true,
				storeInterval: 5 * time.Second,
				fileStorage:   "flag-metrics.json",
				databaseDSN:   "postgres://flag",
				key:           "flag-key",
				auditFile:     "flag-audit.log",
				auditURL:      "http://flag/audit",
				pprofAddr:     "flag:6060",
				cryptoKey:     "flag.pem",
				trustedSubnet: netip.MustParsePrefix("172.16.0.0/12"),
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

// Файл меняет только те параметры, что в нём записаны. Записанный явно
// параметр меняет значение по умолчанию, даже если он false или пустой.
func TestParseFlagsPartialConfigFile(t *testing.T) {
	path := writeConfig(t, `{"restore": false, "store_file": "", "store_interval": "500ms"}`)

	want := config{
		runAddr:       "localhost:8080",
		storeInterval: 500 * time.Millisecond,
		fileStorage:   "",
		restore:       false,
	}

	if got := mustParseArgs(t, []string{"-c", path}, nil); got != want {
		t.Errorf("parseFlags() = %+v, want %+v", got, want)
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
		{
			name: "пустая CONFIG отменяет файл из флага",
			args: []string{"-c", flagFile},
			env:  map[string]string{"CONFIG": ""},
			want: "localhost:8080",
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

// Сервер с негодной конфигурацией не должен стартовать: ошибка в файле или в
// переменной окружения возвращается, а не превращается в значение по умолчанию.
func TestParseFlagsErrors(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.json")

	tests := []struct {
		name    string
		args    []string
		env     map[string]string
		wantErr string
	}{
		{name: "нет файла", args: []string{"-c", missing}, wantErr: "missing.json"},
		{
			name:    "опечатка в ключе",
			args:    []string{"-c", writeConfig(t, `{"store_intreval": "1s"}`)},
			wantErr: `unknown field "store_intreval"`,
		},
		{
			name:    "интервал числом",
			args:    []string{"-c", writeConfig(t, `{"store_interval": 300}`)},
			wantErr: `duration must be a string such as "1s", got 300`,
		},
		{name: "STORE_INTERVAL не число", env: map[string]string{"STORE_INTERVAL": "5s"}, wantErr: "STORE_INTERVAL"},
		{name: "-i не число", args: []string{"-i", "5s"}, wantErr: "-i"},
		// Числа секунд, которые не помещаются в time.Duration. Умножение на
		// time.Second превратило бы первое в 290 миллисекунд, а второе — в
		// отрицательный интервал, то есть в запись дампа после каждого
		// изменения, и сервер молча запустился бы с другими настройками.
		{name: "переполнение в -i", args: []string{"-i", "18446744074"}, wantErr: "out of range"},
		{name: "переполнение в -i до отрицательного", args: []string{"-i", "9223372037"}, wantErr: "out of range"},
		{
			name:    "переполнение в STORE_INTERVAL",
			env:     map[string]string{"STORE_INTERVAL": "18446744074"},
			wantErr: "STORE_INTERVAL: interval of 18446744074 seconds is out of range",
		},
		{
			name:    "переполнение в STORE_INTERVAL до отрицательного",
			env:     map[string]string{"STORE_INTERVAL": "9223372037"},
			wantErr: "STORE_INTERVAL: interval of 9223372037 seconds is out of range",
		},
		{name: "-t без маски", args: []string{"-t", "192.168.1.10"}, wantErr: "-t"},
		{name: "RESTORE не булево", env: map[string]string{"RESTORE": "maybe"}, wantErr: "RESTORE"},
		{
			name:    "подсеть без маски в файле",
			args:    []string{"-c", writeConfig(t, `{"trusted_subnet": "192.168.1.10"}`)},
			wantErr: `"192.168.1.10"`,
		},
		{
			name:    "подсеть числом",
			args:    []string{"-c", writeConfig(t, `{"trusted_subnet": 24}`)},
			wantErr: "trusted_subnet",
		},
		{
			name:    "TRUSTED_SUBNET без маски",
			env:     map[string]string{"TRUSTED_SUBNET": "192.168.1.10"},
			wantErr: "TRUSTED_SUBNET",
		},
		{
			name:    "TRUSTED_SUBNET с маской длиннее адреса",
			env:     map[string]string{"TRUSTED_SUBNET": "10.0.0.0/33"},
			wantErr: "TRUSTED_SUBNET",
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

	t.Run("нет файла — ошибка ErrNotExist", func(t *testing.T) {
		if _, err := parseArgs(t, []string{"-c", missing}, nil); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("parseFlags() error = %v, want fs.ErrNotExist", err)
		}
	})
}

// Отрицательный интервал сохранения из любого источника означает то же, что
// и ноль: писать дамп после каждого изменения.
func TestParseFlagsNegativeStoreInterval(t *testing.T) {
	tests := []struct {
		name string
		args []string
		env  map[string]string
	}{
		{name: "флаг", args: []string{"-i", "-5"}},
		{name: "переменная окружения", env: map[string]string{"STORE_INTERVAL": "-5"}},
		{name: "файл", args: []string{"-c", writeConfig(t, `{"store_interval": "-1s"}`)}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := mustParseArgs(t, tt.args, tt.env).storeInterval; got != 0 {
				t.Errorf("storeInterval = %v, want 0", got)
			}
		})
	}
}

// Самый длинный интервал, который помещается в time.Duration, сервер принимает —
// и во флаге, и в переменной окружения.
func TestParseFlagsLongestStoreInterval(t *testing.T) {
	const longest = 9223372036 * time.Second

	fromFlag := mustParseArgs(t, []string{"-i", "9223372036"}, nil).storeInterval
	fromEnv := mustParseArgs(t, nil, map[string]string{"STORE_INTERVAL": "9223372036"}).storeInterval

	if fromFlag != longest || fromEnv != longest {
		t.Errorf("storeInterval: из флага %v, из переменной %v, want %v", fromFlag, fromEnv, longest)
	}
}

// Без параметров профилировщик выключен: профили раскрывают внутренности процесса,
// поэтому он включается только явно. Переменная окружения перекрывает флаг.
func TestParseFlagsPprof(t *testing.T) {
	tests := []struct {
		name string
		args []string
		env  string
		want string
	}{
		{name: "по умолчанию выключен"},
		{name: "флаг", args: []string{"--pprof-addr", "localhost:6060"}, want: "localhost:6060"},
		{name: "переменная окружения", env: "localhost:7070", want: "localhost:7070"},
		{
			name: "переменная окружения важнее флага",
			args: []string{"--pprof-addr", "localhost:6060"},
			env:  "localhost:7070",
			want: "localhost:7070",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := map[string]string{}
			if tt.env != "" {
				env["PPROF_ADDRESS"] = tt.env
			}

			if got := mustParseArgs(t, tt.args, env).pprofAddr; got != tt.want {
				t.Errorf("pprofAddr = %q, want %q", got, tt.want)
			}
		})
	}
}

// gRPC-сервер, как и pprof, включается адресом: без него сервер принимает
// метрики только по HTTP.
func TestParseFlagsGRPCAddress(t *testing.T) {
	tests := []struct {
		name string
		args []string
		env  string
		want string
	}{
		{name: "по умолчанию выключен"},
		{name: "флаг", args: []string{"--grpc-addr", "localhost:3200"}, want: "localhost:3200"},
		{name: "флаг с одним дефисом", args: []string{"-grpc-addr", ":3200"}, want: ":3200"},
		{name: "переменная окружения", env: "localhost:3300", want: "localhost:3300"},
		{
			name: "переменная окружения важнее флага",
			args: []string{"--grpc-addr", "localhost:3200"},
			env:  "localhost:3300",
			want: "localhost:3300",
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
			// Адрес gRPC-сервера не трогает адрес HTTP-сервера.
			if cfg.runAddr != "localhost:8080" {
				t.Errorf("runAddr = %q, want the default %q", cfg.runAddr, "localhost:8080")
			}
		})
	}
}

// Без параметров аудит выключен, а переменная окружения, как и везде,
// перекрывает значение флага.
func TestParseFlagsAudit(t *testing.T) {
	tests := []struct {
		name     string
		args     []string
		env      map[string]string
		wantFile string
		wantURL  string
	}{
		{name: "по умолчанию аудит выключен"},
		{
			name:     "флаги",
			args:     []string{"--audit-file", "audit.log", "--audit-url", "http://localhost:9090/audit"},
			wantFile: "audit.log",
			wantURL:  "http://localhost:9090/audit",
		},
		{
			name:     "переменные окружения",
			env:      map[string]string{"AUDIT_FILE": "audit.log", "AUDIT_URL": "http://localhost:9090/audit"},
			wantFile: "audit.log",
			wantURL:  "http://localhost:9090/audit",
		},
		{
			name: "переменные окружения важнее флагов",
			args: []string{"--audit-file", "flag.log", "--audit-url", "http://localhost:9090/flag"},
			env: map[string]string{
				"AUDIT_FILE": "env.log",
				"AUDIT_URL":  "http://localhost:9090/env",
			},
			wantFile: "env.log",
			wantURL:  "http://localhost:9090/env",
		},
		{
			name:     "только файл",
			args:     []string{"--audit-file", "audit.log"},
			wantFile: "audit.log",
		},
		{
			name:    "только URL",
			args:    []string{"--audit-url", "http://localhost:9090/audit"},
			wantURL: "http://localhost:9090/audit",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := mustParseArgs(t, tt.args, tt.env)

			if cfg.auditFile != tt.wantFile {
				t.Errorf("auditFile = %q, want %q", cfg.auditFile, tt.wantFile)
			}
			if cfg.auditURL != tt.wantURL {
				t.Errorf("auditURL = %q, want %q", cfg.auditURL, tt.wantURL)
			}
		})
	}
}

// Без параметров ключа нет, и сервер ничего не расшифровывает. Путь до ключа
// задаётся флагом -crypto-key или переменной CRYPTO_KEY, и переменная важнее.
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

// Без параметров подсеть не задана, и сервер принимает метрики от всех.
// Переменная окружения, как и везде, важнее флага и файла, а заданная пустой —
// снимает ограничение из флага или файла.
func TestParseFlagsTrustedSubnet(t *testing.T) {
	path := writeConfig(t, `{"trusted_subnet": "10.0.0.0/8"}`)

	tests := []struct {
		name string
		args []string
		env  map[string]string
		want string // пустая строка — подсеть не задана
	}{
		{name: "по умолчанию не задана"},
		{name: "флаг", args: []string{"-t", "192.168.1.0/24"}, want: "192.168.1.0/24"},
		{name: "файл", args: []string{"-c", path}, want: "10.0.0.0/8"},
		{
			name: "переменная окружения",
			env:  map[string]string{"TRUSTED_SUBNET": "192.168.1.0/24"},
			want: "192.168.1.0/24",
		},
		{
			name: "переменная окружения важнее флага",
			args: []string{"-t", "10.0.0.0/8"},
			env:  map[string]string{"TRUSTED_SUBNET": "192.168.1.0/24"},
			want: "192.168.1.0/24",
		},
		{
			name: "пустая переменная снимает ограничение из файла",
			args: []string{"-c", path},
			env:  map[string]string{"TRUSTED_SUBNET": ""},
		},
		{
			name: "пустой флаг снимает ограничение из файла",
			args: []string{"-c", path, "-t", ""},
		},
		{name: "пустая строка в файле", args: []string{"-c", writeConfig(t, `{"trusted_subnet": ""}`)}},
		// Биты хоста не меняют сеть, поэтому отбрасываются: в логе подсеть
		// записана так, как её принято записывать.
		{name: "биты хоста", args: []string{"-t", "192.168.1.10/24"}, want: "192.168.1.0/24"},
		{name: "IPv6", args: []string{"-t", "fd00::/8"}, want: "fd00::/8"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var want netip.Prefix
			if tt.want != "" {
				want = netip.MustParsePrefix(tt.want)
			}

			if got := mustParseArgs(t, tt.args, tt.env).trustedSubnet; got != want {
				t.Errorf("trustedSubnet = %v, want %v", got, want)
			}
		})
	}
}
