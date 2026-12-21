package main

import (
	"context"
	"crypto/rsa"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net/http"
	"net/netip"
	"os"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/Vortex-art-01/mertic/internal/audit"
	"github.com/Vortex-art-01/mertic/internal/buildinfo"
	"github.com/Vortex-art-01/mertic/internal/crypto"
	"github.com/Vortex-art-01/mertic/internal/database"
	"github.com/Vortex-art-01/mertic/internal/dump"
	"github.com/Vortex-art-01/mertic/internal/handler/counter"
	"github.com/Vortex-art-01/mertic/internal/handler/gauge"
	"github.com/Vortex-art-01/mertic/internal/handler/index"
	"github.com/Vortex-art-01/mertic/internal/handler/ping"
	"github.com/Vortex-art-01/mertic/internal/handler/unknowntype"
	"github.com/Vortex-art-01/mertic/internal/handler/updatejson"
	"github.com/Vortex-art-01/mertic/internal/handler/updatesjson"
	"github.com/Vortex-art-01/mertic/internal/handler/value"
	"github.com/Vortex-art-01/mertic/internal/handler/valuejson"
	"github.com/Vortex-art-01/mertic/internal/logger"
	"github.com/Vortex-art-01/mertic/internal/middleware"
	"github.com/Vortex-art-01/mertic/internal/repository"
	"github.com/Vortex-art-01/mertic/internal/shutdown"
)

const (
	// shutdownTimeout — сколько сервер при остановке ждёт начатые запросы.
	// Запросу агента хватает миллисекунд, так что пять секунд — с запасом
	// даже для медленной сети.
	shutdownTimeout = 5 * time.Second

	// maxRequestBody — предел тела запроса: и того, что пришло по сети, и
	// распакованного. Пакет агента из нескольких десятков метрик занимает
	// единицы килобайт, так что мегабайта хватает с большим запасом, а занять
	// всю память сервера один запрос не сможет.
	maxRequestBody = 1 << 20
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

	ctx, stop := shutdown.NotifyContext(context.Background())
	defer stop()

	if err := run(ctx, cfg, logger.New(os.Stdout)); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, cfg config, l *slog.Logger) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Ключ читается первым: с негодным ключом сервер всё равно не запустится,
	// так что ни файлы аудита, ни база ему не нужны.
	var privateKey *rsa.PrivateKey
	if cfg.cryptoKey != "" {
		key, err := crypto.LoadPrivateKey(cfg.cryptoKey)
		if err != nil {
			return err
		}

		privateKey = key
	}

	auditor := audit.NewSubject(l)
	defer auditor.Close()

	if err := registerAuditObservers(auditor, cfg); err != nil {
		return err
	}

	if cfg.pprofAddr != "" {
		profiler, err := startPprof(cfg.pprofAddr, l)
		if err != nil {
			return err
		}
		defer profiler.Close()
	}

	var (
		storage metricsStorage
		pinger  ping.Pinger
		dumps   io.Closer
	)

	switch {
	case cfg.databaseDSN != "":
		pool, err := database.New(ctx, cfg.databaseDSN)
		if err != nil {
			return err
		}
		defer pool.Close()

		l.Info("database schema is up to date")

		storage, pinger = repository.NewPostgres(pool), pool
	default:
		storage, dumps = dump.Attach(ctx, repository.NewMemStorage(), dump.Config{
			Path:     cfg.fileStorage,
			Interval: cfg.storeInterval,
			Restore:  cfg.restore,
		}, l)
	}

	srv := &http.Server{Addr: cfg.runAddr, Handler: newRouter(routerDeps{
		storage:       storage,
		pinger:        pinger,
		auditor:       auditor,
		key:           cfg.key,
		privateKey:    privateKey,
		trustedSubnet: cfg.trustedSubnet,
		log:           l,
	})}

	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)

		<-ctx.Done()

		l.Info("shutting down server", slog.Any("reason", context.Cause(ctx)))

		stopServer(srv, shutdownTimeout, l)
	}()

	l.Info("running server",
		slog.String("address", cfg.runAddr),
		slog.String("storage", storageKind(cfg)),
		slog.String("file", cfg.fileStorage),
		slog.Duration("store interval", cfg.storeInterval),
		slog.Bool("restore", cfg.restore),
		slog.Bool("signed", cfg.key != ""),
		slog.String("crypto key", cfg.cryptoKey),
		// Пустая подсеть попадает в JSON-лог пустой строкой: так пишет её
		// netip.Prefix.MarshalText.
		slog.Any("trusted subnet", cfg.trustedSubnet),
		slog.String("audit file", cfg.auditFile),
		slog.Bool("audit url", cfg.auditURL != ""),
		slog.String("pprof", cfg.pprofAddr))

	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}

	<-shutdownDone

	// Запросов к этому моменту нет, так что в последний дамп попадает всё,
	// что сервер успел принять. Очереди аудита разбираются уже после него,
	// в отложенном auditor.Close.
	if dumps != nil {
		if err := dumps.Close(); err != nil {
			return fmt.Errorf("save metrics on shutdown: %w", err)
		}
	}

	l.Info("server stopped")

	return nil
}

// stopServer останавливает srv штатно: закрывает слушатель и ждёт, пока
// закончатся начатые запросы, но не дольше timeout. Запросы, которые не успели,
// обрываются вместе с соединениями. Иначе такой запрос мог бы ответить 200 уже
// после записи последнего дампа, и принятые метрики пропали бы; оборванный же
// запрос клиент считает неудавшимся.
func stopServer(srv *http.Server, timeout time.Duration, l *slog.Logger) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	err := srv.Shutdown(ctx)
	if err == nil {
		return
	}

	l.Error("failed to shut down server gracefully, dropping unfinished requests",
		slog.Any("error", err))

	if err = srv.Close(); err != nil {
		l.Error("failed to close connections", slog.Any("error", err))
	}
}

func storageKind(cfg config) string {
	switch {
	case cfg.databaseDSN != "":
		return "database"
	case cfg.fileStorage != "":
		return "file"
	default:
		return "memory"
	}
}

// registerAuditObservers подписывает приёмники, заданные в конфигурации. Если
// не задан ни один, субъекту некого уведомлять — так аудит и выключается.
func registerAuditObservers(subject *audit.Subject, cfg config) error {
	if cfg.auditFile != "" {
		file, err := audit.NewFile(cfg.auditFile)
		if err != nil {
			return err
		}

		subject.Register(file)
	}

	if cfg.auditURL != "" {
		remote, err := audit.NewRemote(cfg.auditURL)
		if err != nil {
			return err
		}

		subject.Register(remote)
	}

	return nil
}

type routerDeps struct {
	storage       metricsStorage
	pinger        ping.Pinger
	auditor       *audit.Subject
	key           string
	privateKey    *rsa.PrivateKey
	trustedSubnet netip.Prefix
	log           *slog.Logger
}

func newRouter(deps routerDeps) http.Handler {
	r := chi.NewRouter()

	r.Use(middleware.WithLogging(deps.log))
	// Агент сжимает пакет, а потом шифрует, поэтому сервер снимает слои в
	// обратном порядке: сначала расшифровывает, затем распаковывает. Предел
	// тела стоит дважды. Первый ограничивает тело в том виде, в каком оно
	// пришло: WithDecrypt читает шифротекст в память целиком. Второй — уже
	// распакованное тело, ведь мегабайт gzip распаковывается в гигабайт; он
	// стоит перед подписью, потому что WithHash читает тело целиком ещё до
	// хендлера.
	r.Use(middleware.WithBodyLimit(maxRequestBody))
	r.Use(middleware.WithDecrypt(deps.privateKey))
	r.Use(middleware.WithGzip)
	r.Use(middleware.WithBodyLimit(maxRequestBody))
	r.Use(middleware.WithHash(deps.key))

	updateJSON := updatejson.New(deps.storage, deps.auditor, deps.log)
	updatesJSON := updatesjson.New(deps.storage, deps.auditor, deps.log)
	valueJSON := valuejson.New(deps.storage, deps.log)

	r.Get("/", index.New(deps.storage, deps.log))
	r.Get("/ping", ping.New(deps.pinger, deps.log))
	r.Get("/value/{type}/{name}", value.New(deps.storage, deps.log))
	r.Post("/value", valueJSON)
	r.Post("/value/", valueJSON)

	// Доверенная подсеть решает, кто может присылать метрики, поэтому стоит
	// только на маршрутах обновления. Читать метрики можно и без заголовка
	// X-Real-IP: страницу со всеми метриками открывают в браузере, а он такого
	// заголовка не ставит.
	r.Group(func(r chi.Router) {
		r.Use(middleware.WithTrustedSubnet(deps.trustedSubnet))

		r.Post("/update", updateJSON)
		r.Post("/update/", updateJSON)
		r.Post("/updates", updatesJSON)
		r.Post("/updates/", updatesJSON)

		r.Post("/update/gauge/{name}/{value}", gauge.New(deps.storage, deps.auditor, deps.log))
		r.Post("/update/counter/{name}/{value}", counter.New(deps.storage, deps.auditor, deps.log))
		r.Post("/update/{type}/{name}/{value}", unknowntype.New())
	})

	return r
}
