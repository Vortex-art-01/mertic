package interceptor

import (
	"context"
	"log/slog"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/status"
)

// Logging возвращает интерцептор, который пишет в l запись уровня Info о
// каждом вызове: полное имя метода, код ответа и длительность обработки. Ответ
// и ошибку обработчика он возвращает как есть.
func Logging(l *slog.Logger) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		start := time.Now()

		resp, err := handler(ctx, req)

		// Ошибку, у которой нет кода gRPC, клиент получит с кодом Unknown, и
		// status.Code возвращает для неё то же самое.
		l.LogAttrs(ctx, slog.LevelInfo, "rpc handled",
			slog.String("method", info.FullMethod),
			slog.Duration("duration", time.Since(start)),
			slog.String("code", status.Code(err).String()),
		)

		return resp, err
	}
}
