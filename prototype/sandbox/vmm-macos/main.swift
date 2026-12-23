// dagu-vmm starts one Linux VM with no network device. A connection that the
// guest opens to vsock port P is joined to the Unix socket <sockets>/v_P, as
// Firecracker does. The VM ends when stdin closes.
import Foundation
import Virtualization

func fail(_ message: String) -> Never {
    FileHandle.standardError.write(Data("vmm: \(message)\n".utf8))
    exit(1)
}

let args = CommandLine.arguments
guard args.count >= 6 else { fail("usage: dagu-vmm <kernel> <initrd> <sockets> <cmdline> <root disk> [run disk]") }

final class Bridge: NSObject, VZVirtioSocketListenerDelegate, VZVirtualMachineDelegate {
    let path: String
    init(_ path: String) { self.path = path }

    func listener(_ l: VZVirtioSocketListener, shouldAcceptNewConnection c: VZVirtioSocketConnection,
                  from device: VZVirtioSocketDevice) -> Bool {
        let host = socket(AF_UNIX, SOCK_STREAM, 0)
        var address = sockaddr_un()
        address.sun_family = sa_family_t(AF_UNIX)
        let target = "\(path)/v_\(c.destinationPort)"
        guard target.utf8.count < MemoryLayout.size(ofValue: address.sun_path) else { return false }
        withUnsafeMutableBytes(of: &address.sun_path) { $0.copyBytes(from: target.utf8) }
        let ok = withUnsafePointer(to: &address) {
            $0.withMemoryRebound(to: sockaddr.self, capacity: 1) {
                connect(host, $0, socklen_t(MemoryLayout<sockaddr_un>.size)) == 0
            }
        }
        guard ok else { close(host); return false }
        let guest = dup(c.fileDescriptor)
        let group = DispatchGroup()
        for (from, to) in [(guest, host), (host, guest)] {
            group.enter()
            Thread.detachNewThread {
                var buffer = [UInt8](repeating: 0, count: 128 << 10)
                copy: while true {
                    let n = read(from, &buffer, buffer.count)
                    if n < 0 && errno == EINTR { continue }
                    if n <= 0 { break }
                    var sent = 0
                    while sent < n {
                        let w = buffer.withUnsafeBytes { write(to, $0.baseAddress! + sent, n - sent) }
                        if w < 0 && errno == EINTR { continue }
                        if w <= 0 { break copy }
                        sent += w
                    }
                }
                shutdown(to, SHUT_WR)
                group.leave()
            }
        }
        group.notify(queue: .global()) { close(guest); close(host); c.close() }
        return true
    }

    func guestDidStop(_ vm: VZVirtualMachine) { exit(0) }
    func virtualMachine(_ vm: VZVirtualMachine, didStopWithError error: Error) { fail("\(error)") }
}

signal(SIGPIPE, SIG_IGN)
let boot = VZLinuxBootLoader(kernelURL: URL(fileURLWithPath: args[1]))
boot.initialRamdiskURL = URL(fileURLWithPath: args[2])
boot.commandLine = args[4]
let config = VZVirtualMachineConfiguration()
config.bootLoader = boot
config.cpuCount = 2
config.memorySize = 2 << 30
config.entropyDevices = [VZVirtioEntropyDeviceConfiguration()]
config.socketDevices = [VZVirtioSocketDeviceConfiguration()]
if ProcessInfo.processInfo.environment["VMM_CONSOLE"] != nil {
    let console = VZVirtioConsoleDeviceSerialPortConfiguration()
    console.attachment = VZFileHandleSerialPortAttachment(fileHandleForReading: nil, fileHandleForWriting: .standardError)
    config.serialPorts = [console]
}
let folders = VZVirtioFileSystemDeviceConfiguration(tag: "work")
folders.share = VZMultipleDirectoryShare(directories: [:])
config.directorySharingDevices = [folders]
do {
    config.storageDevices = try args[5...].enumerated().map { index, path in
        VZVirtioBlockDeviceConfiguration(attachment: try VZDiskImageStorageDeviceAttachment(
            url: URL(fileURLWithPath: path), readOnly: index == 0))
    }
    try config.validate()
} catch { fail("\(error)") }

let vm = VZVirtualMachine(configuration: config)
let bridge = Bridge(args[3])
vm.delegate = bridge
let listener = VZVirtioSocketListener()
listener.delegate = bridge
vm.start { result in
    if case .failure(let error) = result { fail("\(error)") }
    guard let device = vm.socketDevices.first as? VZVirtioSocketDevice else { fail("no vsock") }
    for port in [UInt32(1024), 1025, 1026] { device.setSocketListener(listener, forPort: port) }
}
Thread.detachNewThread {
    // Each line "<name> <folder>" shares one more folder while the VM runs.
    var shared: [String: VZSharedDirectory] = [:]
    while let line = readLine() {
        let parts = line.split(separator: " ", maxSplits: 1).map(String.init)
        guard parts.count == 2 else { continue }
        shared[parts[0]] = VZSharedDirectory(url: URL(fileURLWithPath: parts[1]), readOnly: false)
        let all = shared
        DispatchQueue.main.async {
            (vm.directorySharingDevices.first as? VZVirtioFileSystemDevice)?.share = VZMultipleDirectoryShare(directories: all)
        }
    }
    exit(0)
}
dispatchMain()
