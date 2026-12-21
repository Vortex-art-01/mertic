# api

Контракты сервиса.

- [`metrics.proto`](metrics.proto) — gRPC-сервис `metrics.Metrics` с единственным методом `UpdateMetrics`: агент отправляет им пакет метрик, как в `POST /updates/` по HTTP. Как метод проверяет пакет и какими кодами отвечает, описано в разделе [gRPC API](../README.md#grpc-api) README.

Код по proto-файлу лежит в пакете [`internal/proto`](../internal/proto). После правки контракта его нужно сгенерировать заново: для этого нужен компилятор `protoc` и плагины `protoc-gen-go` и `protoc-gen-go-grpc` тех же версий, что указаны в заголовках сгенерированных файлов.

```bash
go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.12
go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.6.2
go generate ./internal/proto
```
