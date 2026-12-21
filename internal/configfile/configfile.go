// Package configfile читает файл конфигурации приложения в формате JSON.
//
// Файл — самый слабый из источников настроек: значение из него перекрывает
// только значение по умолчанию. Флаг командной строки важнее файла, а
// переменная окружения важнее и флага, и файла. Приложение читает файл
// функцией [Load] в свою структуру и переносит значения в конфигурацию
// функцией [Apply]: она пропускает параметры, для которых флаг задан явно.
// Переменные окружения приложение применяет уже после файла.
//
// Поля структуры файла — указатели. Параметр, которого в файле нет, остаётся
// nil и не меняет значение по умолчанию, а записанный явно — даже false или
// пустая строка — меняет. Длительности записываются строками, как их понимает
// [time.ParseDuration]: "1s", "500ms", "1m30s"; их разбирает тип [Duration].
//
// Файл разбирается строго. Неизвестный ключ, значение не того типа, данные
// после объекта или пустой файл — ошибка: опечатка в конфигурации должна
// останавливать приложение на старте, а не молча оставлять значение по
// умолчанию. Комментариев JSON не допускает, поэтому их в файле быть не должно.
package configfile

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"
)

// Load читает файл конфигурации path и разбирает его в значение типа T —
// структуру с тегами json, у которой поля — указатели.
//
// Метку порядка байтов UTF-8 в начале файла Load пропускает: RFC 8259
// разрешает это читателю JSON, а Windows PowerShell 5.1 ставит её в начало
// файлов, сохранённых в UTF-8.
func Load[T any](path string) (T, error) {
	var cfg T

	data, err := os.ReadFile(path)
	if err != nil {
		return cfg, fmt.Errorf("config file: %w", err)
	}

	if err := decode(bytes.TrimPrefix(data, []byte("\uFEFF")), &cfg); err != nil {
		var zero T
		return zero, fmt.Errorf("config file %s: %w", path, err)
	}

	return cfg, nil
}

func decode(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()

	if err := dec.Decode(v); err != nil {
		if errors.Is(err, io.EOF) {
			return errors.New("file is empty")
		}

		return err
	}

	// Decode читает одно значение JSON и не смотрит, что идёт после него:
	// второй объект или мусор в конце файла иначе потерялись бы молча.
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("unexpected data after the JSON object")
	}

	return nil
}

// Duration — длительность в файле конфигурации. В JSON она записывается
// строкой в формате [time.ParseDuration]: "1s", "500ms", "1m30s".
//
// Duration и [time.Duration] устроены одинаково, поэтому указатель на одну
// приводится к указателю на другую: (*time.Duration)(d).
type Duration time.Duration

// UnmarshalJSON разбирает длительность из строки JSON. Число — ошибка: по нему
// не понять, секунды это, как во флагах приложений, или наносекунды, как в
// time.Duration. null, по соглашению encoding/json, значение не меняет.
func (d *Duration) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return nil
	}

	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return fmt.Errorf("duration must be a string such as \"1s\", got %s", data)
	}

	v, err := time.ParseDuration(s)
	if err != nil {
		return err
	}

	*d = Duration(v)

	return nil
}

// Apply переносит в dst значение параметра из файла конфигурации value, если
// параметр в файле есть (value не nil), а флаг flagName в fs не задан. Флаг,
// заданный явно, важнее файла, даже если его значение совпадает со значением
// по умолчанию. Вызывать Apply нужно после разбора флагов.
//
// Если флага flagName в fs нет, Apply паникует: имя флага в коде написано с
// ошибкой, и без паники значение из файла молча перекрывало бы флаг.
func Apply[T any](fs *flag.FlagSet, flagName string, dst, value *T) {
	if fs.Lookup(flagName) == nil {
		panic(fmt.Sprintf("configfile: flag -%s is not defined", flagName))
	}

	if value == nil || isSet(fs, flagName) {
		return
	}

	*dst = *value
}

// isSet сообщает, задан ли флаг name в командной строке.
func isSet(fs *flag.FlagSet, name string) bool {
	set := false

	fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			set = true
		}
	})

	return set
}
