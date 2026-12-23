package agent_test

import (
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"

	"github.com/Vortex-art-01/mertic/internal/agent"
	"github.com/Vortex-art-01/mertic/internal/batchid"
	"github.com/Vortex-art-01/mertic/internal/hash"
	"github.com/Vortex-art-01/mertic/internal/model"
	"github.com/Vortex-art-01/mertic/internal/realip"
)

// Клиент отправляет пакет одним запросом POST /updates/: JSON-массив метрик,
// сжатый gzip и подписанный ключом. В X-Real-IP он передаёт адрес, с которого
// ходит на сервер: сервер здесь на том же хосте и слушает 127.0.0.1, так что и
// адрес такой. В X-Batch-Id — идентификатор пакета; здесь он постоянный, чтобы
// вывод не менялся, а агент берёт случайный из batchid.New. Тестовый сервер
// печатает, что к нему пришло.
func ExampleClient_SendBatch() {
	const key = "secret"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Println(r.Method, r.URL.Path)
		fmt.Println("Content-Type:", r.Header.Get("Content-Type"))
		fmt.Println("Content-Encoding:", r.Header.Get("Content-Encoding"))
		fmt.Println("X-Real-IP:", r.Header.Get(realip.Header))
		fmt.Println("X-Batch-Id:", r.Header.Get(batchid.Header))

		zr, err := gzip.NewReader(r.Body)
		if err != nil {
			http.Error(w, "invalid gzip body", http.StatusBadRequest)
			return
		}

		body, err := io.ReadAll(zr)
		if err != nil {
			http.Error(w, "invalid gzip body", http.StatusBadRequest)
			return
		}

		fmt.Println(string(body))
		fmt.Println("signed:", hash.Valid(body, key, r.Header.Get(hash.Header)))
	}))
	defer srv.Close()

	alloc, pollCount := 1024.0, int64(5)

	client := agent.NewClient(srv.URL, key, nil)

	err := client.SendBatch(context.Background(), "batch-1", []model.Metrics{
		{ID: "Alloc", MType: model.Gauge, Value: &alloc},
		{ID: "PollCount", MType: model.Counter, Delta: &pollCount},
	})
	if err != nil {
		log.Fatal(err)
	}

	// Output:
	// POST /updates/
	// Content-Type: application/json
	// Content-Encoding: gzip
	// X-Real-IP: 127.0.0.1
	// X-Batch-Id: batch-1
	// [{"id":"Alloc","type":"gauge","value":1024},{"id":"PollCount","type":"counter","delta":5}]
	// signed: true
}
