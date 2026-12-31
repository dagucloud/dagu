// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"context"
	"errors"
	"os"
	"strings"

	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime"
)

func NewTestExecutorForTest(step ir.Step, prompt string, script string, workDir string) *harnessExecutor {
	return &harnessExecutor{
		step:    step,
		prompt:  prompt,
		script:  script,
		workDir: workDir,
	}
}

func NewTestExecutorWithProviderConfigsForTest(step ir.Step, prompt string, script string, workDir string, configs ...providerConfig) *harnessExecutor {
	return &harnessExecutor{
		step:    step,
		configs: configs,
		prompt:  prompt,
		script:  script,
		workDir: workDir,
	}
}

func NewTestProviderConfigForTest(name string, definition ir.HarnessDefinition, flags map[string]any) providerConfig {
	return providerConfig{
		name:       name,
		definition: &definition,
		flags:      flags,
	}
}

func (e *harnessExecutor) RunOnceForTest(ctx context.Context, cfg providerConfig) (*os.File, error) {
	return e.runOnce(ctx, cfg)
}

func SharedContainerHarnessEnvForTest(userEnv map[string]string) []string {
	return sharedContainerHarnessEnv(userEnv)
}

func ContainerUserEnvForTest(ctx context.Context) map[string]string {
	return containerUserEnv(runtime.GetEnv(ctx))
}

// MountSkillsForTest mounts skills from source, as an attempt of claude in
// the step stepName of the DAG dagName mounts them, and returns the func
// that ends the attempt.
func MountSkillsForTest(ctx context.Context, source runtime.SkillFiles, dagName, stepName string, skills []ir.SkillEntry) (string, func() error, error) {
	ctx = runtime.NewContext(ctx, &ir.DAG{Name: dagName}, "run-1", "", runtime.WithSkillFiles(source))
	files := &attemptFiles{prefix: "dagu-claude-"}
	mount, err := mountSkills(ctx, stepName, files, claudeSkillFiles, skills)
	end := func() error {
		var log strings.Builder
		files.close(&log)
		if log.Len() > 0 {
			return errors.New(log.String())
		}
		return nil
	}
	return mount.dir, end, err
}
