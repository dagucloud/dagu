// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//! What the window needs from Windows.

use std::ffi::c_void;
use std::fs;
use std::io;
use std::os::windows::ffi::OsStrExt;
use std::os::windows::io::{AsRawHandle, FromRawHandle, OwnedHandle};
use std::path::Path;
use std::ptr;

use windows_sys::Win32::Foundation::{ERROR_SUCCESS, LocalFree};
use windows_sys::Win32::Security::Authorization::{GetNamedSecurityInfoW, SE_FILE_OBJECT};
use windows_sys::Win32::Security::{
    ACCESS_ALLOWED_ACE, ACL, DACL_SECURITY_INFORMATION, EqualSid, GetAce,
    GetSecurityDescriptorControl, GetTokenInformation, INHERIT_ONLY_ACE, IsWellKnownSid,
    OWNER_SECURITY_INFORMATION, PSECURITY_DESCRIPTOR, PSID, SE_DACL_PROTECTED, TOKEN_QUERY,
    TOKEN_USER, TokenUser, WinBuiltinAdministratorsSid, WinLocalSystemSid,
};
use windows_sys::Win32::System::Threading::{GetCurrentProcess, OpenProcessToken};

/// A connection to the local socket.
pub(super) type Socket = uds_windows::UnixStream;

/// The kinds of access entry that the checks read.
const ACCESS_ALLOWED_ACE_TYPE: u8 = 0;
const ACCESS_DENIED_ACE_TYPE: u8 = 1;
/// The rights that let an account add, delete, or rename entries of a
/// folder, or change who may: FILE_WRITE_DATA, FILE_APPEND_DATA,
/// FILE_DELETE_CHILD, DELETE, WRITE_DAC, WRITE_OWNER, GENERIC_ALL, and
/// GENERIC_WRITE.
const FOLDER_WRITE_RIGHTS: u32 =
    0x2 | 0x4 | 0x40 | 0x1_0000 | 0x4_0000 | 0x8_0000 | 0x1000_0000 | 0x4000_0000;

/// The owner and access list of a folder, as the process sees them.
struct FolderSecurity {
    descriptor: PSECURITY_DESCRIPTOR,
    owner: PSID,
    dacl: *mut ACL,
}

/// The user of the process, in a buffer aligned for its TOKEN_USER.
struct User(Vec<u64>);

/// Fails unless desktop, the Desktop folder, is a folder of the user that
/// no other account can write, and run, the runtime folder in it, one whose
/// access list, protected from inheritance, grants access only to the user
/// (Spec 110, Runtime Folder). SYSTEM and the Administrators group, which
/// can take over any file, may own either folder and write the Desktop
/// folder.
pub(super) fn check_folders(desktop: &Path, run: &Path) -> io::Result<()> {
    let user = User::current()?;
    let security = FolderSecurity::read(desktop, &user)?;
    security.for_each_grant(desktop, |sid, ace| {
        // An entry that only folders and files created later inherit grants
        // nothing on the folder.
        let writes = u32::from(ace.Header.AceFlags) & INHERIT_ONLY_ACE == 0
            && ace.Mask & FOLDER_WRITE_RIGHTS != 0;
        !writes || user.is(sid) || is_administrative(sid)
    })?;
    let security = FolderSecurity::read(run, &user)?;
    if !security.protected()? {
        return Err(not_private(run, "inherits access from its parent"));
    }
    security.for_each_grant(run, |sid, _| user.is(sid))
}

/// Connects to the local socket at path. The access list of the runtime
/// folder lets only the user create it (Spec 110, Peer Checks).
pub(super) fn connect(path: &Path) -> io::Result<Socket> {
    uds_windows::UnixStream::connect(path)
}

impl FolderSecurity {
    /// Reads the security of folder, a folder and not a link or junction to
    /// one, and fails unless user, SYSTEM, or the Administrators group owns
    /// it.
    fn read(folder: &Path, user: &User) -> io::Result<Self> {
        if !fs::symlink_metadata(folder)?.is_dir() {
            return Err(not_private(folder, "is not a folder"));
        }
        let name: Vec<u16> = folder.as_os_str().encode_wide().chain([0]).collect();
        let mut security = Self {
            descriptor: ptr::null_mut(),
            owner: ptr::null_mut(),
            dacl: ptr::null_mut(),
        };
        // SAFETY: name is NUL-terminated; the owner and the access list
        // point into the descriptor, which Drop releases.
        let code = unsafe {
            GetNamedSecurityInfoW(
                name.as_ptr(),
                SE_FILE_OBJECT,
                OWNER_SECURITY_INFORMATION | DACL_SECURITY_INFORMATION,
                &mut security.owner,
                ptr::null_mut(),
                &mut security.dacl,
                ptr::null_mut(),
                &mut security.descriptor,
            )
        };
        if code != ERROR_SUCCESS {
            return Err(io::Error::from_raw_os_error(code as i32));
        }
        if !user.is(security.owner) && !is_administrative(security.owner) {
            return Err(not_private(folder, "belongs to another account"));
        }
        Ok(security)
    }

    /// Reports whether the access list is protected from inheritance.
    fn protected(&self) -> io::Result<bool> {
        let (mut control, mut revision) = (0, 0);
        // SAFETY: the descriptor is valid while self lives.
        if unsafe { GetSecurityDescriptorControl(self.descriptor, &mut control, &mut revision) }
            == 0
        {
            return Err(io::Error::last_os_error());
        }
        Ok(control & SE_DACL_PROTECTED != 0)
    }

    /// Fails at the first entry of the access list that grants access and
    /// that allowed rejects. A missing access list grants everyone access.
    fn for_each_grant(
        &self,
        folder: &Path,
        allowed: impl Fn(PSID, &ACCESS_ALLOWED_ACE) -> bool,
    ) -> io::Result<()> {
        if self.dacl.is_null() {
            return Err(not_private(folder, "has no access list"));
        }
        // SAFETY: the access list is valid while self lives.
        let count = unsafe { (*self.dacl).AceCount };
        for index in 0..u32::from(count) {
            let mut entry = ptr::null_mut::<c_void>();
            // SAFETY: index is below the count of entries of the list.
            if unsafe { GetAce(self.dacl, index, &mut entry) } == 0 {
                return Err(io::Error::last_os_error());
            }
            // SAFETY: every entry starts with an ACE_HEADER, and an entry of
            // ACCESS_ALLOWED_ACE_TYPE is an ACCESS_ALLOWED_ACE whose SID
            // starts at SidStart.
            let ace = unsafe { &*entry.cast::<ACCESS_ALLOWED_ACE>() };
            match ace.Header.AceType {
                ACCESS_DENIED_ACE_TYPE => continue,
                ACCESS_ALLOWED_ACE_TYPE => {}
                _ => {
                    return Err(not_private(
                        folder,
                        "has an access entry of an unknown kind",
                    ));
                }
            }
            let sid = (&raw const ace.SidStart).cast_mut().cast::<c_void>();
            if !allowed(sid, ace) {
                return Err(not_private(folder, "grants access to another account"));
            }
        }
        Ok(())
    }
}

impl Drop for FolderSecurity {
    fn drop(&mut self) {
        // SAFETY: the descriptor came from GetNamedSecurityInfoW, which
        // allocates it with LocalAlloc.
        unsafe { LocalFree(self.descriptor) };
    }
}

impl User {
    /// Returns the user that runs the process.
    fn current() -> io::Result<Self> {
        let mut token = ptr::null_mut();
        // SAFETY: the token, if any, is owned below.
        if unsafe { OpenProcessToken(GetCurrentProcess(), TOKEN_QUERY, &mut token) } == 0 {
            return Err(io::Error::last_os_error());
        }
        // SAFETY: token is an open handle that nothing else owns.
        let token = unsafe { OwnedHandle::from_raw_handle(token) };
        let mut size: u32 = 0;
        // SAFETY: a null buffer asks only for the size.
        unsafe {
            GetTokenInformation(
                token.as_raw_handle(),
                TokenUser,
                ptr::null_mut(),
                0,
                &mut size,
            )
        };
        // u64 elements keep the TOKEN_USER aligned.
        let mut buffer = vec![0u64; (size as usize).div_ceil(size_of::<u64>())];
        // SAFETY: buffer holds size bytes.
        let filled = unsafe {
            GetTokenInformation(
                token.as_raw_handle(),
                TokenUser,
                buffer.as_mut_ptr().cast(),
                size,
                &mut size,
            )
        };
        if filled == 0 {
            return Err(io::Error::last_os_error());
        }
        Ok(Self(buffer))
    }

    /// Reports whether sid is the user.
    fn is(&self, sid: PSID) -> bool {
        // SAFETY: GetTokenInformation filled the buffer with a TOKEN_USER
        // whose SID points into the buffer.
        let user = unsafe { (*self.0.as_ptr().cast::<TOKEN_USER>()).User.Sid };
        // SAFETY: both SIDs are valid.
        unsafe { EqualSid(user, sid) != 0 }
    }
}

/// Reports whether sid is SYSTEM or the Administrators group.
fn is_administrative(sid: PSID) -> bool {
    // SAFETY: sid is valid.
    unsafe {
        IsWellKnownSid(sid, WinLocalSystemSid) != 0
            || IsWellKnownSid(sid, WinBuiltinAdministratorsSid) != 0
    }
}

fn not_private(folder: &Path, reason: &str) -> io::Error {
    io::Error::new(
        io::ErrorKind::PermissionDenied,
        format!(
            "Folder {} must be private to this account: it {reason}",
            folder.display()
        ),
    )
}
