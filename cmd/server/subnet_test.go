package main

import (
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Vortex-art-01/mertic/internal/agent"
	"github.com/Vortex-art-01/mertic/internal/audit"
	"github.com/Vortex-art-01/mertic/internal/model"
	"github.com/Vortex-art-01/mertic/internal/realip"
	"github.com/Vortex-art-01/mertic/internal/repository"
)

// newSubnetServer запускает сервер с доверенной подсетью subnet и считает
// пришедшие к нему запросы.
func newSubnetServer(t *testing.T, subnet netip.Prefix) (*httptest.Server, *repository.MemStorage, *atomic.Int32) {
	t.Helper()

	repo := repository.NewMemStorage()
	l := slog.New(slog.DiscardHandler)

	subject := audit.NewSubject(l)
	t.Cleanup(subject.Close)

	router := newRouter(routerDeps{storage: repo, auditor: subject, trustedSubnet: subnet, log: l})

	var requests atomic.Int32

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		router.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)

	return ts, repo, &requests
}

// Настоящий агент ходит на тестовый сервер с 127.0.0.1. Из подсети 127.0.0.0/8
// его метрики принимаются, а агент вне подсети получает 403 и отправку не
// повторяет: повтор не поможет, исправлять надо настройки.
func TestRouterTrustedSubnet(t *testing.T) {
	tests := []struct {
		name     string
		subnet   string // пустая строка — подсеть не задана
		wantCode int    // 0 — пакет принят
	}{
		{name: "подсеть не задана"},
		{name: "агент в подсети", subnet: "127.0.0.0/8"},
		{name: "агент вне подсети", subnet: "10.0.0.0/8", wantCode: http.StatusForbidden},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var subnet netip.Prefix
			if tt.subnet != "" {
				subnet = netip.MustParsePrefix(tt.subnet)
			}

			ts, repo, requests := newSubnetServer(t, subnet)

			value := 1.5
			batch := []model.Metrics{{ID: "Alloc", MType: model.Gauge, Value: &value}}

			err := agent.NewClient(ts.URL, "", nil).SendBatch(t.Context(), "", batch)
			_, saved, _ := repo.GetGauge(t.Context(), "Alloc")

			if tt.wantCode == 0 {
				if err != nil {
					t.Fatalf("SendBatch() error = %v", err)
				}
				if !saved {
					t.Error("gauge Alloc was not saved")
				}

				return
			}

			status, ok := errors.AsType[*agent.StatusError](err)
			if !ok || status.Code != tt.wantCode {
				t.Fatalf("SendBatch() error = %v, want status %d", err, tt.wantCode)
			}
			if n := requests.Load(); n != 1 {
				t.Errorf("server got %d requests, want 1", n)
			}
			if saved {
				t.Error("gauge Alloc was saved from an agent outside the trusted subnet")
			}
		})
	}
}

// Подсеть ограничивает только приём метрик. Читать их можно и без X-Real-IP, а
// обновление без него отклоняется на любом маршруте — даже с неизвестным типом
// метрики, на который иначе был бы ответ 400.
func TestRouterTrustedSubnetGuardsOnlyUpdates(t *testing.T) {
	ts, repo, _ := newSubnetServer(t, netip.MustParsePrefix("10.0.0.0/8"))

	if err := repo.SaveGauge(t.Context(), "Alloc", 1.5); err != nil {
		t.Fatalf("failed to save gauge: %v", err)
	}

	tests := []struct {
		method string
		path   string
		body   string
		realIP string
		want   int
	}{
		{method: http.MethodGet, path: "/", want: http.StatusOK},
		{method: http.MethodGet, path: "/ping", want: http.StatusOK},
		{method: http.MethodGet, path: "/value/gauge/Alloc", want: http.StatusOK},
		{method: http.MethodPost, path: "/value/", body: `{"id":"Alloc","type":"gauge"}`, want: http.StatusOK},

		{method: http.MethodPost, path: "/update/gauge/Alloc/2.5", want: http.StatusForbidden},
		{method: http.MethodPost, path: "/update/counter/PollCount/1", want: http.StatusForbidden},
		{method: http.MethodPost, path: "/update/histogram/Alloc/1", want: http.StatusForbidden},
		{method: http.MethodPost, path: "/update/", body: `{"id":"Alloc","type":"gauge","value":2.5}`, want: http.StatusForbidden},
		{method: http.MethodPost, path: "/update", body: `{"id":"Alloc","type":"gauge","value":2.5}`, want: http.StatusForbidden},
		{method: http.MethodPost, path: "/updates/", body: `[{"id":"Alloc","type":"gauge","value":2.5}]`, want: http.StatusForbidden},
		{method: http.MethodPost, path: "/updates", body: `[{"id":"Alloc","type":"gauge","value":2.5}]`, want: http.StatusForbidden},
		{method: http.MethodPost, path: "/update/gauge/Alloc/2.5", realIP: "192.168.1.10", want: http.StatusForbidden},

		// Агенту из подсети не важно, на какой маршрут он отправляет метрики.
		{method: http.MethodPost, path: "/update/counter/PollCount/1", realIP: "10.1.2.3", want: http.StatusOK},
	}

	for _, tt := range tests {
		t.Run(tt.method+" "+tt.path+" "+tt.realIP, func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), tt.method, ts.URL+tt.path, strings.NewReader(tt.body))
			if err != nil {
				t.Fatalf("failed to create request: %v", err)
			}
			if tt.body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			if tt.realIP != "" {
				req.Header.Set(realip.Header, tt.realIP)
			}

			res, err := ts.Client().Do(req)
			if err != nil {
				t.Fatalf("request failed: %v", err)
			}
			defer res.Body.Close()

			if res.StatusCode != tt.want {
				t.Errorf("status = %d, want %d", res.StatusCode, tt.want)
			}
		})
	}

	// Ни одно отклонённое обновление не должно было дойти до хранилища.
	if got, _, _ := repo.GetGauge(t.Context(), "Alloc"); got != 1.5 {
		t.Errorf("Alloc = %v, want 1.5", got)
	}
}
