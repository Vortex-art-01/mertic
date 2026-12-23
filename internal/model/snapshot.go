package model

import "time"

// Snapshot — содержимое хранилища метрик на один момент времени. По нему пишется
// файл дампа.
type Snapshot struct {
	Gauges   map[string]float64
	Counters map[string]int64

	// Batches — недавние пакеты, приращения которых уже вошли в Counters, от
	// старых к новым.
	Batches []AppliedBatch
}

// AppliedBatch — пакет метрик, приращения которого уже прибавлены к счётчикам.
type AppliedBatch struct {
	// ID — идентификатор пакета (см. пакет batchid).
	ID string

	// AppliedAt — когда пакет сохранён.
	AppliedAt time.Time
}
