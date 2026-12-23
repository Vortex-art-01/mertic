// Package crypto шифрует тела запросов агента открытым ключом RSA сервера и
// расшифровывает их закрытым ключом.
//
// Напрямую RSA шифрует только короткие сообщения: с OAEP и SHA-256 — не
// длиннее k−66 байт, где k — длина модуля в байтах, то есть 190 байт для ключа
// на 2048 бит. Пакет метрик агента занимает килобайты, поэтому шифрование
// гибридное, как в TLS и OpenPGP: для каждого сообщения создаётся случайный
// ключ AES-256, тело шифруется им в режиме GCM, а сам ключ — открытым ключом
// RSA-OAEP с SHA-256. Зашифрованное сообщение устроено так:
//
//	ключ AES, зашифрованный RSA-OAEP   k байт
//	nonce GCM                          12 байт
//	тело, зашифрованное AES-256-GCM    столько же, сколько исходное тело
//	тег GCM                            16 байт
//
// Длину первой части получатель знает по своему ключу, поэтому отдельно она не
// передаётся. Отправитель помечает зашифрованное тело заголовком [Header] со
// значением [Scheme].
//
// GCM проверяет целостность: испорченное или обрезанное сообщение не
// расшифруется. Но шифрование не подтверждает, кто прислал сообщение: открытый
// ключ на то и открытый, зашифровать сообщение для сервера может кто угодно.
// Подлинность подтверждает подпись HMAC из пакета hash.
//
// Ключи хранятся в PEM-файлах, их читают [LoadPublicKey] и [LoadPrivateKey].
package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"fmt"
)

// Контракт протокола шифрования.
const (
	// Header — заголовок, которым отправитель помечает зашифрованное тело.
	// Значение заголовка — схема шифрования.
	Header = "Content-Encryption"

	// Scheme — схема шифрования, которую реализует пакет: ключ AES-256
	// шифруется RSA-OAEP с SHA-256, тело — AES-256-GCM. Имена алгоритмов взяты
	// из реестра JOSE (RFC 7518). Если схема когда-нибудь поменяется, у новой
	// будет другое имя, и получатель отличит одни сообщения от других.
	Scheme = "RSA-OAEP-256+A256GCM"
)

const (
	// keySize — длина ключа AES-256.
	keySize = 32

	// sealOverhead — сколько GCM добавляет к телу: nonce в начале и тег в конце.
	sealOverhead = 12 + 16
)

// Encrypt шифрует plaintext открытым ключом получателя key. Ключ AES и nonce
// создаются заново при каждом вызове, поэтому одно и то же тело каждый раз
// шифруется по-разному.
func Encrypt(key *rsa.PublicKey, plaintext []byte) ([]byte, error) {
	secret := make([]byte, keySize)
	// С Go 1.24 rand.Read не возвращает ошибок: если системный источник
	// случайности откажет, процесс упадёт сам.
	rand.Read(secret)

	wrapped, err := rsa.EncryptOAEP(sha256.New(), rand.Reader, key, secret, nil)
	if err != nil {
		return nil, fmt.Errorf("encrypt AES key: %w", err)
	}

	aead, err := newAEAD(secret)
	if err != nil {
		return nil, err
	}

	message := make([]byte, 0, len(wrapped)+sealOverhead+len(plaintext))
	message = append(message, wrapped...)

	return aead.Seal(message, nil, plaintext, nil), nil
}

// Decrypt расшифровывает сообщение, которое [Encrypt] зашифровал открытым
// ключом из пары key. На сообщение, зашифрованное другим ключом, испорченное
// или обрезанное, Decrypt возвращает ошибку.
func Decrypt(key *rsa.PrivateKey, message []byte) ([]byte, error) {
	size := key.Size()

	// Длина сообщения не секрет, а на заведомый обрывок не стоит тратить
	// операцию с закрытым ключом — самую дорогую во всей расшифровке.
	if len(message) < size+sealOverhead {
		return nil, fmt.Errorf("message of %d bytes is too short for a %d-bit key", len(message), size*8)
	}

	secret, err := rsa.DecryptOAEP(sha256.New(), nil, key, message[:size], nil)
	if err != nil {
		return nil, fmt.Errorf("decrypt AES key: %w", err)
	}

	// AES примет и ключ на 16 или 24 байта, но это была бы уже другая схема.
	if len(secret) != keySize {
		return nil, fmt.Errorf("decrypted AES key has %d bytes, want %d", len(secret), keySize)
	}

	aead, err := newAEAD(secret)
	if err != nil {
		return nil, err
	}

	plaintext, err := aead.Open(nil, nil, message[size:], nil)
	if err != nil {
		return nil, fmt.Errorf("decrypt body: %w", err)
	}

	return plaintext, nil
}

// newAEAD возвращает AES-GCM со случайным nonce: Seal дописывает его перед
// шифротекстом, а Open берёт оттуда же. Каждый ключ AES шифрует ровно одно
// сообщение, так что nonce не повторится при любом выборе; случайный просто
// избавляет от необходимости это доказывать.
func newAEAD(secret []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(secret)
	if err != nil {
		return nil, fmt.Errorf("create AES cipher: %w", err)
	}

	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, fmt.Errorf("create GCM: %w", err)
	}

	return aead, nil
}
