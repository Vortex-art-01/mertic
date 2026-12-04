package middleware

import (
	"bytes"
	"crypto/rsa"
	"fmt"
	"io"
	"net/http"

	"github.com/Vortex-art-01/mertic/internal/crypto"
	"github.com/Vortex-art-01/mertic/internal/httpbody"
)

// WithDecrypt расшифровывает тела запросов закрытым ключом сервера key. Клиент
// помечает зашифрованный запрос заголовком [crypto.Header] со схемой
// шифрования, а хендлер за мидлварью получает тело уже расшифрованным и без
// этого заголовка. Как устроено шифрование, описано в пакете crypto.
//
// Запрос без заголовка проходит как есть: расшифровывается то, что клиент
// зашифровал, — так же, как [WithHash] проверяет только присланные подписи.
// Шифрование прячет данные от посторонних, но не подтверждает, кто их прислал:
// открытый ключ известен всем, и зашифровать запрос может любой. Поэтому отказ
// незашифрованным запросам ничего бы не защитил, а сломал бы клиентов, которым
// шифровать нечего: GET-запросы, POST /value/ и обновление метрики через URL.
//
// Зашифрованный запрос, который сервер расшифровать не может в принципе —
// ключа нет или схема в заголовке незнакома, — отклоняется с кодом 415. Тело,
// которое не расшифровалось — зашифровано чужим ключом, испорчено или
// обрезано, — отклоняется с кодом 400.
//
// Для расшифровки тело читается в память целиком, поэтому перед WithDecrypt
// должна стоять [WithBodyLimit]: тело больше её предела отклоняется с кодом
// 413.
func WithDecrypt(key *rsa.PrivateKey) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch scheme := r.Header.Get(crypto.Header); {
			case scheme == "":
				next.ServeHTTP(w, r)
				return
			case key == nil:
				http.Error(w, "request is encrypted, but the server has no crypto key",
					http.StatusUnsupportedMediaType)
				return
			case scheme != crypto.Scheme:
				http.Error(w, "unsupported encryption scheme", http.StatusUnsupportedMediaType)
				return
			}

			plaintext, err := decryptBody(key, r.Body)

			switch {
			case httpbody.TooLarge(err):
				http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
				return
			case err != nil:
				http.Error(w, "failed to decrypt request body", http.StatusBadRequest)
				return
			}

			r.Header.Del(crypto.Header)
			r.Body = io.NopCloser(bytes.NewReader(plaintext))
			r.ContentLength = int64(len(plaintext))

			next.ServeHTTP(w, r)
		})
	}
}

// decryptBody читает зашифрованное тело целиком и расшифровывает его.
// Расшифрованное тело лежит в отдельном срезе, так что буфер с шифротекстом
// возвращается в пул сразу, ещё до хендлера.
func decryptBody(key *rsa.PrivateKey, body io.Reader) ([]byte, error) {
	buf := httpbody.GetBuffer()
	defer httpbody.PutBuffer(buf)

	if _, err := buf.ReadFrom(body); err != nil {
		return nil, fmt.Errorf("read body: %w", err)
	}

	return crypto.Decrypt(key, buf.Bytes())
}
