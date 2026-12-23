// Package seconds разбирает интервалы, которые флаги и переменные окружения
// агента и сервера задают целым числом секунд.
//
// [time.Duration] считает наносекунды в int64, и помещается в неё не больше
// 292 лет. Умножение на time.Second это не проверяет: из 18446744074 секунд
// получилось бы 290 миллисекунд, и дальше такой интервал не отличить от
// настоящего. Поэтому число секунд переводит в интервал только тип [Duration]:
// слишком большое число для него — ошибка.
package seconds

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"time"
)

// limit — сколько целых секунд помещается в time.Duration.
const limit = int64(math.MaxInt64 / time.Second)

// Duration — интервал, который в тексте записан целым числом секунд: "10", а не
// "10s". Флаг с таким значением регистрируют функцией flag.TextVar, а значение
// переменной окружения передают в [Duration.UnmarshalText], так что и запись, и
// ошибки у них общие.
//
// Duration и [time.Duration] устроены одинаково, поэтому указатель на одну
// приводится к указателю на другую: (*seconds.Duration)(&interval).
type Duration time.Duration

// UnmarshalText разбирает десятичное целое число секунд, в том числе
// отрицательное: какие интервалы допустимы, решает приложение. Если text — не
// целое число или интервал не помещается в time.Duration, UnmarshalText
// возвращает ошибку и не меняет d.
func (d *Duration) UnmarshalText(text []byte) error {
	n, err := strconv.ParseInt(string(text), 10, 64)

	switch {
	case errors.Is(err, strconv.ErrRange) || n > limit || n < -limit:
		return fmt.Errorf("interval of %s seconds is out of range, the limit is %d", text, limit)
	case err != nil:
		return fmt.Errorf("interval must be a whole number of seconds, got %q", text)
	}

	*d = Duration(time.Duration(n) * time.Second)

	return nil
}

// MarshalText записывает интервал целым числом секунд, отбрасывая доли секунды.
// Так flag показывает в справке значение по умолчанию.
func (d Duration) MarshalText() ([]byte, error) {
	return strconv.AppendInt(nil, int64(time.Duration(d)/time.Second), 10), nil
}
