package realip_test

import (
	"fmt"
	"log"
	"net"

	"github.com/Vortex-art-01/mertic/internal/realip"
)

// Агент берёт свой адрес у соединения с сервером и передаёт его в заголовке
// X-Real-IP. Сервер здесь на том же хосте и слушает 127.0.0.1, поэтому и
// соединение с ним идёт с 127.0.0.1.
func ExampleOutbound() {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Fatal(err)
	}
	defer ln.Close()

	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		log.Fatal(err)
	}
	defer conn.Close()

	fmt.Println(realip.Header+":", realip.Outbound(conn.LocalAddr()))

	// Output:
	// X-Real-IP: 127.0.0.1
}
