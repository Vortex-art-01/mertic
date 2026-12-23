package agent

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Vortex-art-01/mertic/internal/model"
)

// gateSender держит каждую отправку, пока тест не закроет release, и
// запоминает пакеты, которые дошли. Отправка, контекст которой отменили,
// не доходит.
type gateSender struct {
	started chan struct{}
	release chan struct{}

	mu        sync.Mutex
	batches   int
	pollCount int64
}

func newGateSender() *gateSender {
	return &gateSender{
		started: make(chan struct{}, 1),
		release: make(chan struct{}),
	}
}

func (s *gateSender) SendBatch(ctx context.Context, _ string, metrics []model.Metrics) error {
	select {
	case s.started <- struct{}{}:
	default:
	}

	select {
	case <-s.release:
	case <-ctx.Done():
		return ctx.Err()
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	s.batches++

	for _, m := range metrics {
		if m.ID == pollCountMetric && m.Delta != nil {
			s.pollCount += *m.Delta
		}
	}

	return nil
}

// runAgent запускает a.Run и возвращает отмену его контекста и канал, который
// закрывается, когда Run вернётся.
func runAgent(t *testing.T, a *Agent) (context.CancelFunc, <-chan struct{}) {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)

	done := make(chan struct{})
	go func() {
		defer close(done)
		a.Run(ctx)
	}()

	return cancel, done
}

func waitDone(t *testing.T, done <-chan struct{}, what string) {
	t.Helper()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal(what)
	}
}

// waitPolls ждёт, пока агент накопит не меньше n опросов, о которых сервер ещё не
// знает. Начавшейся отправки для этого мало: первым может уйти пакет с одними
// системными метриками, без PollCount.
func waitPolls(t *testing.T, a *Agent, n int64) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for a.collector.Undelivered() < n {
		if time.Now().After(deadline) {
			t.Fatal("agent did not poll")
		}
		time.Sleep(time.Millisecond)
	}
}

// Отмена контекста не обрывает отправку, которая уже идёт: агент дожидается её
// и только потом отправляет последний пакет.
func TestAgentRunFinishesStartedSendOnStop(t *testing.T) {
	sender := newGateSender()

	var logs bytes.Buffer
	a := New(sender, time.Millisecond, time.Millisecond, 1, slog.New(slog.NewJSONHandler(&logs, nil)))

	cancel, done := runAgent(t, a)

	select {
	case <-sender.started:
	case <-time.After(5 * time.Second):
		t.Fatal("no send started")
	}

	waitPolls(t, a, 1)
	cancel()

	select {
	case <-done:
		t.Fatal("Run returned before the started send finished")
	case <-time.After(100 * time.Millisecond):
	}

	close(sender.release)
	waitDone(t, done, "Run did not return after the started send finished")

	// Начатый пакет и последний, с тем, что накопилось за время отправки.
	if sender.batches != 2 {
		t.Errorf("delivered %d batches, want 2", sender.batches)
	}
	if sender.pollCount == 0 {
		t.Error("PollCount was not delivered")
	}
	if pending := a.collector.Undelivered(); pending != 0 {
		t.Errorf("%d polls were not delivered", pending)
	}
	if strings.Contains(logs.String(), "failed") {
		t.Errorf("stop must not fail any send, got:\n%s", &logs)
	}
}

// Отчёт ещё не наступил, а агент уже останавливается: всё, что он успел
// опросить, уходит последним пакетом.
func TestAgentRunSendsRemainingMetricsOnStop(t *testing.T) {
	sender := newSenderMock()

	var logs bytes.Buffer
	a := New(sender, time.Millisecond, time.Hour, 1, slog.New(slog.NewJSONHandler(&logs, nil)))

	cancel, done := runAgent(t, a)

	waitPolls(t, a, 3)
	cancel()
	waitDone(t, done, "Run did not return after the context was canceled")

	if sender.batches != 1 {
		t.Fatalf("sent %d batches, want only the final one", sender.batches)
	}
	if got := sender.counters[pollCountMetric]; got < 3 {
		t.Errorf("PollCount = %d, want every poll made before the stop, at least 3", got)
	}
	for _, name := range wantRuntimeGauges {
		if _, ok := sender.gauges[name]; !ok {
			t.Errorf("gauge %q not sent", name)
		}
	}
	if pending := a.collector.Undelivered(); pending != 0 {
		t.Errorf("%d polls were not delivered", pending)
	}
	for _, want := range []string{"stopping agent", "remaining metrics sent"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("log must contain %q, got:\n%s", want, &logs)
		}
	}
}

// Сервер завис: агент ждёт его не дольше shutdownTimeout, а потом выходит,
// записав в лог, что метрики не дошли.
func TestAgentRunGivesUpAfterShutdownTimeout(t *testing.T) {
	sender := newGateSender() // release не закрывается: сервер не отвечает

	var logs bytes.Buffer
	a := New(sender, time.Millisecond, time.Millisecond, 1, slog.New(slog.NewJSONHandler(&logs, nil)))
	a.shutdownTimeout = 50 * time.Millisecond

	cancel, done := runAgent(t, a)

	select {
	case <-sender.started:
	case <-time.After(5 * time.Second):
		t.Fatal("no send started")
	}

	waitPolls(t, a, 1)
	cancel()
	stopped := time.Now()

	waitDone(t, done, "Run hangs on a server that does not answer")

	if elapsed := time.Since(stopped); elapsed < a.shutdownTimeout {
		t.Errorf("Run returned in %v, before the shutdown timeout %v", elapsed, a.shutdownTimeout)
	}
	if sender.batches != 0 {
		t.Errorf("delivered %d batches, want none", sender.batches)
	}
	for _, want := range []string{"failed to send metrics", "failed to send remaining metrics"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("log must contain %q, got:\n%s", want, &logs)
		}
	}

	// Учёт не сбился: коллектор помнит опросы, которые так и не дошли.
	if a.collector.Undelivered() == 0 {
		t.Error("undelivered PollCount was dropped from the collector")
	}
}

// Последняя перед остановкой отправка осталась без ответа, хотя сервер её
// сохранил. При остановке её приращение уходит отдельным пакетом под прежним
// идентификатором, а новые опросы — следующим: сложить их вместе нельзя, иначе
// сервер прибавил бы и то, что уже посчитал.
func TestAgentFlushSendsUnconfirmedPollsSeparately(t *testing.T) {
	sender := newSenderMock()
	a, logs := newTestAgent(sender)

	a.collector.PollRuntime()
	sender.loseResponses(errors.New("connection reset"))
	report(t.Context(), a)

	sender.loseResponses(nil)
	a.collector.PollRuntime()
	a.collector.PollRuntime()
	a.flush(t.Context())

	if got := sender.counters[pollCountMetric]; got != 3 {
		t.Errorf("PollCount = %d, want 3", got)
	}
	checkRepeatedPolls(t, sender.polls, 2, 1, 2)

	if pending := a.collector.Undelivered(); pending != 0 {
		t.Errorf("%d polls were not delivered", pending)
	}
	if got := strings.Count(logs.String(), "remaining metrics sent"); got != 2 {
		t.Errorf("log has %d records about sent metrics, want 2:\n%s", got, logs)
	}
}

// Сервер так и не поднялся. После первой же неудачи агент сдаётся, а в логе
// остаётся, сколько опросов не подтверждено всего, а не только в этом пакете.
func TestAgentFlushReportsEveryUndeliveredPoll(t *testing.T) {
	sender := newSenderMock()
	sender.fail(errors.New("server unavailable"))

	a, logs := newTestAgent(sender)

	a.collector.PollRuntime()
	report(t.Context(), a)

	a.collector.PollRuntime()
	a.collector.PollRuntime()
	logs.Reset()
	a.flush(t.Context())

	if got := len(sender.polls); got != 2 {
		t.Errorf("agent tried to send %d batches, want 2: one report and one attempt on stop", got)
	}
	for _, want := range []string{"failed to send remaining metrics", `"poll_count":3`} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("log must contain %q, got:\n%s", want, logs)
		}
	}
}
