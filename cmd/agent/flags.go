package main

import (
	"encoding"
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/Vortex-art-01/mertic/internal/configfile"
	"github.com/Vortex-art-01/mertic/internal/seconds"
)

type config struct {
	runAddr string

	// grpcAddr — адрес gRPC-сервера. Если он задан, агент отправляет метрики
	// по gRPC, а runAddr не использует.
	grpcAddr string

	pollInterval   time.Duration
	reportInterval time.Duration
	key            string
	rateLimit      int
	cryptoKey      string
}

// fileConfig — файл конфигурации агента. Ключи повторяют имена переменных
// окружения. Параметра, которого в файле нет, поле не получает и остаётся nil.
type fileConfig struct {
	Address        *string              `json:"address"`
	GRPCAddress    *string              `json:"grpc_address"`
	ReportInterval *configfile.Duration `json:"report_interval"`
	PollInterval   *configfile.Duration `json:"poll_interval"`
	Key            *string              `json:"key"`
	RateLimit      *int                 `json:"rate_limit"`
	CryptoKey      *string              `json:"crypto_key"`
}

// parseFlags собирает конфигурацию агента. Источники по возрастанию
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
		"адрес gRPC-сервера, например localhost:3200 (пустой — отправлять по HTTP на адрес из -a)")
	// Периоды и из флагов, и из переменных окружения разбирает тип
	// seconds.Duration: он не даст большому числу секунд переполнить
	// time.Duration и превратиться в другой период.
	flag.TextVar((*seconds.Duration)(&cfg.reportInterval), "r", seconds.Duration(10*time.Second),
		"частота отправки метрик на сервер, `сек` (минимум 1)")
	flag.TextVar((*seconds.Duration)(&cfg.pollInterval), "p", seconds.Duration(2*time.Second),
		"частота опроса метрик из пакета runtime, `сек` (минимум 1)")
	flag.StringVar(&cfg.key, "k", "", "ключ подписи передаваемых данных (пустой — не подписывать)")
	flag.IntVar(&cfg.rateLimit, "l", 1, "количество одновременно исходящих запросов на сервер (минимум 1)")
	flag.StringVar(&cfg.cryptoKey, "crypto-key", "",
		"путь до PEM-файла с открытым ключом RSA сервера (пустой — не шифровать)")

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

	envString("ADDRESS", &cfg.runAddr)
	envString("GRPC_ADDRESS", &cfg.grpcAddr)
	envString("KEY", &cfg.key)
	envString("CRYPTO_KEY", &cfg.cryptoKey)

	if err := errors.Join(
		envText("REPORT_INTERVAL", (*seconds.Duration)(&cfg.reportInterval)),
		envText("POLL_INTERVAL", (*seconds.Duration)(&cfg.pollInterval)),
		envInt("RATE_LIMIT", &cfg.rateLimit),
	); err != nil {
		return config{}, err
	}

	if err := cfg.validate(); err != nil {
		return config{}, err
	}

	return cfg, nil
}

// applyTo переносит в cfg параметры из файла, кроме тех, для которых в fs
// задан флаг: флаг важнее файла.
func (f fileConfig) applyTo(cfg *config, fs *flag.FlagSet) {
	configfile.Apply(fs, "a", &cfg.runAddr, f.Address)
	configfile.Apply(fs, "grpc-addr", &cfg.grpcAddr, f.GRPCAddress)
	configfile.Apply(fs, "r", &cfg.reportInterval, (*time.Duration)(f.ReportInterval))
	configfile.Apply(fs, "p", &cfg.pollInterval, (*time.Duration)(f.PollInterval))
	configfile.Apply(fs, "k", &cfg.key, f.Key)
	configfile.Apply(fs, "l", &cfg.rateLimit, f.RateLimit)
	configfile.Apply(fs, "crypto-key", &cfg.cryptoKey, f.CryptoKey)
}

func envString(name string, dst *string) {
	if v, ok := os.LookupEnv(name); ok {
		*dst = v
	}
}

func envInt(name string, dst *int) error {
	raw, ok := os.LookupEnv(name)
	if !ok {
		return nil
	}

	v, err := strconv.Atoi(raw)
	if err != nil {
		return fmt.Errorf("некорректное значение %s: %w", name, err)
	}

	*dst = v

	return nil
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

// validate останавливает агента на старте, если с такой конфигурацией он
// работать не сможет: тикер с неположительным периодом паникует, а без
// воркеров отправлять пакеты некому. Флаги и переменные окружения задают
// периоды целыми секундами, так что для них это значит «не меньше секунды»;
// в файле можно указать и меньше, например "500ms".
//
// Подписывать и шифровать пакеты агент умеет только по HTTP. Если вместе с
// адресом gRPC-сервера задан ключ подписи или открытый ключ сервера, агент тоже
// не запускается: пакеты ушли бы без подписи и шифрования, о которых просили.
func (c config) validate() error {
	if c.grpcAddr != "" && c.key != "" {
		return errors.New("подпись (-k / KEY / key) по gRPC не поддерживается: " +
			"уберите ключ или адрес gRPC-сервера (--grpc-addr / GRPC_ADDRESS / grpc_address)")
	}

	if c.grpcAddr != "" && c.cryptoKey != "" {
		return errors.New("шифрование (--crypto-key / CRYPTO_KEY / crypto_key) по gRPC не поддерживается: " +
			"уберите путь до ключа или адрес gRPC-сервера (--grpc-addr / GRPC_ADDRESS / grpc_address)")
	}

	if c.reportInterval <= 0 {
		return fmt.Errorf(
			"частота отправки метрик (-r / REPORT_INTERVAL / report_interval) должна быть больше нуля, получено %s",
			c.reportInterval)
	}

	if c.pollInterval <= 0 {
		return fmt.Errorf(
			"частота опроса метрик (-p / POLL_INTERVAL / poll_interval) должна быть больше нуля, получено %s",
			c.pollInterval)
	}

	if c.rateLimit < 1 {
		return fmt.Errorf(
			"количество одновременных запросов (-l / RATE_LIMIT / rate_limit) должно быть не меньше 1, получено %d",
			c.rateLimit)
	}

	return nil
}
