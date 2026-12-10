package crypto

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"testing"

	"github.com/Vortex-art-01/mertic/internal/crypto/cryptotest"
)

const testBatch = `[{"id":"Alloc","type":"gauge","value":123.45}]`

// Гибридной схеме длина тела безразлична: проходят и пустое тело, и тело
// длиннее 190 байт — предела, который RSA-OAEP с SHA-256 зашифровал бы ключом
// на 2048 бит напрямую. Длина сообщения ровно та, что описана в документации
// пакета.
func TestEncryptDecryptRoundTrip(t *testing.T) {
	key := cryptotest.Key(t)

	for _, size := range []int{0, 1, 190, 191, 4 << 10, 1 << 20} {
		plaintext := make([]byte, size)
		rand.Read(plaintext)

		message, err := Encrypt(&key.PublicKey, plaintext)
		if err != nil {
			t.Fatalf("Encrypt(%d bytes) error = %v", size, err)
		}

		if want := key.Size() + sealOverhead + size; len(message) != want {
			t.Errorf("Encrypt(%d bytes) returned %d bytes, want %d", size, len(message), want)
		}

		got, err := Decrypt(key, message)
		if err != nil {
			t.Fatalf("Decrypt(%d bytes) error = %v", size, err)
		}

		if !bytes.Equal(got, plaintext) {
			t.Errorf("Decrypt(Encrypt(%d bytes)) differs from the original", size)
		}
	}
}

// Каждое сообщение шифруется своим ключом AES и своим nonce, поэтому по
// шифротекстам не видно, что агент дважды отправил одно и то же.
func TestEncryptIsRandomized(t *testing.T) {
	key := cryptotest.Key(t)

	first, err := Encrypt(&key.PublicKey, []byte(testBatch))
	if err != nil {
		t.Fatalf("Encrypt() error = %v", err)
	}

	second, err := Encrypt(&key.PublicKey, []byte(testBatch))
	if err != nil {
		t.Fatalf("Encrypt() error = %v", err)
	}

	size := key.Size()

	if bytes.Equal(first[:size], second[:size]) {
		t.Error("both messages carry the same encrypted AES key")
	}
	if bytes.Equal(first[size:size+12], second[size:size+12]) {
		t.Error("both messages carry the same nonce")
	}
	if bytes.Equal(first[size+12:], second[size+12:]) {
		t.Error("the same plaintext was encrypted to the same ciphertext twice")
	}
}

// Чужим ключом сообщение не расшифровать.
func TestDecryptWithAnotherKeyFails(t *testing.T) {
	message, err := Encrypt(&cryptotest.Key(t).PublicKey, []byte(testBatch))
	if err != nil {
		t.Fatalf("Encrypt() error = %v", err)
	}

	if _, err := Decrypt(cryptotest.NewKey(t), message); err == nil {
		t.Error("Decrypt() with another key error = nil, want an error")
	}
}

// GCM проверяет целостность: один испорченный бит в любой части сообщения или
// лишний байт в конце не дают его расшифровать.
func TestDecryptRejectsTamperedMessage(t *testing.T) {
	key := cryptotest.Key(t)

	message, err := Encrypt(&key.PublicKey, []byte(testBatch))
	if err != nil {
		t.Fatalf("Encrypt() error = %v", err)
	}

	size := key.Size()

	tests := []struct {
		name   string
		offset int
	}{
		{name: "зашифрованный ключ AES", offset: size / 2},
		{name: "nonce", offset: size},
		{name: "тело", offset: size + 12},
		{name: "тег", offset: len(message) - 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tampered := bytes.Clone(message)
			tampered[tt.offset] ^= 1

			if _, err := Decrypt(key, tampered); err == nil {
				t.Error("Decrypt() of a tampered message error = nil, want an error")
			}
		})
	}

	t.Run("лишний байт", func(t *testing.T) {
		if _, err := Decrypt(key, append(bytes.Clone(message), 0)); err == nil {
			t.Error("Decrypt() of a message with a trailing byte error = nil, want an error")
		}
	})
}

// Обрезанное сообщение — ошибка, а не паника на срезе, даже если от него не
// осталось и зашифрованного ключа.
func TestDecryptRejectsTruncatedMessage(t *testing.T) {
	key := cryptotest.Key(t)

	message, err := Encrypt(&key.PublicKey, []byte(testBatch))
	if err != nil {
		t.Fatalf("Encrypt() error = %v", err)
	}

	size := key.Size()

	for _, n := range []int{0, 1, size - 1, size, size + sealOverhead - 1, len(message) - 1} {
		if _, err := Decrypt(key, message[:n]); err == nil {
			t.Errorf("Decrypt(%d of %d bytes) error = nil, want an error", n, len(message))
		}
	}
}

// Ключ AES-128 вместо AES-256 — уже чужая схема, даже если тело им честно
// зашифровано и расшифровалось бы.
func TestDecryptRejectsShortAESKey(t *testing.T) {
	key := cryptotest.Key(t)

	secret := make([]byte, 16)
	rand.Read(secret)

	wrapped, err := rsa.EncryptOAEP(sha256.New(), rand.Reader, &key.PublicKey, secret, nil)
	if err != nil {
		t.Fatalf("failed to encrypt AES key: %v", err)
	}

	block, err := aes.NewCipher(secret)
	if err != nil {
		t.Fatalf("failed to create AES cipher: %v", err)
	}

	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		t.Fatalf("failed to create GCM: %v", err)
	}

	message := aead.Seal(wrapped, nil, []byte(testBatch), nil)

	if _, err := Decrypt(key, message); err == nil {
		t.Error("Decrypt() of a message with an AES-128 key error = nil, want an error")
	}
}
