// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! The commands that the installer and the uninstaller of Dagu Desktop run
//! on Windows (RFC 033 §Command line tool, §Uninstall). Each prints nothing
//! and exits with 0 on success.
//!
//! | Command | Run by |
//! | --- | --- |
//! | `--add-to-path` | The installer, when "Add dagu to PATH" is chosen |
//! | `--remove-from-path` | The installer, when it is not; the uninstaller |
//! | `--uninstall-service` | The uninstaller, unless it replaces the app |
//! | `--initial-locale=<LANGID>` | The installer, with the language chosen for it |

use std::ffi::OsStr;
use std::io;
use std::ptr;

use windows_sys::Win32::Foundation::{ERROR_FILE_NOT_FOUND, ERROR_SUCCESS};
use windows_sys::Win32::System::Registry::{
    HKEY_CURRENT_USER, REG_EXPAND_SZ, REG_VALUE_TYPE, RRF_NOEXPAND, RRF_RT_REG_EXPAND_SZ,
    RRF_RT_REG_SZ, RegGetValueW, RegSetKeyValueW,
};
use windows_sys::Win32::UI::WindowsAndMessaging::{
    HWND_BROADCAST, SMTO_ABORTIFHUNG, SendMessageTimeoutW, WM_SETTINGCHANGE,
};

use super::{CLI_FOLDER, os, task};

const ADD_TO_PATH: &str = "--add-to-path";
const REMOVE_FROM_PATH: &str = "--remove-from-path";
const UNINSTALL_SERVICE: &str = "--uninstall-service";
const INITIAL_LOCALE: &str = "--initial-locale=";
/// The key of the user's environment variables, and the variable of the
/// search path in it.
const ENVIRONMENT: &str = "Environment";
const PATH: &str = "Path";
const PATH_SEPARATOR: &str = ";";
/// How long each open window may take to read the changed environment.
const BROADCAST_TIMEOUT_MS: u32 = 5000;

/// Runs the command that arg names, and returns the exit code. It returns
/// None when arg names no such command.
pub(crate) fn run_command(arg: &OsStr) -> Option<i32> {
    let arg = arg.to_str()?;
    let done = match arg {
        ADD_TO_PATH => change_path(with_entry),
        REMOVE_FROM_PATH => change_path(without_entry),
        UNINSTALL_SERVICE => task::remove(),
        _ => initial_locale(arg.strip_prefix(INITIAL_LOCALE)?),
    };
    Some(match done {
        Ok(()) => 0,
        Err(err) => {
            eprintln!("Dagu Desktop: {err}");
            1
        }
    })
}

/// Has the app start in the language of the Windows language ID that the
/// installer passes, the one the user chose for it, unless the app has a
/// language already, as on an update.
fn initial_locale(language_id: &str) -> io::Result<()> {
    let Some(locale) = language_id
        .parse()
        .ok()
        .and_then(crate::i18n::of_windows_language)
    else {
        return Ok(());
    };
    let desktop = super::desktop_folder()?;
    super::settings::update(&super::settings_file(&desktop), |settings| {
        super::settings::set_initial_locale(settings, locale)
    })
}

/// Applies change to the user's search path with the folder of the `dagu`
/// of this app, and tells the open windows when it changed something, so
/// that terminals opened later see it.
fn change_path(change: fn(&str, &str) -> Option<String>) -> io::Result<()> {
    let executable = std::env::current_exe()?;
    let folder = executable
        .with_file_name(CLI_FOLDER)
        .into_os_string()
        .into_string()
        .map_err(|_| io::Error::other("The folder of dagu is not Unicode"))?;
    let (path, kind) = read_user_path()?;
    let Some(path) = change(&path, &folder) else {
        return Ok(());
    };
    write_user_path(&path, kind)?;
    let environment = os::wide_os(OsStr::new(ENVIRONMENT));
    // SAFETY: environment is NUL-terminated and outlives the call, which
    // waits for each window up to the timeout.
    unsafe {
        SendMessageTimeoutW(
            HWND_BROADCAST,
            WM_SETTINGCHANGE,
            0,
            environment.as_ptr() as isize,
            SMTO_ABORTIFHUNG,
            BROADCAST_TIMEOUT_MS,
            ptr::null_mut(),
        )
    };
    Ok(())
}

/// Returns path with folder as its last entry, or None when it lists folder.
fn with_entry(path: &str, folder: &str) -> Option<String> {
    if path
        .split(PATH_SEPARATOR)
        .any(|entry| same_entry(entry, folder))
    {
        return None;
    }
    if path.is_empty() || path.ends_with(PATH_SEPARATOR) {
        Some(format!("{path}{folder}"))
    } else {
        Some(format!("{path}{PATH_SEPARATOR}{folder}"))
    }
}

/// Returns path without its entries of folder, or None when it lists none.
fn without_entry(path: &str, folder: &str) -> Option<String> {
    let kept: Vec<&str> = path
        .split(PATH_SEPARATOR)
        .filter(|entry| !same_entry(entry, folder))
        .collect();
    (kept.len() != path.split(PATH_SEPARATOR).count()).then(|| kept.join(PATH_SEPARATOR))
}

/// Reports whether entry of a search path names folder. Windows matches
/// file names in any letter case.
fn same_entry(entry: &str, folder: &str) -> bool {
    let entry = entry.trim().trim_end_matches('\\');
    entry.eq_ignore_ascii_case(folder.trim_end_matches('\\'))
}

/// Returns the user's search path as the registry keeps it, with variables
/// unexpanded, and its type. A missing one is empty.
fn read_user_path() -> io::Result<(String, REG_VALUE_TYPE)> {
    let (key, value) = (
        os::wide_os(OsStr::new(ENVIRONMENT)),
        os::wide_os(OsStr::new(PATH)),
    );
    let flags = RRF_RT_REG_SZ | RRF_RT_REG_EXPAND_SZ | RRF_NOEXPAND;
    let mut kind = REG_EXPAND_SZ;
    let mut size = 0;
    // SAFETY: key and value are NUL-terminated; a null buffer asks for the
    // size.
    let code = unsafe {
        RegGetValueW(
            HKEY_CURRENT_USER,
            key.as_ptr(),
            value.as_ptr(),
            flags,
            &mut kind,
            ptr::null_mut(),
            &mut size,
        )
    };
    if code == ERROR_FILE_NOT_FOUND {
        return Ok((String::new(), REG_EXPAND_SZ));
    }
    if code != ERROR_SUCCESS {
        return Err(io::Error::from_raw_os_error(code as i32));
    }
    let mut data = vec![0u16; (size as usize).div_ceil(size_of::<u16>())];
    // SAFETY: data holds size bytes.
    let code = unsafe {
        RegGetValueW(
            HKEY_CURRENT_USER,
            key.as_ptr(),
            value.as_ptr(),
            flags,
            &mut kind,
            data.as_mut_ptr().cast(),
            &mut size,
        )
    };
    if code != ERROR_SUCCESS {
        return Err(io::Error::from_raw_os_error(code as i32));
    }
    let length = data
        .iter()
        .position(|unit| *unit == 0)
        .unwrap_or(data.len());
    let path = String::from_utf16(&data[..length])
        .map_err(|_| io::Error::other("The user's Path is not Unicode"))?;
    Ok((path, kind))
}

/// Writes path as the user's search path, of type kind.
fn write_user_path(path: &str, kind: REG_VALUE_TYPE) -> io::Result<()> {
    let (key, value) = (
        os::wide_os(OsStr::new(ENVIRONMENT)),
        os::wide_os(OsStr::new(PATH)),
    );
    let data = os::wide_os(OsStr::new(path));
    // SAFETY: key, value, and data are NUL-terminated and outlive the call,
    // which reads data with its NUL.
    let code = unsafe {
        RegSetKeyValueW(
            HKEY_CURRENT_USER,
            key.as_ptr(),
            value.as_ptr(),
            kind,
            data.as_ptr().cast(),
            (data.len() * size_of::<u16>()) as u32,
        )
    };
    if code != ERROR_SUCCESS {
        return Err(io::Error::from_raw_os_error(code as i32));
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    const BIN: &str = r"C:\Users\a\AppData\Local\Dagu Desktop\bin";

    #[test]
    fn with_entry_appends_the_folder_once() {
        assert_eq!(with_entry("", BIN).as_deref(), Some(BIN));
        assert_eq!(
            with_entry(r"%USERPROFILE%\bin;", BIN),
            Some(format!(r"%USERPROFILE%\bin;{BIN}"))
        );
        assert_eq!(
            with_entry(r"C:\tools", BIN),
            Some(format!(r"C:\tools;{BIN}"))
        );
        let listed = format!(r"{}\;C:\tools", BIN.to_uppercase());
        assert_eq!(with_entry(&listed, BIN), None);
    }

    #[test]
    fn without_entry_keeps_the_other_entries() {
        let path = format!(r"C:\tools;{BIN};;%USERPROFILE%\bin");

        assert_eq!(
            without_entry(&path, BIN),
            Some(r"C:\tools;;%USERPROFILE%\bin".to_owned())
        );
        assert_eq!(without_entry(r"C:\tools", BIN), None);
    }
}
