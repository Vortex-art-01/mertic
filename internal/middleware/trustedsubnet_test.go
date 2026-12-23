package middleware

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/Vortex-art-01/mertic/internal/realip"
)

// agentRequest — пакет метрик от агента с адресом ip в заголовке X-Real-IP;
// с пустым ip заголовка в запросе нет.
func agentRequest(ip string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/updates/", nil)
	if ip != "" {
		req.Header.Set(realip.Header, ip)
	}

	return req
}

// serveAgent пропускает запрос агента с адресом ip через WithTrustedSubnet и
// сообщает код ответа и то, дошёл ли запрос до хендлера.
func serveAgent(subnet netip.Prefix, ip string) (int, bool) {
	called := false
	handler := WithTrustedSubnet(subnet)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
	}))

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, agentRequest(ip))

	return rec.Code, called
}

// Метрики принимаются только от агента из доверенной подсети. Всё, что не
// доказывает обратного, — 403, и до хендлера такой запрос не доходит.
func TestWithTrustedSubnet(t *testing.T) {
	tests := []struct {
		name   string
		subnet string
		ip     string
		want   int
	}{
		{name: "адрес в подсети", subnet: "192.168.1.0/24", ip: "192.168.1.10", want: http.StatusOK},
		{name: "первый адрес подсети", subnet: "192.168.1.0/24", ip: "192.168.1.0", want: http.StatusOK},
		{name: "последний адрес подсети", subnet: "192.168.1.0/24", ip: "192.168.1.255", want: http.StatusOK},
		{name: "подсеть из одного адреса", subnet: "192.168.1.10/32", ip: "192.168.1.10", want: http.StatusOK},
		{name: "адрес вне подсети", subnet: "192.168.1.0/24", ip: "192.168.2.10", want: http.StatusForbidden},
		{name: "соседний адрес", subnet: "192.168.1.10/32", ip: "192.168.1.11", want: http.StatusForbidden},
		{name: "нет заголовка", subnet: "192.168.1.0/24", ip: "", want: http.StatusForbidden},
		{name: "имя вместо адреса", subnet: "192.168.1.0/24", ip: "agent.local", want: http.StatusForbidden},
		{name: "адрес с портом", subnet: "192.168.1.0/24", ip: "192.168.1.10:8080", want: http.StatusForbidden},
		{name: "подсеть вместо адреса", subnet: "192.168.1.0/24", ip: "192.168.1.0/24", want: http.StatusForbidden},
		{name: "список адресов", subnet: "192.168.1.0/24", ip: "192.168.1.10, 10.0.0.1", want: http.StatusForbidden},
		{name: "IPv4 в записи IPv6", subnet: "192.168.1.0/24", ip: "::ffff:192.168.1.10", want: http.StatusOK},
		{name: "IPv6 и подсеть IPv4", subnet: "192.168.1.0/24", ip: "fd00::10", want: http.StatusForbidden},
		{name: "подсеть IPv6", subnet: "fd00::/8", ip: "fd00::10", want: http.StatusOK},
		{name: "IPv4 и подсеть IPv6", subnet: "fd00::/8", ip: "192.168.1.10", want: http.StatusForbidden},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, called := serveAgent(netip.MustParsePrefix(tt.subnet), tt.ip)

			if code != tt.want {
				t.Errorf("status = %d, want %d", code, tt.want)
			}
			if wantCalled := tt.want == http.StatusOK; called != wantCalled {
				t.Errorf("handler called = %t, want %t", called, wantCalled)
			}
		})
	}
}

// Без подсети мидлварь не вмешивается: метрики принимаются от всех, даже без
// заголовка X-Real-IP.
func TestWithTrustedSubnetWithoutSubnetDoesNothing(t *testing.T) {
	for _, ip := range []string{"", "10.0.0.1", "agent.local"} {
		code, called := serveAgent(netip.Prefix{}, ip)

		if code != http.StatusOK || !called {
			t.Errorf("X-Real-IP %q: status = %d, handler called = %t; want %d and the handler called",
				ip, code, called, http.StatusOK)
		}
	}
}
