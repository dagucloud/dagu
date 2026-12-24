// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"bytes"
	"context"
	"net"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
)

const panickingService = "panics"

// panickingHealth panics on a call that names panickingService.
type panickingHealth struct {
	grpc_health_v1.UnimplementedHealthServer
}

func (panickingHealth) Check(_ context.Context, req *grpc_health_v1.HealthCheckRequest) (*grpc_health_v1.HealthCheckResponse, error) {
	panicIfNamed(req)
	return &grpc_health_v1.HealthCheckResponse{Status: grpc_health_v1.HealthCheckResponse_SERVING}, nil
}

func (panickingHealth) Watch(req *grpc_health_v1.HealthCheckRequest, stream grpc_health_v1.Health_WatchServer) error {
	panicIfNamed(req)
	return stream.Send(&grpc_health_v1.HealthCheckResponse{Status: grpc_health_v1.HealthCheckResponse_SERVING})
}

func panicIfNamed(req *grpc_health_v1.HealthCheckRequest) {
	if req.GetService() == panickingService {
		panic("cause of the panic")
	}
}

// A call that panics gets an error, and the server answers the next one.
func TestCoordinatorCallPanic(t *testing.T) {
	check := func(ctx context.Context, client grpc_health_v1.HealthClient, service string) error {
		_, err := client.Check(ctx, &grpc_health_v1.HealthCheckRequest{Service: service})
		return err
	}
	watch := func(ctx context.Context, client grpc_health_v1.HealthClient, service string) error {
		stream, err := client.Watch(ctx, &grpc_health_v1.HealthCheckRequest{Service: service})
		if err != nil {
			return err
		}
		_, err = stream.Recv()
		return err
	}
	for _, tt := range []struct {
		name   string
		method string
		call   func(context.Context, grpc_health_v1.HealthClient, string) error
	}{
		{"unary", grpc_health_v1.Health_Check_FullMethodName, check},
		{"stream", grpc_health_v1.Health_Watch_FullMethodName, watch},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var log bytes.Buffer
			logCtx := logger.WithLogger(t.Context(), logger.NewLogger(logger.WithQuiet(), logger.WithWriter(&log)))
			server := grpc.NewServer(
				grpc.ChainUnaryInterceptor(recoverUnary(logCtx)),
				grpc.ChainStreamInterceptor(recoverStream(logCtx)),
			)
			grpc_health_v1.RegisterHealthServer(server, panickingHealth{})
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			require.NoError(t, err)
			go func() { _ = server.Serve(listener) }()
			defer server.Stop()
			conn, err := grpc.NewClient(listener.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
			require.NoError(t, err)
			defer func() { _ = conn.Close() }()
			client := grpc_health_v1.NewHealthClient(conn)

			err = tt.call(t.Context(), client, panickingService)
			require.Equal(t, codes.Internal, status.Code(err))
			assert.NotContains(t, err.Error(), "cause of the panic")
			require.NoError(t, tt.call(t.Context(), client, ""))

			// The call logs before it answers, so the log is complete here.
			assert.Contains(t, log.String(), "cause of the panic")
			assert.Contains(t, log.String(), tt.method)
			assert.Contains(t, log.String(), "panicIfNamed")
		})
	}
}
