// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"sync"

	"github.com/dagucloud/dagu/v3/internal/cmn/crypto"
	"github.com/dagucloud/dagu/v3/internal/cmn/desktop"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/spf13/cobra"
)

var (
	// launchIDFlag names the launch that the host recorded before it
	// started the desktop service (Spec 110).
	launchIDFlag = commandLineFlag{
		name:   "launch-id",
		usage:  "ID of this launch of the Dagu Desktop service, written with its process ID to the runtime folder",
		hidden: true,
	}
	// reportPipeFlag names the inherited pipe on which the desktop service
	// reports how its listeners came up (Spec 110).
	reportPipeFlag = commandLineFlag{
		name:   "report-pipe",
		usage:  "Number of an inherited pipe on which the Dagu Desktop service reports its URL",
		hidden: true,
	}
)

// desktopLaunch is what the host passed the desktop service for one launch.
type desktopLaunch struct {
	// id is the launch ID, or empty.
	id string
	// report is the pipe to report on, or nil.
	report *reportPipe
}

// checkLaunchFlags refuses --launch-id and --report-pipe without the
// lifeline, and values of the wrong form.
func checkLaunchFlags(cmd *cobra.Command, service bool) error {
	for _, name := range []string{launchIDFlag.name, reportPipeFlag.name} {
		if flagChanged(cmd, name) && !service {
			return fmt.Errorf("--%s needs --%s=%s", name, lifelineFlag.name, lifelineStdin)
		}
	}
	if flagChanged(cmd, launchIDFlag.name) {
		id, _ := cmd.Flags().GetString(launchIDFlag.name)
		if err := desktop.CheckLaunchID(id); err != nil {
			return fmt.Errorf("--%s: %w", launchIDFlag.name, err)
		}
	}
	if flagChanged(cmd, reportPipeFlag.name) {
		if _, err := reportPipeNumber(cmd); err != nil {
			return err
		}
	}
	return nil
}

// readDesktopLaunch returns the launch that the flags of the desktop
// service name, and opens its report pipe. It fails when the report pipe
// names no open pipe.
func readDesktopLaunch(cmd *cobra.Command) (desktopLaunch, error) {
	id, _ := cmd.Flags().GetString(launchIDFlag.name)
	launch := desktopLaunch{id: id}
	if !flagChanged(cmd, reportPipeFlag.name) {
		return launch, nil
	}
	n, err := reportPipeNumber(cmd)
	if err != nil {
		return launch, err
	}
	file, err := openReportPipe(n)
	if err != nil {
		return launch, fmt.Errorf("--%s %d: %w", reportPipeFlag.name, n, err)
	}
	launch.report = &reportPipe{file: file}
	return launch, nil
}

func flagChanged(cmd *cobra.Command, name string) bool {
	flag := cmd.Flags().Lookup(name)
	return flag != nil && flag.Changed
}

func reportPipeNumber(cmd *cobra.Command) (uintptr, error) {
	value, _ := cmd.Flags().GetString(reportPipeFlag.name)
	// Descriptors and handles both fit 31 bits; a larger number would be
	// cut short to another one.
	n, err := strconv.ParseUint(value, 10, 31)
	if err != nil {
		return 0, fmt.Errorf("--%s takes the number of an inherited pipe, not %q", reportPipeFlag.name, value)
	}
	return uintptr(n), nil
}

// launchReport is the line the desktop service writes to its report pipe.
type launchReport struct {
	InstanceID string `json:"instanceId"`
	// URL is the address a browser opens, or nil when TCP does not listen.
	URL         *string `json:"url"`
	TCPError    string  `json:"tcpError,omitempty"`
	SocketError string  `json:"socketError,omitempty"`
	// StoreKeyFingerprint is the fingerprint of the store key the service
	// uses, never the key.
	StoreKeyFingerprint string `json:"storeKeyFingerprint,omitempty"`
}

// launchFailure is the line the desktop service writes to its report pipe
// in place of a launchReport when it cannot use its data folder.
type launchFailure struct {
	Error string `json:"error"`
}

// newLaunchReport returns the report of a service that listens at url, or
// not on TCP when url is empty, with tcpErr and socketErr saying why a
// listener does not listen, and that uses the store key of dataDir.
func newLaunchReport(ctx context.Context, instanceID, url string, tcpErr, socketErr error, dataDir string) launchReport {
	report := launchReport{InstanceID: instanceID}
	if url != "" {
		report.URL = &url
	}
	if tcpErr != nil {
		report.TCPError = tcpErr.Error()
	}
	if socketErr != nil {
		report.SocketError = socketErr.Error()
	}
	// The service has resolved the key as it opened its stores.
	if key, err := crypto.LookupKey(dataDir); err != nil {
		logger.Warn(ctx, "Reporting no store key fingerprint", tag.Error(err))
	} else if key != "" {
		report.StoreKeyFingerprint = crypto.Fingerprint(key)
	}
	return report
}

// reportPipe is the pipe on which the desktop service reports once how its
// listeners came up. A nil reportPipe reports nothing.
type reportPipe struct {
	mu sync.Mutex
	// file is the pipe until the report is written or the pipe closed.
	file *os.File
}

// send writes line, a launchReport or a launchFailure, as one line of JSON
// and closes the pipe. Later calls write nothing.
func (p *reportPipe) send(ctx context.Context, line any) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.file == nil {
		return
	}
	data, err := json.Marshal(line)
	if err == nil {
		_, err = p.file.Write(append(data, '\n'))
	}
	if err != nil {
		logger.Warn(ctx, "Failed to write the report pipe", tag.Error(err))
	}
	_ = p.file.Close()
	p.file = nil
}

// close closes the pipe without a report, if it has none yet, so that the
// host reads an empty pipe from a service that stopped before it reported.
func (p *reportPipe) close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.file != nil {
		_ = p.file.Close()
		p.file = nil
	}
}
