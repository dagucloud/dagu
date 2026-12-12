// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package untrusted

import (
	"errors"
	"fmt"
	"io/fs"
	"os/user"
	"strconv"
)

// checkFreeID fails when the ID of the restricted user is a user account or a
// group of the host (Spec 103, "The restricted user"): the private folders of
// an isolated step let the group of that ID pass them, so no other account may
// hold it. lookupUser and lookupGroup look an ID up as os/user does. An ID that
// they do not know is free, and any other error fails the check.
func checkFreeID(id uint32, lookupUser func(string) (*user.User, error), lookupGroup func(string) (*user.Group, error)) error {
	name := strconv.FormatUint(uint64(id), 10)
	account, err := lookupUser(name)
	if err == nil {
		return fmt.Errorf("the restricted user ID %s (sandbox.uid) is the user account %q of the host", name, account.Username)
	}
	if !unknownID(err) {
		return fmt.Errorf("look up the restricted user ID %s (sandbox.uid): %w", name, err)
	}
	group, err := lookupGroup(name)
	if err == nil {
		return fmt.Errorf("the restricted user ID %s (sandbox.uid) is the group %q of the host", name, group.Name)
	}
	if !unknownID(err) {
		return fmt.Errorf("look up the restricted group ID %s (sandbox.uid): %w", name, err)
	}
	return nil
}

// unknownID reports whether a lookup of an ID failed because no account or
// group has it. A host without the file of its accounts or groups has none.
func unknownID(err error) bool {
	var unknownUser user.UnknownUserIdError
	var unknownGroup user.UnknownGroupIdError
	return errors.As(err, &unknownUser) || errors.As(err, &unknownGroup) || errors.Is(err, fs.ErrNotExist)
}
