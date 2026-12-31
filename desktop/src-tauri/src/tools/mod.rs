// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! The command line tool and the MCP clients that Dagu Desktop sets up
//! (RFC 033 §Command line tool, §Port, discovery and readiness). On macOS
//! and Linux both run a copy of the app's `dagu` that the app keeps. On
//! Windows the installer sets up the command line tool, and the MCP clients
//! run that `dagu.exe`, which the installer replaces.

#[cfg(unix)]
pub(crate) mod cli;
#[cfg(unix)]
mod managed;
pub(crate) mod mcp;

#[cfg(unix)]
pub(crate) use managed::refresh;
