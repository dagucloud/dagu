// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"time"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime/runstate"
	"github.com/dagucloud/dagu/v2/internal/runtimeenv"
	secretref "github.com/dagucloud/dagu/v2/internal/secret/ref"
)

type startupResolution struct {
	env               runtimeenv.Result
	envErr            error
	secrets           []string
	credentials       map[string]string
	deferredSecrets   []secretref.Ref
	secretErr         error
	binding           *nodeBinding
	nodeErr           error
	connectionErr     error
	profileValues     resolvedProfileValues
	profileErr        error
	profileName       string
	profileResolvedAt string
	profileEntries    []ir.RuntimeProfileEntry
	panicValue        any
	panicStack        []byte
}

func (a *Agent) resolveStartup(ctx context.Context) (startupResolution, error) {
	if err := ctx.Err(); err != nil {
		return startupResolution{}, err
	}
	// ponytail: Providers can outlive cancellation. Results must not mutate the run.
	snapshot := &Agent{
		dag:                     a.dag.Clone(),
		profileName:             a.profileName,
		profileResolver:         a.profileResolver,
		profileStore:            a.profileStore,
		secretStore:             a.secretStore,
		secretReferenceResolver: a.secretReferenceResolver,
		connectionChecker:       a.connectionChecker,
		identitySource:          a.identitySource,
		attemptID:               a.attemptID,
		dagRunMgr:               a.dagRunMgr,
		boundNode:               a.boundNode,
		workerID:                a.workerID,
		nodeSelector:            a.nodeSelector,
		secretValues:            a.secretValues,
		testSideEffects:         a.testSideEffects,
	}
	resolved := make(chan startupResolution, 1)
	go func() {
		var result startupResolution
		defer func() {
			result.panicValue = recover()
			if result.panicValue != nil {
				result.panicStack = debug.Stack()
			}
			resolved <- result
		}()
		result.env, result.envErr = runtimeenv.Resolve(ctx, snapshot.dag)
		snapshot.dag.Env = result.env.Env
		snapshot.dag.RuntimeResolved = true
		if ctx.Err() != nil {
			return
		}
		result.profileName = snapshot.profileName
		// Identities are checked first: a profile may hold secrets, and a
		// secret may be read with a checked identity.
		if result.connectionErr = snapshot.admitIdentities(ctx); result.connectionErr != nil || ctx.Err() != nil {
			return
		}
		result.profileValues, result.profileErr = snapshot.resolveProfile(ctx)
		result.profileName = snapshot.profileName
		result.profileResolvedAt = snapshot.profileResolvedAt
		result.profileEntries = snapshot.profileEntries
		// Secrets read profile entries. After a profile failure they are
		// skipped, so the profile error is the one reported.
		if result.profileErr != nil || ctx.Err() != nil {
			return
		}
		// Connections are checked first, since a connection secret takes
		// its token from a checked connection.
		result.connectionErr = snapshot.checkConnections(ctx)
		if result.connectionErr != nil || ctx.Err() != nil {
			return
		}
		result.secrets, result.deferredSecrets, result.secretErr = snapshot.resolveSecrets(ctx, result.profileValues)
		if result.secretErr != nil || ctx.Err() != nil {
			return
		}
		// A bound run reads its node's credentials with the DAG's.
		result.binding, result.nodeErr = snapshot.lookupBoundNode(ctx)
		if result.nodeErr != nil || ctx.Err() != nil {
			return
		}
		result.credentials, result.secretErr = snapshot.resolveCredentialRefs(ctx, result.binding)
	}()
	select {
	case result := <-resolved:
		if err := ctx.Err(); err != nil {
			return startupResolution{}, err
		}
		if result.panicValue != nil {
			logRecoveredPanic(ctx, result.panicValue, result.panicStack)
			panic(result.panicValue)
		}
		return result, nil
	case <-ctx.Done():
		return startupResolution{}, ctx.Err()
	}
}

func (a *Agent) abortStartup(ctx context.Context, attempt runstate.Attempt) (runErr error) {
	defer a.finished.Store(true)
	ctx = context.WithoutCancel(ctx)
	if !a.dry {
		if attempt == nil {
			if err := a.checkIsAlreadyRunning(ctx); err != nil {
				return err
			}
			var err error
			attempt, err = a.setupAttempt(ctx)
			if err != nil {
				return fmt.Errorf("failed to setup execution history: %w", err)
			}
		}
		a.lock.Lock()
		a.dagRunAttemptID = attempt.ID()
		a.lock.Unlock()
		if err := attempt.Open(ctx); err != nil {
			return fmt.Errorf("failed to open execution history: %w", err)
		}
		defer func() { runErr = errors.Join(runErr, attempt.Close(ctx)) }()
	}
	return a.recordStartupAbort(ctx, attempt)
}

func (a *Agent) recordStartupAbort(ctx context.Context, attempt runstate.Attempt) error {
	a.lock.Lock()
	a.startupCancel = nil
	a.startupFinishedAt = time.Now()
	a.lock.Unlock()
	a.finished.Store(true)
	if a.dry {
		return nil
	}
	return a.writeStatus(context.WithoutCancel(ctx), attempt, a.Status(ctx))
}

func bindStartupContext(ctx, startupCtx context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(startupCtx, cancel)
	if startupCtx.Err() != nil {
		cancel()
	}
	return ctx, func() {
		stop()
		cancel()
	}
}
