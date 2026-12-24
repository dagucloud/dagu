// swift-tools-version:5.9

// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import PackageDescription

let package = Package(
    name: "dagu-sandbox-vm",
    // Shared folders that change while the VM runs, and the synchronization
    // mode of the disk, need macOS 12.
    platforms: [.macOS(.v12)],
    targets: [
        .executableTarget(name: "dagu-sandbox-vm"),
        .testTarget(name: "HelperTests", dependencies: ["dagu-sandbox-vm"]),
    ]
)
