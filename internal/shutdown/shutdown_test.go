package shutdown

import (
	"os"
	"slices"
	"syscall"
	"testing"
)

// Набор сигналов задан условием: остановка штатная по каждому из трёх.
func TestSignals(t *testing.T) {
	want := []os.Signal{syscall.SIGTERM, syscall.SIGINT, syscall.SIGQUIT}

	if !slices.Equal(signals, want) {
		t.Errorf("signals = %v, want %v", signals, want)
	}
}
