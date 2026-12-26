// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package owner

import (
	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

// measure records the bytes that the sandbox takes on the disk of the
// host, unless it took as many when it was last measured.
func (o *owner) measure() {
	n, err := sandbox.DiskUsage(o.cfg.Dir)
	if err != nil {
		o.log.Printf("measure the sandbox: %v", err)
		return
	}
	if o.machine != nil {
		n += o.machine.Scratch()
	}
	if n == o.size {
		return
	}
	if err := o.box.SetSize(n); err != nil {
		o.log.Printf("measure the sandbox: %v", err)
		return
	}
	o.size = n
}

// markUsed records that a step uses the sandbox and its image now.
func (o *owner) markUsed() {
	err := o.box.MarkUsed()
	if err == nil {
		err = o.images.Touch(o.img.Digest)
	}
	if err != nil {
		o.log.Printf("record the use of the sandbox: %v", err)
	}
}
