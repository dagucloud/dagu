// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

type mockDAGLoader struct {
	mock.Mock
}

func (m *mockDAGLoader) GetDetails(ctx context.Context, fileName string, opts persis.DAGLoadOptions) (*ir.DAG, error) {
	args := m.Called(ctx, fileName, opts)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*ir.DAG), args.Error(1)
}

func TestDAGLoaderFallbacks(t *testing.T) {
	testDAG := &ir.DAG{Name: "test-dag"}

	setupMockLoader := func(name string, dag *ir.DAG, err error) *mockDAGLoader {
		m := new(mockDAGLoader)
		m.On("GetDetails", mock.Anything, name, mock.Anything).Return(dag, err)
		return m
	}

	tests := []struct {
		name              string
		dagLoader         dagDetailsLoader // nil means no local loader
		remoteLoader      RemoteDAGLoader  // nil means no remote loader
		expectDAG         *ir.DAG
		expectError       bool
		expectErrContains string
	}{
		{
			name:         "local hit returns dag",
			dagLoader:    setupMockLoader("test-dag", testDAG, nil),
			remoteLoader: nil,
			expectDAG:    testDAG,
			expectError:  false,
		},
		{
			name:      "local not-found + remote hit",
			dagLoader: setupMockLoader("test-dag", nil, persis.ErrDAGNotFound),
			remoteLoader: func(context.Context, string) (*ir.DAG, error) {
				return testDAG, nil
			},
			expectDAG:   testDAG,
			expectError: false,
		},
		{
			name:      "local not-found + remote returns nil",
			dagLoader: setupMockLoader("test-dag", nil, persis.ErrDAGNotFound),
			remoteLoader: func(context.Context, string) (*ir.DAG, error) {
				return nil, nil
			},
			expectError:       true,
			expectErrContains: "DAG is not found",
		},
		{
			name:      "local not-found + remote returns error",
			dagLoader: setupMockLoader("test-dag", nil, persis.ErrDAGNotFound),
			remoteLoader: func(context.Context, string) (*ir.DAG, error) {
				return nil, errors.New("remote unavailable")
			},
			expectError:       true,
			expectErrContains: "DAG is not found",
		},
		{
			name:              "local not-found + no remote loader",
			dagLoader:         setupMockLoader("test-dag", nil, persis.ErrDAGNotFound),
			remoteLoader:      nil,
			expectError:       true,
			expectErrContains: "DAG is not found",
		},
		{
			name:      "local non-not-found error propagates immediately",
			dagLoader: setupMockLoader("test-dag", nil, errors.New("permission denied")),
			remoteLoader: func(context.Context, string) (*ir.DAG, error) {
				return testDAG, nil // should NOT be called
			},
			expectError:       true,
			expectErrContains: "permission denied",
		},
		{
			name:      "nil local loader + remote hit",
			dagLoader: nil,
			remoteLoader: func(context.Context, string) (*ir.DAG, error) {
				return testDAG, nil
			},
			expectDAG:   testDAG,
			expectError: false,
		},
		{
			name:      "nil local loader + remote returns nil dag",
			dagLoader: nil,
			remoteLoader: func(context.Context, string) (*ir.DAG, error) {
				return nil, nil
			},
			expectError:       true,
			expectErrContains: "not found locally or remotely",
		},
		{
			name:      "nil local loader + remote returns error",
			dagLoader: nil,
			remoteLoader: func(context.Context, string) (*ir.DAG, error) {
				return nil, errors.New("remote unavailable")
			},
			expectError:       true,
			expectErrContains: "remote DAG load failed",
		},
		{
			name:              "nil local loader + no remote loader",
			dagLoader:         nil,
			remoteLoader:      nil,
			expectError:       true,
			expectErrContains: "no local DAG store and no remote loader",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			loader := newDAGLoader(&ir.DAG{}, tt.dagLoader, tt.remoteLoader)

			dag, err := loader.GetDAG(ctx, "test-dag")

			if tt.expectError {
				require.Error(t, err)
				if tt.expectErrContains != "" {
					assert.Contains(t, err.Error(), tt.expectErrContains)
				}
				assert.Nil(t, dag)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tt.expectDAG, dag)
			}

			// Assert mock expectations for the DAG store (when a mock is used).
			if loader, ok := tt.dagLoader.(*mockDAGLoader); ok {
				loader.AssertExpectations(t)
			}
		})
	}
}

// A child DAG that is found where the links of its caller's file lead is named
// beside the caller's entry, if that is the same file.
func TestDAGLoaderNamesChildByEntry(t *testing.T) {
	t.Parallel()

	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	mount := filepath.Join(dir, "team")
	data := filepath.Join(mount, "..data-v1")
	require.NoError(t, os.MkdirAll(data, 0o750))
	for _, name := range []string{"child.yaml", "other.yaml"} {
		require.NoError(t, os.WriteFile(filepath.Join(data, name), nil, 0o600))
	}
	require.NoError(t, os.WriteFile(filepath.Join(mount, "other.yaml"), nil, 0o600))
	for _, name := range []string{"child.yaml", "alias.yaml"} {
		if err := os.Symlink(filepath.Join("..data-v1", "child.yaml"), filepath.Join(mount, name)); err != nil {
			t.Skipf("symlink creation is unavailable: %v", err)
		}
	}

	caller := &ir.DAG{SourceFile: filepath.Join(data, "etl.yaml"), IdentityFile: filepath.Join(mount, "etl.yaml")}
	child := ir.DAG{SourceFile: filepath.Join(data, "child.yaml")}
	alias := ir.DAG{SourceFile: child.SourceFile, IdentityFile: filepath.Join(data, "alias.yaml")}
	for name, tt := range map[string]struct {
		caller *ir.DAG
		name   string
		found  ir.DAG
		want   string
	}{
		"Beside":       {caller, "./child", child, filepath.Join(mount, "child.yaml")},
		"BesideLink":   {caller, "./alias.yaml", alias, filepath.Join(mount, "alias.yaml")},
		"ByPath":       {caller, "team/..data-v1/alias", alias, alias.IdentityFile},
		"AnotherFile":  {caller, "./other", ir.DAG{SourceFile: filepath.Join(data, "other.yaml")}, ""},
		"NoEntry":      {caller, "./gone", ir.DAG{SourceFile: filepath.Join(data, "gone.yaml")}, ""},
		"OwnEntry":     {caller, "child", ir.DAG{SourceFile: child.SourceFile, IdentityFile: filepath.Join(dir, "child.yaml")}, filepath.Join(dir, "child.yaml")},
		"CallerNoLink": {&ir.DAG{SourceFile: caller.SourceFile}, "./child", child, ""},
	} {
		local := new(mockDAGLoader)
		local.On("GetDetails", mock.Anything, tt.name, mock.Anything).Return(&tt.found, nil)
		dag, err := newDAGLoader(tt.caller, local, nil).GetDAG(t.Context(), tt.name)
		require.NoError(t, err)
		assert.Equal(t, tt.want, dag.IdentityFile, name)
	}
}
