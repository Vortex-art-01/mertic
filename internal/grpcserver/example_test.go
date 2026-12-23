package grpcserver_test

import (
	"context"
	"fmt"
	"log"
	"log/slog"
	"math"
	"net"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/Vortex-art-01/mertic/internal/audit"
	"github.com/Vortex-art-01/mertic/internal/batchid"
	"github.com/Vortex-art-01/mertic/internal/grpcserver"
	pb "github.com/Vortex-art-01/mertic/internal/proto"
	"github.com/Vortex-art-01/mertic/internal/repository"
)

// Сервис регистрируется на gRPC-сервере и принимает пакет метрик одним
// вызовом. Повторы имени внутри пакета обрабатываются как отдельные метрики:
// приращения PollCount складываются. Вместо сети здесь соединение в памяти.
func ExampleNewMetrics() {
	ctx := context.Background()
	l := slog.New(slog.DiscardHandler)
	storage := repository.NewMemStorage()

	auditor := audit.NewSubject(l) // без приёмников аудит выключен
	defer auditor.Close()

	srv := grpc.NewServer()
	pb.RegisterMetricsServer(srv, grpcserver.NewMetrics(storage, auditor, l))

	lis := bufconn.Listen(1 << 20)
	go srv.Serve(lis)
	defer srv.Stop()

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		log.Fatal(err)
	}
	defer conn.Close()

	_, err = pb.NewMetricsClient(conn).UpdateMetrics(ctx, &pb.UpdateMetricsRequest{
		Metrics: []*pb.Metric{
			{Id: "Alloc", Type: pb.Metric_GAUGE, Value: 1024},
			{Id: "PollCount", Type: pb.Metric_COUNTER, Delta: 1},
			{Id: "PollCount", Type: pb.Metric_COUNTER, Delta: 2},
		},
	})
	fmt.Println(status.Code(err))

	alloc, _, _ := storage.GetGauge(ctx, "Alloc")
	pollCount, _, _ := storage.GetCounter(ctx, "PollCount")
	fmt.Println("Alloc =", alloc)
	fmt.Println("PollCount =", pollCount)

	// Output:
	// OK
	// Alloc = 1024
	// PollCount = 3
}

// Агент не получил ответ и повторил вызов с тем же идентификатором пакета в
// метаданных. Сервис снова отвечает OK, но приращение PollCount второй раз не
// прибавляет. Здесь метод вызывается напрямую, поэтому метаданные сразу
// входящие; клиент добавляет их через metadata.AppendToOutgoingContext.
func ExampleMetrics_UpdateMetrics_repeated() {
	l := slog.New(slog.DiscardHandler)
	storage := repository.NewMemStorage()

	auditor := audit.NewSubject(l)
	defer auditor.Close()

	service := grpcserver.NewMetrics(storage, auditor, l)
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(batchid.MetadataKey, batchid.New()))

	for range 2 {
		_, err := service.UpdateMetrics(ctx, &pb.UpdateMetricsRequest{
			Metrics: []*pb.Metric{{Id: "PollCount", Type: pb.Metric_COUNTER, Delta: 5}},
		})

		pollCount, _, _ := storage.GetCounter(ctx, "PollCount")
		fmt.Println(status.Code(err), "PollCount =", pollCount)
	}

	// Output:
	// OK PollCount = 5
	// OK PollCount = 5
}

// Пакет проверяется целиком до записи: одна негодная метрика отклоняет весь
// пакет с кодом InvalidArgument, и в хранилище не попадают даже правильные
// метрики. В отличие от JSON, protobuf передаёт и NaN, поэтому сервис сам
// проверяет, что значение gauge — конечное число.
func ExampleMetrics_UpdateMetrics_rejected() {
	ctx := context.Background()
	l := slog.New(slog.DiscardHandler)
	storage := repository.NewMemStorage()

	auditor := audit.NewSubject(l)
	defer auditor.Close()

	_, err := grpcserver.NewMetrics(storage, auditor, l).UpdateMetrics(ctx, &pb.UpdateMetricsRequest{
		Metrics: []*pb.Metric{
			{Id: "Alloc", Type: pb.Metric_GAUGE, Value: 1024},
			{Id: "HeapAlloc", Type: pb.Metric_GAUGE, Value: math.NaN()},
		},
	})

	st := status.Convert(err)
	fmt.Println(st.Code(), st.Message())

	_, saved, _ := storage.GetGauge(ctx, "Alloc")
	fmt.Println("Alloc saved:", saved)

	// Output:
	// InvalidArgument metrics[1] "HeapAlloc": gauge value must be a finite number
	// Alloc saved: false
}
