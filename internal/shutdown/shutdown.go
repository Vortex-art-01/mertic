// Package shutdown превращает сигналы завершения в отмену контекста. Получив
// её, сервер и агент останавливаются штатно: дорабатывают начатое, сохраняют
// и отправляют накопленные данные и только потом выходят.
package shutdown

import (
	"context"
	"os"
	"os/signal"
	"syscall"
)

// signals — сигналы штатного завершения. SIGTERM присылают systemd, Docker и
// Kubernetes, SIGINT — Ctrl+C в терминале, SIGQUIT — Ctrl+\. На Windows
// приходят только SIGINT (Ctrl+C и Ctrl+Break) и SIGTERM (закрытие консоли,
// выход из системы, выключение).
var signals = []os.Signal{syscall.SIGTERM, syscall.SIGINT, syscall.SIGQUIT}

// NotifyContext возвращает копию parent, которая отменяется по первому из
// сигналов SIGTERM, SIGINT и SIGQUIT; [context.Cause] называет пришедший
// сигнал. После первого сигнала перехват снимается, и повторный сигнал
// действует как обычно: процесс завершается сразу, не дожидаясь штатной
// остановки, а по SIGQUIT ещё и печатает стеки горутин — так видно, на чём
// остановка зависла.
//
// stop снимает перехват, если сигнала так и не было, и освобождает ресурсы
// контекста; вызовите его, когда контекст больше не нужен.
func NotifyContext(parent context.Context) (ctx context.Context, stop context.CancelFunc) {
	ctx, stop = signal.NotifyContext(parent, signals...)

	// Первый сигнал уже отменил контекст, второй перехватывать незачем: тот,
	// кто его послал, ждать остановки не хочет.
	context.AfterFunc(ctx, stop)

	return ctx, stop
}
