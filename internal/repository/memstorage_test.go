package repository_test

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Vortex-art-01/mertic/internal/model"
	"github.com/Vortex-art-01/mertic/internal/repository"
)

// batchStorage — часть хранилища, которой хватает проверке повторов. Она одна на
// оба хранилища: сервер не знает, с каким из них работает.
type batchStorage interface {
	SaveBatch(ctx context.Context, id string, metrics []model.Metrics) error
	GetGauge(ctx context.Context, name string) (float64, bool, error)
	GetCounter(ctx context.Context, name string) (int64, bool, error)
}

// saveBatch сохраняет пакет из одного gauge и одного приращения счётчика.
func saveBatch(t *testing.T, storage batchStorage, id, gauge string, value float64, counter string, delta int64) {
	t.Helper()

	err := storage.SaveBatch(t.Context(), id, []model.Metrics{
		{ID: gauge, MType: model.Gauge, Value: &value},
		{ID: counter, MType: model.Counter, Delta: &delta},
	})
	if err != nil {
		t.Fatalf("SaveBatch(%q) error = %v", id, err)
	}
}

// checkCounter проверяет накопленное значение счётчика name.
func checkCounter(t *testing.T, storage batchStorage, name string, want int64) {
	t.Helper()

	got, _, err := storage.GetCounter(t.Context(), name)
	if err != nil {
		t.Fatalf("GetCounter() error = %v", err)
	}
	if got != want {
		t.Errorf("counter %s = %d, want %d", name, got, want)
	}
}

// checkRepeatedBatches проверяет, что приращения из пакетов с одним
// идентификатором прибавляются один раз, а gauge записываются всегда: агент
// повторяет приращение вместе со свежими значениями. first и second —
// идентификаторы, которых хранилище ещё не видело.
func checkRepeatedBatches(t *testing.T, storage batchStorage, gauge, counter, first, second string) {
	t.Helper()

	steps := []struct {
		id          string
		value       float64
		delta       int64
		wantCounter int64
	}{
		{id: first, value: 1, delta: 3, wantCounter: 3},
		{id: first, value: 2, delta: 3, wantCounter: 3},
		{id: second, value: 3, delta: 4, wantCounter: 7},
		// Повтор может прийти и после других пакетов.
		{id: first, value: 4, delta: 3, wantCounter: 7},
		// Без идентификатора повтор не отличить от нового пакета.
		{id: "", value: 5, delta: 1, wantCounter: 8},
		{id: "", value: 6, delta: 1, wantCounter: 9},
	}

	for _, step := range steps {
		saveBatch(t, storage, step.id, gauge, step.value, counter, step.delta)
		checkCounter(t, storage, counter, step.wantCounter)

		if got, _, err := storage.GetGauge(t.Context(), gauge); err != nil || got != step.value {
			t.Errorf("gauge %s = %v, %v; want %v", gauge, got, err, step.value)
		}
	}
}

func TestMemStorageSaveBatch(t *testing.T) {
	storage := repository.NewMemStorage()

	if err := storage.AddCounter(t.Context(), "PollCount", 2); err != nil {
		t.Fatalf("AddCounter() error = %v", err)
	}

	value, delta := 42.5, int64(3)
	batch := []model.Metrics{
		{ID: "Alloc", MType: model.Gauge, Value: &value},
		{ID: "PollCount", MType: model.Counter, Delta: &delta},
	}

	if err := storage.SaveBatch(t.Context(), "", batch); err != nil {
		t.Fatalf("SaveBatch() error = %v", err)
	}

	if got, ok, err := storage.GetGauge(t.Context(), "Alloc"); err != nil || !ok || got != value {
		t.Errorf("gauge Alloc = %v, %v, %v; want %v, true, nil", got, ok, err, value)
	}
	// Приращение складывается с уже накопленным: 2 + 3.
	if got, ok, err := storage.GetCounter(t.Context(), "PollCount"); err != nil || !ok || got != 5 {
		t.Errorf("counter PollCount = %v, %v, %v; want 5, true, nil", got, ok, err)
	}
}

// Повторы внутри пакета обрабатываются так же, как отдельные запросы.
func TestMemStorageSaveBatchWithRepeatedNames(t *testing.T) {
	storage := repository.NewMemStorage()

	first, last := 1.5, 2.25
	one, two := int64(4), int64(6)
	batch := []model.Metrics{
		{ID: "Alloc", MType: model.Gauge, Value: &first},
		{ID: "PollCount", MType: model.Counter, Delta: &one},
		{ID: "Alloc", MType: model.Gauge, Value: &last},
		{ID: "PollCount", MType: model.Counter, Delta: &two},
	}

	if err := storage.SaveBatch(t.Context(), "", batch); err != nil {
		t.Fatalf("SaveBatch() error = %v", err)
	}

	if got, _, _ := storage.GetGauge(t.Context(), "Alloc"); got != last {
		t.Errorf("gauge Alloc = %v, want %v", got, last)
	}
	if got, _, _ := storage.GetCounter(t.Context(), "PollCount"); got != 10 {
		t.Errorf("counter PollCount = %v, want 10", got)
	}
}

// Параллельные пакеты не должны терять приращения: под -race тест ловит и
// гонку, и потерянные обновления.
func TestMemStorageSaveBatchConcurrently(t *testing.T) {
	const (
		writers = 16
		batches = 32
	)

	storage := repository.NewMemStorage()

	var wg sync.WaitGroup
	for range writers {
		wg.Go(func() {
			for range batches {
				value, delta := 1.0, int64(1)
				err := storage.SaveBatch(t.Context(), "", []model.Metrics{
					{ID: "Alloc", MType: model.Gauge, Value: &value},
					{ID: "PollCount", MType: model.Counter, Delta: &delta},
				})
				if err != nil {
					t.Errorf("SaveBatch() error = %v", err)
					return
				}
			}
		})
	}
	wg.Wait()

	if got, _, _ := storage.GetCounter(t.Context(), "PollCount"); got != writers*batches {
		t.Errorf("counter PollCount = %v, want %d", got, writers*batches)
	}
}

func TestMemStorageSaveBatchSkipsRepeatedIncrements(t *testing.T) {
	checkRepeatedBatches(t, repository.NewMemStorage(), "Alloc", "PollCount", "first", "second")
}

// Если агент не дождался ответа, повтор может прийти, пока сервер ещё сохраняет
// сам пакет. Из одновременных повторов прибавляется один.
func TestMemStorageSaveBatchConcurrentRepeats(t *testing.T) {
	const (
		senders = 16
		batches = 32
	)

	storage := repository.NewMemStorage()

	var wg sync.WaitGroup
	for range senders {
		wg.Go(func() {
			for i := range batches {
				delta := int64(1)
				err := storage.SaveBatch(t.Context(), fmt.Sprintf("batch-%d", i), []model.Metrics{
					{ID: "PollCount", MType: model.Counter, Delta: &delta},
				})
				if err != nil {
					t.Errorf("SaveBatch() error = %v", err)
					return
				}
			}
		})
	}
	wg.Wait()

	checkCounter(t, storage, "PollCount", batches)
}

// batchIDs — идентификаторы пакетов из снимка хранилища.
func batchIDs(t *testing.T, storage *repository.MemStorage) []string {
	t.Helper()

	snapshot, err := storage.Snapshot(t.Context())
	if err != nil {
		t.Fatalf("Snapshot() error = %v", err)
	}

	var ids []string
	for _, batch := range snapshot.Batches {
		ids = append(ids, batch.ID)
	}

	return ids
}

// Идентификатор хранится час с сохранения пакета, повторы его не продлевают.
// Потом хранилище его забывает, иначе память и дамп росли бы без предела.
func TestMemStorageForgetsBatchAfterHour(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		storage := repository.NewMemStorage()

		save := func(id string, wantCounter int64) {
			t.Helper()
			saveBatch(t, storage, id, "Alloc", 1, "PollCount", 1)
			checkCounter(t, storage, "PollCount", wantCounter)
		}

		save("old", 1)
		time.Sleep(30 * time.Minute)
		save("recent", 2)

		before, err := storage.Snapshot(t.Context())
		if err != nil {
			t.Fatalf("Snapshot() error = %v", err)
		}

		// Ровно через час хранилище ещё помнит пакет.
		time.Sleep(30 * time.Minute)
		if got, want := batchIDs(t, storage), []string{"old", "recent"}; !slices.Equal(got, want) {
			t.Errorf("batches at an hour = %q, want %q", got, want)
		}
		save("old", 2)

		time.Sleep(time.Second)
		if got, want := batchIDs(t, storage), []string{"recent"}; !slices.Equal(got, want) {
			t.Errorf("batches after an hour = %q, want %q", got, want)
		}

		save("new", 3)
		save("recent", 3)
		save("old", 4)

		if got, want := batchIDs(t, storage), []string{"recent", "new", "old"}; !slices.Equal(got, want) {
			t.Errorf("batches = %q, want %q", got, want)
		}

		// Снимок — копия, и то, что хранилище забыло, в нём осталось.
		if len(before.Batches) != 2 || before.Batches[0].ID != "old" || before.Batches[1].ID != "recent" {
			t.Errorf("earlier snapshot has changed: %+v", before.Batches)
		}
	})
}

// Идентификатор из дампа защищает от повтора так же, как сохранённый без
// перезапуска, и не дольше. Время из будущего появляется в дампе, если часы
// сервера перевели назад, и держать идентификатор до него не нужно.
func TestMemStorageRestoreBatch(t *testing.T) {
	for name, age := range map[string]time.Duration{
		"недавний пакет":      time.Minute,
		"время из будущего":   -24 * time.Hour,
		"пакет старше часа":   2 * time.Hour,
		"сохранён только что": 0,
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				storage := repository.NewMemStorage()

				err := storage.RestoreBatch(t.Context(), model.AppliedBatch{ID: "restored", AppliedAt: time.Now().Add(-age)})
				if err != nil {
					t.Fatalf("RestoreBatch() error = %v", err)
				}

				// Первый пакет после перезапуска — повтор последнего до него.
				saveBatch(t, storage, "restored", "Alloc", 1, "PollCount", 5)
				checkCounter(t, storage, "PollCount", 0)

				time.Sleep(time.Hour + time.Second)
				saveBatch(t, storage, "new", "Alloc", 1, "PollCount", 1)

				if got, want := batchIDs(t, storage), []string{"new"}; !slices.Equal(got, want) {
					t.Errorf("batches after an hour = %q, want %q", got, want)
				}
			})
		})
	}
}

// Приращение и идентификатор пакета попадают в снимок только вместе, даже если
// его делают посреди записи. В каждом пакете приращение равно единице, поэтому
// сумма всегда совпадает с числом идентификаторов.
func TestMemStorageSnapshotIsConsistent(t *testing.T) {
	const batches = 2000

	storage := repository.NewMemStorage()

	done := make(chan struct{})
	go func() {
		defer close(done)

		for i := range batches {
			delta := int64(1)
			_ = storage.SaveBatch(context.Background(), fmt.Sprintf("batch-%d", i), []model.Metrics{
				{ID: "PollCount", MType: model.Counter, Delta: &delta},
			})
		}
	}()

	check := func() {
		t.Helper()

		snapshot, err := storage.Snapshot(t.Context())
		if err != nil {
			t.Fatalf("Snapshot() error = %v", err)
		}
		if got, want := snapshot.Counters["PollCount"], int64(len(snapshot.Batches)); got != want {
			t.Fatalf("snapshot has PollCount = %d and %d batches, want equal numbers", got, want)
		}
	}

	for {
		check()

		select {
		case <-done:
			check()
			checkCounter(t, storage, "PollCount", batches)

			return
		default:
		}
	}
}
