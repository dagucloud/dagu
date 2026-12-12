// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package untrusted

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"strconv"
	"strings"
)

// accountFiles opens the account files of the host: passwd as /etc/passwd
// and group as /etc/group.
type accountFiles struct {
	passwd func() (io.ReadCloser, error)
	group  func() (io.ReadCloser, error)
}

// checkFreeID fails when the ID of the restricted user is the user ID or the
// primary group ID of an account of the passwd file, or the group ID of a
// group of the group file (Spec 103, "The restricted user"): the private
// folders of an isolated step let the group of that ID pass them, so no other
// account may hold it. The IDs compare as numbers, as the C library reads
// them. A file that does not exist names no ID, a row whose ID is not a number
// names none either, as the C library skips it, and an error of a read fails
// the check. Other sources of accounts, such as NSS, are the duty of the
// operator.
func checkFreeID(id uint32, files accountFiles) error {
	name := strconv.FormatUint(uint64(id), 10)
	err := scanAccounts(files.passwd, name, func(fields []string) error {
		// name:password:UID:GID:comment:home:shell
		switch {
		case len(fields) < 4:
		case sameID(fields[2], id):
			return fmt.Errorf("the restricted user ID %s (sandbox.uid) is the user account %q of the host", name, fields[0])
		case sameID(fields[3], id):
			return fmt.Errorf("the restricted user ID %s (sandbox.uid) is the primary group of the user account %q of the host", name, fields[0])
		}
		return nil
	})
	if err != nil {
		return err
	}
	return scanAccounts(files.group, name, func(fields []string) error {
		// name:password:GID:members
		if len(fields) >= 3 && sameID(fields[2], id) {
			return fmt.Errorf("the restricted user ID %s (sandbox.uid) is the group %q of the host", name, fields[0])
		}
		return nil
	})
}

// scanAccounts calls check with the fields of each row of the file that open
// opens, and returns its first error.
func scanAccounts(open func() (io.ReadCloser, error), id string, check func(fields []string) error) error {
	file, err := open()
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the account files of the host for the restricted user ID %s (sandbox.uid): %w", id, err)
	}
	defer func() { _ = file.Close() }()
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if err := check(strings.Split(line, ":")); err != nil {
			return err
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read the account files of the host for the restricted user ID %s (sandbox.uid): %w", id, err)
	}
	return nil
}

// sameID reports whether the field holds the ID id, as fileID reads it.
func sameID(field string, id uint32) bool {
	n, ok := fileID(field)
	return ok && n == id
}

// fileID reads an ID field of an account file as the files parser of glibc
// does, with strtoul in base 10 clamped to 32 bits: white space, an optional
// sign, then decimal digits, which must end the field. A value above
// 4294967295, and a negative value other than zero, read as 4294967295. ok is
// false for a field that glibc rejects, whose row names no account.
func fileID(field string) (id uint32, ok bool) {
	digits := strings.TrimLeft(field, " \t\n\v\f\r")
	negative := false
	if digits != "" && (digits[0] == '+' || digits[0] == '-') {
		negative = digits[0] == '-'
		digits = digits[1:]
	}
	if digits == "" {
		return 0, false
	}
	var n uint64
	for _, c := range []byte(digits) {
		if c < '0' || c > '9' {
			return 0, false
		}
		if n <= math.MaxUint32 {
			n = n*10 + uint64(c-'0')
		}
	}
	if n > math.MaxUint32 || (negative && n != 0) {
		return math.MaxUint32, true
	}
	return uint32(n), true
}
