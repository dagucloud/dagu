// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox

// DefaultImage is the image of a sandbox whose description names none
// (Spec 117, "Which Sandbox a Step Uses"). A named sandbox without an image
// is used as it is, and is made from DefaultImage when it does not exist.
const DefaultImage = "node:26"
