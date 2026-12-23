package main

import (
	"encoding"
	"errors"
	"flag"
	"fmt"
	"net/netip"
	"os"
	"strconv"
	"time"

	"github.com/Vortex-art-01/mertic/internal/configfile"
	"github.com/Vortex-art-01/mertic/internal/seconds"
)

type config struct {
	runAddr string

	// grpcAddr — адрес gRPC-сервера. Пустой — gRPC выключен, метрики
	// принимаются только по HTTP.
	grpcAddr string

	storeInterval time.Duration
	fileStorage   string
	restore       bool
	databaseDSN   string
	key           string
	auditFile     string
	auditURL      string
	pprofAddr     string
	cryptoKey     string

	// trustedSubnet — подсеть, из которой сервер принимает метрики. Нулевое
	// значение — подсеть не задана, метрики принимаются от всех.
	trustedSubnet netip.Prefix
}

// fileConfig — файл конфигурации сервера. Ключи повторяют имена переменных
// окружения, только store_file — пара к FILE_STORAGE_PATH. Параметра, которого
// в файле нет, поле не получает и остаётся nil.
type fileConfig struct {
	Address       *string              `json:"address"`
	GRPCAddress   *string              `json:"grpc_address"`
	Restore       *bool                `json:"restore"`
	StoreInterval *configfile.Duration `json:"store_interval"`
	StoreFile     *string              `json:"store_file"`
	DatabaseDSN   *string              `json:"database_dsn"`
	Key           *string              `json:"key"`
	AuditFile     *string              `json:"audit_file"`
	AuditURL      *string              `json:"audit_url"`
	PprofAddress  *string              `json:"pprof_address"`
	CryptoKey     *string              `json:"crypto_key"`
	TrustedSubnet *netip.Prefix        `json:"trusted_subnet"`
}

// parseFlags собирает конфигурацию сервера. Источники по возрастанию
// приоритета: значения по умолчанию, файл конфигурации, флаги, переменные
// окружения.
func parseFlags() (config, error) {
	var (
		cfg        config
		configPath string
	)

	flag.StringVar(&configPath, "c", "", "путь до файла конфигурации в формате JSON")
	flag.StringVar(&configPath, "config", "", "путь до файла конфигурации в формате JSON (то же, что -c)")
	flag.StringVar(&cfg.runAddr, "a", "localhost:8080", "адрес эндпоинта HTTP-сервера")
	flag.StringVar(&cfg.grpcAddr, "grpc-addr", "",
		"адрес gRPC-сервера, например localhost:3200 (пустой — gRPC выключен)")
	// Интервал и из флага, и из переменной окружения разбирает тип
	// seconds.Duration: он не даст большому числу секунд переполнить
	// time.Duration и превратиться в другой интервал.
	flag.TextVar((*seconds.Duration)(&cfg.storeInterval), "i", seconds.Duration(300*time.Second),
		"интервал сохранения метрик на диск, `сек` (0 — писать синхронно)")
	flag.StringVar(&cfg.fileStorage, "f", "/tmp/metrics-db.json", "путь до файла с сохранёнными метриками")
	flag.BoolVar(&cfg.restore, "r", true, "загружать ранее сохранённые метрики при старте")
	flag.StringVar(&cfg.databaseDSN, "d", "", "строка подключения к базе данных PostgreSQL")
	flag.StringVar(&cfg.key, "k", "",
		"ключ подписи данных (пустой — не подписывать; с ключом сервер проверяет только запросы с подписью)")
	flag.StringVar(&cfg.auditFile, "audit-file", "", "файл для логов аудита (пустой — в файл не писать)")
	flag.StringVar(&cfg.auditURL, "audit-url", "", "полный URL для логов аудита (пустой — на сервер не отправлять)")
	flag.StringVar(&cfg.pprofAddr, "pprof-addr", "", "адрес профилировщика net/http/pprof (пустой — выключен)")
	flag.StringVar(&cfg.cryptoKey, "crypto-key", "",
		"путь до PEM-файла с закрытым ключом RSA для расшифровки запросов (пустой — зашифрованные запросы отклоняются)")
	// Подсеть из флага, из файла и из переменной окружения разбирает один и тот
	// же метод netip.Prefix.UnmarshalText, так что и запись, и ошибки у них общие.
	flag.TextVar(&cfg.trustedSubnet, "t", netip.Prefix{},
		"доверенная подсеть агентов в нотации CIDR, например 192.168.1.0/24 (пустая — принимать метрики от всех)")

	// На ошибке в аргументах flag.CommandLine сам завершает программу. Сюда
	// ошибка попадает, только если набор настроен её возвращать, как в тестах.
	if err := flag.CommandLine.Parse(os.Args[1:]); err != nil {
		return config{}, err
	}

	// Как и для любого параметра, переменная окружения CONFIG важнее флага -c.
	envString("CONFIG", &configPath)

	if configPath != "" {
		file, err := configfile.Load[fileConfig](configPath)
		if err != nil {
			return config{}, err
		}

		file.applyTo(&cfg, flag.CommandLine)
	}

	if err := applyEnv(&cfg); err != nil {
		return config{}, err
	}

	cfg.storeInterval = max(cfg.storeInterval, 0)

	// 192.168.1.10/24 — та же сеть, что и 192.168.1.0/24: биты хоста
	// отбрасываются, чтобы в логе подсеть была записана в привычном виде.
	cfg.trustedSubnet = cfg.trustedSubnet.Masked()

	return cfg, nil
}

// applyTo переносит в cfg параметры из файла, кроме тех, для которых в fs
// задан флаг: флаг важнее файла.
func (f fileConfig) applyTo(cfg *config, fs *flag.FlagSet) {
	configfile.Apply(fs, "a", &cfg.runAddr, f.Address)
	configfile.Apply(fs, "grpc-addr", &cfg.grpcAddr, f.GRPCAddress)
	configfile.Apply(fs, "r", &cfg.restore, f.Restore)
	configfile.Apply(fs, "i", &cfg.storeInterval, (*time.Duration)(f.StoreInterval))
	configfile.Apply(fs, "f", &cfg.fileStorage, f.StoreFile)
	configfile.Apply(fs, "d", &cfg.databaseDSN, f.DatabaseDSN)
	configfile.Apply(fs, "k", &cfg.key, f.Key)
	configfile.Apply(fs, "audit-file", &cfg.auditFile, f.AuditFile)
	configfile.Apply(fs, "audit-url", &cfg.auditURL, f.AuditURL)
	configfile.Apply(fs, "pprof-addr", &cfg.pprofAddr, f.PprofAddress)
	configfile.Apply(fs, "crypto-key", &cfg.cryptoKey, f.CryptoKey)
	configfile.Apply(fs, "t", &cfg.trustedSubnet, f.TrustedSubnet)
}

// applyEnv переносит в cfg заданные переменные окружения: они важнее и флагов,
// и файла конфигурации. Заданная пустой переменная тоже считается заданной.
func applyEnv(cfg *config) error {
	envString("ADDRESS", &cfg.runAddr)
	envString("GRPC_ADDRESS", &cfg.grpcAddr)
	envString("FILE_STORAGE_PATH", &cfg.fileStorage)
	envString("DATABASE_DSN", &cfg.databaseDSN)
	envString("KEY", &cfg.key)
	envString("AUDIT_FILE", &cfg.auditFile)
	envString("AUDIT_URL", &cfg.auditURL)
	envString("PPROF_ADDRESS", &cfg.pprofAddr)
	envString("CRYPTO_KEY", &cfg.cryptoKey)

	return errors.Join(
		envText("STORE_INTERVAL", (*seconds.Duration)(&cfg.storeInterval)),
		envBool("RESTORE", &cfg.restore),
		envText("TRUSTED_SUBNET", &cfg.trustedSubnet),
	)
}

func envString(name string, dst *string) {
	if v, ok := os.LookupEnv(name); ok {
		*dst = v
	}
}

// envText разбирает переменную name методом UnmarshalText значения dst — так
// же, как flag.TextVar разбирает значение флага.
func envText(name string, dst encoding.TextUnmarshaler) error {
	raw, ok := os.LookupEnv(name)
	if !ok {
		return nil
	}

	if err := dst.UnmarshalText([]byte(raw)); err != nil {
		return fmt.Errorf("некорректное значение %s: %w", name, err)
	}

	return nil
}

func envBool(name string, dst *bool) error {
	raw, ok := os.LookupEnv(name)
	if !ok {
		return nil
	}

	v, err := strconv.ParseBool(raw)
	if err != nil {
		return fmt.Errorf("некорректное значение %s: %w", name, err)
	}

	*dst = v

	return nil
}
