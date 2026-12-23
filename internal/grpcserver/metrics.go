// Package grpcserver реализует gRPC-сервис Metrics из api/metrics.proto.
//
// Его единственный метод UpdateMetrics — это POST /updates/, только по gRPC:
// пакет проверяется целиком и сохраняется одним вызовом SaveBatch, так что
// принимается либо весь, либо никак, а о принятых метриках узнаёт аудит.
// Проверку доверенной подсети и лог вызовов добавляют интерцепторы из пакета
// interceptor.
package grpcserver

import (
	"context"
	"log/slog"
	"math"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"github.com/Vortex-art-01/mertic/internal/audit"
	"github.com/Vortex-art-01/mertic/internal/batchid"
	"github.com/Vortex-art-01/mertic/internal/model"
	pb "github.com/Vortex-art-01/mertic/internal/proto"
)

// MetricsStorage сохраняет весь пакет разом: и хранилище в памяти, и база
// применяют его целиком, поэтому частично принятых пакетов не бывает. Если
// пакет с идентификатором id уже сохранён, приращения счётчиков из нового не
// прибавляются; пустой id — идентификатора у пакета нет. Указатели на значения
// в метриках действительны только во время вызова SaveBatch: хранить их
// хранилищу нельзя.
type MetricsStorage interface {
	SaveBatch(ctx context.Context, id string, metrics []model.Metrics) error
}

// Auditor узнаёт о принятых метриках; кому он передаст событие, сервису
// неважно. Enabled позволяет не собирать событие, когда его некому отправить.
type Auditor interface {
	Enabled() bool
	Notify(event audit.Event)
}

// Metrics — сервис Metrics. Создаётся функцией [NewMetrics] и подключается к
// серверу функцией proto.RegisterMetricsServer.
type Metrics struct {
	pb.UnimplementedMetricsServer

	storage MetricsStorage
	auditor Auditor
	log     *slog.Logger
}

var _ pb.MetricsServer = (*Metrics)(nil)

// NewMetrics возвращает сервис, который сохраняет метрики в storage, сообщает
// о принятых auditor, а сбои и причины отказов пишет в l.
func NewMetrics(storage MetricsStorage, auditor Auditor, l *slog.Logger) *Metrics {
	return &Metrics{storage: storage, auditor: auditor, log: l}
}

// UpdateMetrics сохраняет пакет метрик из req. К каждой метрике те же
// требования, что у POST /updates/, насколько их можно выразить в protobuf.
// Пакет проверяется целиком до записи и сохраняется одним вызовом
// [MetricsStorage.SaveBatch], поэтому принимается либо весь, либо никак.
// Пустой пакет — не ошибка: метод ответит OK, ничего не записав.
//
// В метаданных [batchid.MetadataKey] клиент может передать идентификатор
// пакета. С ним вызов можно безопасно повторить, если ответ не дошёл: на повтор
// метод тоже ответит OK, но приращения счётчиков второй раз не прибавятся. Без
// идентификатора повтор не отличить от нового пакета.
//
// Коды ответа:
//   - OK — пакет сохранён, сейчас или раньше;
//   - InvalidArgument — в пакете есть метрика без имени, неизвестного типа или
//     gauge со значением NaN либо ±Inf (в сообщении — номер и имя метрики) или
//     идентификатор пакета негоден (см. [batchid.Parse]);
//   - Internal — сбой хранилища, подробности уходят в лог.
//
// В protobuf у числа нет признака «не задано», как у отсутствующего поля в
// JSON. Поэтому gauge без value записывается со значением 0, counter без
// delta прибавляет 0, а метрика без типа считается gauge: GAUGE — нулевое
// значение перечисления. Поле, которое к типу метрики не относится, например
// delta у gauge, не проверяется и не используется — так же, как в JSON.
//
// Значение gauge должно быть конечным числом. JSON не может передать NaN и
// бесконечность, а protobuf может; дамп метрик и JSON API их не запишут, так
// что такой gauge сломал бы и то и другое.
//
// О принятом пакете метод сообщает auditor одним событием со всеми именами,
// если аудит включён. Адрес в событии — адрес соединения, а не метаданные
// x-real-ip: их клиент ставит сам.
func (s *Metrics) UpdateMetrics(ctx context.Context, req *pb.UpdateMetricsRequest) (*pb.UpdateMetricsResponse, error) {
	id, err := batchid.Parse(metadata.ValueFromIncomingContext(ctx, batchid.MetadataKey))
	if err != nil {
		s.log.Warn("batch update rejected", slog.String("reason", err.Error()))

		return nil, status.Error(codes.InvalidArgument, err.Error())
	}

	metrics, err := s.convert(req.GetMetrics())
	if err != nil {
		return nil, err
	}

	// Пустой пакет — не ошибка, но и хранилище тревожить незачем.
	if len(metrics) == 0 {
		return &pb.UpdateMetricsResponse{}, nil
	}

	if err := s.storage.SaveBatch(ctx, id, metrics); err != nil {
		s.log.Error("batch update failed",
			slog.Int("count", len(metrics)), slog.Any("error", err))

		return nil, status.Error(codes.Internal, "failed to save metrics")
	}

	// Имена собираются, только если есть кому их отправить: по умолчанию
	// аудит выключен.
	if s.auditor.Enabled() {
		s.auditor.Notify(audit.NewEventFrom(peerAddr(ctx), metricNames(metrics)...))
	}

	return &pb.UpdateMetricsResponse{}, nil
}

// convert проверяет пакет и переводит его в модель хранилища. Значения в
// результате указывают на поля сообщений из in: копировать их незачем, ведь
// запрос живёт до конца вызова, а хранилище указатели не хранит.
func (s *Metrics) convert(in []*pb.Metric) ([]model.Metrics, error) {
	metrics := make([]model.Metrics, len(in))

	for i, m := range in {
		if reason := validate(m); reason != "" {
			// Лог вызовов знает только код ответа, а причина отказа нужна
			// тому, кто будет разбираться, почему агент теряет метрики.
			s.log.Warn("batch update rejected",
				slog.String("reason", reason), slog.Int("index", i),
				slog.String("metric", m.GetId()), slog.String("type", m.GetType().String()))

			return nil, status.Errorf(codes.InvalidArgument, "metrics[%d] %q: %s", i, m.GetId(), reason)
		}

		// После validate m не nil: у nil нет имени.
		metrics[i].ID = m.Id

		switch m.Type {
		case pb.Metric_GAUGE:
			metrics[i].MType, metrics[i].Value = model.Gauge, &m.Value
		case pb.Metric_COUNTER:
			metrics[i].MType, metrics[i].Delta = model.Counter, &m.Delta
		}
	}

	return metrics, nil
}

// validate возвращает причину, по которой метрику m нельзя принять, или
// пустую строку. Тексты те же, что у POST /updates/.
func validate(m *pb.Metric) string {
	if m.GetId() == "" {
		return "metric name is required"
	}

	switch m.GetType() {
	case pb.Metric_GAUGE:
		if v := m.GetValue(); math.IsNaN(v) || math.IsInf(v, 0) {
			return "gauge value must be a finite number"
		}
	case pb.Metric_COUNTER:
	default:
		return "unknown metric type"
	}

	return ""
}

// peerAddr возвращает адрес соединения, с которого пришёл вызов, вида
// host:port, или пустую строку, если адреса у вызова нет.
func peerAddr(ctx context.Context) string {
	if p, ok := peer.FromContext(ctx); ok && p.Addr != nil {
		return p.Addr.String()
	}

	return ""
}

func metricNames(metrics []model.Metrics) []string {
	names := make([]string, len(metrics))
	for i, m := range metrics {
		names[i] = m.ID
	}

	return names
}
