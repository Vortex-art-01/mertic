package repository

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Vortex-art-01/mertic/internal/model"
	"github.com/Vortex-art-01/mertic/internal/pgerrors"
	"github.com/Vortex-art-01/mertic/internal/retry"
)

// Postgres хранит метрики в PostgreSQL: gauge — в таблице gauges, counter — в
// таблице counters, идентификаторы сохранённых пакетов — в applied_batches.
// Схему создают миграции при подключении, см. database.New.
//
// Запрос, завершившийся временной ошибкой — обрыв соединения, конфликт
// транзакций, нехватка ресурсов, — повторяется с паузами 1s, 3s, 5s. Какие
// ошибки считаются временными, решает pgerrors.Retriable.
type Postgres struct {
	pool *pgxpool.Pool
}

// NewPostgres возвращает хранилище, работающее через пул pool. Пул закрывает
// вызывающий.
func NewPostgres(pool *pgxpool.Pool) *Postgres {
	return &Postgres{pool: pool}
}

// SaveGauge записывает значение gauge, заменяя прежнее.
func (p *Postgres) SaveGauge(ctx context.Context, name string, value float64) error {
	const query = `
		INSERT INTO gauges (name, value) VALUES ($1, $2)
		ON CONFLICT (name) DO UPDATE SET value = EXCLUDED.value`

	if err := p.exec(ctx, query, name, value); err != nil {
		return fmt.Errorf("save gauge %s: %w", name, err)
	}

	return nil
}

// AddCounter прибавляет value к счётчику name. Складывает сама база, поэтому
// параллельные приращения не теряются.
func (p *Postgres) AddCounter(ctx context.Context, name string, value int64) error {
	const query = `
		INSERT INTO counters (name, delta) VALUES ($1, $2)
		ON CONFLICT (name) DO UPDATE SET delta = counters.delta + EXCLUDED.delta`

	if err := p.exec(ctx, query, name, value); err != nil {
		return fmt.Errorf("add counter %s: %w", name, err)
	}

	return nil
}

func (p *Postgres) exec(ctx context.Context, query string, args ...any) error {
	return retry.Do(ctx, pgerrors.Retriable, func() error {
		_, err := p.pool.Exec(ctx, query, args...)
		return err
	})
}

// SaveBatch применяет пакет метрик одной транзакцией: если она не прошла, в базе
// не остаётся ничего из пакета. Повторяющиеся имена обрабатываются так же, как
// в [MemStorage.SaveBatch]: у gauge остаётся последнее значение, приращения
// counter складываются. Метрики без значения и неизвестных типов пропускаются.
//
// Так же и с идентификатором пакета id: приращения из пакета с уже известным
// идентификатором не прибавляются. Он записывается в той же транзакции, поэтому
// защищает и от повтора самой транзакции, когда она зафиксирована, а соединение
// с базой оборвалось раньше ответа.
func (p *Postgres) SaveBatch(ctx context.Context, id string, metrics []model.Metrics) error {
	gauges, counters := splitBatch(metrics)
	if len(gauges) == 0 && len(counters) == 0 {
		return nil
	}

	err := retry.Do(ctx, pgerrors.Retriable, func() error {
		return p.saveBatch(ctx, id, gauges, counters)
	})
	if err != nil {
		return fmt.Errorf("save batch: %w", err)
	}

	return nil
}

func (p *Postgres) saveBatch(ctx context.Context, id string, gauges map[string]float64, counters map[string]int64) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	repeated := false

	if id != "" {
		if repeated, err = registerBatch(ctx, tx, id); err != nil {
			return err
		}
	}

	if err := saveGauges(ctx, tx, gauges); err != nil {
		return err
	}

	if !repeated {
		if err := addCounters(ctx, tx, counters); err != nil {
			return err
		}
	}

	return tx.Commit(ctx)
}

// registerBatch записывает идентификатор пакета id и сообщает, был ли он уже
// записан. Если пакет с тем же идентификатором прямо сейчас сохраняет другая
// транзакция, INSERT ждёт её конца: после фиксации идентификатор занят, после
// отката — свободен.
//
// Заодно с новым идентификатором registerBatch удаляет старые. Строки, которые
// уже удаляет другая транзакция, он пропускает, а не ждёт.
func registerBatch(ctx context.Context, tx pgx.Tx, id string) (repeated bool, err error) {
	const insert = `INSERT INTO applied_batches (id) VALUES ($1) ON CONFLICT (id) DO NOTHING`

	tag, err := tx.Exec(ctx, insert, id)
	if err != nil {
		return false, fmt.Errorf("register batch %s: %w", id, err)
	}

	if tag.RowsAffected() == 0 {
		return true, nil
	}

	const cleanup = `
		DELETE FROM applied_batches
		WHERE id IN (
			SELECT id FROM applied_batches
			WHERE applied_at < now() - $1::interval
			FOR UPDATE SKIP LOCKED
		)`

	if _, err := tx.Exec(ctx, cleanup, batchRetention); err != nil {
		return false, fmt.Errorf("delete expired batches: %w", err)
	}

	return false, nil
}

func saveGauges(ctx context.Context, tx pgx.Tx, gauges map[string]float64) error {
	if len(gauges) == 0 {
		return nil
	}

	const query = `
		INSERT INTO gauges (name, value)
		SELECT * FROM unnest($1::text[], $2::double precision[])
		ON CONFLICT (name) DO UPDATE SET value = EXCLUDED.value`

	names := slices.Sorted(maps.Keys(gauges))
	values := make([]float64, len(names))
	for i, name := range names {
		values[i] = gauges[name]
	}

	if _, err := tx.Exec(ctx, query, names, values); err != nil {
		return fmt.Errorf("save gauges batch: %w", err)
	}

	return nil
}

func addCounters(ctx context.Context, tx pgx.Tx, counters map[string]int64) error {
	if len(counters) == 0 {
		return nil
	}

	const query = `
		INSERT INTO counters (name, delta)
		SELECT * FROM unnest($1::text[], $2::bigint[])
		ON CONFLICT (name) DO UPDATE SET delta = counters.delta + EXCLUDED.delta`

	names := slices.Sorted(maps.Keys(counters))
	deltas := make([]int64, len(names))
	for i, name := range names {
		deltas[i] = counters[name]
	}

	if _, err := tx.Exec(ctx, query, names, deltas); err != nil {
		return fmt.Errorf("add counters batch: %w", err)
	}

	return nil
}

func splitBatch(metrics []model.Metrics) (map[string]float64, map[string]int64) {
	// Почти весь пакет — gauge, поэтому их карта сразу рассчитана на весь пакет.
	gauges := make(map[string]float64, len(metrics))
	counters := make(map[string]int64)

	for _, m := range metrics {
		switch m.MType {
		case model.Gauge:
			if m.Value != nil {
				gauges[m.ID] = *m.Value
			}
		case model.Counter:
			if m.Delta != nil {
				counters[m.ID] += *m.Delta
			}
		}
	}

	return gauges, counters
}

// GetGauge возвращает значение gauge и признак, есть ли такая метрика.
func (p *Postgres) GetGauge(ctx context.Context, name string) (float64, bool, error) {
	const query = `SELECT value FROM gauges WHERE name = $1`

	var value float64

	err := retry.Do(ctx, pgerrors.Retriable, func() error {
		return p.pool.QueryRow(ctx, query, name).Scan(&value)
	})

	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return 0, false, nil
	case err != nil:
		return 0, false, fmt.Errorf("get gauge %s: %w", name, err)
	}

	return value, true, nil
}

// GetCounter возвращает накопленное значение счётчика и признак, есть ли такая
// метрика.
func (p *Postgres) GetCounter(ctx context.Context, name string) (int64, bool, error) {
	const query = `SELECT delta FROM counters WHERE name = $1`

	var delta int64

	err := retry.Do(ctx, pgerrors.Retriable, func() error {
		return p.pool.QueryRow(ctx, query, name).Scan(&delta)
	})

	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return 0, false, nil
	case err != nil:
		return 0, false, fmt.Errorf("get counter %s: %w", name, err)
	}

	return delta, true, nil
}

// Gauges возвращает все gauge.
func (p *Postgres) Gauges(ctx context.Context) (map[string]float64, error) {
	const query = `SELECT name, value FROM gauges`

	var gauges map[string]float64

	err := retry.Do(ctx, pgerrors.Retriable, func() error {
		rows, err := p.pool.Query(ctx, query)
		if err != nil {
			return err
		}
		defer rows.Close()

		gauges = make(map[string]float64)

		for rows.Next() {
			var (
				name  string
				value float64
			)
			if err := rows.Scan(&name, &value); err != nil {
				return err
			}
			gauges[name] = value
		}

		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("list gauges: %w", err)
	}

	return gauges, nil
}

// Counters возвращает все счётчики с накопленными значениями.
func (p *Postgres) Counters(ctx context.Context) (map[string]int64, error) {
	const query = `SELECT name, delta FROM counters`

	var counters map[string]int64

	err := retry.Do(ctx, pgerrors.Retriable, func() error {
		rows, err := p.pool.Query(ctx, query)
		if err != nil {
			return err
		}
		defer rows.Close()

		counters = make(map[string]int64)

		for rows.Next() {
			var (
				name  string
				delta int64
			)
			if err := rows.Scan(&name, &delta); err != nil {
				return err
			}
			counters[name] = delta
		}

		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("list counters: %w", err)
	}

	return counters, nil
}
