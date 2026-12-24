// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import Foundation

/// The most bytes that one read moves from one side of a join to the other.
private let bufferSize = 64 << 10

/// Streams joins streams of the guest to connections to the owner, and
/// copies the bytes of every join both ways on one thread, so that a join
/// costs its two descriptors, and a buffer only while one side takes bytes
/// slower than the other gives them.
///
/// Each direction of a join ends when its source ends, which ends the
/// writing half of its destination, or when its destination can no longer
/// receive, as when the owner closed its connection. A join closes when both
/// directions ended, or at the first error.
final class Streams {
    /// queue is the kqueue that reports when a descriptor of a join can be
    /// read or written. Each event carries the ID of its join as udata.
    private let queue: Int32
    private let lock = NSLock()
    private var joins: [UInt: Join] = [:]
    private var lastID: UInt = 0
    private let buffer = UnsafeMutableRawPointer.allocate(byteCount: bufferSize, alignment: 1)

    init() throws {
        queue = kqueue()
        guard queue >= 0 else { throw Failure("make a kqueue: \(systemError())") }
        Thread.detachNewThread { [self] in serve() }
    }

    /// count is the number of joins that are open.
    var count: Int {
        lock.lock()
        defer { lock.unlock() }
        return joins.count
    }

    /// add joins guest, a stream of the guest, to owner, a connection to the
    /// owner. When the join ends, it closes owner, and guest by calling
    /// closeGuest. When add fails, the caller closes both.
    func add(guest: Int32, owner: Int32, closeGuest: @escaping () -> Void) throws {
        for fd in [guest, owner] {
            guard fcntl(fd, F_SETFL, fcntl(fd, F_GETFL) | O_NONBLOCK) == 0 else {
                throw Failure("make a stream non-blocking: \(systemError())")
            }
        }
        lock.lock()
        defer { lock.unlock() }
        lastID += 1
        let join = Join(id: lastID, guest: guest, owner: owner, closeGuest: closeGuest)
        // A level-triggered read event for the source of each direction, and
        // an edge-triggered write event for its destination, which reports
        // room after a short write, and that the destination can no longer
        // receive.
        for fd in [guest, owner] {
            guard change(fd, EVFILT_READ, EV_ADD, join), change(fd, EVFILT_WRITE, EV_ADD | EV_CLEAR, join) else {
                throw Failure("watch a stream: \(systemError())")
            }
        }
        joins[join.id] = join
    }

    private func serve() -> Never {
        var events: [kevent] = Array(repeating: kevent(ident: 0, filter: 0, flags: 0, fflags: 0, data: 0, udata: nil), count: 64)
        while true {
            let n = kevent(queue, nil, 0, &events, Int32(events.count), nil)
            if n < 0 {
                if errno == EINTR { continue }
                fail("wait for the streams of the guest: \(systemError())")
            }
            var ended: [Join] = []
            lock.lock()
            for event in events[..<Int(n)] {
                // An event of a join that ended earlier in the same batch.
                guard let join = joins[UInt(bitPattern: event.udata)] else { continue }
                if !handle(event, join) || join.up.ended && join.down.ended {
                    joins[join.id] = nil
                    ended.append(join)
                }
            }
            lock.unlock()
            // Outside the lock, since the framework may close a stream of the
            // guest on the queue of the VM, which can wait for the lock in add.
            for join in ended {
                close(join.owner)
                join.closeGuest()
            }
        }
    }

    /// handle serves an event of a join, and returns false after an error.
    private func handle(_ event: kevent, _ join: Join) -> Bool {
        let fd = Int32(event.ident)
        switch Int32(event.filter) {
        case EVFILT_READ:
            return pump(join, fd == join.guest ? join.up : join.down)
        case EVFILT_WRITE:
            let direction = fd == join.owner ? join.up : join.down
            if direction.ended { return true }
            if event.flags & UInt16(EV_EOF) != 0 { return stop(join, direction) }
            return direction.pending.isEmpty || pump(join, direction)
        default:
            return true
        }
    }

    /// pump moves the bytes of a direction: those that are pending, or else
    /// one read of its source. It returns false after an error.
    private func pump(_ join: Join, _ direction: Direction) -> Bool {
        if direction.ended { return true }
        if !direction.pending.isEmpty {
            switch direction.pending.withUnsafeBytes({ send($0, to: direction.destination) }) {
            case .failed: return false
            case .closed: return stop(join, direction)
            case .taken(let n):
                direction.pending.removeFirst(n)
                // The source is read again once its destination took all.
                return !direction.pending.isEmpty || change(direction.source, EVFILT_READ, EV_ENABLE, join)
            }
        }
        let n = read(direction.source, buffer, bufferSize)
        if n < 0 { return errno == EAGAIN || errno == EINTR }
        if n == 0 { return finish(join, direction) }
        switch send(UnsafeRawBufferPointer(start: buffer, count: n), to: direction.destination) {
        case .failed: return false
        case .closed: return stop(join, direction)
        case .taken(let taken):
            if taken == n { return true }
            direction.pending = Array(UnsafeRawBufferPointer(start: buffer + taken, count: n - taken))
            return change(direction.source, EVFILT_READ, EV_DISABLE, join)
        }
    }

    /// Sent is what a destination did with bytes.
    private enum Sent {
        /// The destination took this many bytes, fewer than all when it is
        /// full.
        case taken(Int)
        /// The destination can no longer receive.
        case closed
        case failed
    }

    /// send writes bytes to a destination until it is full.
    private func send(_ bytes: UnsafeRawBufferPointer, to fd: Int32) -> Sent {
        var taken = 0
        while taken < bytes.count {
            let n = write(fd, bytes.baseAddress! + taken, bytes.count - taken)
            if n >= 0 {
                taken += n
                continue
            }
            switch errno {
            case EINTR: continue
            case EAGAIN: return .taken(taken)
            // ENOTCONN: the guest closed its stream, which may still hold
            // bytes to read.
            case EPIPE, ENOTCONN: return .closed
            default: return .failed
            }
        }
        return .taken(taken)
    }

    /// finish ends a direction whose source ended after all its bytes were
    /// written, and passes the end on to its destination.
    private func finish(_ join: Join, _ direction: Direction) -> Bool {
        direction.ended = true
        // ENOTCONN: the peer of the destination closed already, and needs no end.
        guard shutdown(direction.destination, SHUT_WR) == 0 || errno == ENOTCONN else { return false }
        return unwatch(join, direction)
    }

    /// stop ends a direction whose destination can no longer receive, and
    /// drops its pending bytes.
    private func stop(_ join: Join, _ direction: Direction) -> Bool {
        direction.ended = true
        direction.pending = []
        return unwatch(join, direction)
    }

    /// unwatch deletes the events of a direction that ended.
    private func unwatch(_ join: Join, _ direction: Direction) -> Bool {
        change(direction.source, EVFILT_READ, EV_DELETE, join)
            && change(direction.destination, EVFILT_WRITE, EV_DELETE, join)
    }

    /// change adds, changes, or deletes the event of a filter for a
    /// descriptor of a join, and reports whether it could.
    private func change(_ fd: Int32, _ filter: Int32, _ flags: Int32, _ join: Join) -> Bool {
        var event = kevent(ident: UInt(fd), filter: Int16(filter), flags: UInt16(flags), fflags: 0, data: 0,
                           udata: UnsafeMutableRawPointer(bitPattern: join.id))
        return kevent(queue, &event, 1, nil, 0, nil) == 0
    }
}

/// Join is a stream of the guest, joined to a connection to the owner.
private final class Join {
    let id: UInt
    let guest: Int32
    let owner: Int32
    let closeGuest: () -> Void
    /// up carries the bytes of the guest to the owner, and down those of the
    /// owner to the guest.
    let up: Direction
    let down: Direction

    init(id: UInt, guest: Int32, owner: Int32, closeGuest: @escaping () -> Void) {
        self.id = id
        self.guest = guest
        self.owner = owner
        self.closeGuest = closeGuest
        up = Direction(source: guest, destination: owner)
        down = Direction(source: owner, destination: guest)
    }
}

/// Direction is one way of a join.
private final class Direction {
    let source: Int32
    let destination: Int32
    /// pending holds bytes of the source that the destination did not take
    /// yet. The source is not read while it holds any.
    var pending: [UInt8] = []
    var ended = false

    init(source: Int32, destination: Int32) {
        self.source = source
        self.destination = destination
    }
}
