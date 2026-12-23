package agent

import (
	"context"
	"fmt"
	"math"
	"net"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/Vortex-art-01/mertic/internal/batchid"
	"github.com/Vortex-art-01/mertic/internal/model"
	pb "github.com/Vortex-art-01/mertic/internal/proto"
	"github.com/Vortex-art-01/mertic/internal/retry"
)

// connectParams — как gRPC переподключается к серверу. Пока очередная попытка
// подключиться не удалась, канал сразу отвечает на вызов ошибкой Unavailable и
// следующего подключения ждёт сам. По умолчанию пауза между подключениями
// растёт до двух минут, и повторы отправки через 1s, 3s и 5s только упирались
// бы в неё: сервер мог давно подняться, а канал ещё не проверял. Поэтому
// пауза не дольше секунды — к каждому повтору канал успевает ещё раз
// попробовать. Время на само подключение — 20 секунд, как по умолчанию.
var connectParams = grpc.ConnectParams{
	Backoff: backoff.Config{
		BaseDelay:  100 * time.Millisecond,
		Multiplier: backoff.DefaultConfig.Multiplier,
		Jitter:     backoff.DefaultConfig.Jitter,
		MaxDelay:   time.Second,
	},
	MinConnectTimeout: 20 * time.Second,
}

// GRPCClient отправляет метрики на сервер по gRPC: вызывает метод
// UpdateMetrics сервиса Metrics из api/metrics.proto. В метаданных x-real-ip
// клиент передаёт IP-адрес, с которого уходит вызов: по нему сервер проверяет
// доверенную подсеть. Отправку, которая не дошла до сервера или получила в
// ответ временную ошибку, клиент повторяет с паузами 1s, 3s, 5s — как и
// [Client]. Метаданные [batchid.MetadataKey] с идентификатором пакета у всех
// попыток одни, и по ним сервер узнаёт повтор пакета, который уже сохранил.
//
// Подписи и шифрования, как у [Client], у него нет. Пакет он не сжимает:
// protobuf и так компактен, а компрессор gzip занимает сотни килобайт памяти,
// чтобы сэкономить на пакете агента меньше килобайта.
//
// Соединение клиент открывает при первой отправке и держит между отправками,
// а закрывает его [GRPCClient.Close]. Отправлять пакеты можно из нескольких
// горутин одновременно.
type GRPCClient struct {
	conn   *grpc.ClientConn
	client pb.MetricsClient
	delays []time.Duration
}

var _ MetricsSender = (*GRPCClient)(nil)

// NewGRPCClient возвращает клиент gRPC-сервера по адресу addr вида host:port,
// например localhost:3200. Соединение он не открывает: оно откроется при
// первой отправке, так что сервер к этому моменту может быть ещё не запущен.
// Ошибку NewGRPCClient возвращает, только если addr — не host:port.
func NewGRPCClient(addr string) (*GRPCClient, error) {
	if _, _, err := net.SplitHostPort(addr); err != nil {
		return nil, fmt.Errorf("gRPC server address %q: %w", addr, err)
	}

	// Схема dns:/// задана явно: без неё gRPC принял бы имя хоста вроде unix
	// или passthrough за схему и разбирал адрес по её правилам.
	conn, err := grpc.NewClient("dns:///"+addr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithPerRPCCredentials(realIPCredentials{}),
		grpc.WithConnectParams(connectParams),
	)
	if err != nil {
		return nil, fmt.Errorf("gRPC client for %s: %w", addr, err)
	}

	return &GRPCClient{
		conn:   conn,
		client: pb.NewMetricsClient(conn),
		delays: retry.DefaultDelays(),
	}, nil
}

// SendBatch отправляет метрики одним вызовом UpdateMetrics с идентификатором
// пакета id; пустой пакет не отправляется.
//
// Метрику неизвестного типа, gauge без значения или counter без приращения
// protobuf передать не может: незаданное число в нём — ноль. Gauge со
// значением NaN или ±Inf сервер не примет, как не передаст его и JSON. Такой
// пакет SendBatch не отправляет и сразу возвращает ошибку.
//
// Если сервер так и не принял пакет, ошибка содержит статус gRPC: достать его
// можно через status.FromError или status.Code. Как и у [Client.SendBatch],
// ошибка не значит, что сервер пакета не сохранил, и повторять отправку нужно с
// тем же id.
func (c *GRPCClient) SendBatch(ctx context.Context, id string, metrics []model.Metrics) error {
	if len(metrics) == 0 {
		return nil
	}

	req, err := toProto(metrics)
	if err != nil {
		return fmt.Errorf("convert batch of %d: %w", len(metrics), err)
	}

	if id != "" {
		ctx = metadata.AppendToOutgoingContext(ctx, batchid.MetadataKey, id)
	}

	err = retry.DoWith(ctx, c.delays, retriableRPC, func() error {
		_, callErr := c.client.UpdateMetrics(ctx, req)
		return callErr
	})
	if err != nil {
		return fmt.Errorf("send batch of %d: %w", len(metrics), err)
	}

	return nil
}

// Close закрывает соединение с сервером. Вызывать его стоит, когда отправки
// закончены: SendBatch после Close сразу возвращает ошибку с кодом Canceled и
// не повторяет её.
func (c *GRPCClient) Close() error {
	return c.conn.Close()
}

// toProto переводит пакет в запрос UpdateMetrics.
func toProto(metrics []model.Metrics) (*pb.UpdateMetricsRequest, error) {
	out := make([]*pb.Metric, len(metrics))

	for i, m := range metrics {
		pm := &pb.Metric{Id: m.ID}

		switch m.MType {
		case model.Gauge:
			if m.Value == nil {
				return nil, fmt.Errorf("gauge %q: value is required", m.ID)
			}

			if math.IsNaN(*m.Value) || math.IsInf(*m.Value, 0) {
				return nil, fmt.Errorf("gauge %q: value must be a finite number, got %v", m.ID, *m.Value)
			}

			pm.Type, pm.Value = pb.Metric_GAUGE, *m.Value
		case model.Counter:
			if m.Delta == nil {
				return nil, fmt.Errorf("counter %q: delta is required", m.ID)
			}

			pm.Type, pm.Delta = pb.Metric_COUNTER, *m.Delta
		default:
			return nil, fmt.Errorf("metric %q: unknown type %q", m.ID, m.MType)
		}

		out[i] = pm
	}

	return &pb.UpdateMetricsRequest{Metrics: out}, nil
}

// retriableRPC сообщает, имеет ли смысл повторить вызов, завершившийся
// ошибкой err. Годится как предикат для retry.Do.
//
// Повторяются вызовы, которые не дошли до сервера или не дождались ответа
// (Unavailable, DeadlineExceeded), и сбои на стороне сервера (Internal,
// Unknown) — то же, что ответы 5xx у HTTP. Отказ по существу вызова —
// InvalidArgument, PermissionDenied — от повтора не изменится. Не повторяется
// и ResourceExhausted: в отличие от ответа 429 у HTTP, им gRPC отвечает и на
// слишком большой пакет, а повтор его не уменьшит.
func retriableRPC(err error) bool {
	s, ok := status.FromError(err)
	if !ok {
		// Ошибка без кода gRPC — наша собственная, и повтор её не исправит.
		return false
	}

	switch s.Code() {
	case codes.Unavailable, codes.DeadlineExceeded, codes.Internal, codes.Unknown:
		return true
	default:
		return false
	}
}
