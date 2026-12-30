// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package storage keeps the sandboxes of a host in its folder, Host.Dir,
// whose layout layout.go shows (Spec 117). It owns the files and the locks
// of that folder: the folders of named sandboxes by namespace and of the
// sandboxes of DAG runs, the record and the state of each sandbox, the
// settings of the host, the shares of the sandboxes that run and the turns
// of those that wait for one, the space in use and the deletions that free
// it, the ID of the folder, and the credentials with which people signed
// agent CLIs in. It starts no process and speaks to no owner.
//
// List reads the folders of named sandboxes; the owner of a sandbox writes
// in its folder whether the sandbox runs and which steps use it, which List
// trusts only while the owner holds its lock. ReportSettings tells the
// settings that hold on the host, where each comes from, and what the
// sandboxes use of its limits.
//
// ListCache lists the images and builds of agent CLIs that a host keeps for
// its sandboxes, with the sandboxes that need each image, and DeleteCache
// and DeleteUnusedCache delete those that nothing needs.
//
// SignInDir, SignIns, SignOut, and DeleteSignIns keep, for each namespace,
// the folders that hold the credentials with which people signed agent CLIs
// in. Package sandboxstep gives such a credential to the commands of a CLI
// alone.
package storage
