// Package proto — код, сгенерированный из протокола api/metrics.proto:
// сообщения Metric, UpdateMetricsRequest и UpdateMetricsResponse, а также
// клиент и сервер gRPC-сервиса Metrics с единственным методом UpdateMetrics.
//
// Сервер реализует сервис в internal/grpcserver, агент вызывает его через
// agent.GRPCClient.
//
// Файлы *.pb.go руками не правятся. После изменения протокола их создают
// заново из корня репозитория:
//
//	go generate ./internal/proto
//
// Команде нужны компилятор protoc и его плагины protoc-gen-go и
// protoc-gen-go-grpc. Версии плагинов записаны в начале сгенерированных
// файлов. Ставить стоит те же: тогда файлы не изменятся без причины, а код
// останется совместим с модулями google.golang.org/protobuf и
// google.golang.org/grpc из go.mod.
//
//	go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.12
//	go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.6.2
package proto

//go:generate protoc --proto_path=../../api --go_out=. --go_opt=paths=source_relative --go-grpc_out=. --go-grpc_opt=paths=source_relative ../../api/metrics.proto
