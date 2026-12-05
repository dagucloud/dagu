// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//! Names the program that holds the web port when the service cannot
//! listen on it (RFC 033 §Failures).

/// Finds the holder of a port once per start of the service, since each
/// lookup lists the sockets of the whole system.
#[derive(Default)]
pub(super) struct Holders {
    /// The instance and port of the latest lookup, and what it found.
    latest: Option<(String, u16, Option<String>)>,
}

impl Holders {
    /// Returns the name of the program that listens on port, which the
    /// service instance could not take, or None when it is unknown.
    pub(super) fn find(&mut self, instance: &str, port: u16) -> Option<String> {
        match &self.latest {
            Some((seen, seen_port, holder)) if seen == instance && *seen_port == port => {
                holder.clone()
            }
            _ => {
                let holder = holder(port);
                self.latest = Some((instance.to_owned(), port, holder.clone()));
                holder
            }
        }
    }
}

/// Reports whether the process pid listens on the TCP port, as the OS
/// reports it.
#[cfg(unix)]
pub(crate) fn listens(pid: u32, port: u16) -> bool {
    let process = format!("p{pid}");
    lsof(port, &["-a", &format!("-{process}"), "-Fp"])
        .lines()
        .any(|line| line == process)
}

/// Returns the command name of a process that listens on the TCP port, as
/// lsof reports it.
#[cfg(unix)]
fn holder(port: u16) -> Option<String> {
    lsof(port, &["-Fc"])
        .lines()
        .find_map(|line| line.strip_prefix('c'))
        .map(str::to_owned)
}

/// Returns what lsof prints of the processes that listen on the TCP port,
/// with fields, the fields it prints, and the processes it selects. lsof
/// sees only the processes it may inspect.
#[cfg(unix)]
fn lsof(port: u16, fields: &[&str]) -> String {
    let Some(lsof) = ["/usr/sbin/lsof", "/usr/bin/lsof", "/bin/lsof"]
        .into_iter()
        .find(|path| std::path::Path::new(path).exists())
    else {
        return String::new();
    };
    std::process::Command::new(lsof)
        .args(["-nP", "-w", "-sTCP:LISTEN"])
        .args(fields)
        .arg(format!("-iTCP:{port}"))
        .stdin(std::process::Stdio::null())
        .stderr(std::process::Stdio::null())
        .output()
        .map(|output| String::from_utf8_lossy(&output.stdout).into_owned())
        .unwrap_or_default()
}

/// Reports whether the process pid listens on the IPv4 TCP port, as the OS
/// reports it.
#[cfg(windows)]
pub(crate) fn listens(pid: u32, port: u16) -> bool {
    listeners(port).contains(&pid)
}

/// Returns the executable name of a process that listens on the IPv4 TCP
/// port, or its process ID when the process cannot be opened.
#[cfg(windows)]
fn holder(port: u16) -> Option<String> {
    use std::ffi::OsString;
    use std::os::windows::ffi::OsStringExt;
    use std::os::windows::io::{AsRawHandle, FromRawHandle, OwnedHandle};
    use std::path::Path;

    use windows_sys::Win32::System::Threading::{
        OpenProcess, PROCESS_NAME_WIN32, PROCESS_QUERY_LIMITED_INFORMATION,
        QueryFullProcessImageNameW,
    };

    /// The longest executable path that the lookup reads.
    const MAX_PATH_LENGTH: usize = 32 << 10;

    let pid = *listeners(port).first()?;
    let unknown = Some(format!("process {pid}"));
    // SAFETY: the handle, if any, is owned below.
    let process = unsafe { OpenProcess(PROCESS_QUERY_LIMITED_INFORMATION, 0, pid) };
    if process.is_null() {
        return unknown;
    }
    // SAFETY: process is an open handle that nothing else owns.
    let process = unsafe { OwnedHandle::from_raw_handle(process) };
    let mut path = vec![0u16; MAX_PATH_LENGTH];
    let mut length = path.len() as u32;
    // SAFETY: path holds length units.
    let named = unsafe {
        QueryFullProcessImageNameW(
            process.as_raw_handle(),
            PROCESS_NAME_WIN32,
            path.as_mut_ptr(),
            &mut length,
        )
    };
    if named == 0 {
        return unknown;
    }
    let path = OsString::from_wide(&path[..length as usize]);
    Path::new(&path)
        .file_name()
        .map(|name| name.to_string_lossy().into_owned())
        .or(unknown)
}

/// Returns the IDs of the processes that listen on the IPv4 TCP port, on
/// any address.
#[cfg(windows)]
fn listeners(port: u16) -> Vec<u32> {
    use std::{ptr, slice};

    use windows_sys::Win32::Foundation::NO_ERROR;
    use windows_sys::Win32::NetworkManagement::IpHelper::{
        GetExtendedTcpTable, MIB_TCPROW_OWNER_PID, MIB_TCPTABLE_OWNER_PID,
        TCP_TABLE_OWNER_PID_LISTENER,
    };
    use windows_sys::Win32::Networking::WinSock::AF_INET;

    let mut size = 0;
    // SAFETY: a null table asks only for the size.
    unsafe {
        GetExtendedTcpTable(
            ptr::null_mut(),
            &mut size,
            0,
            u32::from(AF_INET),
            TCP_TABLE_OWNER_PID_LISTENER,
            0,
        )
    };
    // u64 elements keep the table aligned.
    let mut buffer = vec![0u64; (size as usize).div_ceil(size_of::<u64>())];
    // SAFETY: buffer holds size bytes.
    let read = unsafe {
        GetExtendedTcpTable(
            buffer.as_mut_ptr().cast(),
            &mut size,
            0,
            u32::from(AF_INET),
            TCP_TABLE_OWNER_PID_LISTENER,
            0,
        )
    };
    if read != NO_ERROR {
        return Vec::new();
    }
    // SAFETY: the call filled buffer with a table of dwNumEntries rows.
    let rows: &[MIB_TCPROW_OWNER_PID] = unsafe {
        let table = &*buffer.as_ptr().cast::<MIB_TCPTABLE_OWNER_PID>();
        slice::from_raw_parts(table.table.as_ptr(), table.dwNumEntries as usize)
    };
    // The port is in network byte order in the low 16 bits.
    rows.iter()
        .filter(|row| u16::from_be(row.dwLocalPort as u16) == port)
        .map(|row| row.dwOwningPid)
        .collect()
}

#[cfg(test)]
mod tests {
    use std::net::{Ipv4Addr, TcpListener};

    use super::*;

    #[test]
    fn listens_names_the_process_of_the_listener() {
        let listener = TcpListener::bind((Ipv4Addr::LOCALHOST, 0)).unwrap();
        let port = listener.local_addr().unwrap().port();

        assert!(listens(std::process::id(), port));
        assert!(!listens(std::process::id() + 1, port));
    }
}
