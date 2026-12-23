// Package dump сохраняет значения метрик в файл и восстанавливает их
// при старте сервера.
//
// Файл — массив JSON. Кроме метрик в нём лежат идентификаторы недавних пакетов
// (см. пакет batchid), чтобы сервер узнал повтор и после перезапуска:
//
//	[
//	  {"id":"Alloc","type":"gauge","value":1024.5},
//	  {"id":"PollCount","type":"counter","delta":5},
//	  {"id":"4QHZ7K2M5XWJ3N6T4R5VBCDFGA","type":"batch","applied_at":"2026-12-23T12:00:00Z"}
//	]
package dump

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/Vortex-art-01/mertic/internal/model"
)

// batchType — тип записи с идентификатором пакета. Остальные записи — метрики.
const batchType = "batch"

// record — запись дампа: метрика или идентификатор пакета, приращения которого
// уже вошли в счётчики.
type record struct {
	model.Metrics

	// AppliedAt — когда сохранён пакет, а у метрики nil. Указатель, а не omitzero:
	// тот копировал бы время в кучу у каждой записи.
	AppliedAt *time.Time `json:"applied_at,omitempty"`
}

// File — файл дампа: в него сохраняются все метрики хранилища, из него они
// восстанавливаются при старте. Запись атомарная: дамп пишется во временный файл
// рядом и затем заменяет прежний, так что оборванная запись не портит
// предыдущий дамп. Создаётся функцией [Attach].
type File struct {
	mu      sync.Mutex
	path    string
	storage Storage
	l       *slog.Logger

	// stop и stopped задаёт start, если дамп пишется в фоне: stop
	// останавливает запись, а stopped закрывается, когда она остановилась.
	stop    context.CancelFunc
	stopped chan struct{}
}

// newFile создаёт дамп и, если попросили, сразу восстанавливает из него
// метрики: отдельного шага инициализации у файла нет.
func newFile(ctx context.Context, path string, storage Storage, restore bool, l *slog.Logger) *File {
	f := &File{path: path, storage: storage, l: l}

	if restore {
		if err := f.load(ctx); err != nil {
			l.Warn("failed to restore metrics", slog.Any("error", err))
		}
	}

	return f
}

// start пишет дамп в фоне раз в interval, пока не отменён ctx или не вызван Close.
func (f *File) start(ctx context.Context, interval time.Duration) {
	ctx, f.stop = context.WithCancel(ctx)
	f.stopped = make(chan struct{})

	go func() {
		defer close(f.stopped)

		f.run(ctx, interval)
	}()
}

// Close останавливает фоновую запись, дожидается её и дописывает последний
// дамп. Так последняя запись не пересекается с фоновой, а та не оборвётся на
// выходе из процесса, оставив рядом с дампом временный файл. Контекст сервера к
// этому моменту уже отменён, поэтому последняя запись идёт с чистым.
func (f *File) Close() error {
	if f.stop != nil {
		f.stop()
		<-f.stopped
	}

	return f.save(context.Background())
}

func (f *File) save(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	records, err := f.snapshot(ctx)
	if err != nil {
		return err
	}

	data, err := json.MarshalIndent(records, "", "  ")
	if err != nil {
		return fmt.Errorf("encode metrics: %w", err)
	}

	dir := filepath.Dir(f.path)
	if err = os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create directory %s: %w", dir, err)
	}

	tmp, err := os.CreateTemp(dir, filepath.Base(f.path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file for %s: %w", f.path, err)
	}

	defer os.Remove(tmp.Name())

	if err := writeAndClose(tmp, data); err != nil {
		return fmt.Errorf("write %s: %w", tmp.Name(), err)
	}

	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		return fmt.Errorf("chmod %s: %w", tmp.Name(), err)
	}

	if err := os.Rename(tmp.Name(), f.path); err != nil {
		return fmt.Errorf("replace %s: %w", f.path, err)
	}

	return nil
}

func writeAndClose(file *os.File, data []byte) error {
	if _, err := file.Write(data); err != nil {
		file.Close()
		return err
	}

	if err := file.Sync(); err != nil {
		file.Close()
		return err
	}

	return file.Close()
}

func (f *File) load(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	data, err := os.ReadFile(f.path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		f.l.Info("dump file not found, starting with empty storage",
			slog.String("file", f.path))
		return nil
	case err != nil:
		return fmt.Errorf("read %s: %w", f.path, err)
	case len(data) == 0:
		return nil
	}

	var records []record
	if err := json.Unmarshal(data, &records); err != nil {
		return fmt.Errorf("decode %s: %w", f.path, err)
	}

	batches := 0

	for _, r := range records {
		var err error

		switch r.MType {
		case model.Gauge:
			if r.Value != nil {
				err = f.storage.SaveGauge(ctx, r.ID, *r.Value)
			}
		case model.Counter:
			if r.Delta != nil {
				err = f.storage.SetCounter(ctx, r.ID, *r.Delta)
			}
		case batchType:
			batches++
			if r.AppliedAt != nil {
				err = f.storage.RestoreBatch(ctx, model.AppliedBatch{ID: r.ID, AppliedAt: *r.AppliedAt})
			}
		default:
			f.l.Warn("skipping metric of unknown type",
				slog.String("metric", r.ID), slog.String("type", r.MType))
		}

		if err != nil {
			return fmt.Errorf("restore %s: %w", r.ID, err)
		}
	}

	f.l.Info("metrics restored",
		slog.String("file", f.path), slog.Int("count", len(records)-batches), slog.Int("batches", batches))

	return nil
}

func (f *File) run(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			if err := f.save(ctx); err != nil {
				f.l.Error("failed to save metrics", slog.Any("error", err))
			}
		case <-ctx.Done():
			return
		}
	}
}

func (f *File) snapshot(ctx context.Context) ([]record, error) {
	s, err := f.storage.Snapshot(ctx)
	if err != nil {
		return nil, err
	}

	records := make([]record, 0, len(s.Gauges)+len(s.Counters)+len(s.Batches))

	values := make([]float64, 0, len(s.Gauges))
	deltas := make([]int64, 0, len(s.Counters))
	times := make([]time.Time, 0, len(s.Batches))

	for _, name := range slices.Sorted(maps.Keys(s.Gauges)) {
		values = append(values, s.Gauges[name])
		records = append(records, record{
			Metrics: model.Metrics{ID: name, MType: model.Gauge, Value: &values[len(values)-1]},
		})
	}
	for _, name := range slices.Sorted(maps.Keys(s.Counters)) {
		deltas = append(deltas, s.Counters[name])
		records = append(records, record{
			Metrics: model.Metrics{ID: name, MType: model.Counter, Delta: &deltas[len(deltas)-1]},
		})
	}
	for _, batch := range s.Batches {
		// Доли секунды и часовой пояс только удлинили бы дамп.
		times = append(times, batch.AppliedAt.UTC().Truncate(time.Second))
		records = append(records, record{
			Metrics:   model.Metrics{ID: batch.ID, MType: batchType},
			AppliedAt: &times[len(times)-1],
		})
	}

	return records, nil
}
