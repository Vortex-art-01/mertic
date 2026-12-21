package configfile_test

import (
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/Vortex-art-01/mertic/internal/configfile"
)

// Приложение задаёт значения по умолчанию флагами, читает файл конфигурации в
// структуру с полями-указателями и переносит из неё то, что не задано флагами.
// Здесь адрес указан и в файле, и во флаге — побеждает флаг. Интервал и
// restore берутся из файла, а store_file в файле нет, и путь остаётся прежним.
func Example() {
	dir, err := os.MkdirTemp("", "configfile")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(dir)

	path := filepath.Join(dir, "server.json")
	content := `{"address": "localhost:9090", "store_interval": "1m30s", "restore": false}`

	if err = os.WriteFile(path, []byte(content), 0o600); err != nil {
		log.Fatal(err)
	}

	type fileConfig struct {
		Address       *string              `json:"address"`
		StoreInterval *configfile.Duration `json:"store_interval"`
		Restore       *bool                `json:"restore"`
		StoreFile     *string              `json:"store_file"`
	}

	fs := flag.NewFlagSet("server", flag.ExitOnError)
	address := fs.String("a", "localhost:8080", "адрес сервера")
	interval := fs.Duration("i", 300*time.Second, "интервал сохранения метрик")
	restore := fs.Bool("r", true, "загружать метрики при старте")
	storeFile := fs.String("f", "/tmp/metrics-db.json", "файл с метриками")

	if err = fs.Parse([]string{"-a", "localhost:7070"}); err != nil {
		log.Fatal(err)
	}

	file, err := configfile.Load[fileConfig](path)
	if err != nil {
		log.Fatal(err)
	}

	configfile.Apply(fs, "a", address, file.Address)
	configfile.Apply(fs, "i", interval, (*time.Duration)(file.StoreInterval))
	configfile.Apply(fs, "r", restore, file.Restore)
	configfile.Apply(fs, "f", storeFile, file.StoreFile)

	fmt.Println("address:", *address)
	fmt.Println("store interval:", *interval)
	fmt.Println("restore:", *restore)
	fmt.Println("store file:", *storeFile)

	// Output:
	// address: localhost:7070
	// store interval: 1m30s
	// restore: false
	// store file: /tmp/metrics-db.json
}
