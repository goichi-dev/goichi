package grpc

import (
	"context"
	"log"
	"runtime/debug"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/goichi-dev/goichi/internal/logtext"
)

// Logger logs the full method, status code and duration of every unary call.
// Register it with GRPCServer.UseUnary.
func Logger() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		start := time.Now()
		resp, err := handler(ctx, req)
		dur := time.Since(start)

		st, _ := status.FromError(err)
		code := st.Code()

		color := "\033[32m" // default green
		if err != nil {
			color = "\033[31m" // red for errors
		}

		log.Printf("[gRPC] %-30s %s%v%s  %s",
			info.FullMethod, color, code, "\033[0m", dur)

		return resp, err
	}
}

// StreamLogger logs the full method, status code and duration of every
// streaming call. Register it with GRPCServer.UseStream.
func StreamLogger() grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		start := time.Now()
		err := handler(srv, ss)
		dur := time.Since(start)

		st, _ := status.FromError(err)
		code := st.Code()

		color := "\033[32m"
		if err != nil {
			color = "\033[31m"
		}

		log.Printf("[gRPC-Stream] %-30s %s%v%s  %s",
			info.FullMethod, color, code, "\033[0m", dur)

		return err
	}
}

func recoverUnary(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (resp any, err error) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[gRPC-PANIC] %s: %v\n%s", info.FullMethod, logtext.Value(r), debug.Stack())
			resp, err = nil, status.Error(codes.Internal, "internal server error")
		}
	}()
	return handler(ctx, req)
}

func recoverStream(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) (err error) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[gRPC-Stream-PANIC] %s: %v\n%s", info.FullMethod, logtext.Value(r), debug.Stack())
			err = status.Error(codes.Internal, "internal server error")
		}
	}()
	return handler(srv, ss)
}
