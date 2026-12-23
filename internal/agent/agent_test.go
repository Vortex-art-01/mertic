package agent

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Vortex-art-01/mertic/internal/model"
)

// senderMock ведёт себя как сервер: раскладывает пакет по метрикам и
// складывает приращения счётчиков, а из пакета с уже знакомым идентификатором
// приращения не прибавляет.
type senderMock struct {
	mu       sync.Mutex
	gauges   map[string]float64
	counters map[string]int64
	applied  map[string]bool // идентификаторы сохранённых пакетов
	batches  int
	polls    []Polls // приращения PollCount из всех отправок, в том числе неудачных
	err      error   // пакет до сервера не доходит
	lost     error   // сервер сохраняет пакет, но ответ теряется
}

func newSenderMock() *senderMock {
	return &senderMock{
		gauges:   make(map[string]float64),
		counters: make(map[string]int64),
		applied:  make(map[string]bool),
	}
}

func (m *senderMock) SendBatch(_ context.Context, id string, metrics []model.Metrics) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, metric := range metrics {
		if metric.ID == pollCountMetric {
			m.polls = append(m.polls, Polls{Count: *metric.Delta, BatchID: id})
		}
	}

	if m.err != nil {
		return m.err
	}

	m.batches++

	repeated := id != "" && m.applied[id]
	m.applied[id] = true

	for _, metric := range metrics {
		switch metric.MType {
		case model.Gauge:
			m.gauges[metric.ID] = *metric.Value
		case model.Counter:
			if !repeated {
				m.counters[metric.ID] += *metric.Delta
			}
		}
	}

	return m.lost
}

func (m *senderMock) fail(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.err = err
}

func (m *senderMock) loseResponses(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.lost = err
}

// newTestAgent возвращает агент вместе с буфером, куда он пишет лог.
func newTestAgent(sender MetricsSender) (*Agent, *bytes.Buffer) {
	var logs bytes.Buffer
	a := New(sender, time.Second, time.Second, 1, slog.New(slog.NewJSONHandler(&logs, nil)))
	return a, &logs
}

// report повторяет один шаг отчётной горутины: снять накопленное и отправить.
func report(ctx context.Context, a *Agent) {
	a.send(ctx, a.collect())
}

func TestAgentReportSendsAllMetricsInOneBatch(t *testing.T) {
	sender := newSenderMock()
	a, logs := newTestAgent(sender)

	a.collector.PollRuntime()
	a.collector.PollRuntime()
	if err := a.collector.PollSystem(t.Context()); err != nil {
		t.Fatalf("PollSystem: %v", err)
	}
	report(t.Context(), a)

	if sender.batches != 1 {
		t.Errorf("sent %d batches, want 1", sender.batches)
	}
	for _, name := range slices.Concat(wantRuntimeGauges, wantSystemGauges) {
		if _, ok := sender.gauges[name]; !ok {
			t.Errorf("gauge %q not sent", name)
		}
	}
	if got := sender.counters["PollCount"]; got != 2 {
		t.Errorf("PollCount = %d, want 2", got)
	}
	if logs.Len() != 0 {
		t.Errorf("successful report must not log, got:\n%s", logs)
	}
}

func TestAgentReportSendsPollCountDelta(t *testing.T) {
	sender := newSenderMock()
	a, _ := newTestAgent(sender)

	a.collector.PollRuntime()
	report(t.Context(), a)
	a.collector.PollRuntime()
	a.collector.PollRuntime()
	report(t.Context(), a)

	// Сервер суммирует приращения: 1 + 2 = 3.
	if got := sender.counters["PollCount"]; got != 3 {
		t.Errorf("accumulated PollCount = %d, want 3", got)
	}
}

// checkRepeatedPolls проверяет приращения PollCount, которые агент отправлял:
// первые repeats раз — одно и то же приращение first под одним идентификатором,
// а потом next под другим.
func checkRepeatedPolls(t *testing.T, polls []Polls, repeats int, first, next int64) {
	t.Helper()

	if len(polls) != repeats+1 {
		t.Fatalf("agent sent PollCount %d times, want %d: %+v", len(polls), repeats+1, polls)
	}

	if polls[0].BatchID == "" {
		t.Error("PollCount was sent without a batch id")
	}

	for i, got := range polls[:repeats] {
		if want := (Polls{Count: first, BatchID: polls[0].BatchID}); got != want {
			t.Errorf("polls[%d] = %+v, want the same increment %+v", i, got, want)
		}
	}

	last := polls[repeats]
	if last.Count != next || last.BatchID == "" || last.BatchID == polls[0].BatchID {
		t.Errorf("polls[%d] = %+v, want %d new polls with a new batch id", repeats, last, next)
	}
}

// Отправка не удалась: её приращение уходит со следующим отчётом, а опросы,
// сделанные за это время, — с отчётом после него. Не теряется ни один.
func TestAgentReportRetriesPollCountAfterError(t *testing.T) {
	sender := newSenderMock()
	a, logs := newTestAgent(sender)

	a.collector.PollRuntime()
	sender.fail(errors.New("server unavailable"))
	report(t.Context(), a)

	sender.fail(nil)
	a.collector.PollRuntime()
	a.collector.PollRuntime()
	report(t.Context(), a)
	report(t.Context(), a)

	if got := sender.counters["PollCount"]; got != 3 {
		t.Errorf("accumulated PollCount = %d, want 3", got)
	}
	checkRepeatedPolls(t, sender.polls, 2, 1, 2)

	// Отправка не прерывает работу агента, поэтому единственный след
	// неудачи — запись в логе.
	for _, want := range []string{"failed to send metrics", "server unavailable"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("log must contain %q, got:\n%s", want, logs)
		}
	}
}

// Сервер сохраняет пакет, а ответ теряется, и для агента такая отправка — тоже
// неудача. Следующие отчёты повторяют приращение под тем же идентификатором и в
// том же размере, поэтому сервер не прибавляет его второй раз. Сколько бы это ни
// длилось, нового идентификатора не появляется: опросы копятся до ответа.
func TestAgentReportDoesNotRecountAfterLostResponse(t *testing.T) {
	const lost = 5

	sender := newSenderMock()
	sender.loseResponses(errors.New("connection reset"))

	a, _ := newTestAgent(sender)

	for range lost {
		a.collector.PollRuntime()
		report(t.Context(), a)
	}

	if got := sender.counters["PollCount"]; got != 1 {
		t.Errorf("PollCount = %d while responses are lost, want 1: only the first increment was sent", got)
	}

	sender.loseResponses(nil)
	report(t.Context(), a)
	report(t.Context(), a)

	if got := sender.counters["PollCount"]; got != lost {
		t.Errorf("accumulated PollCount = %d, want %d: one for each poll", got, lost)
	}
	checkRepeatedPolls(t, sender.polls, lost+1, 1, lost-1)

	if got := a.collector.Undelivered(); got != 0 {
		t.Errorf("%d polls are still undelivered", got)
	}
}

// Отчёт, между которым и предыдущим не было опросов, приращения не содержит, и
// запоминать его серверу незачем: идентификатора у него нет.
func TestAgentReportWithoutPollsHasNoBatchID(t *testing.T) {
	sender := newSenderMock()
	a, _ := newTestAgent(sender)

	a.collector.PollRuntime()
	report(t.Context(), a)
	report(t.Context(), a)

	if sender.batches != 2 {
		t.Fatalf("sent %d batches, want 2", sender.batches)
	}
	if len(sender.polls) != 1 {
		t.Errorf("PollCount was sent %d times, want 1", len(sender.polls))
	}
	if !sender.applied[""] {
		t.Error("a batch without PollCount must be sent without a batch id")
	}
}

// flakySender по очереди теряет пакет, сохраняет его, но теряет ответ, и
// отвечает как положено.
type flakySender struct {
	*senderMock

	calls atomic.Int64
}

func (s *flakySender) SendBatch(ctx context.Context, id string, metrics []model.Metrics) error {
	switch s.calls.Add(1) % 3 {
	case 1:
		return errors.New("connection refused")
	case 2:
		if err := s.senderMock.SendBatch(ctx, id, metrics); err != nil {
			return err
		}
		return errors.New("connection reset")
	default:
		return s.senderMock.SendBatch(ctx, id, metrics)
	}
}

// Отправок идёт несколько сразу, и каждая может потерять пакет или ответ. Каждый
// опрос всё равно доходит, и каждый посчитан один раз.
func TestAgentCountsEveryPollOnceWithConcurrentSends(t *testing.T) {
	const (
		workers = 4
		reports = 50
		polls   = 500
	)

	sender := &flakySender{senderMock: newSenderMock()}
	a := New(sender, time.Second, time.Second, workers, slog.New(slog.DiscardHandler))

	var wg sync.WaitGroup

	wg.Go(func() {
		for range polls {
			a.collector.PollRuntime()
		}
	})
	for range workers {
		wg.Go(func() {
			for range reports {
				report(t.Context(), a)
			}
		})
	}
	wg.Wait()

	// Неподтверждённых приращений не больше, чем было отправок одновременно.
	if got := len(a.collector.unconfirmed); got > workers {
		t.Errorf("%d unconfirmed increments, want at most %d", got, workers)
	}

	// Каждая третья попытка успешна, так что остаток уйдёт за несколько отчётов.
	for range 3 * (workers + 1) {
		report(t.Context(), a)
	}

	if got := a.collector.Undelivered(); got != 0 {
		t.Errorf("%d polls were not delivered", got)
	}
	if got := sender.counters["PollCount"]; got != polls {
		t.Errorf("PollCount = %d, want %d", got, polls)
	}
}

// До первого опроса отправлять нечего — пустой пакет до сервера не доходит.
func TestAgentReportSkipsEmptyBatch(t *testing.T) {
	sender := newSenderMock()
	a, logs := newTestAgent(sender)

	report(t.Context(), a)

	if sender.batches != 0 {
		t.Errorf("sent %d batches, want none", sender.batches)
	}
	if logs.Len() != 0 {
		t.Errorf("skipped report must not log, got:\n%s", logs)
	}
}

// Отмена контекста останавливает агент: Run возвращается сам.
func TestAgentRunStopsOnCanceledContext(t *testing.T) {
	a, _ := newTestAgent(newSenderMock())

	ctx, cancel := context.WithCancel(t.Context())

	done := make(chan struct{})
	go func() {
		defer close(done)
		a.Run(ctx)
	}()

	cancel()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Error("Run did not return after the context was canceled")
	}
}

// blockingSender задерживает каждую отправку до закрытия release
// и отмечает, сколько отправок шло одновременно.
type blockingSender struct {
	started  chan struct{}
	release  chan struct{}
	inFlight atomic.Int64
	peak     atomic.Int64
}

func (s *blockingSender) SendBatch(ctx context.Context, _ string, _ []model.Metrics) error {
	inFlight := s.inFlight.Add(1)
	defer s.inFlight.Add(-1)

	for peak := s.peak.Load(); inFlight > peak; peak = s.peak.Load() {
		if s.peak.CompareAndSwap(peak, inFlight) {
			break
		}
	}

	// Сигнал теста не должен блокировать воркер: после того как тест
	// перестал читать, лишние отправки просто не отмечаются.
	select {
	case s.started <- struct{}{}:
	default:
	}

	select {
	case <-s.release:
	case <-ctx.Done():
	}

	return nil
}

// Пул из rateLimit воркеров не даёт уйти на сервер большему числу
// одновременных запросов, сколько бы отчётов ни накопилось.
func TestAgentRunLimitsConcurrentSends(t *testing.T) {
	const rateLimit = 2

	sender := &blockingSender{
		started: make(chan struct{}, 16),
		release: make(chan struct{}),
	}

	var logs bytes.Buffer
	a := New(sender, time.Millisecond, time.Millisecond, rateLimit,
		slog.New(slog.NewJSONHandler(&logs, nil)))

	ctx, cancel := context.WithCancel(t.Context())

	done := make(chan struct{})
	go func() {
		defer close(done)
		a.Run(ctx)
	}()

	// Отчёты идут чаще, чем воркеры их разбирают, поэтому пул занимает
	// ровно rateLimit отправок и дальше не растёт.
	for range rateLimit {
		select {
		case <-sender.started:
		case <-time.After(5 * time.Second):
			t.Fatal("worker pool did not reach the rate limit")
		}
	}

	select {
	case <-sender.started:
		t.Error("more sends started than the rate limit allows")
	case <-time.After(200 * time.Millisecond):
	}

	close(sender.release)
	cancel()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after the context was canceled")
	}

	if peak := sender.peak.Load(); peak > rateLimit {
		t.Errorf("peak concurrent sends = %d, want at most %d", peak, rateLimit)
	}
}

// Пул без воркеров некому разбирать: некорректный лимит поднимается до единицы.
func TestNewRaisesNonPositiveRateLimit(t *testing.T) {
	for _, rateLimit := range []int{-1, 0} {
		a := New(newSenderMock(), time.Second, time.Second, rateLimit, slog.Default())
		if a.rateLimit != 1 {
			t.Errorf("New(rateLimit=%d) kept %d, want 1", rateLimit, a.rateLimit)
		}
	}
}
