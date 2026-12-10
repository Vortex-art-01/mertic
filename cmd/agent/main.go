package main

import (
	"context"
	"crypto/rsa"
	"fmt"
	"log"
	"log/slog"
	"os"

	"github.com/Vortex-art-01/mertic/internal/agent"
	"github.com/Vortex-art-01/mertic/internal/buildinfo"
	"github.com/Vortex-art-01/mertic/internal/crypto"
	"github.com/Vortex-art-01/mertic/internal/logger"
	"github.com/Vortex-art-01/mertic/internal/shutdown"
)

// Сведения о сборке подставляет линкер флагом -X, например
// -ldflags "-X main.buildVersion=v1.0.0". Без флага значение остаётся пустым и
// при старте печатается как N/A.
var (
	buildVersion string
	buildDate    string
	buildCommit  string
)

func main() {
	// Печатаем до разбора флагов: по этим строкам видно, какая сборка
	// запущена, даже если дальше старт сорвётся из-за конфигурации.
	fmt.Println(buildinfo.Info{Version: buildVersion, Date: buildDate, Commit: buildCommit})

	cfg, err := parseFlags()
	if err != nil {
		log.Fatal(err)
	}

	// Без пути до ключа шифрование выключено: publicKey остаётся nil.
	var publicKey *rsa.PublicKey
	if cfg.cryptoKey != "" {
		key, err := crypto.LoadPublicKey(cfg.cryptoKey)
		if err != nil {
			log.Fatal(err)
		}

		publicKey = key
	}

	ctx, stop := shutdown.NotifyContext(context.Background())
	defer stop()

	l := logger.New(os.Stdout)
	l.Info("running agent",
		slog.String("server_address", cfg.runAddr),
		slog.String("poll_interval", cfg.pollInterval.String()),
		slog.String("report_interval", cfg.reportInterval.String()),
		slog.Int("rate_limit", cfg.rateLimit),
		slog.Bool("signed", cfg.key != ""),
		slog.Bool("encrypted", publicKey != nil),
	)

	client := agent.NewClient("http://"+cfg.runAddr, cfg.key, publicKey)
	a := agent.New(client, cfg.pollInterval, cfg.reportInterval, cfg.rateLimit, l)
	a.Run(ctx)

	l.Info("agent stopped")
}
