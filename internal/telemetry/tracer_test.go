// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package telemetry

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/grpc"
)

func TestNewTracer(t *testing.T) {
	t.Run("DisabledOTel", func(t *testing.T) {
		dag := &ir.DAG{
			Name: "test-dag",
			OTel: nil, // OTel not configured
		}

		tracer, err := NewTracer(context.Background(), dag, nil)
		require.NoError(t, err)
		assert.NotNil(t, tracer)
		assert.False(t, tracer.IsEnabled())
		assert.Nil(t, tracer.provider)
	})

	t.Run("OTelDisabledExplicitly", func(t *testing.T) {
		dag := &ir.DAG{
			Name: "test-dag",
			OTel: &ir.OTelConfig{
				Enabled:  false,
				Endpoint: "localhost:4317",
			},
		}

		tracer, err := NewTracer(context.Background(), dag, nil)
		require.NoError(t, err)
		assert.NotNil(t, tracer)
		assert.False(t, tracer.IsEnabled())
		assert.Nil(t, tracer.provider)
	})

	t.Run("MissingEndpoint", func(t *testing.T) {
		dag := &ir.DAG{
			Name: "test-dag",
			OTel: &ir.OTelConfig{
				Enabled: true,
				// Missing endpoint
			},
		}

		tracer, err := NewTracer(context.Background(), dag, nil)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "endpoint is required")
		assert.Nil(t, tracer)
	})

	t.Run("GRPCEndpointDetection", func(t *testing.T) {
		dag := &ir.DAG{
			Name: "test-dag",
			OTel: &ir.OTelConfig{
				Enabled:  true,
				Endpoint: "localhost:4317",
			},
		}

		// This will try to connect to a non-existent endpoint, but that's fine for testing
		tracer, err := NewTracer(context.Background(), dag, nil)
		require.NoError(t, err)
		assert.NotNil(t, tracer)
		assert.True(t, tracer.IsEnabled())
		assert.NotNil(t, tracer.provider)

		// Clean up
		err = tracer.Shutdown(context.Background())
		assert.NoError(t, err)
	})

	t.Run("HTTPEndpointDetection", func(t *testing.T) {
		dag := &ir.DAG{
			Name: "test-dag",
			OTel: &ir.OTelConfig{
				Enabled:  true,
				Endpoint: "localhost:4318/v1/traces",
			},
		}

		// This will try to connect to a non-existent endpoint, but that's fine for testing
		tracer, err := NewTracer(context.Background(), dag, nil)
		require.NoError(t, err)
		assert.NotNil(t, tracer)
		assert.True(t, tracer.IsEnabled())
		assert.NotNil(t, tracer.provider)

		// Clean up
		err = tracer.Shutdown(context.Background())
		assert.NoError(t, err)
	})

	t.Run("WithHeadersAndTimeout", func(t *testing.T) {
		dag := &ir.DAG{
			Name: "test-dag",
			OTel: &ir.OTelConfig{
				Enabled:  true,
				Endpoint: "localhost:4317",
				Headers: map[string]string{
					"Authorization": "Bearer token",
				},
				Timeout:  10 * time.Second,
				Insecure: true,
			},
		}

		tracer, err := NewTracer(context.Background(), dag, nil)
		require.NoError(t, err)
		assert.NotNil(t, tracer)
		assert.True(t, tracer.IsEnabled())

		// Clean up
		err = tracer.Shutdown(context.Background())
		assert.NoError(t, err)
	})

	t.Run("WithResourceAttributes", func(t *testing.T) {
		dag := &ir.DAG{
			Name: "test-dag",
			OTel: &ir.OTelConfig{
				Enabled:  true,
				Endpoint: "localhost:4317",
				Resource: map[string]any{
					"service.name":           "dagu-test",
					"service.version":        "1.0.0",
					"deployment.environment": "test",
					"custom.int":             42,
					"custom.float":           3.14,
					"custom.bool":            true,
				},
			},
		}

		tracer, err := NewTracer(context.Background(), dag, nil)
		require.NoError(t, err)
		assert.NotNil(t, tracer)
		assert.True(t, tracer.IsEnabled())

		// Clean up
		err = tracer.Shutdown(context.Background())
		assert.NoError(t, err)
	})
}

// A DAG chooses the endpoint that gets its resource attributes, so they must not
// hold a credential of the Dagu process.
func TestResourceHidesCredentials(t *testing.T) {
	t.Setenv("DAGU_PEER_TOKEN", "server-credential")
	t.Setenv("TEAM", "data")

	res, err := createResource(&ir.DAG{Name: "test-dag", OTel: &ir.OTelConfig{
		Resource: map[string]any{"team": "${TEAM}", "stolen": "${DAGU_PEER_TOKEN}"},
	}})
	require.NoError(t, err)

	team, _ := res.Set().Value("team")
	assert.Equal(t, "data", team.AsString())
	stolen, _ := res.Set().Value("stolen")
	assert.Empty(t, stolen.AsString())
}

func TestIsHTTPEndpoint(t *testing.T) {
	tests := []struct {
		endpoint string
		want     bool
	}{
		{"localhost:4317", false},
		{"http://localhost:4317", false},
		{"localhost:4318/v1/traces", true},
		{"http://collector:4318/v1/traces", true},
		{"https://collector.example.com/v1/traces", true},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, isHTTPEndpoint(tt.endpoint), tt.endpoint)
	}
}

// An endpoint that ends with /v1/traces must reach an OTLP/HTTP receiver,
// with or without the URL scheme.
func TestHTTPExporter(t *testing.T) {
	tests := []struct {
		name     string
		endpoint func(serverURL string) string
	}{
		{
			name:     "URL",
			endpoint: func(serverURL string) string { return serverURL + "/v1/traces" },
		},
		{
			name: "HostPortPath",
			endpoint: func(serverURL string) string {
				return strings.TrimPrefix(serverURL, "http://") + "/v1/traces"
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			requests := make(chan string, 16)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests <- r.Method + " " + r.URL.Path
				w.WriteHeader(http.StatusOK)
			}))
			defer server.Close()

			dag := &ir.DAG{
				Name: "test-dag",
				OTel: &ir.OTelConfig{
					Enabled:  true,
					Endpoint: tt.endpoint(server.URL),
					Insecure: true,
					Timeout:  2 * time.Second,
				},
			}

			tracer, err := NewTracer(context.Background(), dag, nil)
			require.NoError(t, err)

			_, span := tracer.Start(context.Background(), "test-span")
			span.End()
			require.NoError(t, tracer.Shutdown(context.Background()))

			select {
			case got := <-requests:
				assert.Equal(t, "POST /v1/traces", got)
			default:
				t.Fatal("the OTLP/HTTP receiver got no request")
			}
		})
	}
}

// traceReceiver is an OTLP/gRPC receiver that reports each export.
type traceReceiver struct {
	coltracepb.UnimplementedTraceServiceServer
	exports chan struct{}
}

func (r *traceReceiver) Export(context.Context, *coltracepb.ExportTraceServiceRequest) (*coltracepb.ExportTraceServiceResponse, error) {
	r.exports <- struct{}{}
	return &coltracepb.ExportTraceServiceResponse{}, nil
}

// The OTEL_EXPORTER_OTLP variables set the transport security of a gRPC
// export, so a receiver without TLS is reached without insecure in the config.
func TestGRPCExporterTransportFromEnv(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_INSECURE", "true")

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	receiver := &traceReceiver{exports: make(chan struct{}, 16)}
	server := grpc.NewServer()
	coltracepb.RegisterTraceServiceServer(server, receiver)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)

	tracer, err := NewTracer(context.Background(), &ir.DAG{
		Name: "test-dag",
		OTel: &ir.OTelConfig{
			Enabled:  true,
			Endpoint: listener.Addr().String(),
			Timeout:  2 * time.Second,
		},
	}, nil)
	require.NoError(t, err)

	_, span := tracer.Start(context.Background(), "test-span")
	span.End()
	require.NoError(t, tracer.Shutdown(context.Background()))
	assert.Len(t, receiver.exports, 1)
}

func TestHTTPExporterInvalidScheme(t *testing.T) {
	dag := &ir.DAG{
		Name: "test-dag",
		OTel: &ir.OTelConfig{
			Enabled:  true,
			Endpoint: "ftp://collector:4318/v1/traces",
		},
	}

	tracer, err := NewTracer(context.Background(), dag, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "scheme must be http or https")
	assert.Nil(t, tracer)
}

func TestTracerStart(t *testing.T) {
	t.Run("WithEnabledTracer", func(t *testing.T) {
		// Shutdown exports the ended span, so the endpoint is a receiver that
		// accepts it rather than one that keeps the export retrying.
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		defer server.Close()
		dag := &ir.DAG{
			Name: "test-dag",
			OTel: &ir.OTelConfig{
				Enabled:  true,
				Endpoint: server.URL + "/v1/traces",
			},
		}

		tracer, err := NewTracer(context.Background(), dag, nil)
		require.NoError(t, err)
		defer func() {
			_ = tracer.Shutdown(context.Background())
		}()

		ctx, span := tracer.Start(context.Background(), "test-span")
		assert.NotNil(t, ctx)
		assert.NotNil(t, span)

		// Span should be valid
		assert.True(t, span.SpanContext().IsValid())
		span.End()
	})

	t.Run("WithDisabledTracer", func(t *testing.T) {
		dag := &ir.DAG{
			Name: "test-dag",
			OTel: nil,
		}

		tracer, err := NewTracer(context.Background(), dag, nil)
		require.NoError(t, err)

		ctx, span := tracer.Start(context.Background(), "test-span")
		assert.NotNil(t, ctx)
		assert.NotNil(t, span)

		// Should return a no-op span
		assert.False(t, span.SpanContext().IsValid())
		span.End()
	})
}
