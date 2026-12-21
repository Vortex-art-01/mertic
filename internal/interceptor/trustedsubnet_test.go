package interceptor

import (
	"context"
	"errors"
	"net/netip"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	pb "github.com/Vortex-art-01/mertic/internal/proto"
	"github.com/Vortex-art-01/mertic/internal/realip"
)

// agentContext — контекст входящего вызова агента со значениями values в
// метаданных x-real-ip. С nil values метаданных x-real-ip у вызова нет, хотя
// другие, как у любого вызова grpc-go, есть.
func agentContext(values []string) context.Context {
	md := metadata.Pairs("user-agent", "grpc-go/1.86.0")
	if values != nil {
		md[realip.MetadataKey] = values
	}

	return metadata.NewIncomingContext(context.Background(), md)
}

// callAgent пропускает вызов агента со значениями values в x-real-ip через
// TrustedSubnet и сообщает код ответа и то, дошёл ли вызов до обработчика.
func callAgent(subnet netip.Prefix, values []string) (codes.Code, bool) {
	called := false
	handler := func(context.Context, any) (any, error) {
		called = true
		return &pb.UpdateMetricsResponse{}, nil
	}

	info := &grpc.UnaryServerInfo{FullMethod: pb.Metrics_UpdateMetrics_FullMethodName}
	_, err := TrustedSubnet(subnet)(agentContext(values), &pb.UpdateMetricsRequest{}, info, handler)

	return status.Code(err), called
}

// Метрики принимаются только от агента из доверенной подсети. Всё, что не
// доказывает обратного, — PermissionDenied, и до обработчика такой вызов не
// доходит.
func TestTrustedSubnet(t *testing.T) {
	tests := []struct {
		name   string
		subnet string
		values []string
		want   codes.Code
	}{
		{name: "адрес в подсети", subnet: "192.168.1.0/24", values: []string{"192.168.1.10"}, want: codes.OK},
		{name: "первый адрес подсети", subnet: "192.168.1.0/24", values: []string{"192.168.1.0"}, want: codes.OK},
		{name: "последний адрес подсети", subnet: "192.168.1.0/24", values: []string{"192.168.1.255"}, want: codes.OK},
		{name: "подсеть из одного адреса", subnet: "192.168.1.10/32", values: []string{"192.168.1.10"}, want: codes.OK},
		{name: "адрес вне подсети", subnet: "192.168.1.0/24", values: []string{"192.168.2.10"}, want: codes.PermissionDenied},
		{name: "соседний адрес", subnet: "192.168.1.10/32", values: []string{"192.168.1.11"}, want: codes.PermissionDenied},
		{name: "нет метаданных", subnet: "192.168.1.0/24", values: nil, want: codes.PermissionDenied},
		{name: "пустое значение", subnet: "192.168.1.0/24", values: []string{""}, want: codes.PermissionDenied},
		{name: "имя вместо адреса", subnet: "192.168.1.0/24", values: []string{"agent.local"}, want: codes.PermissionDenied},
		{name: "адрес с портом", subnet: "192.168.1.0/24", values: []string{"192.168.1.10:8080"}, want: codes.PermissionDenied},
		{name: "подсеть вместо адреса", subnet: "192.168.1.0/24", values: []string{"192.168.1.0/24"}, want: codes.PermissionDenied},
		{name: "список адресов в одном значении", subnet: "192.168.1.0/24", values: []string{"192.168.1.10, 10.0.0.1"}, want: codes.PermissionDenied},
		{name: "два значения из подсети", subnet: "192.168.1.0/24", values: []string{"192.168.1.10", "192.168.1.11"}, want: codes.PermissionDenied},
		{name: "чужой адрес перед своим", subnet: "192.168.1.0/24", values: []string{"10.0.0.7", "192.168.1.10"}, want: codes.PermissionDenied},
		{name: "IPv4 в записи IPv6", subnet: "192.168.1.0/24", values: []string{"::ffff:192.168.1.10"}, want: codes.OK},
		{name: "IPv6 и подсеть IPv4", subnet: "192.168.1.0/24", values: []string{"fd00::10"}, want: codes.PermissionDenied},
		{name: "подсеть IPv6", subnet: "fd00::/8", values: []string{"fd00::10"}, want: codes.OK},
		{name: "IPv4 и подсеть IPv6", subnet: "fd00::/8", values: []string{"192.168.1.10"}, want: codes.PermissionDenied},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, called := callAgent(netip.MustParsePrefix(tt.subnet), tt.values)

			if code != tt.want {
				t.Errorf("code = %s, want %s", code, tt.want)
			}
			if wantCalled := tt.want == codes.OK; called != wantCalled {
				t.Errorf("handler called = %t, want %t", called, wantCalled)
			}
		})
	}
}

// Отказ объясняет причину: агенту с неверными метаданными чинить клиент, а
// агенту вне подсети — настройку сервера.
func TestTrustedSubnetRejectReason(t *testing.T) {
	subnet := netip.MustParsePrefix("192.168.1.0/24")
	info := &grpc.UnaryServerInfo{FullMethod: pb.Metrics_UpdateMetrics_FullMethodName}
	handler := func(context.Context, any) (any, error) { return &pb.UpdateMetricsResponse{}, nil }

	tests := []struct {
		name   string
		values []string
		want   string
	}{
		{name: "нет метаданных", values: nil, want: "missing or invalid x-real-ip metadata"},
		{name: "не адрес", values: []string{"agent.local"}, want: "missing or invalid x-real-ip metadata"},
		{name: "вне подсети", values: []string{"10.0.0.7"}, want: "agent is not in the trusted subnet"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := TrustedSubnet(subnet)(agentContext(tt.values), &pb.UpdateMetricsRequest{}, info, handler)

			if got := status.Convert(err).Message(); got != tt.want {
				t.Errorf("message = %q, want %q", got, tt.want)
			}
		})
	}
}

// Пропущенный вызов интерцептор не трогает: ответ и ошибку обработчика клиент
// получает как есть.
func TestTrustedSubnetPassesHandlerResult(t *testing.T) {
	subnet := netip.MustParsePrefix("192.168.1.0/24")
	info := &grpc.UnaryServerInfo{FullMethod: pb.Metrics_UpdateMetrics_FullMethodName}

	wantResp := &pb.UpdateMetricsResponse{}
	wantErr := status.Error(codes.InvalidArgument, "metrics[0] \"\": metric name is required")
	handler := func(context.Context, any) (any, error) { return wantResp, wantErr }

	resp, err := TrustedSubnet(subnet)(agentContext([]string{"192.168.1.10"}), &pb.UpdateMetricsRequest{}, info, handler)

	if resp != wantResp {
		t.Errorf("response = %v, want the handler's response", resp)
	}
	if !errors.Is(err, wantErr) {
		t.Errorf("error = %v, want the handler's error %v", err, wantErr)
	}
}

// Без подсети интерцептор не вмешивается: метрики принимаются от всех, даже
// без метаданных x-real-ip.
func TestTrustedSubnetWithoutSubnetDoesNothing(t *testing.T) {
	for _, values := range [][]string{nil, {"10.0.0.1"}, {"agent.local"}, {"10.0.0.1", "10.0.0.2"}} {
		code, called := callAgent(netip.Prefix{}, values)

		if code != codes.OK || !called {
			t.Errorf("x-real-ip %q: code = %s, handler called = %t; want %s and the handler called",
				values, code, called, codes.OK)
		}
	}
}
