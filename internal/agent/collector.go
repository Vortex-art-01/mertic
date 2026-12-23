package agent

import (
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"runtime"
	"slices"
	"strconv"
	"sync"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/mem"
)

const pollCountMetric = "PollCount"

// Polls — приращение PollCount, которое уходит на сервер одним пакетом.
type Polls struct {
	// Count — сколько опросов в приращении.
	Count int64

	// BatchID — идентификатор пакета, с которым приращение уже отправляли; пустой,
	// если отправок ещё не было. Неудачная отправка могла и дойти до сервера,
	// просто без ответа. Поэтому приращение повторяют с тем же идентификатором и
	// в том же размере: по нему сервер узнает повтор.
	BatchID string
}

// Collector накапливает метрики между отправками: последние значения gauge и
// число опросов, о которых сервер ещё не знает, — PollCount. Методы можно
// вызывать из нескольких горутин.
type Collector struct {
	mu     sync.Mutex
	gauges map[string]float64

	// pollCount — опросы, которые ещё не отправляли.
	pollCount int64

	// unconfirmed — приращения, которые отправляли, но сервер не подтвердил.
	unconfirmed []Polls
}

// NewCollector возвращает пустой Collector.
func NewCollector() *Collector {
	return &Collector{
		gauges: make(map[string]float64),
	}
}

// PollRuntime снимает 27 метрик runtime.MemStats и случайное число RandomValue и
// увеличивает PollCount на единицу.
func (c *Collector) PollRuntime() {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)

	c.mu.Lock()
	defer c.mu.Unlock()

	c.gauges["Alloc"] = float64(ms.Alloc)
	c.gauges["BuckHashSys"] = float64(ms.BuckHashSys)
	c.gauges["Frees"] = float64(ms.Frees)
	c.gauges["GCCPUFraction"] = ms.GCCPUFraction
	c.gauges["GCSys"] = float64(ms.GCSys)
	c.gauges["HeapAlloc"] = float64(ms.HeapAlloc)
	c.gauges["HeapIdle"] = float64(ms.HeapIdle)
	c.gauges["HeapInuse"] = float64(ms.HeapInuse)
	c.gauges["HeapObjects"] = float64(ms.HeapObjects)
	c.gauges["HeapReleased"] = float64(ms.HeapReleased)
	c.gauges["HeapSys"] = float64(ms.HeapSys)
	c.gauges["LastGC"] = float64(ms.LastGC)
	c.gauges["Lookups"] = float64(ms.Lookups)
	c.gauges["MCacheInuse"] = float64(ms.MCacheInuse)
	c.gauges["MCacheSys"] = float64(ms.MCacheSys)
	c.gauges["MSpanInuse"] = float64(ms.MSpanInuse)
	c.gauges["MSpanSys"] = float64(ms.MSpanSys)
	c.gauges["Mallocs"] = float64(ms.Mallocs)
	c.gauges["NextGC"] = float64(ms.NextGC)
	c.gauges["NumForcedGC"] = float64(ms.NumForcedGC)
	c.gauges["NumGC"] = float64(ms.NumGC)
	c.gauges["OtherSys"] = float64(ms.OtherSys)
	c.gauges["PauseTotalNs"] = float64(ms.PauseTotalNs)
	c.gauges["StackInuse"] = float64(ms.StackInuse)
	c.gauges["StackSys"] = float64(ms.StackSys)
	c.gauges["Sys"] = float64(ms.Sys)
	c.gauges["TotalAlloc"] = float64(ms.TotalAlloc)
	c.gauges["RandomValue"] = rand.Float64()

	c.pollCount++
}

// PollSystem снимает системные метрики через gopsutil: TotalMemory, FreeMemory и
// загрузку каждого ядра CPU в процентах — CPUutilization1, CPUutilization2 и так
// далее. PollCount не меняется.
func (c *Collector) PollSystem(ctx context.Context) error {
	memory, err := mem.VirtualMemoryWithContext(ctx)
	if err != nil {
		return fmt.Errorf("read virtual memory: %w", err)
	}

	utilization, err := cpu.PercentWithContext(ctx, 0, true)
	if err != nil {
		return fmt.Errorf("read cpu utilization: %w", err)
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	c.gauges["TotalMemory"] = float64(memory.Total)
	c.gauges["FreeMemory"] = float64(memory.Free)

	for i, percent := range utilization {
		c.gauges[cpuUtilizationMetric(i+1)] = percent
	}

	return nil
}

func cpuUtilizationMetric(core int) string {
	return "CPUutilization" + strconv.Itoa(core)
}

// Take возвращает копию собранных gauge и приращение PollCount для очередного
// пакета. Сами gauge остаются: до следующего опроса они уходят на сервер с
// прежними значениями.
//
// Сначала Take отдаёт приращения, которые сервер не подтвердил, — по одному за
// вызов и такими же, какими их отправляли. Новые опросы копятся, пока такие
// приращения не закончатся. Поэтому, сколько бы сервер ни был недоступен, с
// каждым отчётом неподтверждённых приращений не прибавляется: их число зависит
// только от того, сколько отправок идёт одновременно.
func (c *Collector) Take() (map[string]float64, Polls) {
	c.mu.Lock()
	defer c.mu.Unlock()

	gauges := make(map[string]float64, len(c.gauges))
	maps.Copy(gauges, c.gauges)

	if len(c.unconfirmed) > 0 {
		polls := c.unconfirmed[0]
		c.unconfirmed = slices.Delete(c.unconfirmed, 0, 1)

		return gauges, polls
	}

	polls := Polls{Count: c.pollCount}
	c.pollCount = 0

	return gauges, polls
}

// Return возвращает приращение, полученное из Take, если сервер его не
// подтвердил. Приращение, которое так и не отправляли, складывается с новыми
// опросами, а отправленное остаётся отдельным, со своим идентификатором.
func (c *Collector) Return(polls Polls) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if polls.BatchID == "" {
		c.pollCount += polls.Count
		return
	}

	c.unconfirmed = append(c.unconfirmed, polls)
}

// Undelivered возвращает число опросов, которых сервер ещё не подтвердил:
// и новых, и из неудавшихся отправок. Приращения в пакетах, которые прямо сейчас
// отправляются, в него не входят.
func (c *Collector) Undelivered() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()

	total := c.pollCount
	for _, polls := range c.unconfirmed {
		total += polls.Count
	}

	return total
}
