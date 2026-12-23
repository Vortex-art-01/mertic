package agent_test

import (
	"context"
	"fmt"
	"log"
	"net"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	"github.com/Vortex-art-01/mertic/internal/agent"
	"github.com/Vortex-art-01/mertic/internal/batchid"
	"github.com/Vortex-art-01/mertic/internal/model"
	pb "github.com/Vortex-art-01/mertic/internal/proto"
	"github.com/Vortex-art-01/mertic/internal/realip"
)

// printingService — сервис Metrics, который печатает, что к нему пришло.
type printingService struct {
	pb.UnimplementedMetricsServer
}

func (printingService) UpdateMetrics(ctx context.Context, req *pb.UpdateMetricsRequest) (*pb.UpdateMetricsResponse, error) {
	fmt.Println(realip.MetadataKey+":", metadata.ValueFromIncomingContext(ctx, realip.MetadataKey))
	fmt.Println(batchid.MetadataKey+":", metadata.ValueFromIncomingContext(ctx, batchid.MetadataKey))

	for _, m := range req.GetMetrics() {
		switch m.GetType() {
		case pb.Metric_GAUGE:
			fmt.Println(m.GetId(), m.GetType(), m.GetValue())
		case pb.Metric_COUNTER:
			fmt.Println(m.GetId(), m.GetType(), m.GetDelta())
		}
	}

	return &pb.UpdateMetricsResponse{}, nil
}

// Клиент отправляет пакет одним вызовом UpdateMetrics. В метаданных x-real-ip
// он передаёт адрес, с которого ходит на сервер: сервер здесь на том же хосте
// и слушает 127.0.0.1, так что и адрес такой. В x-batch-id — идентификатор
// пакета; здесь он постоянный, чтобы вывод не менялся, а агент берёт случайный
// из batchid.New. Сервер печатает, что к нему пришло.
func ExampleGRPCClient_SendBatch() {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Fatal(err)
	}

	srv := grpc.NewServer()
	pb.RegisterMetricsServer(srv, printingService{})

	go srv.Serve(lis)
	defer srv.Stop()

	client, err := agent.NewGRPCClient(lis.Addr().String())
	if err != nil {
		log.Fatal(err)
	}
	defer client.Close()

	alloc, pollCount := 1024.0, int64(5)

	err = client.SendBatch(context.Background(), "batch-1", []model.Metrics{
		{ID: "Alloc", MType: model.Gauge, Value: &alloc},
		{ID: "PollCount", MType: model.Counter, Delta: &pollCount},
	})
	if err != nil {
		log.Fatal(err)
	}

	// Output:
	// x-real-ip: [127.0.0.1]
	// x-batch-id: [batch-1]
	// Alloc GAUGE 1024
	// PollCount COUNTER 5
}
