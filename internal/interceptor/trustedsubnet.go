package interceptor

import (
	"context"
	"net/netip"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/Vortex-art-01/mertic/internal/realip"
)

// Ошибки, которыми TrustedSubnet отклоняет вызов. Тексты те же, что у
// middleware.WithTrustedSubnet, только вместо заголовка — метаданные.
var (
	errInvalidRealIP = status.Error(codes.PermissionDenied, "missing or invalid "+realip.MetadataKey+" metadata")
	errUntrusted     = status.Error(codes.PermissionDenied, "agent is not in the trusted subnet")
)

// TrustedSubnet возвращает интерцептор, который пропускает только вызовы
// агентов из доверенной подсети subnet. Адрес агента берётся из метаданных
// [realip.MetadataKey]. Вызов без них, с несколькими значениями, с тем, что не
// является IP-адресом, или с адресом вне subnet отклоняется с кодом
// codes.PermissionDenied и до обработчика не доходит. IPv4-адрес в записи
// IPv6, например ::ffff:192.168.1.10, сверяется как IPv4.
//
// Несколько значений — повод отказать, а не выбрать одно из них: прокси,
// который дописывает свой адрес к присланному клиентом, а не заменяет его,
// оставил бы первым значением адрес, который клиент выбрал сам.
//
// Нулевая subnet выключает проверку: интерцептор сразу передаёт вызов дальше.
//
// Метаданные ставит сам клиент, и подделать их может любой, кто дотянется до
// сервера. Поэтому, как и с HTTP, проверка защищает, только когда сервер стоит
// за прокси, который перезаписывает x-real-ip адресом соединения, или когда
// посторонним в его сеть хода нет.
func TrustedSubnet(subnet netip.Prefix) grpc.UnaryServerInterceptor {
	if !subnet.IsValid() {
		return func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
			return handler(ctx, req)
		}
	}

	return func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		values := metadata.ValueFromIncomingContext(ctx, realip.MetadataKey)
		if len(values) != 1 {
			return nil, errInvalidRealIP
		}

		ip, err := netip.ParseAddr(values[0])
		if err != nil {
			return nil, errInvalidRealIP
		}

		if !subnet.Contains(ip.Unmap()) {
			return nil, errUntrusted
		}

		return handler(ctx, req)
	}
}
