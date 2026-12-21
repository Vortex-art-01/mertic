// Package agent собирает метрики рантайма Go и системы и отправляет их на сервер.
//
// [Collector] накапливает метрики между отправками, [Client] отправляет пакет на
// POST /updates/, а [GRPCClient] — вызовом UpdateMetrics по gRPC. [Agent]
// запускает их по расписанию: опрашивает источники каждые pollInterval, раз в
// reportInterval собирает пакет и передаёт его воркерам, число которых
// ограничивает одновременные запросы к серверу. При остановке агент дожидается
// начатых отправок и отправляет остаток последним пакетом.
package agent

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/Vortex-art-01/mertic/internal/model"
)

// shutdownTimeout — сколько после остановки агент ждёт начатые отправки и
// последний пакет. Десяти секунд хватает, чтобы одна отправка прошла все
// повторы с паузами 1s, 3s и 5s.
const shutdownTimeout = 10 * time.Second

// MetricsSender отправляет пакет метрик на сервер. Его реализуют [Client] и
// [GRPCClient].
type MetricsSender interface {
	SendBatch(ctx context.Context, metrics []model.Metrics) error
}

var _ MetricsSender = (*Client)(nil)

type batch struct {
	metrics []model.Metrics
	delta   int64
}

// Agent опрашивает метрики и отправляет их на сервер по расписанию. Создаётся
// функцией [New] и запускается методом [Agent.Run].
type Agent struct {
	collector      *Collector
	sender         MetricsSender
	log            *slog.Logger
	pollInterval   time.Duration
	reportInterval time.Duration
	rateLimit      int

	// shutdownTimeout — всегда одноимённая константа; поле есть, чтобы тесты
	// не ждали её по десять секунд.
	shutdownTimeout time.Duration
}

// New возвращает агента, который каждые pollInterval опрашивает метрики, раз в
// reportInterval отправляет накопленное через sender и держит не больше
// rateLimit одновременных отправок; rateLimit меньше единицы считается единицей.
// Ошибки опроса и отправки агент пишет в l.
func New(sender MetricsSender, pollInterval, reportInterval time.Duration, rateLimit int, l *slog.Logger) *Agent {
	if rateLimit < 1 {
		rateLimit = 1
	}

	return &Agent{
		collector:       NewCollector(),
		sender:          sender,
		log:             l,
		pollInterval:    pollInterval,
		reportInterval:  reportInterval,
		rateLimit:       rateLimit,
		shutdownTimeout: shutdownTimeout,
	}
}

// Run опрашивает и отправляет метрики, пока не отменён ctx. Если пакет так и не
// удалось отправить, приращение PollCount не теряется: оно уйдёт со следующим
// пакетом.
//
// Отмена ctx останавливает агент штатно: опрос и отчёты прекращаются, а
// начатые отправки продолжаются — отмена их не прерывает. Когда они
// закончатся, агент последним пакетом отправляет всё, что накопилось с
// прошлой отправки: свежие значения и приращения PollCount, в том числе из
// неудавшихся отправок. На всё это у него десять секунд; что не успело уйти,
// теряется, оставляя запись в логе. Run возвращается, когда остановятся все
// горутины агента.
func (a *Agent) Run(ctx context.Context) {
	// Отправки живут дольше ctx: начатые к остановке должны дойти до сервера.
	// Прерывает их только истёкший shutdownTimeout.
	sendCtx, cancelSends := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelSends()

	batches := make(chan batch)

	var workers sync.WaitGroup

	for range a.rateLimit {
		workers.Go(func() {
			for b := range batches {
				a.send(sendCtx, b)
			}
		})
	}

	var sources sync.WaitGroup

	sources.Go(func() { a.pollRuntime(ctx) })
	sources.Go(func() { a.pollSystem(ctx) })
	sources.Go(func() { a.report(ctx, batches) })

	<-ctx.Done()

	a.log.Info("stopping agent",
		slog.Any("reason", context.Cause(ctx)), slog.String("timeout", a.shutdownTimeout.String()))

	deadline := time.AfterFunc(a.shutdownTimeout, cancelSends)
	defer deadline.Stop()

	sources.Wait()
	close(batches)
	workers.Wait()

	// Последний пакет уходит после всех начатых: так свежие значения gauge не
	// перезапишутся на сервере старыми, а приращения из неудавшихся отправок
	// уже вернулись в коллектор.
	a.flush(sendCtx)
}

func (a *Agent) pollRuntime(ctx context.Context) {
	ticker := time.NewTicker(a.pollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			a.collector.PollRuntime()
		case <-ctx.Done():
			return
		}
	}
}

func (a *Agent) pollSystem(ctx context.Context) {
	ticker := time.NewTicker(a.pollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			if err := a.collector.PollSystem(ctx); err != nil {
				a.log.Error("failed to poll system metrics", slog.Any("error", err))
			}
		case <-ctx.Done():
			return
		}
	}
}

func (a *Agent) report(ctx context.Context, batches chan<- batch) {
	ticker := time.NewTicker(a.reportInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			b := a.collect()

			select {
			case batches <- b:
			case <-ctx.Done():
				// Агент останавливается, и пакет уже не встанет в очередь.
				// Значения gauge уйдут с последним пакетом, а приращение
				// возвращается в коллектор, чтобы уйти вместе с ними.
				a.collector.AddPollCount(b.delta)
				return
			}
		case <-ctx.Done():
			return
		}
	}
}

func (a *Agent) collect() batch {
	gauges, delta := a.collector.Take()

	metrics := make([]model.Metrics, 0, len(gauges)+1)

	for name, value := range gauges {
		metrics = append(metrics, model.Metrics{ID: name, MType: model.Gauge, Value: &value})
	}

	if delta != 0 {
		metrics = append(metrics, model.Metrics{
			ID: pollCountMetric, MType: model.Counter, Delta: &delta,
		})
	}

	return batch{metrics: metrics, delta: delta}
}

func (a *Agent) send(ctx context.Context, b batch) {
	if len(b.metrics) == 0 {
		return
	}

	if err := a.sender.SendBatch(ctx, b.metrics); err != nil {
		a.log.Error("failed to send metrics",
			slog.Int("count", len(b.metrics)), slog.Any("error", err))

		a.collector.AddPollCount(b.delta)
	}
}

// flush отправляет при остановке всё, что накопилось с прошлой отправки.
// Следующего пакета не будет, поэтому неудача здесь означает потерю: в лог
// уходит, сколько опросов PollCount не дошло до сервера.
func (a *Agent) flush(ctx context.Context) {
	b := a.collect()
	if len(b.metrics) == 0 {
		return
	}

	if err := a.sender.SendBatch(ctx, b.metrics); err != nil {
		a.log.Error("failed to send remaining metrics, they are lost",
			slog.Int("count", len(b.metrics)), slog.Int64("poll_count", b.delta),
			slog.Any("error", err))

		// Коллектор по-прежнему знает, сколько опросов не дошло, — на случай,
		// если агент запустят снова.
		a.collector.AddPollCount(b.delta)

		return
	}

	a.log.Info("remaining metrics sent",
		slog.Int("count", len(b.metrics)), slog.Int64("poll_count", b.delta))
}
