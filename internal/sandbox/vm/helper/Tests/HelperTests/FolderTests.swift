// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import XCTest

@testable import dagu_sandbox_vm

final class FolderTests: XCTestCase {
    private var root = ""

    override func setUpWithError() throws {
        let temporary = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: temporary, withIntermediateDirectories: false)
        // The temporary folder is below /var, a symbolic link.
        guard let resolved = realpath(temporary.path, nil) else { throw Failure("realpath: \(systemError())") }
        root = String(cString: resolved)
        free(resolved)
    }

    override func tearDownWithError() throws {
        try FileManager.default.removeItem(atPath: root)
    }

    func testPinsAFolderWhereverItMoves() throws {
        try FileManager.default.createDirectory(atPath: "\(root)/project", withIntermediateDirectories: false)
        let pinned = try pinFolder("\(root)/project")
        try FileManager.default.moveItem(atPath: "\(root)/project", toPath: "\(root)/moved")
        try FileManager.default.createDirectory(atPath: "\(root)/project", withIntermediateDirectories: false)
        try Data("kept".utf8).write(to: URL(fileURLWithPath: "\(root)/moved/file"))
        XCTAssertEqual(try String(contentsOf: pinned.appendingPathComponent("file"), encoding: .utf8), "kept")
    }

    // A program of the guest can replace a shared folder's subfolder with a
    // link to any folder of the Mac. Sharing that path must not reach it.
    func testRefusesAPathWithASymbolicLink() throws {
        let fileManager = FileManager.default
        try fileManager.createDirectory(atPath: "\(root)/project/sub", withIntermediateDirectories: true)
        try fileManager.createDirectory(atPath: "\(root)/outside", withIntermediateDirectories: false)
        try fileManager.createSymbolicLink(atPath: "\(root)/project/last", withDestinationPath: "\(root)/outside")
        try fileManager.createSymbolicLink(atPath: "\(root)/project/parent", withDestinationPath: "\(root)/project")
        for path in ["\(root)/project/last", "\(root)/project/parent/sub"] {
            XCTAssertThrowsError(try pinFolder(path)) { error in
                XCTAssertEqual(describe(error), "\(path) has a symbolic link in it")
            }
        }
    }

    func testRefusesAFileAndARelativePath() throws {
        try Data().write(to: URL(fileURLWithPath: "\(root)/file"))
        XCTAssertThrowsError(try pinFolder("\(root)/file")) { error in
            XCTAssertEqual(describe(error), "\(root)/file is not a folder")
        }
        XCTAssertThrowsError(try pinFolder("project")) { error in
            XCTAssertEqual(describe(error), "project is not an absolute path")
        }
    }
}
