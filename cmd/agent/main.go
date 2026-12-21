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

	// С адресом gRPC-сервера метрики уходят по gRPC, иначе — по HTTP.
	var (
		sender   agent.MetricsSender
		protocol = "http"
		address  = cfg.runAddr
	)

	if cfg.grpcAddr != "" {
		client, err := agent.NewGRPCClient(cfg.grpcAddr)
		if err != nil {
			log.Fatal(err)
		}
		defer client.Close()

		sender, protocol, address = client, "grpc", cfg.grpcAddr
	} else {
		sender = agent.NewClient("http://"+cfg.runAddr, cfg.key, publicKey)
	}

	ctx, stop := shutdown.NotifyContext(context.Background())
	defer stop()

	l := logger.New(os.Stdout)
	l.Info("running agent",
		slog.String("protocol", protocol),
		slog.String("server_address", address),
		slog.String("poll_interval", cfg.pollInterval.String()),
		slog.String("report_interval", cfg.reportInterval.String()),
		slog.Int("rate_limit", cfg.rateLimit),
		slog.Bool("signed", cfg.key != ""),
		slog.Bool("encrypted", publicKey != nil),
	)

	a := agent.New(sender, cfg.pollInterval, cfg.reportInterval, cfg.rateLimit, l)
	a.Run(ctx)

	l.Info("agent stopped")
}
