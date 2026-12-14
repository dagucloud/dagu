// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/dagucloud/dagu/v2/internal/tools/schemagen"
)

func main() {
	schemaPath := flag.String("schema", filepath.Join("internal", "cmn", "schema", "dag.schema.json"), "path of the DAG schema to update")
	flag.Parse()

	if err := schemagen.WriteFile(*schemaPath); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
