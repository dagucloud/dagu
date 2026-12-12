// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package untrusted

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os/user"
	"strconv"
	"strings"
)

// accountFiles reads the accounts and the groups of the host as os/user does
// without cgo: from the files /etc/passwd and /etc/group.
type accountFiles struct {
	lookupUser  func(id string) (*user.User, error)
	lookupGroup func(id string) (*user.Group, error)
	// passwd opens the file of the accounts, for their primary group IDs.
	passwd func() (io.ReadCloser, error)
}

// checkFreeID fails when the ID of the restricted user is the user ID, the
// primary group ID or the group ID of an account or a group in the account
// files of the host (Spec 103, "The restricted user"): the private folders of
// an isolated step let the group of that ID pass them, so no other account may
// hold it. An ID that the files do not name is free, and any other error
// fails the check. Other sources of accounts, such as NSS, are the duty of the
// operator.
func checkFreeID(id uint32, files accountFiles) error {
	name := strconv.FormatUint(uint64(id), 10)
	account, err := files.lookupUser(name)
	if err == nil {
		return fmt.Errorf("the restricted user ID %s (sandbox.uid) is the user account %q of the host", name, account.Username)
	}
	if !unknownID(err) {
		return fmt.Errorf("look up the restricted user ID %s (sandbox.uid): %w", name, err)
	}
	group, err := files.lookupGroup(name)
	if err == nil {
		return fmt.Errorf("the restricted user ID %s (sandbox.uid) is the group %q of the host", name, group.Name)
	}
	if !unknownID(err) {
		return fmt.Errorf("look up the restricted group ID %s (sandbox.uid): %w", name, err)
	}
	return checkPrimaryGroup(name, files.passwd)
}

// checkPrimaryGroup fails when an account of the file of passwd has the
// primary group ID id, which no line of the groups may name.
func checkPrimaryGroup(id string, passwd func() (io.ReadCloser, error)) error {
	file, err := passwd()
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the accounts of the host for the restricted group ID %s (sandbox.uid): %w", id, err)
	}
	defer func() { _ = file.Close() }()
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		// name:password:UID:GID:comment:home:shell
		fields := strings.Split(scanner.Text(), ":")
		if len(fields) >= 4 && !strings.HasPrefix(fields[0], "#") && fields[3] == id {
			return fmt.Errorf("the restricted user ID %s (sandbox.uid) is the primary group of the user account %q of the host", id, fields[0])
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read the accounts of the host for the restricted group ID %s (sandbox.uid): %w", id, err)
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
