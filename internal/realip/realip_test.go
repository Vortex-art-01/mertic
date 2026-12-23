package realip_test

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"

	"github.com/Vortex-art-01/mertic/internal/agent"
	"github.com/Vortex-art-01/mertic/internal/model"
	pb "github.com/Vortex-art-01/mertic/internal/proto"
	"github.com/Vortex-art-01/mertic/internal/realip"
)

// Агент передаёт тот адрес, с которого к серверу пришло соединение с пакетом:
// без прокси сервер видит его у соединения и сам. Проверяется настоящая
// отправка агента, по HTTP и по gRPC.
//
// У двухстекового имени маршрут есть до обоих адресов, а соединения сервер
// принимает только на одном. Адрес агента должен быть того же семейства: его
// выбирает соединение, а не маршрут.
func TestOutboundMatchesConnectionAddress(t *testing.T) {
	tests := []struct {
		name   string
		listen string // адрес, на котором слушает сервер
		host   string // адрес сервера, который знает агент
	}{
		{name: "IPv4", listen: "127.0.0.1:0", host: "127.0.0.1"},
		{name: "localhost", listen: "localhost:0", host: "localhost"},
		{name: "IPv6", listen: "[::1]:0", host: "::1"},
		{name: "двухстековое имя, сервер только на IPv4", listen: "127.0.0.1:0", host: dualStackName},
		{name: "двухстековое имя, сервер только на IPv6", listen: "[::1]:0", host: dualStackName},
	}

	protocols := []struct {
		name string
		send func(t *testing.T, ln net.Listener, addr string) delivery
	}{
		{name: "HTTP", send: sendHTTP},
		{name: "gRPC", send: sendGRPC},
	}

	for _, tt := range tests {
		for _, protocol := range protocols {
			t.Run(tt.name+"/"+protocol.name, func(t *testing.T) {
				if tt.host == dualStackName {
					resolveDualStackName(t)
				}

				ln, err := net.Listen("tcp", tt.listen)
				if err != nil {
					t.Skipf("не удалось слушать %s, семейство адресов недоступно: %v", tt.listen, err)
				}

				_, port, err := net.SplitHostPort(ln.Addr().String())
				if err != nil {
					t.Fatalf("failed to split listener address: %v", err)
				}

				got := protocol.send(t, ln, net.JoinHostPort(tt.host, port))

				want, _, err := net.SplitHostPort(got.remoteAddr)
				if err != nil {
					t.Fatalf("failed to split connection address %q: %v", got.remoteAddr, err)
				}
				if got.realIP != want {
					t.Errorf("агент передал адрес %q, а соединение пришло с %q", got.realIP, want)
				}
			})
		}
	}
}

// delivery — что сервер узнал об агенте вместе с его пакетом.
type delivery struct {
	realIP     string // адрес, который передал агент
	remoteAddr string // адрес соединения, по которому пришёл пакет, host:port
}

// sendHTTP запускает на ln HTTP-сервер и отправляет на него пакет клиентом
// агента, который знает сервер по адресу addr.
func sendHTTP(t *testing.T, ln net.Listener, addr string) delivery {
	t.Helper()

	var got delivery

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = delivery{realIP: r.Header.Get(realip.Header), remoteAddr: r.RemoteAddr}
	}))
	srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	defer srv.Close()

	if err := agent.NewClient("http://"+addr, "", nil).SendBatch(t.Context(), "", batch()); err != nil {
		t.Fatalf("SendBatch: %v", err)
	}

	return got
}

// sendGRPC — то же самое, что sendHTTP, но по gRPC.
func sendGRPC(t *testing.T, ln net.Listener, addr string) delivery {
	t.Helper()

	var service metricsService

	srv := grpc.NewServer()
	pb.RegisterMetricsServer(srv, &service)

	go srv.Serve(ln)
	defer srv.Stop()

	client, err := agent.NewGRPCClient(addr)
	if err != nil {
		t.Fatalf("NewGRPCClient(%q): %v", addr, err)
	}
	defer client.Close()

	if err := client.SendBatch(t.Context(), "", batch()); err != nil {
		t.Fatalf("SendBatch: %v", err)
	}

	return service.got
}

// metricsService — сервис Metrics, который запоминает, откуда пришёл вызов.
type metricsService struct {
	pb.UnimplementedMetricsServer

	got delivery
}

func (s *metricsService) UpdateMetrics(ctx context.Context, _ *pb.UpdateMetricsRequest) (*pb.UpdateMetricsResponse, error) {
	// Адрес должен быть один: несколько значений сервер не примет.
	s.got.realIP = strings.Join(metadata.ValueFromIncomingContext(ctx, realip.MetadataKey), ", ")
	if p, ok := peer.FromContext(ctx); ok {
		s.got.remoteAddr = p.Addr.String()
	}

	return &pb.UpdateMetricsResponse{}, nil
}

func batch() []model.Metrics {
	value := 1.0
	return []model.Metrics{{ID: "Alloc", MType: model.Gauge, Value: &value}}
}

// Серверу нужен адрес в обычной записи. Система может отдать IPv4-адрес в
// записи IPv6, а зона имеет смысл только на хосте агента.
func TestOutbound(t *testing.T) {
	tcp := func(addr string) net.Addr {
		return net.TCPAddrFromAddrPort(netip.MustParseAddrPort(addr))
	}

	tests := []struct {
		name  string
		local net.Addr
		want  netip.Addr
	}{
		{name: "IPv4", local: tcp("10.0.0.1:50000"), want: netip.MustParseAddr("10.0.0.1")},
		{name: "IPv4 в записи IPv6", local: tcp("[::ffff:10.0.0.1]:50000"), want: netip.MustParseAddr("10.0.0.1")},
		{name: "IPv6", local: tcp("[fd00::10]:50000"), want: netip.MustParseAddr("fd00::10")},
		{name: "IPv6 с зоной", local: tcp("[fe80::1%eth0]:50000"), want: netip.MustParseAddr("fe80::1")},
		{name: "не TCP", local: &net.UnixAddr{Name: "/run/agent.sock", Net: "unix"}},
		{name: "нет адреса", local: nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := realip.Outbound(tt.local); got != tt.want {
				t.Errorf("Outbound(%v) = %v, want %v", tt.local, got, tt.want)
			}
		})
	}
}
