//go:build unix

package shutdown

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Сигналы посылаются самому тестовому процессу: перехват стоит до отправки,
// поэтому до действия по умолчанию дело не доходит.
func TestNotifyContextCancelsOnSignal(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT, syscall.SIGQUIT} {
		t.Run(sig.String(), func(t *testing.T) {
			ctx, stop := NotifyContext(context.Background())
			defer stop()

			if err := syscall.Kill(syscall.Getpid(), sig); err != nil {
				t.Fatalf("kill: %v", err)
			}

			select {
			case <-ctx.Done():
			case <-time.After(5 * time.Second):
				t.Fatalf("context was not canceled by %v", sig)
			}

			if cause := context.Cause(ctx); cause == nil || !strings.Contains(cause.Error(), sig.String()) {
				t.Errorf("context.Cause = %v, want it to name %q", cause, sig.String())
			}
		})
	}
}

const helperEnv = "SHUTDOWN_TEST_HELPER"

// Остановка, которая зависла, не должна держать процесс: второй сигнал
// завершает его сразу. Проверяется на отдельном процессе — тестовый погиб бы
// вместе с ним.
func TestNotifyContextRepeatedSignalTerminates(t *testing.T) {
	if os.Getenv(helperEnv) == "1" {
		hangOnShutdown()
		return
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestNotifyContextRepeatedSignalTerminates$")
	cmd.Env = append(os.Environ(), helperEnv+"=1")

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}

	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper: %v", err)
	}
	defer cmd.Process.Kill()

	lines := bufio.NewReader(stdout)

	waitLine(t, lines, "ready")

	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("first SIGTERM: %v", err)
	}

	waitLine(t, lines, "stopping")

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	// Перехват снимается из отдельной горутины, и сигнал, пришедший раньше,
	// ещё поглотится, поэтому он повторяется, пока процесс не выйдет. Сам он
	// выйти не может: остановка зависла на минуту.
	deadline := time.After(5 * time.Second)

	for {
		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
			t.Fatalf("repeated SIGTERM: %v", err)
		}

		select {
		case err := <-done:
			exitErr, ok := errors.AsType[*exec.ExitError](err)
			if !ok {
				t.Fatalf("helper exited with %v, want to be killed by SIGTERM", err)
			}

			status, ok := exitErr.Sys().(syscall.WaitStatus)
			if !ok || !status.Signaled() || status.Signal() != syscall.SIGTERM {
				t.Errorf("helper exit status = %v, want to be killed by SIGTERM", exitErr)
			}

			return
		case <-deadline:
			t.Fatal("repeated SIGTERM did not terminate the process")
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// hangOnShutdown изображает программу, которая получила сигнал и не может
// остановиться.
func hangOnShutdown() {
	ctx, stop := NotifyContext(context.Background())
	defer stop()

	fmt.Println("ready")

	<-ctx.Done()

	fmt.Println("stopping")

	time.Sleep(time.Minute)
}

// waitLine читает вывод вспомогательного процесса до строки want.
func waitLine(t *testing.T, r *bufio.Reader, want string) {
	t.Helper()

	got := make(chan error, 1)

	go func() {
		for {
			line, err := r.ReadString('\n')
			if strings.TrimSpace(line) == want {
				got <- nil
				return
			}

			if err != nil {
				got <- fmt.Errorf("helper output ended before %q: %w", want, err)
				return
			}
		}
	}()

	select {
	case err := <-got:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("helper did not print %q", want)
	}
}
