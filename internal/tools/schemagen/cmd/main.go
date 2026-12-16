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
	referencePath := flag.String("reference", filepath.Join("skills", "dagu", "references", "steptypes.md"), "path of the skill reference that holds the table of the built-in agent CLIs")
	flag.Parse()

	if err := schemagen.WriteFile(*schemaPath); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := schemagen.WriteReference(*referencePath); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
