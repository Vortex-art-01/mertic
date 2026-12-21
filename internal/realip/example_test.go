package realip_test

import (
	"context"
	"fmt"
	"log"
	"net/http"

	"github.com/Vortex-art-01/mertic/internal/realip"
)

// Агент определяет адрес, с которого ходит на сервер, и передаёт его в
// заголовке X-Real-IP. Сервер здесь на том же хосте, поэтому адрес — loopback.
// localhost резолвится и в ::1, но Outbound предпочитает IPv4.
func ExampleOutbound() {
	req, err := http.NewRequest(http.MethodPost, "http://localhost:8080/updates/", nil)
	if err != nil {
		log.Fatal(err)
	}

	ip, err := realip.Outbound(context.Background(), req.URL.Hostname())
	if err != nil {
		log.Fatal(err)
	}

	req.Header.Set(realip.Header, ip.String())

	fmt.Println(realip.Header+":", req.Header.Get(realip.Header))

	// Output:
	// X-Real-IP: 127.0.0.1
}
