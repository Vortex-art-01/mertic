package grpcserver

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"math"
	"net"
	"slices"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"github.com/Vortex-art-01/mertic/internal/audit"
	"github.com/Vortex-art-01/mertic/internal/batchid"
	"github.com/Vortex-art-01/mertic/internal/model"
	pb "github.com/Vortex-art-01/mertic/internal/proto"
	"github.com/Vortex-art-01/mertic/internal/realip"
)

type mockAuditor struct {
	events   []audit.Event
	disabled bool
}

func (m *mockAuditor) Enabled() bool { return !m.disabled }

func (m *mockAuditor) Notify(event audit.Event) {
	m.events = append(m.events, event)
}

// mockStorage повторяет поведение настоящих хранилищ: у gauge остаётся
// последнее значение, приращения counter складываются.
type mockStorage struct {
	gauges   map[string]float64
	counters map[string]int64
	ids      []string // идентификаторы сохранённых пакетов
	calls    int
	err      error
}

func newMockStorage() *mockStorage {
	return &mockStorage{
		gauges:   make(map[string]float64),
		counters: make(map[string]int64),
	}
}

func (m *mockStorage) SaveBatch(_ context.Context, id string, metrics []model.Metrics) error {
	if m.err != nil {
		return m.err
	}

	m.calls++
	m.ids = append(m.ids, id)

	for _, metric := range metrics {
		switch metric.MType {
		case model.Gauge:
			m.gauges[metric.ID] = *metric.Value
		case model.Counter:
			m.counters[metric.ID] += *metric.Delta
		}
	}

	return nil
}

// agentAddr — адрес соединения, с которого в тестах приходят вызовы.
var agentAddr = &net.TCPAddr{IP: net.IPv4(192, 168, 0, 42), Port: 5555}

// update вызывает UpdateMetrics так, как его вызвал бы сервер для агента с
// адресом agentAddr, и возвращает то, что сервис написал в лог, вместе с
// ошибкой вызова.
func update(storage MetricsStorage, auditor Auditor, metrics ...*pb.Metric) (string, error) {
	return updateWithID(storage, auditor, nil, metrics...)
}

// updateWithID делает то же самое, передавая идентификаторы batchIDs в
// метаданных x-batch-id.
func updateWithID(storage MetricsStorage, auditor Auditor, batchIDs []string, metrics ...*pb.Metric) (string, error) {
	var logs bytes.Buffer
	l := slog.New(slog.NewJSONHandler(&logs, nil))

	ctx := peer.NewContext(context.Background(), &peer.Peer{Addr: agentAddr})
	if len(batchIDs) > 0 {
		ctx = metadata.NewIncomingContext(ctx, metadata.MD{batchid.MetadataKey: batchIDs})
	}

	_, err := NewMetrics(storage, auditor, l).UpdateMetrics(ctx, &pb.UpdateMetricsRequest{Metrics: metrics})

	return logs.String(), err
}

func gauge(id string, value float64) *pb.Metric {
	return &pb.Metric{Id: id, Type: pb.Metric_GAUGE, Value: value}
}

func counter(id string, delta int64) *pb.Metric {
	return &pb.Metric{Id: id, Type: pb.Metric_COUNTER, Delta: delta}
}

func TestUpdateMetricsSavesWholeBatch(t *testing.T) {
	storage := newMockStorage()

	logs, err := update(storage, &mockAuditor{}, gauge("Alloc", 42.5), counter("PollCount", 3))
	if err != nil {
		t.Fatalf("UpdateMetrics: %v", err)
	}

	// Пакет уходит в хранилище целиком, одним вызовом.
	if storage.calls != 1 {
		t.Errorf("storage called %d times, want 1", storage.calls)
	}
	if got := storage.gauges["Alloc"]; got != 42.5 {
		t.Errorf("Alloc = %v, want 42.5", got)
	}
	if got := storage.counters["PollCount"]; got != 3 {
		t.Errorf("PollCount = %d, want 3", got)
	}
	if logs != "" {
		t.Errorf("successful update must not log, got:\n%s", logs)
	}
}

// Один и тот же счётчик может прийти в пакете несколько раз — приращения
// должны сложиться, как если бы метрики пришли по одной. Каждая метрика
// пакета сохраняется со своим значением, а не с последним из пакета.
func TestUpdateMetricsAccumulatesRepeatedCounter(t *testing.T) {
	storage := newMockStorage()

	_, err := update(storage, &mockAuditor{},
		counter("PollCount", 2), gauge("Alloc", 1), counter("PollCount", 5), gauge("HeapAlloc", 2))
	if err != nil {
		t.Fatalf("UpdateMetrics: %v", err)
	}

	if got := storage.counters["PollCount"]; got != 7 {
		t.Errorf("PollCount = %d, want 7", got)
	}
	if got := storage.gauges["Alloc"]; got != 1 {
		t.Errorf("Alloc = %v, want 1", got)
	}
	if got := storage.gauges["HeapAlloc"]; got != 2 {
		t.Errorf("HeapAlloc = %v, want 2", got)
	}
}

// Повтор распознаёт хранилище, а сервис передаёт ему идентификатор из метаданных.
// Без него — старый агент или grpcurl — пакет принимается как раньше.
func TestUpdateMetricsPassesBatchID(t *testing.T) {
	storage := newMockStorage()

	for _, batchIDs := range [][]string{{"batch-1"}, nil} {
		logs, err := updateWithID(storage, &mockAuditor{}, batchIDs, counter("PollCount", 3))
		if err != nil {
			t.Errorf("batch ids %q: UpdateMetrics: %v", batchIDs, err)
		}
		if logs != "" {
			t.Errorf("batch ids %q: successful update must not log, got:\n%s", batchIDs, logs)
		}
	}

	if want := []string{"batch-1", ""}; !slices.Equal(storage.ids, want) {
		t.Errorf("storage got batch ids %q, want %q", storage.ids, want)
	}
}

// Клиент с негодным идентификатором рассчитывает на защиту от повторов, но
// сервер не смог бы её дать. Поэтому такой пакет отклоняется, а не сохраняется
// без идентификатора.
func TestUpdateMetricsRejectsInvalidBatchID(t *testing.T) {
	for name, batchIDs := range map[string][]string{
		"пустой": {""},
		"недопустимые символы": {"batch 1"},
		"слишком длинный":      {strings.Repeat("a", 65)},
		"два значения":         {"batch-1", "batch-1"},
	} {
		t.Run(name, func(t *testing.T) {
			storage := newMockStorage()
			auditor := &mockAuditor{}

			logs, err := updateWithID(storage, auditor, batchIDs, counter("PollCount", 3))

			st := status.Convert(err)
			if st.Code() != codes.InvalidArgument {
				t.Errorf("code = %s, want %s", st.Code(), codes.InvalidArgument)
			}
			if !strings.Contains(st.Message(), "batch id") {
				t.Errorf("message = %q, want it to name the batch id", st.Message())
			}
			if storage.calls != 0 {
				t.Errorf("rejected batch must not reach storage, got %d calls", storage.calls)
			}
			if len(auditor.events) != 0 {
				t.Errorf("events = %+v, want none", auditor.events)
			}
			if !strings.Contains(logs, "batch update rejected") {
				t.Errorf("log must explain the refusal, got:\n%s", logs)
			}
		})
	}
}

// Пустой пакет — не ошибка, но и хранилище тревожить незачем.
func TestUpdateMetricsAcceptsEmptyBatch(t *testing.T) {
	storage := newMockStorage()
	auditor := &mockAuditor{}

	if _, err := update(storage, auditor); err != nil {
		t.Errorf("UpdateMetrics: %v, want no error", err)
	}
	if storage.calls != 0 {
		t.Errorf("storage called %d times, want none", storage.calls)
	}
	if len(auditor.events) != 0 {
		t.Errorf("events = %+v, want none", auditor.events)
	}
}

// В protobuf у числа нет признака «не задано», поэтому пропущенное поле — это
// его нулевое значение: gauge без value записывается как 0, counter без delta
// прибавляет 0, метрика без типа — gauge. Поле не своего типа не используется.
func TestUpdateMetricsTreatsMissingFieldsAsZero(t *testing.T) {
	storage := newMockStorage()
	storage.counters["PollCount"] = 10

	_, err := update(storage, &mockAuditor{},
		&pb.Metric{Id: "NoValue", Type: pb.Metric_GAUGE},
		&pb.Metric{Id: "PollCount", Type: pb.Metric_COUNTER},
		&pb.Metric{Id: "NoType", Value: 1.5},
		&pb.Metric{Id: "GaugeWithDelta", Type: pb.Metric_GAUGE, Value: 2.5, Delta: 7},
		&pb.Metric{Id: "CounterWithValue", Type: pb.Metric_COUNTER, Value: 9.5, Delta: 4},
	)
	if err != nil {
		t.Fatalf("UpdateMetrics: %v", err)
	}

	wantGauges := map[string]float64{"NoValue": 0, "NoType": 1.5, "GaugeWithDelta": 2.5}
	for name, want := range wantGauges {
		if got, ok := storage.gauges[name]; !ok || got != want {
			t.Errorf("gauge %s = %v (saved: %t), want %v", name, got, ok, want)
		}
	}
	if len(storage.gauges) != len(wantGauges) {
		t.Errorf("gauges = %v, want exactly %v", storage.gauges, wantGauges)
	}

	wantCounters := map[string]int64{"PollCount": 10, "CounterWithValue": 4}
	for name, want := range wantCounters {
		if got, ok := storage.counters[name]; !ok || got != want {
			t.Errorf("counter %s = %d (saved: %t), want %d", name, got, ok, want)
		}
	}
	if len(storage.counters) != len(wantCounters) {
		t.Errorf("counters = %v, want exactly %v", storage.counters, wantCounters)
	}
}

// Метрику, которую нельзя принять, сервис отклоняет вместе со всем пакетом:
// клиент получает InvalidArgument с номером и именем метрики, хранилище —
// ничего, а в логе остаётся причина.
func TestUpdateMetricsRejectsInvalidMetric(t *testing.T) {
	tests := []struct {
		name    string
		metric  *pb.Metric
		wantMsg string
	}{
		{
			name:    "нет имени",
			metric:  &pb.Metric{Type: pb.Metric_GAUGE, Value: 1},
			wantMsg: `metrics[1] "": metric name is required`,
		},
		{
			name:    "нет имени у counter",
			metric:  &pb.Metric{Type: pb.Metric_COUNTER, Delta: 1},
			wantMsg: `metrics[1] "": metric name is required`,
		},
		{
			name:    "nil вместо метрики",
			metric:  nil,
			wantMsg: `metrics[1] "": metric name is required`,
		},
		{
			name:    "неизвестный тип",
			metric:  &pb.Metric{Id: "Broken", Type: pb.Metric_MType(7), Value: 1},
			wantMsg: `metrics[1] "Broken": unknown metric type`,
		},
		{
			name:    "gauge NaN",
			metric:  gauge("Broken", math.NaN()),
			wantMsg: `metrics[1] "Broken": gauge value must be a finite number`,
		},
		{
			name:    "gauge +Inf",
			metric:  gauge("Broken", math.Inf(1)),
			wantMsg: `metrics[1] "Broken": gauge value must be a finite number`,
		},
		{
			name:    "gauge -Inf",
			metric:  gauge("Broken", math.Inf(-1)),
			wantMsg: `metrics[1] "Broken": gauge value must be a finite number`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			storage := newMockStorage()
			auditor := &mockAuditor{}

			// Правильная метрика перед негодной не спасает пакет: половина
			// пакета — это не пакет.
			logs, err := update(storage, auditor, gauge("Alloc", 42.5), tt.metric, counter("PollCount", 1))

			st := status.Convert(err)
			if st.Code() != codes.InvalidArgument {
				t.Errorf("code = %s, want %s", st.Code(), codes.InvalidArgument)
			}
			if st.Message() != tt.wantMsg {
				t.Errorf("message = %q, want %q", st.Message(), tt.wantMsg)
			}
			if storage.calls != 0 || len(storage.gauges) != 0 || len(storage.counters) != 0 {
				t.Errorf("rejected batch must not reach storage, got %d calls, gauges %v, counters %v",
					storage.calls, storage.gauges, storage.counters)
			}
			if len(auditor.events) != 0 {
				t.Errorf("events = %+v, want none", auditor.events)
			}
			if !strings.Contains(logs, "batch update rejected") {
				t.Errorf("log must explain the refusal, got:\n%s", logs)
			}
		})
	}
}

// Подробности сбоя хранилища остаются в логе: клиенту достаточно кода
// Internal, по которому он повторит запрос.
func TestUpdateMetricsReportsStorageFailure(t *testing.T) {
	storage := newMockStorage()
	storage.err = errors.New("database is down")
	auditor := &mockAuditor{}

	logs, err := update(storage, auditor, gauge("Alloc", 1))

	st := status.Convert(err)
	if st.Code() != codes.Internal {
		t.Errorf("code = %s, want %s", st.Code(), codes.Internal)
	}
	if strings.Contains(st.Message(), "database is down") {
		t.Errorf("message %q leaks storage details", st.Message())
	}
	for _, want := range []string{"batch update failed", "database is down"} {
		if !strings.Contains(logs, want) {
			t.Errorf("log must contain %q, got:\n%s", want, logs)
		}
	}
	if len(auditor.events) != 0 {
		t.Errorf("events = %+v, want none: nothing was saved", auditor.events)
	}
}

// С выключенным аудитом событие не собирается и никому не отправляется.
func TestUpdateMetricsSkipsEventWhenAuditIsDisabled(t *testing.T) {
	auditor := &mockAuditor{disabled: true}

	if _, err := update(newMockStorage(), auditor, gauge("Alloc", 1)); err != nil {
		t.Fatalf("UpdateMetrics: %v", err)
	}
	if len(auditor.events) != 0 {
		t.Errorf("events = %+v, want none", auditor.events)
	}
}

// На весь пакет — одно событие со всеми именами в порядке пакета и с адресом
// соединения агента без порта.
func TestUpdateMetricsNotifiesAuditor(t *testing.T) {
	auditor := &mockAuditor{}

	_, err := update(newMockStorage(), auditor, gauge("Alloc", 42.5), counter("PollCount", 3), counter("PollCount", 1))
	if err != nil {
		t.Fatalf("UpdateMetrics: %v", err)
	}

	if len(auditor.events) != 1 {
		t.Fatalf("got %d events, want 1", len(auditor.events))
	}

	event := auditor.events[0]
	if want := []string{"Alloc", "PollCount", "PollCount"}; !slices.Equal(event.Metrics, want) {
		t.Errorf("metrics = %v, want %v", event.Metrics, want)
	}
	if event.IPAddress != "192.168.0.42" {
		t.Errorf("ip_address = %q, want %q", event.IPAddress, "192.168.0.42")
	}
	if event.TS == 0 {
		t.Error("event has no timestamp")
	}
}

// Адрес в событии аудита — адрес соединения: метаданные x-real-ip клиент
// ставит сам, и запись аудита с ними ничего бы не значила.
func TestUpdateMetricsAuditIgnoresRealIPMetadata(t *testing.T) {
	auditor := &mockAuditor{}
	s := NewMetrics(newMockStorage(), auditor, slog.New(slog.DiscardHandler))

	ctx := peer.NewContext(context.Background(), &peer.Peer{Addr: agentAddr})
	ctx = metadata.NewIncomingContext(ctx, metadata.Pairs(realip.MetadataKey, "10.0.0.1"))

	req := &pb.UpdateMetricsRequest{Metrics: []*pb.Metric{gauge("Alloc", 1)}}
	if _, err := s.UpdateMetrics(ctx, req); err != nil {
		t.Fatalf("UpdateMetrics: %v", err)
	}

	if len(auditor.events) != 1 {
		t.Fatalf("got %d events, want 1", len(auditor.events))
	}
	if got := auditor.events[0].IPAddress; got != "192.168.0.42" {
		t.Errorf("ip_address = %q, want the peer address %q", got, "192.168.0.42")
	}
}

// Вызов без адреса соединения — так бывает, если сервис вызывают не через
// сервер, — всё равно попадает в аудит, только с пустым адресом.
func TestUpdateMetricsAuditWithoutPeer(t *testing.T) {
	auditor := &mockAuditor{}
	s := NewMetrics(newMockStorage(), auditor, slog.New(slog.DiscardHandler))

	req := &pb.UpdateMetricsRequest{Metrics: []*pb.Metric{gauge("Alloc", 1)}}
	if _, err := s.UpdateMetrics(context.Background(), req); err != nil {
		t.Fatalf("UpdateMetrics: %v", err)
	}

	if len(auditor.events) != 1 {
		t.Fatalf("got %d events, want 1", len(auditor.events))
	}
	if got := auditor.events[0].IPAddress; got != "" {
		t.Errorf("ip_address = %q, want empty", got)
	}
}
