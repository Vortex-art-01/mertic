// Package repository содержит хранилища метрик: в памяти и в PostgreSQL.
//
// Оба реализуют один набор методов, поэтому сервер выбирает нужное на старте
// и дальше работает с ним одинаково. Контекст и ошибка в сигнатурах нужны
// хранилищу в базе; MemStorage их не использует, но повторяет форму, чтобы
// хранилища оставались взаимозаменяемыми.
package repository

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/Vortex-art-01/mertic/internal/model"
)

// MemStorage хранит метрики в памяти процесса. Все методы работают под одним
// мьютексом, поэтому хранилище можно использовать из нескольких горутин. Между
// перезапусками сервера метрики сохраняет пакет dump.
type MemStorage struct {
	mu       sync.Mutex
	gauges   map[string]float64
	counters map[string]int64
	batches  appliedBatches
}

// NewMemStorage возвращает пустое хранилище.
func NewMemStorage() *MemStorage {
	return &MemStorage{
		gauges:   make(map[string]float64),
		counters: make(map[string]int64),
	}
}

// SaveGauge записывает значение gauge, заменяя прежнее.
func (s *MemStorage) SaveGauge(_ context.Context, name string, value float64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gauges[name] = value
	return nil
}

// AddCounter прибавляет value к счётчику name. Счётчик, которого ещё нет,
// начинается с нуля.
func (s *MemStorage) AddCounter(_ context.Context, name string, value int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.counters[name] += value
	return nil
}

// SetCounter записывает абсолютное значение счётчика — в отличие от
// AddCounter, который накапливает приращения. Нужен при восстановлении
// из дампа, где лежит уже накопленная сумма.
func (s *MemStorage) SetCounter(_ context.Context, name string, value int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.counters[name] = value
	return nil
}

// SaveBatch применяет весь пакет метрик под одной блокировкой: параллельные
// запросы видят хранилище либо до пакета, либо после него целиком.
//
// Идентификатор пакета id хранилище помнит час (см. пакет batchid). Если пакет с
// таким идентификатором уже сохранён, приращения из нового не прибавляются, а
// gauge записываются как обычно. Пустой id — пакет без идентификатора, и
// приращения из него прибавляются всегда.
//
// Повторяющиеся имена внутри пакета обрабатываются так же, как отдельные
// запросы: у gauge остаётся последнее значение, приращения counter
// складываются. Метрики без значения и неизвестных типов пропускаются:
// проверять пакет — забота хендлера.
func (s *MemStorage) SaveBatch(_ context.Context, id string, metrics []model.Metrics) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	repeated := false

	if id != "" {
		now := time.Now()

		repeated = !s.batches.add(id, now)
		s.batches.expire(now)
	}

	for _, m := range metrics {
		switch m.MType {
		case model.Gauge:
			if m.Value != nil {
				s.gauges[m.ID] = *m.Value
			}
		case model.Counter:
			if m.Delta != nil && !repeated {
				s.counters[m.ID] += *m.Delta
			}
		}
	}

	return nil
}

// GetGauge возвращает значение gauge и признак, есть ли такая метрика.
func (s *MemStorage) GetGauge(_ context.Context, name string) (float64, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.gauges[name]
	return v, ok, nil
}

// GetCounter возвращает накопленное значение счётчика и признак, есть ли такая
// метрика.
func (s *MemStorage) GetCounter(_ context.Context, name string) (int64, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.counters[name]
	return v, ok, nil
}

// Gauges возвращает копию всех gauge: менять её можно, хранилище это не затронет.
func (s *MemStorage) Gauges(_ context.Context) (map[string]float64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.gauges), nil
}

// Counters возвращает копию всех счётчиков: менять её можно, хранилище это не
// затронет.
func (s *MemStorage) Counters(_ context.Context) (map[string]int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.counters), nil
}

// Snapshot возвращает копию всего хранилища, снятую под одной блокировкой.
// Приращения пакета и его идентификатор попадают в неё только вместе: иначе
// после восстановления из дампа повтор пакета прибавился бы второй раз или не
// прибавился бы вовсе.
func (s *MemStorage) Snapshot(_ context.Context) (model.Snapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.batches.expire(time.Now())

	return model.Snapshot{
		Gauges:   maps.Clone(s.gauges),
		Counters: maps.Clone(s.counters),
		Batches:  slices.Clone(s.batches.queue),
	}, nil
}

// RestoreBatch запоминает идентификатор пакета, приращения которого уже вошли в
// счётчики. Нужен при восстановлении из дампа, пакеты передаются от старых к
// новым.
func (s *MemStorage) RestoreBatch(_ context.Context, batch model.AppliedBatch) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Время в дампе может оказаться в будущем, если часы с тех пор перевели
	// назад. Тогда идентификатор и все, что за ним в очереди, не устарели бы
	// вовремя.
	if now := time.Now(); batch.AppliedAt.After(now) {
		batch.AppliedAt = now
	}

	s.batches.add(batch.ID, batch.AppliedAt)

	return nil
}
