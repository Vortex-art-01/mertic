package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Vortex-art-01/mertic/internal/model"
)

// syncBuffer — лог, который тест читает, пока в него пишет сервер.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.String()
}

func waitLog(t *testing.T, logs *syncBuffer, want string) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(logs.String(), want) {
		if time.Now().After(deadline) {
			t.Fatalf("log has no %q:\n%s", want, logs)
		}
		time.Sleep(time.Millisecond)
	}
}

// Запрос, который сервер начал обрабатывать до сигнала, дорабатывается, а его
// метрики попадают в последний дамп.
func TestRunFinishesStartedRequestOnShutdown(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics-db.json")

	cfg := config{
		runAddr: freeAddr(t),
		// Тикер до конца теста не дойдёт: метрики в дампе означают, что их
		// записала остановка.
		storeInterval: time.Hour,
		fileStorage:   path,
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	logs := &syncBuffer{}

	done := make(chan error, 1)
	go func() {
		done <- run(ctx, cfg, slog.New(slog.NewJSONHandler(logs, nil)))
	}()

	waitReady(t, "http://"+cfg.runAddr+"/ping").Body.Close()

	conn, err := net.Dial("tcp", cfg.runAddr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()

	if err = conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatalf("set deadline: %v", err)
	}

	body := `[{"id":"Alloc","type":"gauge","value":2.5},{"id":"PollCount","type":"counter","delta":3}]`

	// С Expect: 100-continue сервер отвечает «100 Continue», когда хендлер
	// начинает читать тело. После этого ответа запрос точно в обработке, а
	// тело тест придерживает до начала остановки.
	_, err = fmt.Fprintf(conn, "POST /updates/ HTTP/1.1\r\nHost: %s\r\n"+
		"Content-Type: application/json\r\nContent-Length: %d\r\nExpect: 100-continue\r\n\r\n",
		cfg.runAddr, len(body))
	if err != nil {
		t.Fatalf("write request head: %v", err)
	}

	responses := bufio.NewReader(conn)

	interim, err := http.ReadResponse(responses, nil)
	if err != nil {
		t.Fatalf("read 100 Continue: %v", err)
	}
	interim.Body.Close()

	if interim.StatusCode != http.StatusContinue {
		t.Fatalf("status = %s, want 100 Continue", interim.Status)
	}

	cancel()
	waitLog(t, logs, "shutting down server")

	if _, err = io.WriteString(conn, body); err != nil {
		t.Fatalf("write request body: %v", err)
	}

	res, err := http.ReadResponse(responses, nil)
	if err != nil {
		t.Fatalf("request started before the shutdown was dropped: %v", err)
	}
	res.Body.Close()

	if res.StatusCode != http.StatusOK {
		t.Errorf("status = %s, want 200 OK", res.Status)
	}

	select {
	case err = <-done:
		if err != nil {
			t.Fatalf("run() error = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("run() did not return after the context was canceled")
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("failed to read dump: %v", err)
	}

	var metrics []model.Metrics
	if err := json.Unmarshal(data, &metrics); err != nil {
		t.Fatalf("dump is not valid json: %v\n%s", err, data)
	}

	got := make(map[string]model.Metrics, len(metrics))
	for _, m := range metrics {
		got[m.ID] = m
	}

	if m, ok := got["Alloc"]; !ok || m.Value == nil || *m.Value != 2.5 {
		t.Errorf("dump has no Alloc gauge with value 2.5:\n%s", data)
	}
	if m, ok := got["PollCount"]; !ok || m.Delta == nil || *m.Delta != 3 {
		t.Errorf("dump has no PollCount counter with delta 3:\n%s", data)
	}
}

// Запрос, не успевший за таймаут остановки, обрывается: ответить клиенту после
// записи последнего дампа он уже не сможет.
func TestStopServerDropsUnfinishedRequests(t *testing.T) {
	entered := make(chan struct{})

	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)

		// Хендлер завис и освобождается, только когда рвётся соединение.
		<-r.Context().Done()
	})}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	go srv.Serve(ln)

	type result struct {
		status string
		err    error
	}

	got := make(chan result, 1)
	go func() {
		res, err := http.Post("http://"+ln.Addr().String()+"/updates/", "application/json", nil)
		if err != nil {
			got <- result{err: err}
			return
		}
		res.Body.Close()
		got <- result{status: res.Status}
	}()

	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("request did not reach the handler")
	}

	logs := &syncBuffer{}

	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		stopServers(srv, nil, 50*time.Millisecond, slog.New(slog.NewJSONHandler(logs, nil)))
	}()

	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("stopServers waits for a stuck request past the timeout")
	}

	select {
	case r := <-got:
		if r.err == nil {
			t.Errorf("client got %s, want the connection dropped", r.status)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("client is still waiting for a response")
	}

	if !strings.Contains(logs.String(), "failed to shut down server gracefully") {
		t.Errorf("log must report the forced stop, got:\n%s", logs)
	}
}
