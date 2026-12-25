// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import XCTest

@testable import dagu_sandbox_vm

final class StreamsTests: XCTestCase {
    func testCopiesBothWaysAndPassesHalfCloses() throws {
        let streams = try Streams()
        let ends = try join(streams)
        try put(ends.guest, "hello")
        XCTAssertEqual(try take(ends.owner, 5), "hello")
        shutdown(ends.guest, SHUT_WR)
        XCTAssertEqual(try take(ends.owner, 1), "", "the owner sees the end of the guest's bytes")
        try put(ends.owner, "reply")
        XCTAssertEqual(try take(ends.guest, 5), "reply")
        shutdown(ends.owner, SHUT_WR)
        XCTAssertEqual(try take(ends.guest, 1), "")
        try waitForNoJoins(streams)
    }

    // A guest that keeps its stream open, and sends nothing, must not hold a
    // join that the owner closed.
    func testClosesAJoinThatTheOwnerClosed() throws {
        let streams = try Streams()
        let ends = try join(streams)
        close(ends.owner)
        try waitForNoJoins(streams)
        XCTAssertEqual(try take(ends.guest, 1), "")
    }

    // A guest that writes its last bytes and closes at once still has them
    // reach the owner. They are several times what the join reads at once,
    // so that it still holds some of them when it sees the close, however
    // fast the owner reads.
    func testDeliversTheLastBytesOfAGuestThatClosed() throws {
        let streams = try Streams()
        let last = String(repeating: "exit", count: 64 << 10)
        let ends = try join(streams) { ends in
            // Room for all of them before the join reads any.
            var size = Int32(last.utf8.count)
            guard setsockopt(ends.guest, SOL_SOCKET, SO_SNDBUF, &size, socklen_t(MemoryLayout<Int32>.size)) == 0 else {
                throw Failure("setsockopt: \(systemError())")
            }
            try put(ends.guest, last)
            close(ends.guest)
        }
        XCTAssertEqual(try take(ends.owner, last.utf8.count), last)
        XCTAssertEqual(try take(ends.owner, 1), "")
        try waitForNoJoins(streams)
    }

    // An owner that answers a guest's half-close and closes at once, before
    // the join passed the half-close on, still has its answer reach the
    // guest.
    func testDeliversTheAnswerOfAnOwnerThatClosed() throws {
        let streams = try Streams()
        let ends = try join(streams) { ends in
            shutdown(ends.guest, SHUT_WR)
            try put(ends.owner, "reply")
            close(ends.owner)
        }
        XCTAssertEqual(try take(ends.guest, 5), "reply")
        XCTAssertEqual(try take(ends.guest, 1), "")
        try waitForNoJoins(streams)
    }

    // More bytes than the sockets and the buffer of a join hold go both ways
    // at once, so that each side waits for the other to read.
    func testCarriesMoreBytesThanTheBuffersHold() throws {
        let streams = try Streams()
        let ends = try join(streams)
        let up = (0..<(8 << 20)).map { UInt8(truncatingIfNeeded: $0 &* 7) }
        let down = (0..<(8 << 20)).map { UInt8(truncatingIfNeeded: $0 &* 13) }
        let writers = DispatchGroup()
        for (fd, bytes) in [(ends.guest, up), (ends.owner, down)] {
            DispatchQueue.global().async(group: writers) {
                bytes.withUnsafeBytes { buffer in
                    var written = 0
                    while written < buffer.count {
                        let n = write(fd, buffer.baseAddress! + written, buffer.count - written)
                        if n <= 0 { break }
                        written += n
                    }
                }
                shutdown(fd, SHUT_WR)
            }
        }
        var receivedDown: [UInt8] = []
        DispatchQueue.global().async(group: writers) { receivedDown = (try? self.readAll(ends.guest)) ?? [] }
        let receivedUp = try readAll(ends.owner)
        XCTAssertEqual(writers.wait(timeout: .now() + 10), .success)
        XCTAssertEqual(receivedUp, up)
        XCTAssertEqual(receivedDown, down)
        try waitForNoJoins(streams)
    }

    /// Ends are the sockets that the guest and the owner hold of a join.
    private struct Ends {
        let guest: Int32
        let owner: Int32
    }

    /// join adds a join of two socket pairs to streams, and returns the ends
    /// that the join does not hold. prepare runs on those ends before the
    /// join is added.
    private func join(_ streams: Streams, prepare: (Ends) throws -> Void = { _ in }) throws -> Ends {
        let (guest, guestSide) = try socketPair()
        let (ownerSide, owner) = try socketPair()
        let ends = Ends(guest: guest, owner: owner)
        try prepare(ends)
        try streams.add(guest: guestSide, owner: ownerSide) { close(guestSide) }
        return ends
    }

    private func socketPair() throws -> (Int32, Int32) {
        var fds: [Int32] = [0, 0]
        guard socketpair(AF_UNIX, SOCK_STREAM, 0, &fds) == 0 else { throw Failure("socketpair: \(systemError())") }
        // A read that the join never answers fails the test instead of
        // hanging it.
        var timeout = timeval(tv_sec: 10, tv_usec: 0)
        for fd in fds {
            setsockopt(fd, SOL_SOCKET, SO_RCVTIMEO, &timeout, socklen_t(MemoryLayout<timeval>.size))
            setsockopt(fd, SOL_SOCKET, SO_NOSIGPIPE, [Int32(1)], socklen_t(MemoryLayout<Int32>.size))
        }
        return (fds[0], fds[1])
    }

    private func put(_ fd: Int32, _ text: String) throws {
        let bytes = Array(text.utf8)
        guard write(fd, bytes, bytes.count) == bytes.count else { throw Failure("write: \(systemError())") }
    }

    /// take reads up to count bytes, and returns an empty string at the end.
    private func take(_ fd: Int32, _ count: Int) throws -> String {
        var bytes = [UInt8](repeating: 0, count: count)
        var got = 0
        while got < count {
            let n = bytes.withUnsafeMutableBytes { read(fd, $0.baseAddress! + got, count - got) }
            if n < 0 { throw Failure("read: \(systemError())") }
            if n == 0 { break }
            got += n
        }
        return String(decoding: bytes[..<got], as: UTF8.self)
    }

    private func readAll(_ fd: Int32) throws -> [UInt8] {
        var all: [UInt8] = []
        var buffer = [UInt8](repeating: 0, count: 1 << 16)
        while true {
            let n = read(fd, &buffer, buffer.count)
            if n < 0 { throw Failure("read: \(systemError())") }
            if n == 0 { return all }
            all += buffer[..<n]
        }
    }

    private func waitForNoJoins(_ streams: Streams) throws {
        let deadline = Date().addingTimeInterval(10)
        while streams.count > 0 {
            if Date() > deadline { throw Failure("\(streams.count) joins are still open") }
            usleep(1000)
        }
    }
}
