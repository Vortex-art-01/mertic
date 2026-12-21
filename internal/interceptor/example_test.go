package interceptor_test

import (
	"context"
	"fmt"
	"net/netip"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/Vortex-art-01/mertic/internal/interceptor"
	pb "github.com/Vortex-art-01/mertic/internal/proto"
	"github.com/Vortex-art-01/mertic/internal/realip"
)

// Агент сообщает свой адрес в метаданных x-real-ip, а сервер принимает
// метрики только от агентов из доверенной подсети. Вызов с адресом вне
// подсети или без метаданных отклоняется с кодом PermissionDenied и до
// обработчика не доходит. Сервер вызывает интерцептор сам; здесь он вызван
// напрямую, а вместо сервиса — заглушка.
func ExampleTrustedSubnet() {
	check := interceptor.TrustedSubnet(netip.MustParsePrefix("192.168.1.0/24"))

	info := &grpc.UnaryServerInfo{FullMethod: pb.Metrics_UpdateMetrics_FullMethodName}
	handler := func(context.Context, any) (any, error) {
		return "accepted", nil
	}

	for _, ip := range []string{"192.168.1.10", "10.0.0.7", ""} {
		md := metadata.MD{}
		if ip != "" {
			md.Set(realip.MetadataKey, ip)
		}
		ctx := metadata.NewIncomingContext(context.Background(), md)

		resp, err := check(ctx, &pb.UpdateMetricsRequest{}, info, handler)
		if err != nil {
			resp = status.Convert(err).Message()
		}

		fmt.Printf("%q: %s %s\n", ip, status.Code(err), resp)
	}

	// Output:
	// "192.168.1.10": OK accepted
	// "10.0.0.7": PermissionDenied agent is not in the trusted subnet
	// "": PermissionDenied missing or invalid x-real-ip metadata
}
