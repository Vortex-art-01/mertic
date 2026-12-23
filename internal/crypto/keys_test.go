package crypto

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Vortex-art-01/mertic/internal/crypto/cryptotest"
)

// writeFile сохраняет data во временный каталог теста и возвращает путь до файла.
func writeFile(t *testing.T, data []byte) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "key.pem")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("failed to write %s: %v", path, err)
	}

	return path
}

// writePEM сохраняет файл из одного PEM-блока и возвращает путь до него.
func writePEM(t *testing.T, blockType string, der []byte) string {
	t.Helper()

	return writeFile(t, pem.EncodeToMemory(&pem.Block{Type: blockType, Bytes: der}))
}

func marshalPKIX(t *testing.T, key any) []byte {
	t.Helper()

	der, err := x509.MarshalPKIXPublicKey(key)
	if err != nil {
		t.Fatalf("failed to marshal public key: %v", err)
	}

	return der
}

func marshalPKCS8(t *testing.T, key any) []byte {
	t.Helper()

	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("failed to marshal private key: %v", err)
	}

	return der
}

// selfSignedCertificate возвращает сертификат X.509 с открытым ключом
// cryptotest.Key, подписанный парным закрытым ключом.
func selfSignedCertificate(t *testing.T) []byte {
	t.Helper()

	key := cryptotest.Key(t)

	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "mertic server"},
		NotBefore:    time.Now(),
		NotAfter:     time.Now().Add(time.Hour),
	}

	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("failed to create certificate: %v", err)
	}

	return der
}

// Открытый ключ читается во всех ходовых форматах: в PKIX его сохраняет
// openssl, в PKCS #1 — старые утилиты, а ещё его можно взять из сертификата
// сервера.
func TestLoadPublicKey(t *testing.T) {
	key := cryptotest.Key(t)

	tests := []struct {
		name      string
		blockType string
		der       []byte
	}{
		{name: "PKIX", blockType: "PUBLIC KEY", der: marshalPKIX(t, &key.PublicKey)},
		{name: "PKCS #1", blockType: "RSA PUBLIC KEY", der: x509.MarshalPKCS1PublicKey(&key.PublicKey)},
		{name: "сертификат", blockType: "CERTIFICATE", der: selfSignedCertificate(t)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := LoadPublicKey(writePEM(t, tt.blockType, tt.der))
			if err != nil {
				t.Fatalf("LoadPublicKey() error = %v", err)
			}

			if !got.Equal(&key.PublicKey) {
				t.Error("LoadPublicKey() returned another key")
			}
		})
	}
}

func TestLoadPrivateKey(t *testing.T) {
	key := cryptotest.Key(t)

	tests := []struct {
		name      string
		blockType string
		der       []byte
	}{
		{name: "PKCS #8", blockType: "PRIVATE KEY", der: marshalPKCS8(t, key)},
		{name: "PKCS #1", blockType: "RSA PRIVATE KEY", der: x509.MarshalPKCS1PrivateKey(key)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := LoadPrivateKey(writePEM(t, tt.blockType, tt.der))
			if err != nil {
				t.Fatalf("LoadPrivateKey() error = %v", err)
			}

			if !got.Equal(key) {
				t.Error("LoadPrivateKey() returned another key")
			}
		})
	}
}

// Пара, сохранённая так же, как её сохраняет openssl, читается из файлов и
// работает: что зашифровано открытым ключом, расшифровывается закрытым.
func TestLoadedKeysMatch(t *testing.T) {
	privatePath, publicPath := cryptotest.WriteKeys(t, cryptotest.Key(t))

	publicKey, err := LoadPublicKey(publicPath)
	if err != nil {
		t.Fatalf("LoadPublicKey() error = %v", err)
	}

	privateKey, err := LoadPrivateKey(privatePath)
	if err != nil {
		t.Fatalf("LoadPrivateKey() error = %v", err)
	}

	message, err := Encrypt(publicKey, []byte(testBatch))
	if err != nil {
		t.Fatalf("Encrypt() error = %v", err)
	}

	got, err := Decrypt(privateKey, message)
	if err != nil {
		t.Fatalf("Decrypt() error = %v", err)
	}

	if string(got) != testBatch {
		t.Errorf("Decrypt() = %q, want %q", got, testBatch)
	}
}

// Негодный ключ останавливает приложение на старте, поэтому ошибка должна
// называть файл: иначе непонятно, какой ключ не подошёл и почему.
func TestLoadKeyErrors(t *testing.T) {
	key := cryptotest.Key(t)

	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("failed to generate ECDSA key: %v", err)
	}

	missing := func(t *testing.T) string { return filepath.Join(t.TempDir(), "missing.pem") }
	notPEM := func(t *testing.T) string { return writeFile(t, []byte("not a key")) }

	tests := []struct {
		name string
		path func(t *testing.T) string
		load func(path string) error
	}{
		{name: "открытый: файла нет", path: missing, load: loadPublic},
		{name: "открытый: не PEM", path: notPEM, load: loadPublic},
		{
			name: "открытый: вместо него закрытый",
			path: func(t *testing.T) string {
				return writePEM(t, "RSA PRIVATE KEY", x509.MarshalPKCS1PrivateKey(key))
			},
			load: loadPublic,
		},
		{
			name: "открытый: не RSA",
			path: func(t *testing.T) string { return writePEM(t, "PUBLIC KEY", marshalPKIX(t, &ecKey.PublicKey)) },
			load: loadPublic,
		},
		{
			name: "открытый: испорченный блок",
			path: func(t *testing.T) string { return writePEM(t, "PUBLIC KEY", []byte("garbage")) },
			load: loadPublic,
		},
		{name: "закрытый: файла нет", path: missing, load: loadPrivate},
		{name: "закрытый: не PEM", path: notPEM, load: loadPrivate},
		{
			name: "закрытый: вместо него открытый",
			path: func(t *testing.T) string { return writePEM(t, "PUBLIC KEY", marshalPKIX(t, &key.PublicKey)) },
			load: loadPrivate,
		},
		{
			name: "закрытый: не RSA",
			path: func(t *testing.T) string { return writePEM(t, "PRIVATE KEY", marshalPKCS8(t, ecKey)) },
			load: loadPrivate,
		},
		{
			name: "закрытый: испорченный блок",
			path: func(t *testing.T) string { return writePEM(t, "RSA PRIVATE KEY", []byte("garbage")) },
			load: loadPrivate,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := tt.path(t)

			err := tt.load(path)
			if err == nil {
				t.Fatal("error = nil, want an error")
			}

			if !strings.Contains(err.Error(), path) {
				t.Errorf("error %q does not name the file %s", err, path)
			}
		})
	}
}

func loadPublic(path string) error {
	_, err := LoadPublicKey(path)
	return err
}

func loadPrivate(path string) error {
	_, err := LoadPrivateKey(path)
	return err
}
