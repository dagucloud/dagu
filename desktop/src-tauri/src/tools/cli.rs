// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! "Install the Command Line Tool": the link `~/.local/bin/dagu` to the copy
//! of the app's `dagu`, and the block that adds `~/.local/bin` to the `PATH`
//! of new terminals, in the form of `installer.sh`. A `dagu` that another
//! method installed there stays.

use std::ffi::OsString;
use std::fs::{self, OpenOptions};
use std::io::{self, Write};
use std::os::unix::fs::symlink;
use std::path::{Path, PathBuf};
use std::sync::{Mutex, PoisonError};

use rfd::MessageButtons;
use tauri::AppHandle;

use crate::i18n::{t, tf};
use crate::service::{self, environment};
use crate::{startup, window};

/// The folder of the link, in the home folder.
const LINK_FOLDER: [&str; 2] = [".local", "bin"];
const LINK: &str = "dagu";
/// The marker of install ownership, and the values of copies that Dagu
/// Desktop makes (Spec 110, Install Ownership).
const OWNER_MARKER: &str = "install-owner";
const DESKTOP_OWNERS: [&str; 2] = ["desktop", "managed-copy"];
/// The block that adds the link's folder to `PATH`, after the folders that
/// `PATH` names already, so that it shadows no other `dagu`.
const PATH_BLOCK_START: &str = "# >>> dagu desktop >>>";
const PATH_BLOCK: &str = "\n# >>> dagu desktop >>>\n\
    export PATH=\"$PATH:$HOME/.local/bin\"\n\
    # <<< dagu desktop <<<\n";

/// Orders the installs of this process, which share a temporary link name.
static LINKING: Mutex<()> = Mutex::new(());

/// Links `~/.local/bin/dagu` to the copy of the app's `dagu`, and offers to
/// add `~/.local/bin` to the `PATH` of the login shell when it lacks it. It
/// returns what to tell the user.
#[tauri::command]
pub(crate) async fn install_cli(app: AppHandle) -> Result<String, String> {
    let home = service::account_home().map_err(|err| tf("error.homeFolder", &[("err", &err)]))?;
    let desktop =
        service::desktop_folder().map_err(|err| tf("error.desktopFolder", &[("err", &err)]))?;
    let copy = super::managed::copy(&desktop, &service::bundled_dagu()?)
        .map_err(|err| tf("error.copyDagu", &[("err", &err)]))?;
    let folder = link_folder(&home);
    // A startup file may add the folder only when it exists, as Ubuntu's
    // .profile does. A login shell then finds it at once, but on Linux new
    // terminals keep the PATH of the session until the next login.
    let trusted = cfg!(target_os = "macos") || folder.is_dir();
    let link = link(&home, &copy)?;
    let installed = tf("cli.installed", &[("path", &link.display())]);
    // A login shell that cannot be read gets the offer; the block is added
    // only once.
    if trusted && environment::login_environment().is_ok_and(|env| on_path(&env, &folder)) {
        return Ok(format!("{installed} {}", t("cli.openTerminal")));
    }
    let manual = format!(
        "{installed} {}",
        tf("cli.addManually", &[("folder", &folder.display())])
    );
    let Some(profile) = profile_file(&home, &environment::login_shell().unwrap_or_default()) else {
        return Ok(manual);
    };
    let question = tf(
        "cli.addToPathQuestion",
        &[
            ("folder", &folder.display()),
            ("profile", &profile.display()),
        ],
    );
    let buttons =
        MessageButtons::OkCancelCustom(t("cli.addToPath").to_owned(), t("cli.notNow").to_owned());
    if !window::chose(&startup::ask(&app, question, buttons), t("cli.addToPath")) {
        return Ok(manual);
    }
    add_to_path(&profile).map_err(|err| {
        tf(
            "error.cannotChange",
            &[("path", &profile.display()), ("err", &err)],
        )
    })?;
    Ok(format!("{installed} {}", t("cli.openTerminal")))
}

fn link_folder(home: &Path) -> PathBuf {
    LINK_FOLDER
        .iter()
        .fold(home.to_owned(), |path, part| path.join(part))
}

/// Links dagu in the link folder of home to copy, and returns the link. It
/// replaces only a link to a copy that Dagu Desktop made.
fn link(home: &Path, copy: &Path) -> Result<PathBuf, String> {
    let _linking = LINKING.lock().unwrap_or_else(PoisonError::into_inner);
    let folder = link_folder(home);
    let link = folder.join(LINK);
    match fs::symlink_metadata(&link) {
        Err(err) if err.kind() == io::ErrorKind::NotFound => {}
        Err(err) => {
            return Err(tf(
                "error.cannotRead",
                &[("path", &link.display()), ("err", &err)],
            ));
        }
        Ok(found) if found.is_symlink() && links_to_desktop_copy(&link, copy) => {
            if fs::read_link(&link).is_ok_and(|target| target == copy) {
                return Ok(link);
            }
        }
        Ok(_) => {
            return Err(format!(
                "{} is a dagu that another method installed. Dagu Desktop leaves it as it is.",
                link.display()
            ));
        }
    }
    let linked = fs::create_dir_all(&folder).and_then(|()| {
        // The new link replaces the old one at once.
        let temp = folder.join(format!(".{LINK}.{}.tmp", std::process::id()));
        let _ = fs::remove_file(&temp);
        symlink(copy, &temp)?;
        fs::rename(&temp, &link).inspect_err(|_| {
            let _ = fs::remove_file(&temp);
        })
    });
    linked.map_err(|err| {
        tf(
            "import.cannotCreate",
            &[("path", &link.display()), ("err", &err)],
        )
    })?;
    Ok(link)
}

/// Reports whether link names copy, or another copy that Dagu Desktop made,
/// by the install-owner marker beside it.
fn links_to_desktop_copy(link: &Path, copy: &Path) -> bool {
    if fs::read_link(link).is_ok_and(|target| target == copy) {
        return true;
    }
    fs::canonicalize(link)
        .ok()
        .and_then(|target| fs::read_to_string(target.with_file_name(OWNER_MARKER)).ok())
        .is_some_and(|owner| DESKTOP_OWNERS.contains(&owner.trim()))
}

/// Reports whether the `PATH` of env names folder.
fn on_path(env: &[(OsString, OsString)], folder: &Path) -> bool {
    env.iter()
        .find(|(name, _)| name == "PATH")
        .is_some_and(|(_, path)| std::env::split_paths(path).any(|entry| entry == folder))
}

/// Returns the startup file in home that shell reads in a new terminal, which
/// gets the `PATH` block, or None for a shell that reads none of them, such
/// as fish. Terminals start login shells on macOS, and interactive shells
/// that are not login shells on Linux.
fn profile_file(home: &Path, shell: &Path) -> Option<PathBuf> {
    let macos = cfg!(target_os = "macos");
    let file = match shell.file_name()?.to_str()? {
        "zsh" if macos => ".zprofile",
        "zsh" => ".zshrc",
        // A bash login shell reads only the first of these that exists.
        "bash" if macos => [".bash_profile", ".bash_login"]
            .into_iter()
            .find(|file| home.join(file).is_file())
            .unwrap_or(".profile"),
        "bash" => ".bashrc",
        "sh" | "dash" | "ksh" => ".profile",
        _ => return None,
    };
    Some(home.join(file))
}

/// Appends the `PATH` block to the startup file profile, unless it holds it.
fn add_to_path(profile: &Path) -> io::Result<()> {
    match fs::read(profile) {
        Ok(text) if String::from_utf8_lossy(&text).contains(PATH_BLOCK_START) => return Ok(()),
        Err(err) if err.kind() != io::ErrorKind::NotFound => return Err(err),
        _ => {}
    }
    OpenOptions::new()
        .create(true)
        .append(true)
        .open(profile)?
        .write_all(PATH_BLOCK.as_bytes())
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::service::testing::TestDir;

    #[test]
    fn link_leaves_another_dagu() {
        let home = TestDir::new();
        let copy = home.0.join("desktop/bin/dagu");
        fs::create_dir_all(copy.parent().unwrap()).unwrap();
        fs::write(&copy, "dagu").unwrap();
        let installed = home.0.join(".local/bin/dagu");

        assert_eq!(link(&home.0, &copy).unwrap(), installed);
        assert_eq!(fs::read_link(&installed).unwrap(), copy);
        // Installing again keeps the link.
        assert_eq!(link(&home.0, &copy).unwrap(), installed);

        // A link to another copy of Dagu Desktop, such as one of an older
        // Desktop folder, is replaced.
        let older = home.0.join("older/dagu");
        fs::create_dir_all(older.parent().unwrap()).unwrap();
        fs::write(&older, "dagu").unwrap();
        fs::write(older.with_file_name(OWNER_MARKER), "managed-copy\n").unwrap();
        fs::remove_file(&installed).unwrap();
        symlink(&older, &installed).unwrap();
        link(&home.0, &copy).unwrap();
        assert_eq!(fs::read_link(&installed).unwrap(), copy);

        // A dagu of installer.sh, or a link to another dagu, stays.
        let other = home.0.join("other/dagu");
        fs::create_dir_all(other.parent().unwrap()).unwrap();
        fs::write(&other, "dagu").unwrap();
        fs::remove_file(&installed).unwrap();
        symlink(&other, &installed).unwrap();
        let err = link(&home.0, &copy).unwrap_err();
        assert!(err.contains("another method installed"), "{err}");
        assert_eq!(fs::read_link(&installed).unwrap(), other);
        fs::remove_file(&installed).unwrap();
        fs::write(&installed, "installer").unwrap();
        assert!(link(&home.0, &copy).is_err());
        assert_eq!(fs::read(&installed).unwrap(), b"installer");
    }

    #[test]
    fn add_to_path_adds_the_block_once() {
        let home = TestDir::new();
        let folder = link_folder(&home.0);
        let env = |path: &str| vec![(OsString::from("PATH"), OsString::from(path))];
        assert!(on_path(
            &env(&format!("/usr/bin:{}/", folder.display())),
            &folder
        ));
        assert!(!on_path(&env("/usr/bin"), &folder));

        let macos = cfg!(target_os = "macos");
        let file = |shell: &str| profile_file(&home.0, Path::new(shell));
        let zsh = file("/bin/zsh").unwrap();
        assert_eq!(zsh, home.0.join(if macos { ".zprofile" } else { ".zshrc" }));
        let bash = if macos { ".profile" } else { ".bashrc" };
        assert_eq!(file("/bin/bash"), Some(home.0.join(bash)));
        fs::write(home.0.join(".bash_login"), "").unwrap();
        let bash = if macos { ".bash_login" } else { ".bashrc" };
        assert_eq!(file("/usr/local/bin/bash"), Some(home.0.join(bash)));
        assert_eq!(file("/usr/bin/fish"), None);

        fs::write(&zsh, "export EDITOR=vi\n").unwrap();
        add_to_path(&zsh).unwrap();
        add_to_path(&zsh).unwrap();

        assert_eq!(
            fs::read_to_string(&zsh).unwrap(),
            format!("export EDITOR=vi\n{PATH_BLOCK}")
        );
    }
}
