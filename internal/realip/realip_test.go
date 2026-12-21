package realip

import (
	"context"
	"net"
	"testing"
)

// Outbound возвращает тот же адрес, с которого приходит настоящее соединение с
// сервером: его сервер и увидел бы у соединения без прокси. Сервер в тесте
// слушает так же, как настоящий: с адресом localhost он слушает только
// 127.0.0.1, хотя localhost резолвится и в ::1.
func TestOutboundMatchesConnectionAddress(t *testing.T) {
	tests := []struct {
		name   string
		listen string // адрес, на котором слушает сервер
		host   string // адрес сервера, который знает агент
	}{
		{name: "IPv4", listen: "127.0.0.1:0", host: "127.0.0.1"},
		{name: "localhost", listen: "localhost:0", host: "localhost"},
		{name: "IPv6", listen: "[::1]:0", host: "::1"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ln, err := net.Listen("tcp", tt.listen)
			if err != nil {
				t.Skipf("не удалось слушать %s, семейство адресов недоступно: %v", tt.listen, err)
			}
			defer ln.Close()

			_, port, err := net.SplitHostPort(ln.Addr().String())
			if err != nil {
				t.Fatalf("failed to split listener address: %v", err)
			}

			conn, err := net.Dial("tcp", net.JoinHostPort(tt.host, port))
			if err != nil {
				t.Fatalf("failed to connect to the server: %v", err)
			}
			defer conn.Close()

			want := conn.LocalAddr().(*net.TCPAddr).AddrPort().Addr().Unmap()

			got, err := Outbound(t.Context(), tt.host)
			if err != nil {
				t.Fatalf("Outbound(%q) error = %v", tt.host, err)
			}
			if got != want {
				t.Errorf("Outbound(%q) = %v, want %v — адрес, с которого пришло соединение", tt.host, got, want)
			}
		})
	}
}

// Агента останавливают отменой контекста, и ждать резолвера ему незачем.
func TestOutboundCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if ip, err := Outbound(ctx, "127.0.0.1"); err == nil {
		t.Errorf("Outbound() = %v, want an error for a canceled context", ip)
	}
}
