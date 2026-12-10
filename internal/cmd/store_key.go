// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"fmt"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/crypto"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
)

// storeKeyError refuses the store key of a data folder. Its message names
// the folder and the key file, never the key.
type storeKeyError struct {
	dataDir string
	// missing is set when there is no key; otherwise the key has another
	// fingerprint than the recorded one.
	missing bool
}

func (e *storeKeyError) Error() string {
	if e.missing {
		return fmt.Sprintf("Store key missing for %s: set the key that encrypted it in DAGU_ENCRYPTION_KEY or %s",
			e.dataDir, crypto.KeyFile(e.dataDir))
	}
	return fmt.Sprintf("Store key for %s differs from the one Dagu Desktop recorded", e.dataDir)
}

// checkStoreKey applies the store key rules of desktop mode (Spec 110)
// before any store opens. A key must exist and match the fingerprint Dagu
// Desktop records for the data folder. Without a recorded fingerprint, a
// missing key is refused while a store holds encrypted values. The process
// may generate a key later only when it starts with no key and no encrypted
// value. Outside desktop mode it does nothing.
func checkStoreKey(ctx context.Context, cfg *config.Config) error {
	if cfg.Desktop == nil {
		return nil
	}
	dataDir := cfg.Paths.DataDir
	key, err := crypto.LookupKey(dataDir)
	if err != nil {
		return err
	}
	recorded := cfg.Desktop.StoreKeyFingerprint
	switch {
	case key != "" && recorded != "" && crypto.Fingerprint(key) != recorded:
		return &storeKeyError{dataDir: dataDir}
	case key == "" && recorded != "":
		return &storeKeyError{dataDir: dataDir, missing: true}
	case key == "":
		encrypted, err := holdsEncryptedValues(ctx, cfg)
		if err != nil {
			return err
		}
		if encrypted {
			return &storeKeyError{dataDir: dataDir, missing: true}
		}
		return nil
	}
	crypto.DisableKeyGeneration()
	return nil
}

// holdsEncryptedValues reports whether a store of the data folder, the CLI
// contexts included, holds a value encrypted with the store key.
func holdsEncryptedValues(ctx context.Context, cfg *config.Config) (bool, error) {
	contexts, err := hasStoredContexts(cfg.Paths.ContextsDir)
	if err != nil || contexts {
		return contexts, err
	}
	return file.HoldsEncryptedValues(ctx, cfg)
}
