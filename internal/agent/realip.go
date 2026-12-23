package agent

import (
	"context"
	"net/http"
	"net/http/httptrace"

	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"

	"github.com/Vortex-art-01/mertic/internal/realip"
)

// Свой адрес агент берёт у соединения, по которому уходит пакет, а не
// вычисляет заранее. До подключения неизвестно, на каком из своих адресов
// ответит сервер, а соединение из пула открыто ещё до того, как собран пакет.
// Любая проверка перед отправкой описывала бы другое соединение.

// realIPTransport ставит в каждый запрос заголовок [realip.Header] с адресом, с
// которого этот запрос уходит.
type realIPTransport struct {
	base http.RoundTripper
}

// RoundTrip отправляет копию req с адресом агента: менять сам req
// http.RoundTripper не вправе.
func (t realIPTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	header := req.Header.Clone()

	// GotConn вызывается синхронно, когда соединение для запроса уже выбрано, но
	// в него ещё ничего не записано, поэтому заголовок успевает уйти с этим же
	// запросом. Если транспорт повторит запрос на другом соединении, он вызовет
	// GotConn снова, и адрес заменится.
	trace := &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) {
			if ip := realip.Outbound(info.Conn.LocalAddr()); ip.IsValid() {
				header.Set(realip.Header, ip.String())
			}
		},
	}

	req = req.WithContext(httptrace.WithClientTrace(req.Context(), trace))
	req.Header = header

	return t.base.RoundTrip(req)
}

// realIPCredentials добавляет к каждому вызову gRPC метаданные
// [realip.MetadataKey] с адресом, с которого этот вызов уходит.
//
// Адрес — не учётные данные, но другого места, где соединение уже выбрано, а
// метаданные ещё не отправлены, у клиента gRPC нет.
type realIPCredentials struct{}

var _ credentials.PerRPCCredentials = realIPCredentials{}

// GetRequestMetadata возвращает метаданные с адресом агента. gRPC вызывает его
// на каждую попытку вызова, когда соединение для неё уже выбрано, и кладёт в ctx
// сведения об этом соединении. В документации PerRPCCredentials о них не
// сказано, но если они пропадут, это заметит TestGRPCClientSendsRealIP.
func (realIPCredentials) GetRequestMetadata(ctx context.Context, _ ...string) (map[string]string, error) {
	p, ok := peer.FromContext(ctx)
	if !ok {
		return nil, nil
	}

	ip := realip.Outbound(p.LocalAddr)
	if !ip.IsValid() {
		return nil, nil
	}

	return map[string]string{realip.MetadataKey: ip.String()}, nil
}

// RequireTransportSecurity разрешает передавать адрес без шифрования: он не
// секрет, сервер и сам видит его у соединения.
func (realIPCredentials) RequireTransportSecurity() bool {
	return false
}
