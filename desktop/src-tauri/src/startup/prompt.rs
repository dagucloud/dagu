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

/// The username that the dialog asks for.
#[derive(Clone, Debug, PartialEq)]
pub(super) enum Username {
    /// Filled in, for the user to keep or change.
    Suggested(String),
    /// The only one there is: the dialog asks for its password alone.
    Known(String),
}

/// Asks for username and a password, explaining message. It returns None
/// when the user cancels.
pub(super) fn credentials(message: &str, username: &Username) -> io::Result<Option<Typed>> {
    os::credentials(message, username)
}

/// Returns the username, which ask asks for with message unless it is
/// known, and the text of the dialog that asks for its password, or None
/// when the user cancels. These dialogs have no labels of their own.
#[cfg(unix)]
fn ask_username(
    message: &str,
    username: &Username,
    ask: impl FnOnce(&str, &str) -> io::Result<Option<String>>,
) -> io::Result<Option<(String, String)>> {
    let (username, asking) = match username {
        Username::Known(username) => (username.clone(), format!("{message}\n\n")),
        Username::Suggested(suggested) => {
            let asking = format!("{message}\n\n{}", crate::i18n::t("setup.username"));
            let Some(username) = ask(&asking, suggested)? else {
                return Ok(None);
            };
            (username, String::new())
        }
    };
    let password_of = crate::i18n::tf("setup.passwordOf", &[("username", &username)]);
    Ok(Some((username, asking + &password_of)))
}

#[cfg(target_os = "macos")]
mod os {
    use std::io;
    use std::process::{Command, Stdio};

    use super::{Typed, Username, ask_username};

    const OSASCRIPT: &str = "/usr/bin/osascript";

    /// Asks in one dialog for the password of a known username, else first
    /// for the username.
    pub(super) fn credentials(message: &str, username: &Username) -> io::Result<Option<Typed>> {
        let Some((username, asking)) = ask_username(message, username, |text, suggested| {
            ask(text, suggested, false)
        })?
        else {
            return Ok(None);
        };
        let Some(password) = ask(&asking, "", true)? else {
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

    use super::{Typed, Username, ask_username};
    use crate::i18n::t;

    const TITLE: &str = "Dagu";

    pub(super) fn credentials(message: &str, username: &Username) -> io::Result<Option<Typed>> {
        match zenity(message, username) {
            Err(err) if err.kind() == io::ErrorKind::NotFound => kdialog(message, username),
            typed => typed,
        }
        .map_err(|err| match err.kind() {
            io::ErrorKind::NotFound => io::Error::other(t("setup.needsZenity")),
            _ => err,
        })
    }

    /// Asks with zenity dialogs: for the password of a known username, else
    /// first for the username.
    fn zenity(message: &str, username: &Username) -> io::Result<Option<Typed>> {
        let title = format!("--title={TITLE}");
        let entry = |text: &str, filled: &str, hidden: bool| {
            let (text, filled) = (format!("--text={text}"), format!("--entry-text={filled}"));
            let mut command = Command::new("zenity");
            command.args(["--entry", title.as_str(), text.as_str(), filled.as_str()]);
            if hidden {
                command.arg("--hide-text");
            }
            run(&mut command)
        };
        let Some((username, asking)) = ask_username(message, username, |text, suggested| {
            entry(text, suggested, false)
        })?
        else {
            return Ok(None);
        };
        let Some(password) = entry(&asking, "", true)? else {
            return Ok(None);
        };
        Ok(Some(Typed { username, password }))
    }

    /// Asks with kdialog dialogs: for the password of a known username, else
    /// first for the username.
    fn kdialog(message: &str, username: &Username) -> io::Result<Option<Typed>> {
        let Some((username, asking)) = ask_username(message, username, |text, suggested| {
            run(Command::new("kdialog").args(["--title", TITLE, "--inputbox", text, suggested]))
        })?
        else {
            return Ok(None);
        };
        let Some(password) =
            run(Command::new("kdialog").args(["--title", TITLE, "--password", asking.as_str()]))?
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
        CREDUI_FLAGS_EXCLUDE_CERTIFICATES, CREDUI_FLAGS_GENERIC_CREDENTIALS,
        CREDUI_FLAGS_KEEP_USERNAME, CREDUI_INFOW, CREDUI_MAX_USERNAME_LENGTH,
        CredUIPromptForCredentialsW,
    };

    use super::{Typed, Username};

    const TITLE: &str = "Dagu";
    /// The longest password that the dialog takes (`CREDUI_MAX_PASSWORD_LENGTH`).
    const MAX_PASSWORD_LENGTH: usize = 256;

    /// Asks in the credentials dialog, which labels its fields, and keeps a
    /// known username from being changed.
    pub(super) fn credentials(message: &str, username: &Username) -> io::Result<Option<Typed>> {
        let (username, keep) = match username {
            Username::Known(username) => (username.as_str(), CREDUI_FLAGS_KEEP_USERNAME),
            Username::Suggested(username) => (username.as_str(), 0),
        };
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
                    | CREDUI_FLAGS_EXCLUDE_CERTIFICATES
                    | keep,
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
