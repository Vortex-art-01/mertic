// Package agent собирает метрики рантайма Go и системы и отправляет их на сервер.
//
// [Collector] накапливает метрики между отправками, [Client] отправляет пакет на
// POST /updates/, а [GRPCClient] — вызовом UpdateMetrics по gRPC. [Agent]
// запускает их по расписанию: опрашивает источники каждые pollInterval, раз в
// reportInterval собирает пакет и передаёт его воркерам, число которых
// ограничивает одновременные запросы к серверу. При остановке агент дожидается
// начатых отправок и отправляет остаток последним пакетом.
//
// # Гарантия доставки
//
// Пакет доставляется хотя бы один раз (at-least-once): агент повторяет его, пока
// сервер не ответит, что принял. Сервер мог принять пакет и раньше, но ответ
// потерялся, поэтому повтор не должен ничего менять. Для gauge это так само по
// себе, а приращение PollCount повторяется с тем же идентификатором пакета, и
// сервер прибавляет его один раз (см. пакет batchid). Идентификатор один и у
// повторов внутри отправки, и у более поздних отчётов, если она не удалась.
//
// Гарантия действует, пока агент работает: неподтверждённые приращения он хранит
// в памяти. Есть у неё и предел на стороне сервера: он помнит идентификатор час.
package agent

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/Vortex-art-01/mertic/internal/batchid"
	"github.com/Vortex-art-01/mertic/internal/model"
)

// shutdownTimeout — сколько после остановки агент ждёт начатые отправки и
// последний пакет. Десяти секунд хватает, чтобы одна отправка прошла все
// повторы с паузами 1s, 3s и 5s.
const shutdownTimeout = 10 * time.Second

// MetricsSender отправляет пакет метрик на сервер. Его реализуют [Client] и
// [GRPCClient].
//
// Вместе с пакетом SendBatch передаёт его идентификатор id. Приращения счётчиков
// из пакетов с одним идентификатором сервер прибавляет один раз, поэтому
// неудавшуюся отправку можно повторить с тем же id, даже если на самом деле она
// дошла. Пустой id — без идентификатора: каждый повтор прибавится заново.
type MetricsSender interface {
	SendBatch(ctx context.Context, id string, metrics []model.Metrics) error
}

var _ MetricsSender = (*Client)(nil)

// batch — пакет метрик. Приращение PollCount лежит в нём дважды: метрикой в
// metrics и в polls, чтобы вернуть его в коллектор, если отправка не удастся.
type batch struct {
	metrics []model.Metrics
	polls   Polls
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
// удалось отправить, приращение PollCount не теряется: оно уйдёт с одним из
// следующих пакетов под тем же идентификатором. Новые опросы с ним не
// складываются и уходят отдельно.
//
// Отмена ctx останавливает агент штатно: опрос и отчёты прекращаются, а
// начатые отправки продолжаются — отмена их не прерывает. Когда они
// закончатся, агент последним пакетом отправляет всё, что накопилось с
// прошлой отправки: свежие значения и приращение PollCount. Приращения из
// неудавшихся отправок уходят перед ним, каждое своим пакетом. На всё это у
// агента десять секунд; что не успело уйти, теряется, оставляя запись в логе.
// Run возвращается, когда остановятся все горутины агента.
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

	// Остаток уходит после всех начатых отправок: так свежие значения gauge не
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
				a.collector.Return(b.polls)
				return
			}
		case <-ctx.Done():
			return
		}
	}
}

func (a *Agent) collect() batch {
	gauges, polls := a.collector.Take()

	metrics := make([]model.Metrics, 0, len(gauges)+1)

	for name, value := range gauges {
		metrics = append(metrics, model.Metrics{ID: name, MType: model.Gauge, Value: &value})
	}

	if polls.Count != 0 {
		metrics = append(metrics, model.Metrics{
			ID: pollCountMetric, MType: model.Counter, Delta: &polls.Count,
		})
	}

	return batch{metrics: metrics, polls: polls}
}

func (a *Agent) send(ctx context.Context, b batch) {
	if len(b.metrics) == 0 {
		return
	}

	if err := a.deliver(ctx, b); err != nil {
		a.log.Error("failed to send metrics",
			slog.Int("count", len(b.metrics)), slog.Any("error", err))
	}
}

// deliver отправляет пакет. Если отправка не удалась, приращение PollCount
// возвращается в коллектор вместе с идентификатором, под которым сервер мог его
// принять, и один из следующих пакетов повторит его под тем же.
func (a *Agent) deliver(ctx context.Context, b batch) error {
	// Приращение получает идентификатор перед первой отправкой, а не раньше: пока
	// его не отправляли, сервер о нём не знает, и его можно сложить с новыми
	// опросами. Без приращения идентификатор не нужен: gauge не накапливаются.
	if b.polls.BatchID == "" && b.polls.Count != 0 {
		b.polls.BatchID = batchid.New()
	}

	if err := a.sender.SendBatch(ctx, b.polls.BatchID, b.metrics); err != nil {
		a.collector.Return(b.polls)
		return err
	}

	return nil
}

// flush отправляет при остановке всё, что накопилось с прошлой отправки. Обычно
// это один пакет, но у каждого приращения из неудавшихся отправок свой
// идентификатор, поэтому они уходят отдельными. Следующих отчётов не будет, и
// неудача здесь означает потерю: в лог уходит, сколько опросов PollCount сервер
// так и не подтвердил.
func (a *Agent) flush(ctx context.Context) {
	for {
		b := a.collect()
		if len(b.metrics) == 0 {
			return
		}

		if err := a.deliver(ctx, b); err != nil {
			a.log.Error("failed to send remaining metrics, they are lost",
				slog.Int("count", len(b.metrics)), slog.Int64("poll_count", a.collector.Undelivered()),
				slog.Any("error", err))

			return
		}

		a.log.Info("remaining metrics sent",
			slog.Int("count", len(b.metrics)), slog.Int64("poll_count", b.polls.Count))

		if a.collector.Undelivered() == 0 {
			return
		}
	}
}
