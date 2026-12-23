package dump

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/Vortex-art-01/mertic/internal/batchid"
	"github.com/Vortex-art-01/mertic/internal/model"
	"github.com/Vortex-art-01/mertic/internal/repository"
)

// benchRepo заполняет хранилище size метриками поровну двух типов и
// идентификаторами batches недавних пакетов.
func benchRepo(b *testing.B, size, batches int) *repository.MemStorage {
	b.Helper()

	ctx := context.Background()
	repo := repository.NewMemStorage()

	for i := range size {
		name := fmt.Sprintf("Metric%04d", i)

		if i%2 == 0 {
			_ = repo.SaveGauge(ctx, name, float64(i)*1.5)
		} else {
			_ = repo.AddCounter(ctx, name, int64(i))
		}
	}

	for range batches {
		_ = repo.RestoreBatch(ctx, model.AppliedBatch{ID: batchid.New(), AppliedAt: time.Now()})
	}

	return repo
}

// 44 метрики присылает один агент, 1000 — запас на пользовательские метрики. 360
// пакетов один агент отправляет за час, пока сервер помнит их идентификаторы.
func BenchmarkFile(b *testing.B) {
	ctx := context.Background()
	l := slog.New(slog.DiscardHandler)

	for _, bb := range []struct {
		name          string
		size, batches int
	}{
		{name: "44", size: 44},
		{name: "1000", size: 1000},
		{name: "44+360", size: 44, batches: 360},
	} {
		repo := benchRepo(b, bb.size, bb.batches)

		b.Run("snapshot/"+bb.name, func(b *testing.B) {
			f := newFile(ctx, filepath.Join(b.TempDir(), "metrics-db.json"), repo, false, l)

			b.ReportAllocs()
			for b.Loop() {
				if _, err := f.snapshot(ctx); err != nil {
					b.Fatal(err)
				}
			}
		})

		// В режиме STORE_INTERVAL=0 такая запись идёт на каждое изменение.
		b.Run("save/"+bb.name, func(b *testing.B) {
			f := newFile(ctx, filepath.Join(b.TempDir(), "metrics-db.json"), repo, false, l)

			b.ReportAllocs()
			for b.Loop() {
				if err := f.save(ctx); err != nil {
					b.Fatal(err)
				}
			}
		})

		b.Run("load/"+bb.name, func(b *testing.B) {
			f := newFile(ctx, filepath.Join(b.TempDir(), "metrics-db.json"), repo, false, l)
			if err := f.save(ctx); err != nil {
				b.Fatal(err)
			}

			b.ReportAllocs()
			for b.Loop() {
				if err := f.load(ctx); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
