package agent

import (
	"context"
	"math"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"github.com/Vortex-art-01/mertic/internal/batchid"
	"github.com/Vortex-art-01/mertic/internal/model"
	pb "github.com/Vortex-art-01/mertic/internal/proto"
	"github.com/Vortex-art-01/mertic/internal/realip"
)

// recordedCall — то, что тестовый gRPC-сервер узнал о вызове UpdateMetrics.
type recordedCall struct {
	metrics []*pb.Metric
	realIP  []string // значения метаданных x-real-ip
	batchID []string // значения метаданных x-batch-id
	peer    string   // адрес соединения, host:port
}

// metricsServer — сервис Metrics для тестов: записывает каждый вызов и на
// первые failures вызовов отвечает ошибкой с кодом code, а на остальные —
// успехом. Так ведёт себя сервер, который вот-вот поднимется.
type metricsServer struct {
	pb.UnimplementedMetricsServer

	failures int
	code     codes.Code

	mu    sync.Mutex
	calls []recordedCall
}

func (s *metricsServer) UpdateMetrics(ctx context.Context, req *pb.UpdateMetricsRequest) (*pb.UpdateMetricsResponse, error) {
	call := recordedCall{
		metrics: req.GetMetrics(),
		realIP:  metadata.ValueFromIncomingContext(ctx, realip.MetadataKey),
		batchID: metadata.ValueFromIncomingContext(ctx, batchid.MetadataKey),
	}
	if p, ok := peer.FromContext(ctx); ok {
		call.peer = p.Addr.String()
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	s.calls = append(s.calls, call)
	if len(s.calls) <= s.failures {
		return nil, status.Error(s.code, "try again later")
	}

	return &pb.UpdateMetricsResponse{}, nil
}

func (s *metricsServer) recorded() []recordedCall {
	s.mu.Lock()
	defer s.mu.Unlock()

	return slices.Clone(s.calls)
}

// newGRPCTestServer запускает srv на gRPC-сервере на 127.0.0.1 и возвращает
// клиент, который отправляет метрики на этот сервер.
func newGRPCTestServer(t *testing.T, srv pb.MetricsServer) *GRPCClient {
	t.Helper()

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	s := grpc.NewServer()
	pb.RegisterMetricsServer(s, srv)

	go s.Serve(lis)
	t.Cleanup(s.Stop)

	return newGRPCTestClient(t, lis.Addr().String())
}

// newGRPCTestClient — клиент с теми же повторами, но без настоящих пауз между
// ними: проверять расписание задержек — дело тестов пакета retry.
func newGRPCTestClient(t *testing.T, addr string) *GRPCClient {
	t.Helper()

	c, err := NewGRPCClient(addr)
	if err != nil {
		t.Fatalf("NewGRPCClient(%q): %v", addr, err)
	}
	c.delays = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}

	t.Cleanup(func() { _ = c.Close() })

	return c
}

func gaugeBatch() []model.Metrics {
	value := 1.0
	return []model.Metrics{{ID: "Alloc", MType: model.Gauge, Value: &value}}
}

func TestGRPCClientSendBatch(t *testing.T) {
	srv := &metricsServer{}
	client := newGRPCTestServer(t, srv)

	value, delta := 123.45, int64(5)
	batch := []model.Metrics{
		{ID: "Alloc", MType: model.Gauge, Value: &value},
		{ID: "PollCount", MType: model.Counter, Delta: &delta},
	}

	if err := client.SendBatch(t.Context(), "", batch); err != nil {
		t.Fatalf("SendBatch: %v", err)
	}

	// Весь пакет уходит одним вызовом.
	calls := srv.recorded()
	if len(calls) != 1 {
		t.Fatalf("got %d calls, want 1", len(calls))
	}

	got := calls[0].metrics
	if len(got) != 2 {
		t.Fatalf("request has %d metrics, want 2", len(got))
	}
	// Поле не своего типа остаётся нулевым: сервер его всё равно не читает.
	if m := got[0]; m.GetId() != "Alloc" || m.GetType() != pb.Metric_GAUGE || m.GetValue() != value || m.GetDelta() != 0 {
		t.Errorf("metrics[0] = %v, want Alloc gauge with value %v", m, value)
	}
	if m := got[1]; m.GetId() != "PollCount" || m.GetType() != pb.Metric_COUNTER || m.GetDelta() != delta || m.GetValue() != 0 {
		t.Errorf("metrics[1] = %v, want PollCount counter with delta %d", m, delta)
	}
}

// В x-real-ip агент передаёт ровно один адрес — тот, с которого пришло
// соединение: без прокси сервер видит его у соединения и сам.
func TestGRPCClientSendsRealIP(t *testing.T) {
	srv := &metricsServer{}
	client := newGRPCTestServer(t, srv)

	if err := client.SendBatch(t.Context(), "", gaugeBatch()); err != nil {
		t.Fatalf("SendBatch: %v", err)
	}

	calls := srv.recorded()
	if len(calls) != 1 {
		t.Fatalf("got %d calls, want 1", len(calls))
	}

	host, _, err := net.SplitHostPort(calls[0].peer)
	if err != nil {
		t.Fatalf("peer address %q: %v", calls[0].peer, err)
	}
	if want := []string{host}; !slices.Equal(calls[0].realIP, want) {
		t.Errorf("%s = %q, want the connection address %q", realip.MetadataKey, calls[0].realIP, want)
	}
}

// Соединение открывается один раз и служит всем отправкам.
func TestGRPCClientReusesConnection(t *testing.T) {
	srv := &metricsServer{}
	client := newGRPCTestServer(t, srv)

	for range 3 {
		if err := client.SendBatch(t.Context(), "", gaugeBatch()); err != nil {
			t.Fatalf("SendBatch: %v", err)
		}
	}

	calls := srv.recorded()
	if len(calls) != 3 {
		t.Fatalf("got %d calls, want 3", len(calls))
	}
	for i, call := range calls[1:] {
		if call.peer != calls[0].peer {
			t.Errorf("call %d came from %s, want the same connection %s", i+2, call.peer, calls[0].peer)
		}
	}
}

// Пустой пакет не повод беспокоить сервер.
func TestGRPCClientSendBatchSkipsEmpty(t *testing.T) {
	srv := &metricsServer{}
	client := newGRPCTestServer(t, srv)

	for _, batch := range [][]model.Metrics{nil, {}} {
		if err := client.SendBatch(t.Context(), "", batch); err != nil {
			t.Fatalf("SendBatch(%v): %v", batch, err)
		}
	}

	if calls := srv.recorded(); len(calls) != 0 {
		t.Errorf("got %d calls, want none", len(calls))
	}
}

// Пакет, который protobuf не передаст или сервер не примет, клиент не
// отправляет вовсе, и повторять тут нечего.
func TestGRPCClientRejectsInvalidBatch(t *testing.T) {
	value, delta := 1.0, int64(1)
	nan, inf := math.NaN(), math.Inf(1)

	tests := []struct {
		name    string
		metric  model.Metrics
		wantErr string
	}{
		{
			name:    "gauge без значения",
			metric:  model.Metrics{ID: "Alloc", MType: model.Gauge},
			wantErr: `gauge "Alloc": value is required`,
		},
		{
			name:    "counter без приращения",
			metric:  model.Metrics{ID: "PollCount", MType: model.Counter},
			wantErr: `counter "PollCount": delta is required`,
		},
		{
			name:    "неизвестный тип",
			metric:  model.Metrics{ID: "Alloc", MType: "histogram", Value: &value, Delta: &delta},
			wantErr: `metric "Alloc": unknown type "histogram"`,
		},
		{
			name:    "gauge NaN",
			metric:  model.Metrics{ID: "Alloc", MType: model.Gauge, Value: &nan},
			wantErr: `gauge "Alloc": value must be a finite number, got NaN`,
		},
		{
			name:    "gauge +Inf",
			metric:  model.Metrics{ID: "Alloc", MType: model.Gauge, Value: &inf},
			wantErr: `gauge "Alloc": value must be a finite number, got +Inf`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := &metricsServer{}
			client := newGRPCTestServer(t, srv)

			// Правильная метрика рядом с негодной пакет не спасает.
			batch := append(gaugeBatch(), tt.metric)

			err := client.SendBatch(t.Context(), "", batch)
			if err == nil {
				t.Fatal("expected error for invalid batch, got nil")
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %q, want it to contain %q", err, tt.wantErr)
			}
			if calls := srv.recorded(); len(calls) != 0 {
				t.Errorf("got %d calls, want none", len(calls))
			}
		})
	}
}

// Временная ошибка сервера — повод повторить, а не потерять метрики.
func TestGRPCClientRetriesUntilServerRecovers(t *testing.T) {
	srv := &metricsServer{failures: 2, code: codes.Unavailable}
	client := newGRPCTestServer(t, srv)

	if err := client.SendBatch(t.Context(), "", gaugeBatch()); err != nil {
		t.Fatalf("SendBatch: %v", err)
	}

	// Две неудачи и успех с третьей попытки.
	if calls := srv.recorded(); len(calls) != 3 {
		t.Errorf("server got %d calls, want 3", len(calls))
	}
}

// Идентификатор пакета у всех попыток один: по нему сервер узнаёт повтор. Без
// идентификатора нет и метаданных.
func TestGRPCClientRepeatsBatchID(t *testing.T) {
	for _, id := range []string{"batch-1", ""} {
		t.Run("id="+id, func(t *testing.T) {
			srv := &metricsServer{failures: 2, code: codes.Unavailable}

			if err := newGRPCTestServer(t, srv).SendBatch(t.Context(), id, gaugeBatch()); err != nil {
				t.Fatalf("SendBatch: %v", err)
			}

			var want []string
			if id != "" {
				want = []string{id}
			}

			calls := srv.recorded()
			if len(calls) != 3 {
				t.Fatalf("server got %d calls, want 3", len(calls))
			}
			for i, call := range calls {
				if !slices.Equal(call.batchID, want) {
					t.Errorf("attempt %d: %s = %q, want %q", i+1, batchid.MetadataKey, call.batchID, want)
				}
				if len(call.realIP) != 1 {
					t.Errorf("attempt %d: %s = %q, want one address", i+1, realip.MetadataKey, call.realIP)
				}
			}
		})
	}
}

// Вызов, который не дошёл до сервера или не дождался ответа, и сбой на
// стороне сервера повторяются; повторов ровно три сверх первой попытки, и
// в ошибке остаётся код последнего ответа.
func TestGRPCClientGivesUpAfterThreeRetries(t *testing.T) {
	for _, code := range []codes.Code{codes.Unavailable, codes.DeadlineExceeded, codes.Internal, codes.Unknown} {
		t.Run(code.String(), func(t *testing.T) {
			srv := &metricsServer{failures: 100, code: code}
			client := newGRPCTestServer(t, srv)

			err := client.SendBatch(t.Context(), "", gaugeBatch())
			if got := status.Code(err); got != code {
				t.Errorf("error = %v, want code %s", err, code)
			}
			if calls := srv.recorded(); len(calls) != 4 {
				t.Errorf("server got %d calls, want 4 (1 attempt + 3 retries)", len(calls))
			}
		})
	}
}

// Отказ по существу вызова повторять бессмысленно: ответ не изменится. Это
// относится и к ResourceExhausted — им gRPC отвечает на слишком большой пакет.
func TestGRPCClientDoesNotRetryRefusal(t *testing.T) {
	for _, code := range []codes.Code{
		codes.InvalidArgument,
		codes.PermissionDenied,
		codes.ResourceExhausted,
		codes.Unimplemented,
	} {
		t.Run(code.String(), func(t *testing.T) {
			srv := &metricsServer{failures: 100, code: code}
			client := newGRPCTestServer(t, srv)

			err := client.SendBatch(t.Context(), "", gaugeBatch())
			if got := status.Code(err); got != code {
				t.Errorf("error = %v, want code %s", err, code)
			}
			if calls := srv.recorded(); len(calls) != 1 {
				t.Errorf("server got %d calls, want 1", len(calls))
			}
		})
	}
}

// Недоступный сервер — тот самый случай, ради которого повторы и заведены:
// агент обязан пережить его, вернув ошибку с кодом Unavailable, а не
// завершившись.
func TestGRPCClientRetriesUnreachableServer(t *testing.T) {
	client := newGRPCTestClient(t, "127.0.0.1:1") // заведомо недоступный адрес

	err := client.SendBatch(t.Context(), "", gaugeBatch())
	if got := status.Code(err); got != codes.Unavailable {
		t.Errorf("error = %v, want code %s", err, codes.Unavailable)
	}
}

// Отмена контекста прекращает повторы сразу: досиживать паузы незачем.
func TestGRPCClientStopsRetryingOnCanceledContext(t *testing.T) {
	srv := &metricsServer{failures: 100, code: codes.Unavailable}
	client := newGRPCTestServer(t, srv)
	client.delays = []time.Duration{time.Hour, time.Hour, time.Hour}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if err := client.SendBatch(ctx, "", gaugeBatch()); err == nil {
		t.Fatal("expected error on canceled context, got nil")
	}

	if calls := srv.recorded(); len(calls) != 0 {
		t.Errorf("server got %d calls, want none", len(calls))
	}
}

// После Close отправлять некуда: SendBatch сразу возвращает ошибку с кодом
// Canceled и не повторяет её.
func TestGRPCClientSendAfterClose(t *testing.T) {
	srv := &metricsServer{}
	client := newGRPCTestServer(t, srv)
	client.delays = []time.Duration{time.Hour, time.Hour, time.Hour}

	if err := client.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	err := client.SendBatch(t.Context(), "", gaugeBatch())
	if got := status.Code(err); got != codes.Canceled {
		t.Errorf("error = %v, want code %s", err, codes.Canceled)
	}
	if calls := srv.recorded(); len(calls) != 0 {
		t.Errorf("server got %d calls, want none", len(calls))
	}
}

// Адрес сервера — host:port, как у HTTP-сервера в -a, а не URL. Ошибку в нём
// агент должен заметить при запуске, а не на первой отправке.
func TestNewGRPCClientAddress(t *testing.T) {
	tests := []struct {
		addr    string
		wantErr bool
	}{
		{addr: "localhost:3200"},
		{addr: "127.0.0.1:3200"},
		{addr: "[::1]:3200"},
		{addr: ":3200"},
		{addr: "", wantErr: true},
		{addr: "localhost", wantErr: true},
		{addr: "http://localhost:3200", wantErr: true},
		{addr: "::1", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.addr, func(t *testing.T) {
			c, err := NewGRPCClient(tt.addr)
			if err == nil {
				_ = c.Close()
			}

			if gotErr := err != nil; gotErr != tt.wantErr {
				t.Errorf("NewGRPCClient(%q) error = %v, want error: %t", tt.addr, err, tt.wantErr)
			}
		})
	}
}
