// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! The native dialog that asks for the username and password of a Dagu
//! administrator. A password passes only through native dialogs, never the
//! WebView (RFC 033 §Local transport and the desktop user).
//!
//! | OS | Dialog |
//! | --- | --- |
//! | macOS | `display dialog` of AppleScript, once for each |
//! | Windows | The credentials dialog of Windows (`CredUIPromptForCredentialsW`) |
//! | Linux | zenity, else kdialog |

use std::io;

/// A username and a password that the user typed.
pub(super) struct Typed {
    pub(super) username: String,
    pub(super) password: String,
}

/// Asks for a username, with username filled in, and a password, explaining
/// message. It returns None when the user cancels.
pub(super) fn credentials(message: &str, username: &str) -> io::Result<Option<Typed>> {
    os::credentials(message, username)
}

#[cfg(target_os = "macos")]
mod os {
    use std::io;
    use std::process::{Command, Stdio};

    use super::Typed;
    use crate::i18n::tf;

    const OSASCRIPT: &str = "/usr/bin/osascript";

    pub(super) fn credentials(message: &str, username: &str) -> io::Result<Option<Typed>> {
        let Some(username) = ask(message, username, false)? else {
            return Ok(None);
        };
        let Some(password) = ask(
            &tf("setup.passwordOf", &[("username", &username)]),
            "",
            true,
        )?
        else {
            return Ok(None);
        };
        Ok(Some(Typed { username, password }))
    }

    /// Asks for one line in a dialog with message and answer filled in,
    /// hidden as it is typed with hidden. The text goes to the script as an
    /// argument, never as code.
    fn ask(message: &str, answer: &str, hidden: bool) -> io::Result<Option<String>> {
        let hidden = if hidden { " with hidden answer" } else { "" };
        let script = format!(
            "on run argv\n\
             text returned of (display dialog (item 1 of argv) default answer (item 2 of argv)\
             {hidden} with title \"Dagu\" with icon note)\n\
             end run"
        );
        let output = Command::new(OSASCRIPT)
            .arg("-e")
            .arg(script)
            .args([message, answer])
            .stdin(Stdio::null())
            .stderr(Stdio::null())
            .output()?;
        // Cancel ends the script with an error.
        if !output.status.success() {
            return Ok(None);
        }
        let mut text = String::from_utf8(output.stdout).map_err(io::Error::other)?;
        if text.ends_with('\n') {
            text.pop();
        }
        Ok(Some(text))
    }
}

#[cfg(all(unix, not(target_os = "macos")))]
mod os {
    use std::io;
    use std::process::{Command, Output, Stdio};

    use super::Typed;
    use crate::i18n::{t, tf};

    const TITLE: &str = "Dagu";

    pub(super) fn credentials(message: &str, username: &str) -> io::Result<Option<Typed>> {
        match zenity(message, username) {
            Err(err) if err.kind() == io::ErrorKind::NotFound => kdialog(message, username),
            typed => typed,
        }
        .map_err(|err| match err.kind() {
            io::ErrorKind::NotFound => io::Error::other(t("setup.needsZenity")),
            _ => err,
        })
    }

    /// Asks with two zenity dialogs, the first with username filled in.
    fn zenity(message: &str, username: &str) -> io::Result<Option<Typed>> {
        let title = format!("--title={TITLE}");
        let (text, entry) = (
            format!("--text={message}"),
            format!("--entry-text={username}"),
        );
        let Some(username) = run(Command::new("zenity").args([
            "--entry",
            title.as_str(),
            text.as_str(),
            entry.as_str(),
        ]))?
        else {
            return Ok(None);
        };
        let Some(password) = run(Command::new("zenity").args(["--password", title.as_str()]))?
        else {
            return Ok(None);
        };
        Ok(Some(Typed { username, password }))
    }

    /// Asks with two kdialog dialogs.
    fn kdialog(message: &str, username: &str) -> io::Result<Option<Typed>> {
        let Some(username) =
            run(Command::new("kdialog").args(["--title", TITLE, "--inputbox", message, username]))?
        else {
            return Ok(None);
        };
        let prompt = tf("setup.passwordOf", &[("username", &username)]);
        let Some(password) =
            run(Command::new("kdialog").args(["--title", TITLE, "--password", prompt.as_str()]))?
        else {
            return Ok(None);
        };
        Ok(Some(Typed { username, password }))
    }

    /// Runs a dialog and returns what it prints without the last line
    /// break, or None when the user cancels it.
    fn run(command: &mut Command) -> io::Result<Option<String>> {
        let Output { status, stdout, .. } = command
            .stdin(Stdio::null())
            .stderr(Stdio::null())
            .output()?;
        if !status.success() {
            return Ok(None);
        }
        let mut text = String::from_utf8(stdout).map_err(io::Error::other)?;
        if text.ends_with('\n') {
            text.pop();
        }
        Ok(Some(text))
    }
}

#[cfg(windows)]
mod os {
    use std::ffi::OsStr;
    use std::io;
    use std::os::windows::ffi::OsStrExt;
    use std::ptr;

    use windows_sys::Win32::Foundation::{ERROR_CANCELLED, NO_ERROR};
    use windows_sys::Win32::Security::Credentials::{
        CREDUI_FLAGS_ALWAYS_SHOW_UI, CREDUI_FLAGS_DO_NOT_PERSIST,
        CREDUI_FLAGS_EXCLUDE_CERTIFICATES, CREDUI_FLAGS_GENERIC_CREDENTIALS, CREDUI_INFOW,
        CREDUI_MAX_USERNAME_LENGTH, CredUIPromptForCredentialsW,
    };

    use super::Typed;

    const TITLE: &str = "Dagu";
    /// The longest password that the dialog takes (`CREDUI_MAX_PASSWORD_LENGTH`).
    const MAX_PASSWORD_LENGTH: usize = 256;

    pub(super) fn credentials(message: &str, username: &str) -> io::Result<Option<Typed>> {
        let (message, title) = (wide(message), wide(TITLE));
        let info = CREDUI_INFOW {
            cbSize: size_of::<CREDUI_INFOW>() as u32,
            hwndParent: ptr::null_mut(),
            pszMessageText: message.as_ptr(),
            pszCaptionText: title.as_ptr(),
            hbmBanner: ptr::null_mut(),
        };
        let mut user = vec![0u16; CREDUI_MAX_USERNAME_LENGTH as usize + 1];
        for (unit, typed) in user
            .iter_mut()
            .zip(OsStr::new(username).encode_wide())
            .take(CREDUI_MAX_USERNAME_LENGTH as usize)
        {
            *unit = typed;
        }
        let mut password = vec![0u16; MAX_PASSWORD_LENGTH + 1];
        let mut save = 0;
        // SAFETY: info, title, user, and password outlive the call; the
        // buffers are NUL-terminated and their lengths include the NUL.
        let code = unsafe {
            CredUIPromptForCredentialsW(
                &info,
                title.as_ptr(),
                ptr::null(),
                0,
                user.as_mut_ptr(),
                user.len() as u32,
                password.as_mut_ptr(),
                password.len() as u32,
                &mut save,
                CREDUI_FLAGS_GENERIC_CREDENTIALS
                    | CREDUI_FLAGS_ALWAYS_SHOW_UI
                    | CREDUI_FLAGS_DO_NOT_PERSIST
                    | CREDUI_FLAGS_EXCLUDE_CERTIFICATES,
            )
        };
        let typed = match code {
            NO_ERROR => Ok(Some(Typed {
                username: text(&user)?,
                password: text(&password)?,
            })),
            ERROR_CANCELLED => Ok(None),
            code => Err(io::Error::from_raw_os_error(code as i32)),
        };
        password.fill(0);
        typed
    }

    fn wide(text: &str) -> Vec<u16> {
        OsStr::new(text).encode_wide().chain([0]).collect()
    }

    /// Returns the string before the NUL of buffer.
    fn text(buffer: &[u16]) -> io::Result<String> {
        let length = buffer
            .iter()
            .position(|unit| *unit == 0)
            .unwrap_or(buffer.len());
        String::from_utf16(&buffer[..length]).map_err(io::Error::other)
    }
}
