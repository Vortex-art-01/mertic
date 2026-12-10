package middleware

import (
	"bytes"
	"crypto/rsa"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Vortex-art-01/mertic/internal/crypto"
	"github.com/Vortex-art-01/mertic/internal/crypto/cryptotest"
)

// markedRequest — POST с телом body как есть и заголовком шифрования со
// схемой scheme.
func markedRequest(body []byte, scheme string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/updates/", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(crypto.Header, scheme)

	return req
}

// encryptedRequest — POST с телом body, зашифрованным открытым ключом key, как
// его отправляет агент.
func encryptedRequest(t *testing.T, key *rsa.PublicKey, body string) *http.Request {
	t.Helper()

	message, err := crypto.Encrypt(key, []byte(body))
	if err != nil {
		t.Fatalf("failed to encrypt %q: %v", body, err)
	}

	return markedRequest(message, crypto.Scheme)
}

func TestWithDecryptDecryptsBody(t *testing.T) {
	key := cryptotest.Key(t)

	var (
		got    string
		header string
		length int64
	)

	handler := WithDecrypt(key)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("failed to read body: %v", err)
		}

		got, header, length = string(raw), r.Header.Get(crypto.Header), r.ContentLength
	}))

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, encryptedRequest(t, &key.PublicKey, testBody))

	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if got != testBody {
		t.Errorf("handler got body %q, want %q", got, testBody)
	}
	// Тело уже расшифровано, и заголовок не должен утверждать обратное.
	if header != "" {
		t.Errorf("handler still sees %s: %q", crypto.Header, header)
	}
	if length != int64(len(testBody)) {
		t.Errorf("ContentLength = %d, want %d", length, len(testBody))
	}
}

// Незашифрованный запрос проходит как есть и у сервера с ключом, и у сервера
// без ключа: расшифровывать в нём нечего.
func TestWithDecryptPassesPlainRequests(t *testing.T) {
	for _, key := range []*rsa.PrivateKey{cryptotest.Key(t), nil} {
		handler := WithDecrypt(key)(echoHandler("application/json"))

		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/updates/", strings.NewReader(testBody)))

		if rec.Code != http.StatusOK {
			t.Errorf("server key %t: status = %d, want %d", key != nil, rec.Code, http.StatusOK)
		}
		if got := rec.Body.String(); got != testBody {
			t.Errorf("server key %t: body = %q, want %q", key != nil, got, testBody)
		}
	}
}

// Тело, которое не расшифровалось, до хендлера не доходит: это 400, а не мусор
// в хранилище.
func TestWithDecryptRejectsUndecryptableBody(t *testing.T) {
	key := cryptotest.Key(t)

	tests := []struct {
		name string
		req  *http.Request
	}{
		{name: "чужой ключ", req: encryptedRequest(t, &cryptotest.NewKey(t).PublicKey, testBody)},
		{name: "тело не зашифровано", req: markedRequest([]byte(testBody), crypto.Scheme)},
		{name: "пустое тело", req: markedRequest(nil, crypto.Scheme)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			called := false
			handler := WithDecrypt(key)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called = true
			}))

			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, tt.req)

			if rec.Code != http.StatusBadRequest {
				t.Errorf("status = %d, want %d", rec.Code, http.StatusBadRequest)
			}
			if called {
				t.Error("handler was called for a body that was not decrypted")
			}
		})
	}
}

// Если расшифровать запрос нечем, сервер отвечает 415: повтор того же запроса
// не поможет, менять надо настройки.
func TestWithDecryptRejectsUnsupportedEncryption(t *testing.T) {
	key := cryptotest.Key(t)

	tests := []struct {
		name string
		key  *rsa.PrivateKey
		req  *http.Request
	}{
		{name: "у сервера нет ключа", key: nil, req: encryptedRequest(t, &key.PublicKey, testBody)},
		{name: "незнакомая схема", key: key, req: markedRequest([]byte(testBody), "RSA1_5+A128CBC-HS256")},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			called := false
			handler := WithDecrypt(tt.key)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called = true
			}))

			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, tt.req)

			if rec.Code != http.StatusUnsupportedMediaType {
				t.Errorf("status = %d, want %d", rec.Code, http.StatusUnsupportedMediaType)
			}
			if called {
				t.Error("handler was called for a request the server cannot decrypt")
			}
		})
	}
}

// Шифротекст читается в память целиком, поэтому мидлварь соблюдает предел,
// поставленный перед ней, и на слишком большое тело отвечает 413, а не 400.
func TestWithDecryptRespectsBodyLimit(t *testing.T) {
	key := cryptotest.Key(t)

	called := false
	handler := WithBodyLimit(64)(WithDecrypt(key)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
	})))

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, encryptedRequest(t, &key.PublicKey, testBody))

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("status = %d, want %d", rec.Code, http.StatusRequestEntityTooLarge)
	}
	if called {
		t.Error("handler was called for a body over the limit")
	}
}

// Буфер с шифротекстом возвращается в пул ещё до хендлера, поэтому одновременные
// запросы не должны получать чужие тела.
func TestWithDecryptConcurrentRequestsDoNotMix(t *testing.T) {
	key := cryptotest.Key(t)
	handler := WithDecrypt(key)(echoHandler("application/json"))

	var running sync.WaitGroup

	for g := range 8 {
		running.Go(func() {
			for i := range 10 {
				want := fmt.Sprintf(`{"goroutine":%d,"request":%d}`, g, i)

				message, err := crypto.Encrypt(&key.PublicKey, []byte(want))
				if err != nil {
					t.Errorf("failed to encrypt %q: %v", want, err)
					return
				}

				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, markedRequest(message, crypto.Scheme))

				if rec.Code != http.StatusOK {
					t.Errorf("status = %d, want %d", rec.Code, http.StatusOK)
				}
				if got := rec.Body.String(); got != want {
					t.Errorf("body = %q, want %q", got, want)
				}
			}
		})
	}

	running.Wait()
}
