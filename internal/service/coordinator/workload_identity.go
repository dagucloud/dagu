// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"google.golang.org/grpc"
)

// WorkloadIdentityUnaryInterceptor turns workload identity on for the DAG
// definitions that unary calls load. A coordinator uses it when its own
// configuration has workload identity on: a call carries no configuration, so
// its definitions would refuse the key identity.
func WorkloadIdentityUnaryInterceptor() grpc.UnaryServerInterceptor {
	cfg := &config.Config{WorkloadIdentityEnabled: true}
	return func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		return handler(config.WithConfig(ctx, cfg), req)
	}
}
