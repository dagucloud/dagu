// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// dagu-sandbox-vm starts the Linux VM of a sandbox on a Mac, and ends it
// when the process that started it goes away. The README of the folder
// above describes its interface.

import Foundation
import Virtualization

/// The tag of the file system device that holds the shared folders, which
/// init mounts.
let shareTag = "shares"

/// The kernel's command line, which starts init in its mode for the VM.
let kernelCommandLine = "-- vm"

/// The vsock ports of the host at which init opens its streams, HostPort
/// and ConsolePort of package wire.
let hostPort: UInt32 = 1024
let consolePort: UInt32 = 1025

/// The most streams of the guest that are open at once: twice the network
/// connections that package egress lets a sandbox have, so that egress
/// refuses first, with a reason, and commands still find room.
let maxStreams = 2048

/// The seconds after the start of the VM within which init opens the
/// console. A start takes well under a second. A kernel that panics before
/// init, or an init that cannot run, restarts the VM again and again without
/// a console.
let consoleWait = 30

struct Failure: Error, CustomStringConvertible {
    let description: String
    init(_ description: String) { self.description = description }
}

func fail(_ message: String) -> Never {
    warn(message)
    exit(1)
}

/// warn writes a message to standard error.
func warn(_ message: String) {
    FileHandle.standardError.write(Data("dagu-sandbox-vm: \(message)\n".utf8))
}

/// systemError returns the message of errno.
func systemError() -> String {
    String(cString: strerror(errno))
}

/// Options are the arguments of the helper.
struct Options {
    var kernel = ""
    var initrd = ""
    var root = ""
    var disk = ""
    var cpus = 0
    /// memory is the memory of the VM in MiB.
    var memory: UInt64 = 0
    /// host and console are the Unix sockets that the connections of the
    /// guest to hostPort and consolePort join.
    var host = ""
    var console = ""

    init(_ arguments: [String]) throws {
        var rest = arguments[...]
        while let flag = rest.popFirst() {
            guard let value = rest.popFirst() else { throw Failure("\(flag) needs a value") }
            switch flag {
            case "--kernel": kernel = value
            case "--initrd": initrd = value
            case "--root": root = value
            case "--disk": disk = value
            case "--cpus":
                guard let n = Int(value), n > 0 else { throw Failure("--cpus \(value) is not a positive number") }
                cpus = n
            case "--memory":
                guard let n = UInt64(value), n > 0 else { throw Failure("--memory \(value) is not a positive number of MiB") }
                memory = n
            case "--host": host = value
            case "--console": console = value
            default:
                throw Failure("unknown option \(flag)")
            }
        }
        for (flag, value) in [("--kernel", kernel), ("--initrd", initrd), ("--root", root), ("--disk", disk),
                              ("--host", host), ("--console", console)] where value.isEmpty {
            throw Failure("\(flag) is missing")
        }
        if cpus == 0 { throw Failure("--cpus is missing") }
        if memory == 0 { throw Failure("--memory is missing") }
    }
}

/// configuration returns the VM: a kernel, an initial RAM disk, the image
/// read-only as the first disk, the sandbox's disk as the second, vsock, a
/// file system device without folders, and a source of random numbers. It
/// has no other device.
func configuration(_ options: Options) throws -> VZVirtualMachineConfiguration {
    // The framework reports a missing file as an operation that is not
    // supported.
    for (what, path) in [("the kernel", options.kernel), ("the initial RAM disk", options.initrd),
                         ("the image", options.root), ("the disk", options.disk)] {
        var isDirectory: ObjCBool = false
        guard FileManager.default.fileExists(atPath: path, isDirectory: &isDirectory), !isDirectory.boolValue else {
            throw Failure("\(what) \(path) is not a file")
        }
    }
    let boot = VZLinuxBootLoader(kernelURL: URL(fileURLWithPath: options.kernel))
    boot.initialRamdiskURL = URL(fileURLWithPath: options.initrd)
    boot.commandLine = kernelCommandLine

    let root: VZDiskImageStorageDeviceAttachment
    let disk: VZDiskImageStorageDeviceAttachment
    do {
        root = try VZDiskImageStorageDeviceAttachment(url: URL(fileURLWithPath: options.root), readOnly: true)
    } catch {
        throw Failure("the image \(options.root): \(describe(error))")
    }
    do {
        // A flush of the guest reaches the Mac's storage, so that the disk
        // survives a power loss of the Mac as ext4 expects.
        disk = try VZDiskImageStorageDeviceAttachment(
            url: URL(fileURLWithPath: options.disk), readOnly: false,
            cachingMode: .automatic, synchronizationMode: .full)
    } catch {
        throw Failure("the disk \(options.disk): \(describe(error))")
    }
    let shares = VZVirtioFileSystemDeviceConfiguration(tag: shareTag)
    shares.share = VZMultipleDirectoryShare(directories: [:])

    let config = VZVirtualMachineConfiguration()
    config.bootLoader = boot
    config.cpuCount = options.cpus
    config.memorySize = options.memory << 20
    config.storageDevices = [VZVirtioBlockDeviceConfiguration(attachment: root), VZVirtioBlockDeviceConfiguration(attachment: disk)]
    config.socketDevices = [VZVirtioSocketDeviceConfiguration()]
    config.directorySharingDevices = [shares]
    // The kernel cannot seed its random number generator from the timer of
    // Apple silicon, and getrandom would wait for it forever.
    config.entropyDevices = [VZVirtioEntropyDeviceConfiguration()]
    do {
        try config.validate()
    } catch {
        throw Failure(describe(error))
    }
    return config
}

/// describe returns the message of an error of the helper or of a framework.
func describe(_ error: Error) -> String {
    if let failure = error as? Failure {
        return failure.description
    }
    return error.localizedDescription
}

/// connectUnix returns a connected Unix socket at path.
func connectUnix(_ path: String) throws -> Int32 {
    var address = sockaddr_un()
    address.sun_family = sa_family_t(AF_UNIX)
    let capacity = MemoryLayout.size(ofValue: address.sun_path)
    guard path.utf8.count < capacity else { throw Failure("the socket path \(path) is longer than \(capacity - 1) bytes") }
    withUnsafeMutableBytes(of: &address.sun_path) { $0.copyBytes(from: path.utf8) }
    let fd = socket(AF_UNIX, SOCK_STREAM, 0)
    guard fd >= 0 else { throw Failure("make a socket: \(systemError())") }
    let connected = withUnsafePointer(to: &address) {
        $0.withMemoryRebound(to: sockaddr.self, capacity: 1) { connect(fd, $0, socklen_t(MemoryLayout<sockaddr_un>.size)) }
    }
    guard connected == 0 else {
        let reason = systemError()
        close(fd)
        throw Failure("connect to \(path): \(reason)")
    }
    return fd
}

/// raiseDescriptorLimit lets the helper hold two descriptors for each stream
/// of the guest, besides the 256 that a process on macOS may open at first.
func raiseDescriptorLimit() throws {
    var limit = rlimit()
    guard getrlimit(RLIMIT_NOFILE, &limit) == 0 else { throw Failure("get the limit of descriptors: \(systemError())") }
    let needed = rlim_t(2 * maxStreams + 256)
    guard limit.rlim_cur < needed else { return }
    guard limit.rlim_max >= needed else {
        throw Failure("the helper needs \(needed) descriptors, and the hard limit is \(limit.rlim_max)")
    }
    limit.rlim_cur = needed
    guard setrlimit(RLIMIT_NOFILE, &limit) == 0 else {
        throw Failure("raise the limit of descriptors to \(needed): \(systemError())")
    }
}

/// Request is a line of standard input: a folder of the Mac to share with
/// the guest under name, at path, or the name of a share to end, unshare.
struct Request: Decodable {
    let name: String?
    let path: String?
    /// readOnly keeps the guest from changing the folder.
    let readOnly: Bool?
    let unshare: String?
}

/// Reply is a line of standard output, the answer to a request.
struct Reply: Encodable {
    let error: String?
}

/// Machine serves a VM: the connections of the guest to vsock ports of the
/// host, and the requests to share folders. Each of its methods runs on the
/// main queue, the queue of the VM.
final class Machine: NSObject, VZVirtualMachineDelegate, VZVirtioSocketListenerDelegate {
    let vm: VZVirtualMachine
    let options: Options
    let streams: Streams
    var shared: [String: VZSharedDirectory] = [:]
    var consoleOpened = false
    var refusedStreams = false

    init(_ vm: VZVirtualMachine, options: Options, streams: Streams) {
        self.vm = vm
        self.options = options
        self.streams = streams
    }

    func listen() {
        guard let device = vm.socketDevices.first as? VZVirtioSocketDevice else { fail("the VM has no vsock device") }
        let listener = VZVirtioSocketListener()
        listener.delegate = self
        device.setSocketListener(listener, forPort: hostPort)
        device.setSocketListener(listener, forPort: consolePort)
    }

    func listener(_ listener: VZVirtioSocketListener, shouldAcceptNewConnection connection: VZVirtioSocketConnection,
                  from socketDevice: VZVirtioSocketDevice) -> Bool {
        let path: String
        switch connection.destinationPort {
        case hostPort:
            path = options.host
        case consolePort:
            // The framework starts the guest again when it restarts, as
            // after a panic of its kernel, and init opens the console again.
            // The sandbox ends instead.
            if consoleOpened {
                fail("the VM restarted")
            }
            consoleOpened = true
            path = options.console
        default:
            return false
        }
        guard streams.count < maxStreams else {
            if !refusedStreams {
                refusedStreams = true
                warn("the guest has \(maxStreams) streams open, the most that it can, and its next ones are refused")
            }
            return false
        }
        do {
            let owner = try connectUnix(path)
            do {
                try streams.add(guest: connection.fileDescriptor, owner: owner) { connection.close() }
            } catch {
                close(owner)
                throw error
            }
            return true
        } catch {
            warn(describe(error))
            return false
        }
    }

    /// awaitConsole ends the VM unless init opens the console within
    /// consoleWait seconds.
    func awaitConsole() {
        DispatchQueue.main.asyncAfter(deadline: .now() + .seconds(consoleWait)) { [self] in
            if !consoleOpened {
                fail("the guest did not open the console within \(consoleWait) s: its kernel or init failed to start")
            }
        }
    }

    /// handle answers a line of standard input on standard output.
    func handle(_ line: String) {
        let malformed = Failure("the request is not a JSON object with a name, a path, and readOnly, or with unshare")
        var reply = Reply(error: nil)
        do {
            let request: Request
            do {
                request = try JSONDecoder().decode(Request.self, from: Data(line.utf8))
            } catch is DecodingError {
                throw malformed
            }
            switch (request.name, request.path, request.readOnly, request.unshare) {
            case let (name?, path?, readOnly?, nil):
                try share(name, path, readOnly: readOnly)
            case let (nil, nil, nil, name?):
                try unshare(name)
            default:
                throw malformed
            }
        } catch {
            reply = Reply(error: describe(error))
        }
        do {
            var data = try JSONEncoder().encode(reply)
            data.append(UInt8(ascii: "\n"))
            try FileHandle.standardOutput.write(contentsOf: data)
        } catch {
            fail("answer on standard output: \(describe(error))")
        }
    }

    /// share adds the folder at path to the file system device, where the
    /// guest finds it under name at once.
    func share(_ name: String, _ path: String, readOnly: Bool) throws {
        guard shared[name] == nil else { throw Failure("the name \(name) is shared already") }
        try VZMultipleDirectoryShare.validateName(name)
        shared[name] = VZSharedDirectory(url: try pinFolder(path), readOnly: readOnly)
        setShares()
    }

    /// unshare removes the folder of name from the file system device. What
    /// the guest holds open of it fails from then on.
    func unshare(_ name: String) throws {
        guard shared.removeValue(forKey: name) != nil else { throw Failure("the name \(name) is not shared") }
        setShares()
    }

    /// setShares gives the file system device the shared folders. Folders
    /// that are gone leave it: with one of them in the list, the framework
    /// ignores the whole list, and reports no error.
    func setShares() {
        guard let device = vm.directorySharingDevices.first as? VZVirtioFileSystemDevice else {
            fail("the VM has no file system device")
        }
        // A folder can go while the list is set, which then needs setting
        // again without it.
        repeat {
            shared = shared.filter { exists($0.value.url) }
            device.share = VZMultipleDirectoryShare(directories: shared)
        } while !shared.values.allSatisfy { exists($0.url) }
    }

    func guestDidStop(_ virtualMachine: VZVirtualMachine) {
        exit(0)
    }

    func virtualMachine(_ virtualMachine: VZVirtualMachine, didStopWithError error: Error) {
        fail("the VM stopped: \(describe(error))")
    }
}

// A write to a socket whose reader went away fails instead of ending the
// helper.
signal(SIGPIPE, SIG_IGN)
let options: Options
let config: VZVirtualMachineConfiguration
let streams: Streams
do {
    options = try Options(Array(CommandLine.arguments.dropFirst()))
    guard VZVirtualMachine.isSupported else { throw Failure("this Mac cannot run virtual machines") }
    config = try configuration(options)
    try raiseDescriptorLimit()
    streams = try Streams()
} catch {
    fail(describe(error))
}
let vm = VZVirtualMachine(configuration: config)
let machine = Machine(vm, options: options, streams: streams)
vm.delegate = machine
machine.listen()
vm.start { result in
    if case .failure(let error) = result {
        fail("start the VM: \(describe(error))")
    }
    machine.awaitConsole()
    // Standard input ends when the process that started the helper closes
    // it or goes away, even when it was killed.
    Thread.detachNewThread {
        while let line = readLine() {
            DispatchQueue.main.sync { machine.handle(line) }
        }
        exit(0)
    }
}
dispatchMain()
