// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/dagucloud/dagu/v2/internal/tools/llmsgen"
)

func main() {
	sourceDir := flag.String("source", filepath.Join("skills", "dagu"), "directory containing the bundled Dagu skill")
	sourcePrefix := flag.String("source-prefix", filepath.ToSlash(filepath.Join("skills", "dagu")), "source path prefix written into the generated links")
	indexPath := flag.String("output", "llms.txt", "path to write the index")
	fullPath := flag.String("full-output", "llms-full.txt", "path to write the full reference")
	flag.Parse()

	err := llmsgen.WriteFiles(*indexPath, *fullPath, llmsgen.Options{
		SourceDir:    *sourceDir,
		SourcePrefix: *sourcePrefix,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
