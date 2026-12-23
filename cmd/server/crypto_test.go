package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Vortex-art-01/mertic/internal/agent"
	"github.com/Vortex-art-01/mertic/internal/audit"
	"github.com/Vortex-art-01/mertic/internal/crypto"
	"github.com/Vortex-art-01/mertic/internal/crypto/cryptotest"
	"github.com/Vortex-art-01/mertic/internal/model"
	"github.com/Vortex-art-01/mertic/internal/repository"
)

// Агент с открытым ключом и сервер с закрытым ключом из той же пары понимают
// друг друга: пакет проходит расшифровку, распаковку и проверку подписи и
// доходит до хранилища. Оба ключа читаются из файлов, как при запуске с флагом
// -crypto-key.
func TestRunAcceptsEncryptedBatches(t *testing.T) {
	const signKey = "secret"

	privatePath, publicPath := cryptotest.WriteKeys(t, cryptotest.Key(t))

	cfg := config{runAddr: freeAddr(t), key: signKey, cryptoKey: privatePath}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- run(ctx, cfg, slog.New(slog.DiscardHandler))
	}()

	base := "http://" + cfg.runAddr

	waitReady(t, base+"/ping").Body.Close()

	publicKey, err := crypto.LoadPublicKey(publicPath)
	if err != nil {
		t.Fatalf("LoadPublicKey() error = %v", err)
	}

	value, delta := 1.5, int64(3)
	batch := []model.Metrics{
		{ID: "Alloc", MType: model.Gauge, Value: &value},
		{ID: "PollCount", MType: model.Counter, Delta: &delta},
	}

	if err := agent.NewClient(base, signKey, publicKey).SendBatch(ctx, "", batch); err != nil {
		t.Fatalf("SendBatch() error = %v", err)
	}

	for _, check := range []struct {
		path string
		want string
	}{
		{path: "/value/gauge/Alloc", want: "1.5"},
		{path: "/value/counter/PollCount", want: "3"},
	} {
		res, err := http.Get(base + check.path)
		if err != nil {
			t.Fatalf("GET %s failed: %v", check.path, err)
		}

		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil {
			t.Fatalf("failed to read %s: %v", check.path, err)
		}

		if string(body) != check.want {
			t.Errorf("GET %s = %q, want %q", check.path, body, check.want)
		}
	}

	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run() error = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("run() did not return after the context was cancelled")
	}
}

// Негодный ключ — ошибка конфигурации: сервер не должен запуститься, чтобы
// потом отклонять каждый зашифрованный пакет.
func TestRunFailsOnInvalidCryptoKey(t *testing.T) {
	_, publicPath := cryptotest.WriteKeys(t, cryptotest.Key(t))

	tests := []struct {
		name string
		path string
	}{
		{name: "файла нет", path: filepath.Join(t.TempDir(), "missing.pem")},
		{name: "открытый ключ вместо закрытого", path: publicPath},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config{runAddr: freeAddr(t), cryptoKey: tt.path}

			// Таймаут не даст тесту зависнуть, если сервер всё-таки запустится.
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()

			if err := run(ctx, cfg, slog.New(slog.DiscardHandler)); err == nil {
				t.Error("run() error = nil, want an error for an invalid crypto key")
			}
		})
	}
}

// Если агенту дали открытый ключ, а серверу закрытый не дали, агент получает
// 415 и не повторяет отправку: повтор тут не поможет, чинить надо настройки.
func TestRouterWithoutKeyRejectsEncryptedBatch(t *testing.T) {
	repo := repository.NewMemStorage()
	l := slog.New(slog.DiscardHandler)

	subject := audit.NewSubject(l)
	defer subject.Close()

	router := newRouter(routerDeps{storage: repo, auditor: subject, log: l})

	var requests atomic.Int32

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		router.ServeHTTP(w, r)
	}))
	defer ts.Close()

	value := 1.0
	batch := []model.Metrics{{ID: "Alloc", MType: model.Gauge, Value: &value}}

	err := agent.NewClient(ts.URL, "", &cryptotest.Key(t).PublicKey).SendBatch(t.Context(), "", batch)

	status, ok := errors.AsType[*agent.StatusError](err)
	if !ok || status.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("SendBatch() error = %v, want status %d", err, http.StatusUnsupportedMediaType)
	}

	if n := requests.Load(); n != 1 {
		t.Errorf("server got %d requests, want 1", n)
	}

	if _, found, _ := repo.GetGauge(t.Context(), "Alloc"); found {
		t.Error("gauge Alloc was saved from a batch the server could not decrypt")
	}
}
