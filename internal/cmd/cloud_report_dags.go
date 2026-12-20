// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"cmp"
	"context"
	"errors"
	"math"

	"github.com/dagucloud/dagu/v2/internal/cloudreport"
	"github.com/dagucloud/dagu/v2/internal/pagination"
	"github.com/dagucloud/dagu/v2/internal/persis"
)

// cloudReportDAGs lists the DAGs of a DAG store for the reports to Dagu
// Console, as the DAG list of the web UI finds them.
type cloudReportDAGs struct {
	dags *persis.DAGRepository
}

var _ cloudreport.DAGFiles = cloudReportDAGs{}

// DAGFiles returns each DAG kept in a file that a lookup of its ID finds,
// with the file as listed.
func (d cloudReportDAGs) DAGFiles(ctx context.Context) ([]cloudreport.DAGFile, error) {
	paginator := pagination.NewPaginator(1, math.MaxInt)
	result, _, err := d.dags.List(ctx, persis.DAGListOptions{Paginator: &paginator})
	if err != nil {
		return nil, err
	}
	files := make([]cloudreport.DAGFile, 0, len(result.Items))
	for _, item := range result.Items {
		if item.Location == "" || item.Unreached {
			continue
		}
		files = append(files, cloudreport.DAGFile{
			Name: cmp.Or(item.Name, item.ID), FileName: item.ID, Path: cmp.Or(item.FileLoadPath, item.Location),
			Size: item.FileSize, ModTime: item.FileModTime,
		})
	}
	return files, nil
}

// closedProjectDAGs stands for the DAGs of a project whose stores are not
// open, which cannot be listed.
type closedProjectDAGs struct{}

var _ cloudreport.DAGFiles = closedProjectDAGs{}

// DAGFiles fails, as the project's DAGs are unknown.
func (closedProjectDAGs) DAGFiles(context.Context) ([]cloudreport.DAGFile, error) {
	return nil, errors.New("the project's stores are not open")
}
