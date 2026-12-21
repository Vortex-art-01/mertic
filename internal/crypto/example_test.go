package crypto_test

import (
	"crypto/rand"
	"crypto/rsa"
	"fmt"
	"log"

	"github.com/Vortex-art-01/mertic/internal/crypto"
)

// Агент шифрует пакет открытым ключом сервера, а сервер расшифровывает его
// закрытым ключом из той же пары. В приложениях ключи читаются из PEM-файлов
// функциями LoadPublicKey и LoadPrivateKey, а здесь пара создаётся на месте.
//
// К телу добавляется 284 байта: 256 — ключ AES, зашифрованный ключом RSA на
// 2048 бит, 12 — nonce, 16 — тег GCM.
func Example() {
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		log.Fatal(err)
	}

	batch := []byte(`[{"id":"Alloc","type":"gauge","value":1024}]`)

	message, err := crypto.Encrypt(&privateKey.PublicKey, batch)
	if err != nil {
		log.Fatal(err)
	}

	fmt.Printf("batch: %d bytes, message: %d bytes\n", len(batch), len(message))

	plaintext, err := crypto.Decrypt(privateKey, message)
	if err != nil {
		log.Fatal(err)
	}

	fmt.Println(string(plaintext))

	// Output:
	// batch: 44 bytes, message: 328 bytes
	// [{"id":"Alloc","type":"gauge","value":1024}]
}
