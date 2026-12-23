package agent

import (
	"strings"
	"testing"

	"github.com/shirou/gopsutil/v4/cpu"
)

var wantRuntimeGauges = []string{
	"Alloc", "BuckHashSys", "Frees", "GCCPUFraction", "GCSys",
	"HeapAlloc", "HeapIdle", "HeapInuse", "HeapObjects", "HeapReleased",
	"HeapSys", "LastGC", "Lookups", "MCacheInuse", "MCacheSys",
	"MSpanInuse", "MSpanSys", "Mallocs", "NextGC", "NumForcedGC",
	"NumGC", "OtherSys", "PauseTotalNs", "StackInuse", "StackSys",
	"Sys", "TotalAlloc", "RandomValue",
}

var wantSystemGauges = []string{"TotalMemory", "FreeMemory", "CPUutilization1"}

func TestCollectorPollRuntimeCollectsAllGauges(t *testing.T) {
	c := NewCollector()
	c.PollRuntime()

	gauges, _ := c.Take()
	for _, name := range wantRuntimeGauges {
		if _, ok := gauges[name]; !ok {
			t.Errorf("gauge %q not collected", name)
		}
	}
	if len(gauges) != len(wantRuntimeGauges) {
		t.Errorf("collected %d gauges, want %d", len(gauges), len(wantRuntimeGauges))
	}
}

func TestCollectorPollSystemCollectsGauges(t *testing.T) {
	c := NewCollector()
	if err := c.PollSystem(t.Context()); err != nil {
		t.Fatalf("PollSystem: %v", err)
	}

	gauges, _ := c.Take()
	for _, name := range wantSystemGauges {
		if _, ok := gauges[name]; !ok {
			t.Errorf("gauge %q not collected", name)
		}
	}
}

// Метрик CPUutilizationN столько, сколько ядер нашлось во время исполнения,
// и нумеруются они подряд с единицы.
func TestCollectorPollSystemCollectsEveryCPU(t *testing.T) {
	want, err := cpu.CountsWithContext(t.Context(), true)
	if err != nil {
		t.Fatalf("count cpus: %v", err)
	}

	c := NewCollector()
	if err := c.PollSystem(t.Context()); err != nil {
		t.Fatalf("PollSystem: %v", err)
	}

	gauges, _ := c.Take()

	got := 0
	for name := range gauges {
		if strings.HasPrefix(name, "CPUutilization") {
			got++
		}
	}
	if got != want {
		t.Errorf("collected %d CPUutilization gauges, want %d", got, want)
	}

	for core := 1; core <= want; core++ {
		if _, ok := gauges[cpuUtilizationMetric(core)]; !ok {
			t.Errorf("gauge %q not collected", cpuUtilizationMetric(core))
		}
	}
}

// PollCount считает только опросы runtime: метрики ОС его не трогают.
func TestCollectorPollCount(t *testing.T) {
	c := NewCollector()

	const polls = 3
	for range polls {
		c.PollRuntime()
	}
	if err := c.PollSystem(t.Context()); err != nil {
		t.Fatalf("PollSystem: %v", err)
	}

	if _, got := c.Take(); got != (Polls{Count: polls}) {
		t.Errorf("Take() after %d polls = %+v, want a new increment of %d", polls, got, polls)
	}
}

// Take отдаёт приращение целиком: повторный вызов без опросов вернёт ноль.
func TestCollectorTakeResetsPollCount(t *testing.T) {
	c := NewCollector()
	c.PollRuntime()
	c.Take()

	if _, got := c.Take(); got != (Polls{}) {
		t.Errorf("Take() after Take() = %+v, want nothing", got)
	}
}

// Приращение, которое так и не отправляли, складывается с новыми опросами: сервер
// о нём не знает.
func TestCollectorReturnMergesUnsentPolls(t *testing.T) {
	c := NewCollector()
	c.PollRuntime()

	_, polls := c.Take()
	c.Return(polls)
	c.PollRuntime()

	if _, got := c.Take(); got != (Polls{Count: 2}) {
		t.Errorf("Take() = %+v, want 2 polls without a batch id", got)
	}
}

// Отправленные приращения возвращаются такими же, каждое со своим
// идентификатором, и уходят раньше новых опросов.
func TestCollectorReturnKeepsSentPollsApart(t *testing.T) {
	c := NewCollector()

	first := Polls{Count: 2, BatchID: "first"}
	second := Polls{Count: 3, BatchID: "second"}

	c.Return(first)
	c.Return(second)
	c.PollRuntime()

	if got := c.Undelivered(); got != 6 {
		t.Errorf("Undelivered() = %d, want 6", got)
	}

	for _, want := range []Polls{first, second, {Count: 1}, {}} {
		if _, got := c.Take(); got != want {
			t.Errorf("Take() = %+v, want %+v", got, want)
		}
	}

	if got := c.Undelivered(); got != 0 {
		t.Errorf("Undelivered() = %d after everything was taken, want 0", got)
	}
}

func TestCollectorTakeReturnsCopy(t *testing.T) {
	c := NewCollector()
	c.PollRuntime()

	gauges, _ := c.Take()
	gauges["Alloc"] = -1

	if next, _ := c.Take(); next["Alloc"] == -1 {
		t.Error("Take() must return a copy, not the internal map")
	}
}
