package main

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Vortex-art-01/mertic/internal/agent"
	"github.com/Vortex-art-01/mertic/internal/audit"
	"github.com/Vortex-art-01/mertic/internal/model"
	"github.com/Vortex-art-01/mertic/internal/repository"
)

// lossyListener помнит принятые соединения, чтобы разом их оборвать.
type lossyListener struct {
	net.Listener

	mu    sync.Mutex
	conns []net.Conn
}

func newLossyListener(t *testing.T) *lossyListener {
	t.Helper()

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	return &lossyListener{Listener: lis}
}

func (l *lossyListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	l.conns = append(l.conns, conn)

	return conn, nil
}

// cut обрывает все соединения: ответ, которого агент ещё не получил, до него уже
// не дойдёт.
func (l *lossyListener) cut() {
	l.mu.Lock()
	defer l.mu.Unlock()

	for _, conn := range l.conns {
		_ = conn.Close()
	}
	l.conns = nil
}

// lossyStorage обрывает соединения с агентом сразу после того, как сохранит
// пакет, — столько раз, сколько записано в lose.
type lossyStorage struct {
	*repository.MemStorage

	lis    *lossyListener
	lose   atomic.Int32
	saved  atomic.Int32 // сколько пакетов сохранено, вместе с повторами
	onLost func()       // вызывается после обрыва
}

func (s *lossyStorage) SaveBatch(ctx context.Context, id string, metrics []model.Metrics) error {
	err := s.MemStorage.SaveBatch(ctx, id, metrics)
	s.saved.Add(1)

	if s.lose.Add(-1) >= 0 {
		s.lis.cut()

		if s.onLost != nil {
			s.onLost()
		}
	}

	return err
}

// Сервер сохранил пакет, а соединение оборвалось раньше, чем ответ дошёл до
// агента. Кто бы ни повторил пакет — сам клиент или агент со следующим
// отчётом, — приращение PollCount прибавляется один раз, а gauge обновляются.
func TestLostResponseIsCountedOnce(t *testing.T) {
	l := slog.New(slog.DiscardHandler)

	// Каждый вариант запускает сервер так же, как run, и возвращает настоящий
	// клиент агента.
	transports := map[string]func(t *testing.T, storage *lossyStorage, auditor *audit.Subject) agent.MetricsSender{
		"HTTP": func(t *testing.T, storage *lossyStorage, auditor *audit.Subject) agent.MetricsSender {
			ts := httptest.NewUnstartedServer(newRouter(routerDeps{storage: storage, auditor: auditor, log: l}))
			_ = ts.Listener.Close()
			ts.Listener = storage.lis
			ts.Start()
			t.Cleanup(ts.Close)

			return agent.NewClient(ts.URL, "", nil)
		},
		"gRPC": func(t *testing.T, storage *lossyStorage, auditor *audit.Subject) agent.MetricsSender {
			srv := newGRPCServer(storage, auditor, netip.Prefix{}, l)
			go srv.Serve(storage.lis)
			t.Cleanup(srv.Stop)

			return newGRPCAgent(t, storage.lis.Addr().String())
		},
	}

	for name, start := range transports {
		t.Run(name, func(t *testing.T) {
			// Клиент ждёт перед повтором секунду, как в работе.
			t.Parallel()

			auditor := audit.NewSubject(l)
			t.Cleanup(auditor.Close)

			storage := &lossyStorage{MemStorage: repository.NewMemStorage(), lis: newLossyListener(t)}
			client := start(t, storage, auditor)

			send := func(ctx context.Context, id string, alloc float64, polls int64) error {
				return client.SendBatch(ctx, id, []model.Metrics{
					{ID: "Alloc", MType: model.Gauge, Value: &alloc},
					{ID: "PollCount", MType: model.Counter, Delta: &polls},
				})
			}
			check := func(saved int32, alloc float64, polls int64) {
				t.Helper()

				if got := storage.saved.Load(); got != saved {
					t.Errorf("server saved %d batches, want %d", got, saved)
				}
				if got, _, _ := storage.GetGauge(t.Context(), "Alloc"); got != alloc {
					t.Errorf("Alloc = %v, want %v", got, alloc)
				}
				if got, _, _ := storage.GetCounter(t.Context(), "PollCount"); got != polls {
					t.Errorf("PollCount = %d, want %d", got, polls)
				}
			}

			// Клиент не получил ответ и повторил пакет сам.
			storage.lose.Store(1)
			if err := send(t.Context(), "first", 1, 3); err != nil {
				t.Fatalf("SendBatch: %v", err)
			}
			check(2, 1, 3)

			// Отправка закончилась ошибкой, хотя сервер пакет сохранил.
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			storage.onLost = cancel
			storage.lose.Store(1)
			if err := send(ctx, "second", 2, 4); err == nil {
				t.Fatal("SendBatch returned no error, although the response was lost")
			}
			check(3, 2, 7)

			// Следующий отчёт несёт то же приращение и свежие gauge.
			if err := send(t.Context(), "second", 3, 4); err != nil {
				t.Fatalf("SendBatch: %v", err)
			}
			check(4, 3, 7)
		})
	}
}

// Сервер сохранил пакет и остановился, а агент так и не узнал, что пакет дошёл.
// Идентификатор попал в дамп вместе с приращением, поэтому сервер узнаёт повтор
// и после перезапуска.
func TestRunRecognizesRepeatedBatchAfterRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics-db.json")

	// serve запускает сервер, отправляет ему пакеты с идентификаторами ids и
	// останавливает его. Возвращает PollCount перед остановкой.
	serve := func(ids ...string) string {
		t.Helper()

		cfg := config{runAddr: freeAddr(t), storeInterval: time.Hour, fileStorage: path, restore: true}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		done := make(chan error, 1)
		go func() {
			done <- run(ctx, cfg, slog.New(slog.DiscardHandler))
		}()

		base := "http://" + cfg.runAddr
		waitReady(t, base+"/ping").Body.Close()

		client := agent.NewClient(base, "", nil)

		for _, id := range ids {
			polls := int64(5)
			if err := client.SendBatch(t.Context(), id, []model.Metrics{
				{ID: "PollCount", MType: model.Counter, Delta: &polls},
			}); err != nil {
				t.Fatalf("SendBatch(%q): %v", id, err)
			}
		}

		res, err := http.Get(base + "/value/counter/PollCount")
		if err != nil {
			t.Fatalf("GET PollCount: %v", err)
		}

		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil {
			t.Fatalf("GET PollCount: read body: %v", err)
		}

		cancel()

		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("run() error = %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("run() did not return after the context was canceled")
		}

		return string(body)
	}

	if got := serve("first"); got != "5" {
		t.Errorf("PollCount = %s, want 5", got)
	}
	if got := serve("first", "second"); got != "10" {
		t.Errorf("PollCount after restart = %s, want 10", got)
	}
}
