// Package cryptotest готовит ключи RSA для тестов шифрования. Им пользуются
// тесты пакета crypto, мидлвари расшифровки, агента и сервера.
package cryptotest

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// bits — размер тестовых ключей. Ключ на 4096 бит 32-битная сборка Go
// генерирует десятки секунд, а на 2048 — меньше секунды. Протоколу размер
// ключа безразличен, так что тестам хватает и такого.
const bits = 2048

var shared = sync.OnceValues(func() (*rsa.PrivateKey, error) {
	return rsa.GenerateKey(rand.Reader, bits)
})

// Key возвращает ключ, общий для всех тестов пакета: он создаётся при первом
// вызове, а дальше переиспользуется.
func Key(t testing.TB) *rsa.PrivateKey {
	t.Helper()

	key, err := shared()
	if err != nil {
		t.Fatalf("failed to generate RSA key: %v", err)
	}

	return key
}

// NewKey возвращает новый ключ, всякий раз другой. Например, чужой: сообщение,
// зашифрованное для [Key], им не расшифровать.
func NewKey(t testing.TB) *rsa.PrivateKey {
	t.Helper()

	key, err := rsa.GenerateKey(rand.Reader, bits)
	if err != nil {
		t.Fatalf("failed to generate RSA key: %v", err)
	}

	return key
}

// WriteKeys сохраняет пару key во временный каталог теста в тех форматах, в
// которых её по умолчанию сохраняет openssl: закрытый ключ — PEM-блоком
// PRIVATE KEY (PKCS #8), открытый — блоком PUBLIC KEY (PKIX). Возвращает пути
// до обоих файлов.
func WriteKeys(t testing.TB, key *rsa.PrivateKey) (privatePath, publicPath string) {
	t.Helper()

	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("failed to marshal private key: %v", err)
	}

	public, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatalf("failed to marshal public key: %v", err)
	}

	dir := t.TempDir()
	privatePath = filepath.Join(dir, "private.pem")
	publicPath = filepath.Join(dir, "public.pem")

	writePEM(t, privatePath, "PRIVATE KEY", private)
	writePEM(t, publicPath, "PUBLIC KEY", public)

	return privatePath, publicPath
}

func writePEM(t testing.TB, path, blockType string, der []byte) {
	t.Helper()

	data := pem.EncodeToMemory(&pem.Block{Type: blockType, Bytes: der})
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("failed to write %s: %v", path, err)
	}
}
