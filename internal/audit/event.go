// Package audit сообщает приёмникам о метриках, принятых сервером. Он устроен
// по паттерну «Наблюдатель»: хендлеры уведомляют субъект (Subject) и не знают,
// кто на него подписан — файл, удалённый сервер или вообще никто.
package audit

import (
	"net"
	"net/http"
	"time"
)

// Event — событие аудита: какие метрики, когда и с какого адреса принял сервер.
type Event struct {
	// TS — время события, Unix-время в секундах.
	TS int64 `json:"ts"`

	// Metrics — имена принятых метрик. На пакет из POST /updates/ приходится одно
	// событие со всеми именами.
	Metrics []string `json:"metrics"`

	// IPAddress — адрес клиента из соединения, без порта.
	IPAddress string `json:"ip_address"`
}

// NewEvent формирует событие о метриках, принятых в HTTP-запросе r.
//
// Адрес берётся из соединения, а не из X-Forwarded-For и подобных заголовков:
// их клиент подставляет сам, и запись аудита ничего бы не значила.
func NewEvent(r *http.Request, metrics ...string) Event {
	return NewEventFrom(r.RemoteAddr, metrics...)
}

// NewEventFrom формирует событие о метриках, принятых от клиента с адресом
// remoteAddr. Это адрес соединения вида host:port, как у
// http.Request.RemoteAddr или peer.Peer.Addr в gRPC; в событие он попадает
// без порта. Адрес, от которого порт не отделяется, записывается как есть.
func NewEventFrom(remoteAddr string, metrics ...string) Event {
	return Event{
		TS:        time.Now().Unix(),
		Metrics:   metrics,
		IPAddress: hostOf(remoteAddr),
	}
}

func hostOf(addr string) string {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}

	return host
}
