package main

import (
	"encoding/gob"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/prototype/sandbox/wire"
)

// serve owns one VM until no step used it for a while.
func serve(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	box := fs.String("dir", "", "folder of the VM")
	image := fs.String("image", "", "image disk")
	idle := fs.Duration("idle", 0, "")
	var network list
	fs.Var(&network, "network", "")
	if err := fs.Parse(args); err != nil {
		return err
	}
	lock, err := lockBox(*box)
	if err != nil {
		return nil // another process was first
	}
	defer func() { _ = lock.Close() }()

	disk := filepath.Join(*box, "disk.ext4")
	if _, err := os.Stat(disk); err != nil && os.Getenv("GVISOR") == "" {
		if out, err := clone(os.Getenv("EMPTY"), disk).CombinedOutput(); err != nil {
			return fmt.Errorf("new disk: %s", out)
		}
	}
	// Socket paths have a short limit, so the VM's are not below BOX_HOME.
	vm, err := os.MkdirTemp("/tmp", "dagu-sbx.")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(vm) }()
	sessions, err := listen(vm, wire.SessionPort)
	if err != nil {
		return err
	}
	dials, err := listen(vm, wire.DialPort)
	if err != nil {
		return err
	}
	go serveDials(dials, network)

	cmd, err := vmCommand(vm, *image, disk)
	if err != nil {
		return err
	}
	cmd.Stderr = os.Stderr
	alive, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	died := make(chan struct{})
	guests := make(chan net.Conn)
	go func() { _ = cmd.Wait(); _ = sessions.Close(); close(died) }()
	go func() {
		for {
			c, err := sessions.Accept()
			if err != nil {
				return
			}
			select {
			case guests <- c:
			case <-died:
				return
			}
		}
	}()

	sock := filepath.Join(*box, "sock")
	_ = os.Remove(sock)
	steps, err := net.Listen("unix", sock)
	if err != nil {
		return err
	}
	var (
		mu     sync.Mutex
		active int
		quit   = make(chan struct{})
	)
	timer := time.AfterFunc(time.Hour, func() {
		mu.Lock()
		defer mu.Unlock()
		if active == 0 {
			_ = steps.Close()
			close(quit)
		}
	})
	timer.Reset(max(*idle, 5*time.Second))
	go func() {
		for {
			c, err := steps.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			active++
			mu.Unlock()
			go func() {
				defer func() {
					mu.Lock()
					defer mu.Unlock()
					if active--; active == 0 {
						timer.Reset(*idle)
					}
				}()
				defer func() { _ = c.Close() }()
				select {
				case g := <-guests:
					if _, err := c.Write([]byte{1}); err != nil {
						_ = g.Close()
						return
					}
					join(c, g)
				case <-died:
				}
			}()
		}
	}()
	select {
	case <-died:
		_ = steps.Close()
		return errors.New("the VM died")
	case <-quit:
	}
	if saves() {
		if err := save(*box); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
	}
	select {
	case g := <-guests:
		_ = gob.NewEncoder(g).Encode(wire.Open{Stop: true})
	case <-time.After(5 * time.Second):
	}
	select {
	case <-died:
	case <-time.After(5 * time.Second):
		_ = alive.Close()
		<-died
	}
	return nil
}

func listen(dir string, port int) (net.Listener, error) {
	return net.Listen("unix", filepath.Join(dir, "v_"+strconv.Itoa(port)))
}

func clone(from, to string) *exec.Cmd {
	if runtime.GOOS == "darwin" {
		return exec.Command("cp", "-c", from, to)
	}
	return exec.Command("cp", "--sparse=always", from, to)
}

func vmCommand(vm, image, disk string) (*exec.Cmd, error) {
	build, kernel := os.Getenv("BUILD"), os.Getenv("KERNEL")
	if os.Getenv("GVISOR") != "" {
		return gvisorCommand(vm, image, filepath.Dir(disk))
	}
	initrd := filepath.Join(build, "initrd")
	if runtime.GOOS == "darwin" {
		cmdline := "quiet panic=-1 dagu.serve"
		if os.Getenv("VMM_CONSOLE") != "" {
			cmdline = "console=hvc0 " + cmdline
		}
		return exec.Command(filepath.Join(build, "dagu-vmm"), kernel, initrd, vm, cmdline, image, disk), nil
	}
	config := map[string]any{
		"boot-source": map[string]any{"kernel_image_path": "/kernel", "initrd_path": "/initrd",
			"boot_args": "quiet panic=-1 reboot=k dagu.serve 8250.nr_uarts=0"},
		"drives": []map[string]any{
			{"drive_id": "image", "path_on_host": "/image", "is_root_device": false, "is_read_only": true},
			{"drive_id": "run", "path_on_host": "/rw-disk", "is_root_device": false, "is_read_only": false},
		},
		"machine-config": map[string]any{"vcpu_count": 2, "mem_size_mib": 2048},
		"vsock":          map[string]any{"guest_cid": 3, "uds_path": "/v"},
	}
	data, err := json.Marshal(config)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(vm, "vm.json"), data, 0o600); err != nil {
		return nil, err
	}
	return exec.Command(filepath.Join(build, "jail"), vm, filepath.Join(build, "firecracker"),
		"kernel="+kernel, "initrd="+initrd, "image="+image, "rw-disk="+disk), nil
}

func join(a, b net.Conn) {
	var wg sync.WaitGroup
	pipe := func(dst, src net.Conn) {
		_, _ = io.Copy(dst, src)
		if h, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = h.CloseWrite()
		}
	}
	wg.Go(func() { pipe(a, b) })
	wg.Go(func() { pipe(b, a) })
	wg.Wait()
	_, _ = a.Close(), b.Close()
}

func serveDials(l net.Listener, network list) {
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		go func() {
			if err := forward(c, network); err != nil {
				_ = c.Close()
				fmt.Fprintln(os.Stderr, "refused", err)
			}
		}()
	}
}

func forward(c net.Conn, network list) error {
	line := make([]byte, 0, 512)
	for b := make([]byte, 1); len(line) < 512; {
		if _, err := c.Read(b); err != nil {
			return err
		}
		if b[0] == '\n' {
			break
		}
		line = append(line, b[0])
	}
	var d wire.Dial
	if err := json.Unmarshal(line, &d); err != nil {
		return err
	}
	target := net.JoinHostPort(d.Host, strconv.Itoa(int(d.Port)))
	listed := slices.ContainsFunc(network, func(e string) bool {
		if !strings.Contains(e, ":") {
			e += ":443"
		}
		return e == target
	})
	up, err := dial(d, listed, len(network) > 0)
	if err != nil {
		_, _ = c.Write([]byte{0})
		return fmt.Errorf("%s: %w", target, err)
	}
	if _, err := c.Write([]byte{1}); err != nil {
		_ = up.Close()
		return err
	}
	join(c, up)
	return nil
}

func dial(d wire.Dial, listed, limited bool) (net.Conn, error) {
	if limited && !listed {
		return nil, errors.New("not in network")
	}
	addrs, err := net.LookupHost(d.Host)
	if err != nil {
		return nil, err
	}
	last := errors.New("no address")
	for _, a := range addrs {
		ip, err := netip.ParseAddr(a)
		if err != nil {
			continue
		}
		if err := check(ip.Unmap(), listed); err != nil {
			last = err
			continue
		}
		up, err := net.DialTimeout("tcp", net.JoinHostPort(a, strconv.Itoa(int(d.Port))), 10*time.Second)
		if err == nil {
			return up, nil
		}
		last = err
	}
	return nil, last
}

func check(ip netip.Addr, listed bool) error {
	if ip.IsLoopback() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsMulticast() || ip == netip.MustParseAddr("fd00:ec2::254") {
		return fmt.Errorf("address %s is never allowed", ip)
	}
	own, err := net.InterfaceAddrs()
	if err != nil {
		return err
	}
	for _, a := range own {
		if n, ok := a.(*net.IPNet); ok {
			if o, ok := netip.AddrFromSlice(n.IP); ok && o.Unmap() == ip {
				return fmt.Errorf("address %s is this host", ip)
			}
		}
	}
	if !listed && (ip.IsPrivate() || netip.MustParsePrefix("100.64.0.0/10").Contains(ip)) {
		return fmt.Errorf("private address %s is not in network", ip)
	}
	return nil
}
