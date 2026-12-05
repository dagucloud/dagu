// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//! Starts the app at login, hidden in the tray, unless Settings turned that
//! off (RFC 033 §Everyday use). The background service starts at login on
//! its own, whatever this says.
//!
//! | OS | Entry |
//! | --- | --- |
//! | macOS | `~/Library/LaunchAgents/sh.dagu.desktop.plist` |
//! | Linux | `$XDG_CONFIG_HOME/autostart/dagu-desktop.desktop` |
//! | Windows | `Dagu Desktop` in `HKCU\Software\Microsoft\Windows\CurrentVersion\Run` |

use std::io;
use std::path::PathBuf;

/// Makes the app start at login when enabled, and not when not. The entry
/// names the running executable, so a moved app is found again on its next
/// start. Debug builds leave the entry alone.
pub(super) fn apply(enabled: bool) -> io::Result<()> {
    if cfg!(debug_assertions) {
        return Ok(());
    }
    os::apply(&executable()?, enabled)
}

/// Removes the login item when it starts executable, and leaves one that
/// the other installation wrote. Debug builds leave the entry alone.
#[cfg(target_os = "linux")]
pub(super) fn remove_if_starts(executable: &std::path::Path) -> io::Result<()> {
    if cfg!(debug_assertions) {
        return Ok(());
    }
    os::xdg::remove_if_starts(executable)
}

/// Returns the executable that the entry starts: for an AppImage, the stable
/// link to the active version once there is one, else the AppImage itself,
/// not the copy it mounts; otherwise the running executable.
pub(super) fn executable() -> io::Result<PathBuf> {
    #[cfg(target_os = "linux")]
    if let Some(image) = std::env::var_os("APPIMAGE").filter(|image| !image.is_empty()) {
        return Ok(crate::service::systemd::launcher().unwrap_or_else(|| PathBuf::from(image)));
    }
    std::env::current_exe()
}

#[cfg(unix)]
mod os {
    use std::fs;
    use std::io;
    use std::path::Path;

    /// Writes entry to path when enabled, unless it holds entry already, and
    /// removes path when not.
    pub(super) fn write_or_remove(path: &Path, entry: &str, enabled: bool) -> io::Result<()> {
        if !enabled {
            return match fs::remove_file(path) {
                Err(err) if err.kind() == io::ErrorKind::NotFound => Ok(()),
                removed => removed,
            };
        }
        if fs::read(path).is_ok_and(|current| current == entry.as_bytes()) {
            return Ok(());
        }
        if let Some(folder) = path.parent() {
            fs::create_dir_all(folder)?;
        }
        fs::write(path, entry)
    }

    #[cfg(target_os = "macos")]
    pub(super) use macos::apply;
    #[cfg(not(target_os = "macos"))]
    pub(super) use xdg::apply;

    #[cfg(target_os = "macos")]
    pub(super) mod macos {
        use std::io;
        use std::path::Path;

        use crate::service::account_home;
        use crate::tray::HIDDEN;

        /// The label of the launchd job, the bundle ID of the app.
        const LABEL: &str = "sh.dagu.desktop";

        /// Writes or removes the launchd agent that starts the app at login.
        /// launchd reads it at the next login; nothing loads it now.
        pub(in super::super) fn apply(executable: &Path, enabled: bool) -> io::Result<()> {
            let path = account_home()?
                .join("Library/LaunchAgents")
                .join(format!("{LABEL}.plist"));
            super::write_or_remove(&path, &entry(executable), enabled)
        }

        /// Returns the property list of the agent, which starts executable
        /// once at login. Login Items names the app by its bundle ID.
        pub(in super::super) fn entry(executable: &Path) -> String {
            let executable = executable
                .to_string_lossy()
                .replace('&', "&amp;")
                .replace('<', "&lt;")
                .replace('>', "&gt;");
            format!(
                r#"<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>{LABEL}</string>
  <key>ProgramArguments</key>
  <array>
    <string>{executable}</string>
    <string>{HIDDEN}</string>
  </array>
  <key>RunAtLoad</key>
  <true/>
  <key>LimitLoadToSessionType</key>
  <string>Aqua</string>
  <key>ProcessType</key>
  <string>Interactive</string>
  <key>AssociatedBundleIdentifiers</key>
  <string>{LABEL}</string>
</dict>
</plist>
"#
            )
        }
    }

    #[cfg(not(target_os = "macos"))]
    pub(super) mod xdg {
        use std::io;
        use std::path::Path;

        use crate::service::config_home;
        use crate::tray::HIDDEN;

        const ENTRY: &str = "dagu-desktop.desktop";

        /// Writes or removes the autostart entry of the desktop.
        pub(in super::super) fn apply(executable: &Path, enabled: bool) -> io::Result<()> {
            let path = config_home()?.join("autostart").join(ENTRY);
            super::write_or_remove(&path, &entry(executable), enabled)
        }

        /// Removes the autostart entry when it starts executable.
        #[cfg(target_os = "linux")]
        pub(in super::super) fn remove_if_starts(executable: &Path) -> io::Result<()> {
            let path = config_home()?.join("autostart").join(ENTRY);
            if std::fs::read(&path).is_ok_and(|current| current == entry(executable).as_bytes()) {
                super::write_or_remove(&path, "", false)?;
            }
            Ok(())
        }

        /// Returns the autostart entry, which starts executable at login.
        pub(in super::super) fn entry(executable: &Path) -> String {
            // The Exec key quotes an argument, escapes its quote, backquote,
            // dollar, and backslash with a backslash, and doubles percent
            // signs; the string escapes of the file then double each
            // backslash again.
            let mut quoted = String::from('"');
            for c in executable.to_string_lossy().chars() {
                match c {
                    '"' | '`' | '$' => {
                        quoted.push_str("\\\\");
                        quoted.push(c);
                    }
                    '\\' => quoted.push_str("\\\\\\\\"),
                    '%' => quoted.push_str("%%"),
                    c => quoted.push(c),
                }
            }
            quoted.push('"');
            format!(
                "[Desktop Entry]\n\
                 Type=Application\n\
                 Name=Dagu Desktop\n\
                 Exec={quoted} {HIDDEN}\n\
                 Terminal=false\n\
                 X-GNOME-Autostart-enabled=true\n"
            )
        }
    }
}

#[cfg(windows)]
mod os {
    use std::ffi::OsStr;
    use std::io;
    use std::os::windows::ffi::OsStrExt;
    use std::path::Path;

    use windows_sys::Win32::Foundation::{ERROR_FILE_NOT_FOUND, ERROR_SUCCESS};
    use windows_sys::Win32::System::Registry::{
        HKEY_CURRENT_USER, REG_SZ, RegDeleteKeyValueW, RegSetKeyValueW,
    };

    use crate::tray::HIDDEN;

    const RUN_KEY: &str = r"Software\Microsoft\Windows\CurrentVersion\Run";
    const VALUE: &str = "Dagu Desktop";

    /// Sets or deletes the value of the user's Run key that starts the app
    /// at login.
    pub(super) fn apply(executable: &Path, enabled: bool) -> io::Result<()> {
        let (key, value) = (wide(OsStr::new(RUN_KEY)), wide(OsStr::new(VALUE)));
        let code = if enabled {
            let command = wide(OsStr::new(&command(executable)));
            // SAFETY: key, value, and command are NUL-terminated and outlive
            // the call, which reads command with its NUL.
            unsafe {
                RegSetKeyValueW(
                    HKEY_CURRENT_USER,
                    key.as_ptr(),
                    value.as_ptr(),
                    REG_SZ,
                    command.as_ptr().cast(),
                    (command.len() * size_of::<u16>()) as u32,
                )
            }
        } else {
            // SAFETY: key and value are NUL-terminated.
            match unsafe { RegDeleteKeyValueW(HKEY_CURRENT_USER, key.as_ptr(), value.as_ptr()) } {
                ERROR_FILE_NOT_FOUND => ERROR_SUCCESS,
                code => code,
            }
        };
        if code != ERROR_SUCCESS {
            return Err(io::Error::from_raw_os_error(code as i32));
        }
        Ok(())
    }

    /// Returns the command line that starts executable, whose path holds no
    /// quote, hidden.
    pub(super) fn command(executable: &Path) -> String {
        format!("\"{}\" {HIDDEN}", executable.display())
    }

    fn wide(text: &OsStr) -> Vec<u16> {
        text.encode_wide().chain([0]).collect()
    }
}

#[cfg(test)]
mod tests {
    use std::path::Path;

    #[cfg(target_os = "macos")]
    #[test]
    fn entry_starts_the_app_hidden() {
        let entry = super::os::macos::entry(Path::new("/Applications/A&B.app/Contents/MacOS/x"));

        assert!(entry.contains("<string>/Applications/A&amp;B.app/Contents/MacOS/x</string>"));
        assert!(entry.contains("<string>--hidden</string>"));
    }

    #[cfg(all(unix, not(target_os = "macos")))]
    #[test]
    fn entry_starts_the_app_hidden() {
        let entry = super::os::xdg::entry(Path::new("/opt/Dagu $1/100%/dagu-desktop"));

        assert!(
            entry.contains("Exec=\"/opt/Dagu \\\\$1/100%%/dagu-desktop\" --hidden\n"),
            "{entry}"
        );
    }

    #[cfg(windows)]
    #[test]
    fn entry_starts_the_app_hidden() {
        let command = super::os::command(Path::new(r"C:\Users\a b\Dagu Desktop.exe"));

        assert_eq!(command, r#""C:\Users\a b\Dagu Desktop.exe" --hidden"#);
    }
}
