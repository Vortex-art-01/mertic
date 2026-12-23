package repository

import (
	"time"

	"github.com/Vortex-art-01/mertic/internal/model"
)

// batchRetention — сколько хранилища помнят идентификаторы сохранённых пакетов.
// Повтор обычно приходит через секунды: в следующей попытке или в следующем
// отчёте агента. Час — запас на перезапуск сервера и перебои в сети. Хранить
// идентификаторы дольше накладно: каждый пакет добавляет по одному, и дамп
// растёт вместе с ними.
const batchRetention = time.Hour

// appliedBatches помнит идентификаторы пакетов, приращения которых уже прибавлены
// к счётчикам. От одновременного доступа его защищает владелец.
type appliedBatches struct {
	ids   map[string]struct{}
	queue []model.AppliedBatch // от старых к новым
}

// add запоминает идентификатор id пакета, сохранённого в момент at. Если такой
// уже есть, add возвращает false: пакет пришёл повторно.
func (b *appliedBatches) add(id string, at time.Time) bool {
	if _, ok := b.ids[id]; ok {
		return false
	}

	if b.ids == nil {
		b.ids = make(map[string]struct{})
	}

	b.ids[id] = struct{}{}
	b.queue = append(b.queue, model.AppliedBatch{ID: id, AppliedAt: at})

	return true
}

// expire забывает идентификаторы, которым к моменту now больше batchRetention.
func (b *appliedBatches) expire(now time.Time) {
	expired := 0

	for _, batch := range b.queue {
		if now.Sub(batch.AppliedAt) <= batchRetention {
			break
		}

		delete(b.ids, batch.ID)
		expired++
	}

	// Массив под очередью ещё послужит, а строки в его начале уже не нужны.
	clear(b.queue[:expired])
	b.queue = b.queue[expired:]
}
