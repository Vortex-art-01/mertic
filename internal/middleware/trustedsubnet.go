package middleware

import (
	"net/http"
	"net/netip"

	"github.com/Vortex-art-01/mertic/internal/realip"
)

// realIPKey — имя заголовка с адресом агента в канонической форме, в какой его
// хранит http.Header. Get с таким именем не приводит его к ней заново на каждом
// запросе и обходится без аллокации.
var realIPKey = http.CanonicalHeaderKey(realip.Header)

// WithTrustedSubnet пропускает только запросы агентов из доверенной подсети
// subnet. Адрес агента берётся из заголовка [realip.Header]. Запрос без
// заголовка, с тем, что не является IP-адресом, или с адресом вне subnet
// отклоняется с кодом 403. IPv4-адрес в записи IPv6, например
// ::ffff:192.168.1.10, сверяется как IPv4.
//
// Нулевая subnet выключает проверку: мидлварь возвращает next как есть.
//
// Заголовок ставит сам клиент, и подделать его может любой, кто дотянется до
// сервера. Поэтому проверка защищает, только когда сервер стоит за обратным
// прокси, который перезаписывает X-Real-IP адресом соединения, или когда
// посторонним в его сеть хода нет. Подлинность пакета подтверждает подпись
// ([WithHash]), а не адрес.
func WithTrustedSubnet(subnet netip.Prefix) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		if !subnet.IsValid() {
			return next
		}

		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ip, err := netip.ParseAddr(r.Header.Get(realIPKey))
			if err != nil {
				http.Error(w, "missing or invalid "+realip.Header+" header", http.StatusForbidden)
				return
			}

			if !subnet.Contains(ip.Unmap()) {
				http.Error(w, "agent is not in the trusted subnet", http.StatusForbidden)
				return
			}

			next.ServeHTTP(w, r)
		})
	}
}
