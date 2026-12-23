package interceptor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Vortex-art-01/mertic/internal/logger"
	pb "github.com/Vortex-art-01/mertic/internal/proto"
)

// Каждый вызов оставляет одну запись: метод, код ответа и длительность. Ответ
// и ошибку обработчика интерцептор возвращает как есть.
func TestLogging(t *testing.T) {
	tests := []struct {
		name     string
		resp     any
		err      error
		wantCode string
	}{
		{name: "успешный вызов", resp: &pb.UpdateMetricsResponse{}, err: nil, wantCode: "OK"},
		{name: "ошибка с кодом gRPC", err: status.Error(codes.InvalidArgument, "unknown metric type"), wantCode: "InvalidArgument"},
		{name: "отказ интерцептора", err: errUntrusted, wantCode: "PermissionDenied"},
		{name: "ошибка без кода gRPC", err: errors.New("boom"), wantCode: "Unknown"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer

			handler := func(context.Context, any) (any, error) { return tt.resp, tt.err }
			info := &grpc.UnaryServerInfo{FullMethod: pb.Metrics_UpdateMetrics_FullMethodName}

			resp, err := Logging(logger.New(&buf))(context.Background(), &pb.UpdateMetricsRequest{}, info, handler)

			if resp != tt.resp {
				t.Errorf("response = %v, want the handler's response %v", resp, tt.resp)
			}
			if !errors.Is(err, tt.err) {
				t.Errorf("error = %v, want the handler's error %v", err, tt.err)
			}

			var record map[string]any
			if err := json.Unmarshal(buf.Bytes(), &record); err != nil {
				t.Fatalf("failed to parse log record %q: %v", buf.String(), err)
			}

			for field, want := range map[string]any{
				"level":  "INFO",
				"msg":    "rpc handled",
				"method": "/metrics.Metrics/UpdateMetrics",
				"code":   tt.wantCode,
			} {
				got, ok := record[field]
				if !ok {
					t.Errorf("log record has no %q field: %s", field, buf.String())
					continue
				}
				if got != want {
					t.Errorf("expected %q to be %v, got %v", field, want, got)
				}
			}

			duration, ok := record["duration"].(float64)
			if !ok {
				t.Errorf("log record has no numeric duration field: %s", buf.String())
			} else if duration < 0 {
				t.Errorf("expected non-negative duration, got %v", duration)
			}
		})
	}
}
