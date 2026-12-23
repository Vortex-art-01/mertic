package main

import (
	"context"
	"log/slog"
	"net/netip"

	"google.golang.org/grpc"

	"github.com/Vortex-art-01/mertic/internal/grpcserver"
	"github.com/Vortex-art-01/mertic/internal/interceptor"
	pb "github.com/Vortex-art-01/mertic/internal/proto"
)

// newGRPCServer собирает gRPC-сервер с сервисом Metrics. Интерцепторы стоят в
// том же порядке, что мидлвари роутера: лог снаружи, чтобы в него попадали и
// отклонённые вызовы, затем доверенная подсеть.
//
// Предел размера сообщения тот же, что у тела HTTP-запроса. На больший вызов
// сервер ответит ResourceExhausted, не читая его в память целиком: по
// умолчанию gRPC принимает сообщения до 4 МБ.
func newGRPCServer(storage grpcserver.MetricsStorage, auditor grpcserver.Auditor,
	subnet netip.Prefix, l *slog.Logger,
) *grpc.Server {
	srv := grpc.NewServer(
		grpc.MaxRecvMsgSize(maxRequestBody),
		grpc.ChainUnaryInterceptor(
			interceptor.Logging(l),
			interceptor.TrustedSubnet(subnet),
		),
	)

	pb.RegisterMetricsServer(srv, grpcserver.NewMetrics(storage, auditor, l))

	return srv
}

// stopGRPCServer останавливает srv штатно: закрывает слушатель, перестаёт
// принимать вызовы и ждёт, пока закончатся начатые, но не дольше, чем до
// отмены ctx. Потом srv закрывает соединения, и ответы не успевших вызовов
// клиентам уже не уйдут — по той же причине, по которой stopHTTPServer
// обрывает запросы: подтверждения за метрики, которых нет в последнем дампе,
// клиент получить не должен.
func stopGRPCServer(ctx context.Context, srv *grpc.Server, l *slog.Logger) {
	stopped := make(chan struct{})

	go func() {
		defer close(stopped)

		srv.GracefulStop()
	}()

	select {
	case <-stopped:
	case <-ctx.Done():
		l.Error("failed to stop gRPC server gracefully, dropping unfinished calls")

		// Stop закрывает соединения сразу, но обработчиков не ждёт. Не ждёт их
		// и stopGRPCServer: GracefulStop вернётся сам, когда зависший
		// обработчик всё-таки закончит.
		srv.Stop()
	}
}
