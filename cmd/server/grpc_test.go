package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/Vortex-art-01/mertic/internal/agent"
	"github.com/Vortex-art-01/mertic/internal/audit"
	"github.com/Vortex-art-01/mertic/internal/grpcserver"
	"github.com/Vortex-art-01/mertic/internal/model"
	pb "github.com/Vortex-art-01/mertic/internal/proto"
	"github.com/Vortex-art-01/mertic/internal/repository"
)

// startGRPCServer запускает на 127.0.0.1 gRPC-сервер, собранный так же, как в
// run, и возвращает его вместе с адресом.
func startGRPCServer(t *testing.T, storage grpcserver.MetricsStorage, subnet netip.Prefix, l *slog.Logger) (*grpc.Server, string) {
	t.Helper()

	subject := audit.NewSubject(l)
	t.Cleanup(subject.Close)

	srv := newGRPCServer(storage, subject, subnet, l)

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	go srv.Serve(lis)
	t.Cleanup(srv.Stop)

	return srv, lis.Addr().String()
}

// newGRPCAgent — настоящий клиент агента для сервера по адресу addr.
func newGRPCAgent(t *testing.T, addr string) *agent.GRPCClient {
	t.Helper()

	client, err := agent.NewGRPCClient(addr)
	if err != nil {
		t.Fatalf("NewGRPCClient(%q): %v", addr, err)
	}
	t.Cleanup(func() { _ = client.Close() })

	return client
}

// newRawGRPCClient — клиент без повторов и без метаданных x-real-ip: каждый
// вызов уходит на сервер ровно один раз и как есть.
func newRawGRPCClient(t *testing.T, addr string) pb.MetricsClient {
	t.Helper()

	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("grpc.NewClient(%q): %v", addr, err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	return pb.NewMetricsClient(conn)
}

// handledCalls — сколько вызовов записал в лог интерцептор Logging.
func handledCalls(logs *syncBuffer) int {
	return strings.Count(logs.String(), `"msg":"rpc handled"`)
}

// blockingStorage держит SaveBatch, пока тест не закроет release или не
// отменится контекст вызова, а о начатом сохранении сообщает в entered.
type blockingStorage struct {
	*repository.MemStorage

	entered chan struct{}
	release chan struct{}
}

func newBlockingStorage() *blockingStorage {
	return &blockingStorage{
		MemStorage: repository.NewMemStorage(),
		entered:    make(chan struct{}, 1),
		release:    make(chan struct{}),
	}
}

func (s *blockingStorage) SaveBatch(ctx context.Context, id string, metrics []model.Metrics) error {
	select {
	case s.entered <- struct{}{}:
	default:
	}

	select {
	case <-s.release:
		return s.MemStorage.SaveBatch(ctx, id, metrics)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func alloc(value float64) []model.Metrics {
	return []model.Metrics{{ID: "Alloc", MType: model.Gauge, Value: &value}}
}

// Агент с адресом gRPC-сервера отправляет метрики по gRPC, а сервер хранит их
// там же, где принятые по HTTP: они видны в HTTP API и попадают в дамп при
// остановке. Вместе с сервером освобождается и порт gRPC.
func TestRunAcceptsMetricsOverGRPC(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics-db.json")

	cfg := config{
		runAddr:  freeAddr(t),
		grpcAddr: freeAddr(t),
		// Тикер до конца теста не дойдёт: метрики в дампе означают, что их
		// записала остановка.
		storeInterval: time.Hour,
		fileStorage:   path,
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	logs := &syncBuffer{}

	done := make(chan error, 1)
	go func() {
		done <- run(ctx, cfg, slog.New(slog.NewJSONHandler(logs, nil)))
	}()

	base := "http://" + cfg.runAddr
	waitReady(t, base+"/ping").Body.Close()

	client := newGRPCAgent(t, cfg.grpcAddr)

	value, delta := 2.5, int64(3)
	batch := []model.Metrics{
		{ID: "Alloc", MType: model.Gauge, Value: &value},
		{ID: "PollCount", MType: model.Counter, Delta: &delta},
	}

	for range 2 {
		if err := client.SendBatch(t.Context(), "", batch); err != nil {
			t.Fatalf("SendBatch: %v", err)
		}
	}

	for path, want := range map[string]string{
		"/value/gauge/Alloc":       "2.5",
		"/value/counter/PollCount": "6",
	} {
		res, err := http.Get(base + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}

		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil {
			t.Fatalf("GET %s: read body: %v", path, err)
		}

		if string(body) != want {
			t.Errorf("GET %s = %q, want %q", path, body, want)
		}
	}

	if got := handledCalls(logs); got != 2 {
		t.Errorf("log has %d handled calls, want 2:\n%s", got, logs)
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

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("failed to read dump: %v", err)
	}

	var metrics []model.Metrics
	if err = json.Unmarshal(data, &metrics); err != nil {
		t.Fatalf("dump is not valid json: %v\n%s", err, data)
	}

	got := make(map[string]model.Metrics, len(metrics))
	for _, m := range metrics {
		got[m.ID] = m
	}

	if m, ok := got["Alloc"]; !ok || m.Value == nil || *m.Value != 2.5 {
		t.Errorf("dump has no Alloc gauge with value 2.5:\n%s", data)
	}
	if m, ok := got["PollCount"]; !ok || m.Delta == nil || *m.Delta != 6 {
		t.Errorf("dump has no PollCount counter with delta 6:\n%s", data)
	}

	ln, err := net.Listen("tcp", cfg.grpcAddr)
	if err != nil {
		t.Errorf("gRPC port is still busy after shutdown: %v", err)
		return
	}
	ln.Close()
}

// Если адрес gRPC-сервера занят, сервер не запускается вовсе: дамп остаётся
// нетронутым, а уже занятый адрес HTTP-сервера освобождается.
func TestRunFailsOnBusyGRPCAddress(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics-db.json")
	saved := `[{"id":"Alloc","type":"gauge","value":1.5}]`

	if err := os.WriteFile(path, []byte(saved), 0o644); err != nil {
		t.Fatalf("failed to write dump: %v", err)
	}

	busy, err := net.Listen("tcp", "localhost:0")
	if err != nil {
		t.Fatalf("failed to occupy a port: %v", err)
	}
	defer busy.Close()

	cfg := config{
		runAddr:       freeAddr(t),
		grpcAddr:      busy.Addr().String(),
		storeInterval: time.Hour,
		fileStorage:   path,
	}

	// Таймаут не даст тесту зависнуть, если сервер всё-таки запустится.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	err = run(ctx, cfg, slog.New(slog.DiscardHandler))
	if err == nil || !strings.Contains(err.Error(), "gRPC server") {
		t.Fatalf("run() error = %v, want a gRPC server error for a busy address", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("failed to read dump: %v", err)
	}
	if string(data) != saved {
		t.Errorf("dump = %s, want it untouched:\n%s", data, saved)
	}

	ln, err := net.Listen("tcp", cfg.runAddr)
	if err != nil {
		t.Errorf("HTTP port is still busy after a failed start: %v", err)
		return
	}
	ln.Close()
}

// Пакет, принятый по gRPC, попадает в аудит так же, как пакет из
// POST /updates/: одним событием со всеми именами и адресом агента.
func TestRunAuditsGRPCCalls(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")

	cfg := config{runAddr: freeAddr(t), grpcAddr: freeAddr(t), auditFile: path}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- run(ctx, cfg, slog.New(slog.DiscardHandler))
	}()

	waitReady(t, "http://"+cfg.runAddr+"/ping").Body.Close()

	client := newGRPCAgent(t, cfg.grpcAddr)

	value, delta := 1.0, int64(2)
	err := client.SendBatch(t.Context(), "", []model.Metrics{
		{ID: "Alloc", MType: model.Gauge, Value: &value},
		{ID: "PollCount", MType: model.Counter, Delta: &delta},
	})
	if err != nil {
		t.Fatalf("SendBatch: %v", err)
	}

	// Пустой пакет и отклонённый в аудит не попадают.
	if err = client.SendBatch(t.Context(), "", nil); err != nil {
		t.Fatalf("SendBatch(empty): %v", err)
	}
	_, err = newRawGRPCClient(t, cfg.grpcAddr).UpdateMetrics(t.Context(), &pb.UpdateMetricsRequest{
		Metrics: []*pb.Metric{{Id: "", Type: pb.Metric_GAUGE, Value: 1}},
	})
	if got := status.Code(err); got != codes.InvalidArgument {
		t.Fatalf("invalid batch: code = %s, want %s", got, codes.InvalidArgument)
	}

	cancel()

	select {
	case err = <-done:
		if err != nil {
			t.Fatalf("run() error = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("run() did not return after the context was canceled")
	}

	events := readAuditFile(t, path)
	if len(events) != 1 {
		t.Fatalf("audit file has %d events, want 1: %+v", len(events), events)
	}

	if want := []string{"Alloc", "PollCount"}; !slices.Equal(events[0].Metrics, want) {
		t.Errorf("metrics = %v, want %v", events[0].Metrics, want)
	}

	// Клиент и сервер в тесте на одной машине, поэтому адрес агента совпадает
	// с адресом, на котором слушает сервер.
	wantIP, _, err := net.SplitHostPort(cfg.grpcAddr)
	if err != nil {
		t.Fatalf("failed to parse server address: %v", err)
	}
	if events[0].IPAddress != wantIP {
		t.Errorf("ip_address = %q, want %q", events[0].IPAddress, wantIP)
	}
}

// Настоящий агент ходит на сервер с 127.0.0.1. Из подсети 127.0.0.0/8 его
// метрики принимаются, а агент вне подсети получает PermissionDenied и вызов
// не повторяет: повтор не поможет, исправлять надо настройки.
func TestGRPCServerTrustedSubnet(t *testing.T) {
	tests := []struct {
		name     string
		subnet   string // пустая строка — подсеть не задана
		wantCode codes.Code
	}{
		{name: "подсеть не задана", wantCode: codes.OK},
		{name: "агент в подсети", subnet: "127.0.0.0/8", wantCode: codes.OK},
		{name: "агент вне подсети", subnet: "10.0.0.0/8", wantCode: codes.PermissionDenied},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var subnet netip.Prefix
			if tt.subnet != "" {
				subnet = netip.MustParsePrefix(tt.subnet)
			}

			repo := repository.NewMemStorage()
			logs := &syncBuffer{}

			_, addr := startGRPCServer(t, repo, subnet, slog.New(slog.NewJSONHandler(logs, nil)))

			err := newGRPCAgent(t, addr).SendBatch(t.Context(), "", alloc(1.5))
			if got := status.Code(err); got != tt.wantCode {
				t.Errorf("error = %v, want code %s", err, tt.wantCode)
			}

			_, saved, err := repo.GetGauge(t.Context(), "Alloc")
			if err != nil {
				t.Fatalf("GetGauge: %v", err)
			}
			if want := tt.wantCode == codes.OK; saved != want {
				t.Errorf("Alloc saved = %t, want %t", saved, want)
			}

			if got := handledCalls(logs); got != 1 {
				t.Errorf("server handled %d calls, want 1:\n%s", got, logs)
			}
			if want := `"code":"` + tt.wantCode.String() + `"`; !strings.Contains(logs.String(), want) {
				t.Errorf("log has no %s:\n%s", want, logs)
			}
		})
	}
}

// Вызов без x-real-ip — например, не от агента — при заданной подсети
// отклоняется: доказать, что он из подсети, нечем.
func TestGRPCServerTrustedSubnetRequiresRealIP(t *testing.T) {
	repo := repository.NewMemStorage()
	_, addr := startGRPCServer(t, repo, netip.MustParsePrefix("127.0.0.0/8"), slog.New(slog.DiscardHandler))

	_, err := newRawGRPCClient(t, addr).UpdateMetrics(t.Context(), &pb.UpdateMetricsRequest{
		Metrics: []*pb.Metric{{Id: "Alloc", Type: pb.Metric_GAUGE, Value: 1}},
	})
	if got := status.Code(err); got != codes.PermissionDenied {
		t.Errorf("error = %v, want code %s", err, codes.PermissionDenied)
	}

	if _, saved, _ := repo.GetGauge(t.Context(), "Alloc"); saved {
		t.Error("rejected call reached the storage")
	}
}

// Пакет больше предела тела HTTP-запроса сервер не принимает: агент получает
// ResourceExhausted и вызов не повторяет — меньше пакет от повтора не станет.
func TestGRPCServerRejectsOversizedBatch(t *testing.T) {
	repo := repository.NewMemStorage()
	_, addr := startGRPCServer(t, repo, netip.Prefix{}, slog.New(slog.DiscardHandler))

	value := 1.0
	batch := []model.Metrics{{ID: strings.Repeat("a", maxRequestBody), MType: model.Gauge, Value: &value}}

	err := newGRPCAgent(t, addr).SendBatch(t.Context(), "", batch)
	if got := status.Code(err); got != codes.ResourceExhausted {
		t.Errorf("error = %v, want code %s", err, codes.ResourceExhausted)
	}

	gauges, err := repo.Gauges(t.Context())
	if err != nil {
		t.Fatalf("Gauges: %v", err)
	}
	if len(gauges) != 0 {
		t.Errorf("oversized batch reached the storage: %d gauges saved", len(gauges))
	}
}

// Вызов, который сервер начал обрабатывать до остановки, дорабатывается:
// остановка ждёт его, и агент получает ответ.
func TestStopServersFinishesStartedGRPCCall(t *testing.T) {
	storage := newBlockingStorage()
	l := slog.New(slog.DiscardHandler)

	grpcSrv, addr := startGRPCServer(t, storage, netip.Prefix{}, l)

	client := newRawGRPCClient(t, addr)

	got := make(chan error, 1)
	go func() {
		_, err := client.UpdateMetrics(context.Background(), &pb.UpdateMetricsRequest{
			Metrics: []*pb.Metric{{Id: "Alloc", Type: pb.Metric_GAUGE, Value: 2.5}},
		})
		got <- err
	}()

	select {
	case <-storage.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("call did not reach the storage")
	}

	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		stopServers(&http.Server{}, grpcSrv, 10*time.Second, l)
	}()

	// Пока вызов не закончен, остановка его ждёт.
	select {
	case <-stopped:
		t.Fatal("stopServers returned before the started call finished")
	case <-time.After(100 * time.Millisecond):
	}

	close(storage.release)

	select {
	case err := <-got:
		if err != nil {
			t.Errorf("call started before the shutdown failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("client is still waiting for a response")
	}

	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("stopServers did not return after the call finished")
	}

	if v, ok, _ := storage.GetGauge(t.Context(), "Alloc"); !ok || v != 2.5 {
		t.Errorf("Alloc = %v (saved: %t), want 2.5", v, ok)
	}
}

// Вызов, не успевший за таймаут остановки, обрывается: ответить агенту после
// записи последнего дампа он уже не сможет. Агент получает Unavailable и
// повторит отправку, когда сервер поднимется.
func TestStopServersDropsUnfinishedGRPCCalls(t *testing.T) {
	storage := newBlockingStorage() // release не закрывается: вызов завис
	logs := &syncBuffer{}
	l := slog.New(slog.NewJSONHandler(logs, nil))

	grpcSrv, addr := startGRPCServer(t, storage, netip.Prefix{}, l)

	client := newRawGRPCClient(t, addr)

	got := make(chan error, 1)
	go func() {
		_, err := client.UpdateMetrics(context.Background(), &pb.UpdateMetricsRequest{
			Metrics: []*pb.Metric{{Id: "Alloc", Type: pb.Metric_GAUGE, Value: 2.5}},
		})
		got <- err
	}()

	select {
	case <-storage.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("call did not reach the storage")
	}

	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		stopServers(&http.Server{}, grpcSrv, 50*time.Millisecond, l)
	}()

	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("stopServers waits for a stuck call past the timeout")
	}

	select {
	case err := <-got:
		if code := status.Code(err); code != codes.Unavailable {
			t.Errorf("client got %v, want the call dropped with code %s", err, codes.Unavailable)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("client is still waiting for a response")
	}

	if !strings.Contains(logs.String(), "failed to stop gRPC server gracefully") {
		t.Errorf("log must report the forced stop, got:\n%s", logs)
	}
	if _, saved, _ := storage.GetGauge(t.Context(), "Alloc"); saved {
		t.Error("dropped call reached the storage")
	}
}

// Останавливать можно и сервер, который ни одного вызова не получил, и сервер
// без gRPC: stopServers не ждёт того, чего нет.
func TestStopServersWithoutCalls(t *testing.T) {
	grpcSrv, _ := startGRPCServer(t, repository.NewMemStorage(), netip.Prefix{}, slog.New(slog.DiscardHandler))

	for name, srv := range map[string]*grpc.Server{"idle gRPC server": grpcSrv, "no gRPC server": nil} {
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			stopServers(&http.Server{}, srv, 5*time.Second, slog.New(slog.DiscardHandler))
		}()

		select {
		case <-stopped:
		case <-time.After(time.Second):
			t.Errorf("%s: stopServers did not return at once", name)
		}
	}
}
