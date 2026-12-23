package dump

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Vortex-art-01/mertic/internal/model"
	"github.com/Vortex-art-01/mertic/internal/repository"
)

// Ошибки MemStorage в тестах игнорируются: хранилище в памяти их не
// возвращает, а context и error есть в сигнатурах ради хранилища в базе.

func newTestFile(t *testing.T, path string, restore bool) (*File, *repository.MemStorage) {
	t.Helper()

	repo := repository.NewMemStorage()
	return newFile(t.Context(), path, repo, restore, slog.New(slog.DiscardHandler)), repo
}

func TestSaveAndLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics-db.json")

	saver, source := newTestFile(t, path, false)
	_ = source.SaveGauge(t.Context(), "Alloc", 123.45)
	_ = source.AddCounter(t.Context(), "PollCount", 42)

	if err := saver.save(t.Context()); err != nil {
		t.Fatalf("save() error = %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("failed to read dump: %v", err)
	}

	var metrics []model.Metrics
	if err := json.Unmarshal(data, &metrics); err != nil {
		t.Fatalf("dump is not valid json: %v\n%s", err, data)
	}
	if len(metrics) != 2 {
		t.Fatalf("dump has %d metrics, want 2:\n%s", len(metrics), data)
	}

	_, restored := newTestFile(t, path, true)

	if v, ok, _ := restored.GetGauge(t.Context(), "Alloc"); !ok || v != 123.45 {
		t.Errorf("gauge Alloc = %v, %v; want 123.45, true", v, ok)
	}
	if v, ok, _ := restored.GetCounter(t.Context(), "PollCount"); !ok || v != 42 {
		t.Errorf("counter PollCount = %v, %v; want 42, true", v, ok)
	}
}

// Формат файла — тот, что описан в документации пакета: по нему дамп читают и
// старые версии сервера, и люди. У метрик нет полей пакета, у пакета — полей
// метрик.
func TestSaveFormat(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics-db.json")
	appliedAt := time.Now().Add(-time.Minute)

	saver, source := newTestFile(t, path, false)
	_ = source.AddCounter(t.Context(), "PollCount", 5)
	_ = source.SaveGauge(t.Context(), "Sys", 2)
	_ = source.SaveGauge(t.Context(), "Alloc", 1024.5)
	_ = source.RestoreBatch(t.Context(), model.AppliedBatch{ID: "batch-1", AppliedAt: appliedAt})

	if err := saver.save(t.Context()); err != nil {
		t.Fatalf("save() error = %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("failed to read dump: %v", err)
	}

	var got bytes.Buffer
	if err := json.Compact(&got, data); err != nil {
		t.Fatalf("dump is not valid json: %v\n%s", err, data)
	}

	want := `[{"id":"Alloc","type":"gauge","value":1024.5},` +
		`{"id":"Sys","type":"gauge","value":2},` +
		`{"id":"PollCount","type":"counter","delta":5},` +
		`{"id":"batch-1","type":"batch","applied_at":"` + appliedAt.UTC().Format(time.RFC3339) + `"}]`

	if got.String() != want {
		t.Errorf("dump = %s\nwant %s", got.String(), want)
	}
}

// batch — пакет с одним приращением PollCount.
func batch(delta int64) []model.Metrics {
	return []model.Metrics{{ID: "PollCount", MType: model.Counter, Delta: &delta}}
}

// Сервер сохранил пакет и остановился раньше, чем агент получил ответ. После
// перезапуска агент повторяет пакет, и приращение, которое уже лежит в дампе, не
// прибавляется второй раз. Новый пакет прибавляется как обычно.
func TestLoadRecognizesRepeatedBatch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics-db.json")

	saver, source := newTestFile(t, path, false)
	_ = source.SaveBatch(t.Context(), "first", batch(3))

	if err := saver.save(t.Context()); err != nil {
		t.Fatalf("save() error = %v", err)
	}

	_, restored := newTestFile(t, path, true)
	_ = restored.SaveBatch(t.Context(), "first", batch(3))
	_ = restored.SaveBatch(t.Context(), "second", batch(4))

	if v, _, _ := restored.GetCounter(t.Context(), "PollCount"); v != 7 {
		t.Errorf("counter PollCount = %d, want 7", v)
	}
}

// Дамп, который записала прежняя версия сервера, идентификаторов не содержит и
// загружается как раньше. Идентификаторы не считаются метриками и в логе.
func TestLoadCountsMetricsAndBatches(t *testing.T) {
	const (
		metrics = `{"id":"Alloc","type":"gauge","value":1.5},{"id":"PollCount","type":"counter","delta":10}`
		batches = `{"id":"batch-1","type":"batch","applied_at":"2026-12-23T12:00:00Z"}`
	)

	for name, tt := range map[string]struct {
		dump    string
		wantLog string
	}{
		"прежний формат":        {dump: "[" + metrics + "]", wantLog: `"count":2,"batches":0`},
		"с идентификатором":     {dump: "[" + metrics + "," + batches + "]", wantLog: `"count":2,"batches":1`},
		"только идентификаторы": {dump: "[" + batches + "]", wantLog: `"count":0,"batches":1`},
		"без времени":           {dump: `[{"id":"batch-1","type":"batch"}]`, wantLog: `"count":0,"batches":1`},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "metrics-db.json")
			if err := os.WriteFile(path, []byte(tt.dump), 0o644); err != nil {
				t.Fatalf("failed to write dump: %v", err)
			}

			var logs bytes.Buffer
			newFile(t.Context(), path, repository.NewMemStorage(), true, slog.New(slog.NewJSONHandler(&logs, nil)))

			if !strings.Contains(logs.String(), tt.wantLog) {
				t.Errorf("log must contain %q, got:\n%s", tt.wantLog, logs.String())
			}
			if strings.Contains(logs.String(), "unknown type") {
				t.Errorf("batch record was taken for a metric:\n%s", logs.String())
			}
		})
	}
}

// Значения дампа лежат в общих массивах, поэтому у каждой метрики должно остаться своё.
func TestSaveKeepsEachValue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics-db.json")

	saver, source := newTestFile(t, path, false)

	gauges := map[string]float64{"Alloc": 1.5, "Frees": 2.5, "Sys": 3.5}
	for name, value := range gauges {
		_ = source.SaveGauge(t.Context(), name, value)
	}

	counters := map[string]int64{"PollCount": 10, "Requests": 20}
	for name, delta := range counters {
		_ = source.AddCounter(t.Context(), name, delta)
	}

	if err := saver.save(t.Context()); err != nil {
		t.Fatalf("save() error = %v", err)
	}

	_, restored := newTestFile(t, path, true)

	for name, want := range gauges {
		if got, ok, _ := restored.GetGauge(t.Context(), name); !ok || got != want {
			t.Errorf("gauge %s = %v, %v; want %v, true", name, got, ok, want)
		}
	}
	for name, want := range counters {
		if got, ok, _ := restored.GetCounter(t.Context(), name); !ok || got != want {
			t.Errorf("counter %s = %v, %v; want %v, true", name, got, ok, want)
		}
	}
}

// Счётчик хранится в дампе накопленной суммой: восстановление не должно
// прибавлять её к тому, что уже есть в хранилище.
func TestLoadReplacesCounter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics-db.json")

	if err := os.WriteFile(path, []byte(`[{"id":"PollCount","type":"counter","delta":10}]`), 0o644); err != nil {
		t.Fatalf("failed to write dump: %v", err)
	}

	loader, repo := newTestFile(t, path, false)
	_ = repo.AddCounter(t.Context(), "PollCount", 7)

	if err := loader.load(t.Context()); err != nil {
		t.Fatalf("load() error = %v", err)
	}

	if v, _, _ := repo.GetCounter(t.Context(), "PollCount"); v != 10 {
		t.Errorf("counter PollCount = %d, want 10", v)
	}
}

func TestLoadMissingFile(t *testing.T) {
	loader, repo := newTestFile(t, filepath.Join(t.TempDir(), "missing.json"), false)

	if err := loader.load(t.Context()); err != nil {
		t.Fatalf("load() error = %v, want nil for a missing file", err)
	}

	gauges, _ := repo.Gauges(t.Context())
	counters, _ := repo.Counters(t.Context())
	if got := len(gauges) + len(counters); got != 0 {
		t.Errorf("storage has %d metrics, want 0", got)
	}
}

func TestLoadBrokenFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "broken.json")
	if err := os.WriteFile(path, []byte("{oops"), 0o644); err != nil {
		t.Fatalf("failed to write dump: %v", err)
	}

	loader, _ := newTestFile(t, path, false)
	if err := loader.load(t.Context()); err == nil {
		t.Error("load() error = nil, want an error for a broken file")
	}
}

// Каталог под файл создаётся сам: путь по умолчанию указывает на /tmp,
// которого может не быть.
func TestSaveCreatesDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "dir", "metrics-db.json")

	saver, repo := newTestFile(t, path, false)
	_ = repo.SaveGauge(t.Context(), "Alloc", 1)

	if err := saver.save(t.Context()); err != nil {
		t.Fatalf("save() error = %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("dump was not created: %v", err)
	}
}

func TestRunSavesPeriodically(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics-db.json")

	saver, repo := newTestFile(t, path, false)
	_ = repo.SaveGauge(t.Context(), "Alloc", 1)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan struct{})
	go func() {
		defer close(done)
		saver.run(ctx, 10*time.Millisecond)
	}()

	deadline := time.After(2 * time.Second)
	for {
		if _, err := os.Stat(path); err == nil {
			break
		}
		select {
		case <-deadline:
			t.Fatal("dump was not written within the deadline")
		case <-time.After(5 * time.Millisecond):
		}
	}

	cancel()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run did not stop after the context was cancelled")
	}
}

func TestSaveReplacesPreviousDump(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "metrics-db.json")

	saver, repo := newTestFile(t, path, false)

	for _, value := range []float64{1, 2} {
		_ = repo.SaveGauge(t.Context(), "Alloc", value)
		if err := saver.save(t.Context()); err != nil {
			t.Fatalf("save() error = %v", err)
		}
	}

	_, restored := newTestFile(t, path, true)
	if v, ok, _ := restored.GetGauge(t.Context(), "Alloc"); !ok || v != 2 {
		t.Errorf("gauge Alloc = %v, %v; want 2, true", v, ok)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("failed to read %s: %v", dir, err)
	}

	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if len(names) != 1 || names[0] != filepath.Base(path) {
		t.Errorf("directory contains %v, want only %s", names, filepath.Base(path))
	}
}
