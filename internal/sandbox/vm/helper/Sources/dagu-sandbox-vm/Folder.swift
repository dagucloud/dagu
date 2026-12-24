// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import Foundation

/// pinFolder returns a path that names the folder at path, and keeps naming
/// it wherever the folder moves: /.vol/<device>/<inode>. No part of path may
/// be a symbolic link. A program of the guest can make links in a folder
/// that is shared already, and a link that the helper followed would share a
/// folder outside of every share.
func pinFolder(_ path: String) throws -> URL {
    guard path.hasPrefix("/") else { throw Failure("\(path) is not an absolute path") }
    let fd = open(path, O_RDONLY | O_DIRECTORY | O_NOFOLLOW_ANY | O_CLOEXEC)
    guard fd >= 0 else {
        switch errno {
        case ELOOP: throw Failure("\(path) has a symbolic link in it")
        case ENOTDIR: throw Failure("\(path) is not a folder")
        default: throw Failure("open \(path): \(systemError())")
        }
    }
    defer { close(fd) }
    var opened = stat()
    guard fstat(fd, &opened) == 0 else { throw Failure("stat \(path): \(systemError())") }
    let pinned = "/.vol/\(opened.st_dev)/\(opened.st_ino)"
    // Only a volume with lasting inode numbers, such as APFS, has its
    // folders in /.vol.
    var found = stat()
    guard stat(pinned, &found) == 0, found.st_dev == opened.st_dev, found.st_ino == opened.st_ino else {
        throw Failure("the volume of \(path) cannot share a folder")
    }
    return URL(fileURLWithPath: pinned)
}

/// exists tells whether the shared folder at url is still there.
func exists(_ url: URL) -> Bool {
    access(url.path, F_OK) == 0
}
