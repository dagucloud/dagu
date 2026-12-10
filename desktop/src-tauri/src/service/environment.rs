// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//! The environment of the user's sessions, from which Dagu Desktop reads the
//! Dagu profile (RFC 033 §Profile resolution): on macOS and Linux, that of an
//! interactive login shell, read as Spec 109 reads its `PATH`; on Windows,
//! the user and system variables of the registry.

#[cfg(unix)]
pub(crate) use unix::{login_environment, login_shell};
#[cfg(windows)]
pub(crate) use windows::login_environment;

#[cfg(unix)]
mod unix {
    use std::ffi::OsString;
    use std::io::{self, Read};
    use std::os::unix::ffi::OsStringExt;
    use std::os::unix::process::CommandExt;
    use std::path::{Path, PathBuf};
    use std::process::{Command, Stdio};
    use std::sync::mpsc;
    use std::sync::{Arc, Mutex};
    use std::thread;
    use std::time::{Duration, Instant};

    use crate::service::os::{account_home, account_shell};

    /// Lets shell startup files skip slow setup (Spec 109).
    const RESOLVING: &str = "DAGU_RESOLVING_ENVIRONMENT";
    /// How long the shell may take to print its environment (Spec 109).
    const TIMEOUT: Duration = Duration::from_secs(10);
    /// How long the output may stay open once the shell exits, held by a
    /// process that a startup file moved out of the shell's process group.
    const OUTPUT_WAIT: Duration = Duration::from_secs(1);
    /// The most output that the app reads from the shell.
    const MAX_OUTPUT: usize = 16 << 20;
    const POLL: Duration = Duration::from_millis(20);
    const BEGIN: &[u8] = b"__DAGU_DESKTOP_ENVIRONMENT_BEGIN__";
    const END: &[u8] = b"__DAGU_DESKTOP_ENVIRONMENT_END__";

    /// Returns the environment that an interactive login shell of the user
    /// sets.
    pub(crate) fn login_environment() -> io::Result<Vec<(OsString, OsString)>> {
        read(&login_shell()?, &account_home()?)
    }

    /// Returns the login shell of the user: the shell of `SHELL`, or of the
    /// account database when `SHELL` is not an absolute path.
    pub(crate) fn login_shell() -> io::Result<PathBuf> {
        std::env::var_os("SHELL")
            .map(PathBuf::from)
            .filter(|shell| shell.is_absolute())
            .map_or_else(account_shell, Ok)
    }

    /// Runs shell as an interactive login shell in home, in a session of its
    /// own, and returns the environment it prints.
    pub(super) fn read(shell: &Path, home: &Path) -> io::Result<Vec<(OsString, OsString)>> {
        let script = format!(
            "echo {}; /usr/bin/env -0; echo {}",
            String::from_utf8_lossy(BEGIN),
            String::from_utf8_lossy(END)
        );
        let mut command = Command::new(shell);
        command
            .args(["-l", "-i", "-c", &script])
            .env(RESOLVING, "1")
            .current_dir(home)
            .stdin(Stdio::null())
            .stdout(Stdio::piped())
            .stderr(Stdio::null());
        // Without a controlling terminal, the interactive shell cannot read
        // from or take over the terminal of the app.
        // SAFETY: setsid is async-signal-safe.
        unsafe {
            command.pre_exec(|| {
                if libc::setsid() == -1 {
                    return Err(io::Error::last_os_error());
                }
                Ok(())
            });
        }
        let mut child = command.spawn()?;
        let mut stdout = child.stdout.take().expect("standard output is piped");
        let output = Arc::new(Mutex::new(Vec::new()));
        let (done, finished) = mpsc::channel();
        let reading = Arc::clone(&output);
        thread::spawn(move || {
            let mut chunk = [0; 8192];
            while let Ok(read @ 1..) = stdout.read(&mut chunk) {
                let mut output = reading.lock().unwrap();
                // A process that a startup file moved to a session of its own
                // may keep writing; the environment fits well below this.
                if output.len() >= MAX_OUTPUT {
                    break;
                }
                output.extend_from_slice(&chunk[..read]);
            }
            let _ = done.send(());
        });
        let deadline = Instant::now() + TIMEOUT;
        let exited = loop {
            match child.try_wait()? {
                Some(_) => break true,
                None if Instant::now() >= deadline => break false,
                None => thread::sleep(POLL),
            }
        };
        // Ends what the startup files left in the shell's process group,
        // which setsid made the group of the shell's ID.
        if let Ok(group) = libc::pid_t::try_from(child.id()) {
            // SAFETY: kill has no memory preconditions.
            unsafe { libc::kill(-group, libc::SIGKILL) };
        }
        let _ = child.wait();
        if !exited {
            return Err(io::Error::new(
                io::ErrorKind::TimedOut,
                format!(
                    "{} printed no environment within {} seconds",
                    shell.display(),
                    TIMEOUT.as_secs()
                ),
            ));
        }
        let _ = finished.recv_timeout(OUTPUT_WAIT);
        let output = output.lock().unwrap();
        parse(&output)
            .ok_or_else(|| io::Error::other(format!("{} printed no environment", shell.display())))
    }

    /// Returns the variables that `env -0` printed between the markers of
    /// output, or None when it printed none.
    pub(super) fn parse(output: &[u8]) -> Option<Vec<(OsString, OsString)>> {
        let begin = find(output, BEGIN)? + BEGIN.len();
        let rest = &output[begin..];
        let end = rest.windows(END.len()).rposition(|window| window == END)?;
        let variables: Vec<_> = rest[..end]
            .strip_prefix(b"\n")
            .unwrap_or(&rest[..end])
            .split(|byte| *byte == 0)
            .filter_map(|entry| {
                let equals = entry.iter().position(|byte| *byte == b'=')?;
                let (name, value) = (&entry[..equals], &entry[equals + 1..]);
                (!name.is_empty() && name != RESOLVING.as_bytes()).then(|| {
                    (
                        OsString::from_vec(name.to_vec()),
                        OsString::from_vec(value.to_vec()),
                    )
                })
            })
            .collect();
        (!variables.is_empty()).then_some(variables)
    }

    fn find(data: &[u8], needle: &[u8]) -> Option<usize> {
        data.windows(needle.len())
            .position(|window| window == needle)
    }
}

#[cfg(windows)]
mod windows {
    use std::ffi::{OsString, c_void};
    use std::io;
    use std::os::windows::ffi::OsStringExt;
    use std::os::windows::io::{AsRawHandle, FromRawHandle, OwnedHandle};
    use std::{ptr, slice};

    use windows_sys::Win32::Security::{TOKEN_DUPLICATE, TOKEN_QUERY};
    use windows_sys::Win32::System::Environment::{
        CreateEnvironmentBlock, DestroyEnvironmentBlock,
    };
    use windows_sys::Win32::System::Threading::{GetCurrentProcess, OpenProcessToken};

    /// Returns the environment of a new logon of the user: the system and
    /// user variables of the registry, without what the app inherited.
    pub(crate) fn login_environment() -> io::Result<Vec<(OsString, OsString)>> {
        let mut token = ptr::null_mut();
        // SAFETY: token outlives the call, which stores a handle in it.
        if unsafe {
            OpenProcessToken(
                GetCurrentProcess(),
                TOKEN_QUERY | TOKEN_DUPLICATE,
                &mut token,
            )
        } == 0
        {
            return Err(io::Error::last_os_error());
        }
        // SAFETY: token is an open handle that nothing else owns.
        let token = unsafe { OwnedHandle::from_raw_handle(token) };
        let mut block: *mut c_void = ptr::null_mut();
        // SAFETY: block outlives the call; FALSE leaves out the variables of
        // this process.
        if unsafe { CreateEnvironmentBlock(&mut block, token.as_raw_handle(), 0) } == 0 {
            return Err(io::Error::last_os_error());
        }
        let mut variables = Vec::new();
        let mut entry = block.cast::<u16>().cast_const();
        loop {
            // SAFETY: the block holds NUL-terminated entries and ends with an
            // empty one.
            let length = (0..)
                .take_while(|offset| unsafe { *entry.add(*offset) } != 0)
                .count();
            if length == 0 {
                break;
            }
            // SAFETY: the entry holds length units before its NUL.
            let text = unsafe { slice::from_raw_parts(entry, length) };
            // The names of hidden variables, such as `=C:`, start with `=`.
            if let Some(equals) = text
                .iter()
                .skip(1)
                .position(|unit| *unit == u16::from(b'='))
                .map(|offset| offset + 1)
            {
                variables.push((
                    OsString::from_wide(&text[..equals]),
                    OsString::from_wide(&text[equals + 1..]),
                ));
            }
            // SAFETY: the next entry starts after the NUL.
            entry = unsafe { entry.add(length + 1) };
        }
        // SAFETY: block came from CreateEnvironmentBlock.
        unsafe { DestroyEnvironmentBlock(block) };
        Ok(variables)
    }
}

#[cfg(all(test, unix))]
mod tests {
    use std::ffi::OsString;
    use std::fs;
    use std::os::unix::fs::PermissionsExt;

    use super::unix::{parse, read};
    use crate::service::testing::TestDir;

    /// Stands in for a login shell whose startup files print a line and set
    /// a variable that holds a line break.
    const SHELL: &str = r#"#!/bin/sh
echo "Welcome"
export DAGU_TZ='Asia/Tokyo
second line'
shift 3
exec /bin/sh -c "$1"
"#;

    #[test]
    fn read_returns_the_variables_of_the_shell() {
        let dir = TestDir::new();
        let shell = dir.0.join("shell");
        fs::write(&shell, SHELL).unwrap();
        fs::set_permissions(&shell, fs::Permissions::from_mode(0o755)).unwrap();

        let env = read(&shell, &dir.0).unwrap();

        let value = |name: &str| {
            env.iter()
                .find(|(key, _)| key == name)
                .map(|(_, value)| value.clone())
        };
        assert_eq!(
            value("DAGU_TZ"),
            Some(OsString::from("Asia/Tokyo\nsecond line"))
        );
        assert_eq!(value("DAGU_RESOLVING_ENVIRONMENT"), None);
        assert!(parse(b"Welcome\n").is_none());
    }
}
