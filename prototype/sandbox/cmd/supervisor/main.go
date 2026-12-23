// Command supervisor runs one job in a VM and is the only thing that the
// guest can talk to.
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
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/prototype/sandbox/wire"
)

type list []string

func (l *list) String() string     { return strings.Join(*l, ",") }
func (l *list) Set(v string) error { *l = append(*l, v); return nil }

func main() {
	var allow, copyIn, copyOut, env list
	sockets := flag.String("sockets", "", "folder of the VM's sockets")
	outDir := flag.String("out", "", "folder for the copied files")
	flag.Var(&allow, "allow", "host[:port] that the guest can reach")
	flag.Var(&copyIn, "in", "file to copy in")
	flag.Var(&copyOut, "copy-out", "file to copy out")
	flag.Var(&env, "env", "NAME=value")
	vmm := flag.String("vmm", "", "command that starts the VM")
	timeout := flag.Duration("timeout", time.Minute, "limit for the whole run")
	model := flag.String("model", "", "URL of the model server; the key is in MODEL_KEY")
	flag.Parse()
	var models *gateway
	if *model != "" {
		g, err := newGateway(*model, os.Getenv("MODEL_KEY"))
		if err != nil {
			fmt.Fprintln(os.Stderr, "supervisor:", err)
			os.Exit(125)
		}
		models = g
	}
	time.AfterFunc(*timeout, func() {
		fmt.Fprintln(os.Stderr, "supervisor: timeout")
		os.Exit(124)
	})
	code, err := run(*sockets, *outDir, *vmm, allow, models, wire.Job{Argv: flag.Args(), Env: env, Dir: "/work", Out: copyOut}, copyIn)
	if err != nil {
		fmt.Fprintln(os.Stderr, "supervisor:", err)
		os.Exit(125)
	}
	os.Exit(code)
}

func run(sockets, outDir, vmm string, allow list, models *gateway, job wire.Job, copyIn list) (int, error) {
	for _, path := range copyIn {
		data, err := os.ReadFile(path)
		if err != nil {
			return 0, err
		}
		job.Files = append(job.Files, wire.File{Path: filepath.Base(path), Mode: 0o644, Data: data})
	}
	control, err := net.Listen("unix", filepath.Join(sockets, "v_"+strconv.Itoa(wire.ControlPort)))
	if err != nil {
		return 0, err
	}
	defer func() { _ = control.Close() }()
	dials, err := net.Listen("unix", filepath.Join(sockets, "v_"+strconv.Itoa(wire.DialPort)))
	if err != nil {
		return 0, err
	}
	defer func() { _ = dials.Close() }()
	go serveDials(dials, allow, models)

	start := time.Now()
	cmd := exec.Command("/bin/sh", "-c", "exec "+vmm)
	cmd.Stderr = os.Stderr
	// The VM ends when this pipe closes, also when this process is killed.
	alive, err := cmd.StdinPipe()
	if err != nil {
		return 0, err
	}
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	died := make(chan error, 1)
	go func() { died <- cmd.Wait(); _ = control.Close() }()

	conn, err := control.Accept()
	if err != nil {
		return 0, fmt.Errorf("the VM ended before its first message: %w", <-died)
	}
	fmt.Fprintf(os.Stderr, "[host] guest ready after %d ms\n", time.Since(start).Milliseconds())
	code, err := converse(conn, job, outDir)
	_ = conn.Close()
	select {
	case <-died:
	case <-time.After(3 * time.Second):
		_ = alive.Close()
		<-died
	}
	fmt.Fprintf(os.Stderr, "[host] VM gone after %d ms\n", time.Since(start).Milliseconds())
	return code, err
}

func converse(conn net.Conn, job wire.Job, outDir string) (int, error) {
	if err := gob.NewEncoder(conn).Encode(job); err != nil {
		return 0, err
	}
	dec := gob.NewDecoder(conn)
	for {
		var ev wire.Event
		if err := dec.Decode(&ev); err != nil {
			return 0, fmt.Errorf("the guest ended early: %w", err)
		}
		switch {
		case ev.Done:
			if ev.Err != "" {
				return ev.Exit, errors.New("guest: " + ev.Err)
			}
			return ev.Exit, nil
		case ev.File != nil:
			if err := keep(outDir, job.Out, *ev.File); err != nil {
				return 0, err
			}
		default:
			_, _ = os.Stdout.Write(ev.Log)
		}
	}
}

func keep(dir string, wanted []string, f wire.File) error {
	if f.Link != "" {
		return fmt.Errorf("refused %q: a link", f.Path)
	}
	if !filepath.IsLocal(f.Path) || !slices.Contains(wanted, f.Path) {
		return fmt.Errorf("refused %q: not in copy_out", f.Path)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	return root.WriteFile(f.Path, f.Data, 0o600)
}

func serveDials(l net.Listener, allow list, models *gateway) {
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		go func() {
			if err := forward(c, allow, models); err != nil {
				fmt.Fprintln(os.Stderr, "[host] refused", err)
			}
		}()
	}
}

func forward(c net.Conn, allow list, models *gateway) error {
	handedOver := false
	defer func() {
		if !handedOver {
			_ = c.Close()
		}
	}()
	// One line at most, read byte by byte, so nothing after it is lost.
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
	if models != nil && d.Host == modelHost && d.Port == 80 {
		if _, err := c.Write([]byte{1}); err != nil {
			return nil
		}
		handedOver = true
		models.conns <- c
		return nil
	}
	up, err := dial(d, target, allow)
	if err != nil {
		_, _ = c.Write([]byte{0})
		return fmt.Errorf("%s: %w", target, err)
	}
	defer func() { _ = up.Close() }()
	fmt.Fprintln(os.Stderr, "[host] allowed", target)
	if _, err := c.Write([]byte{1}); err != nil {
		return nil
	}
	var wg sync.WaitGroup
	wg.Go(func() { _, _ = io.Copy(up, c); _ = up.(*net.TCPConn).CloseWrite() })
	wg.Go(func() { _, _ = io.Copy(c, up); _ = c.(*net.UnixConn).CloseWrite() })
	wg.Wait()
	return nil
}

func dial(d wire.Dial, target string, allow list) (net.Conn, error) {
	listed := slices.ContainsFunc(allow, func(entry string) bool {
		if !strings.Contains(entry, ":") {
			entry += ":443"
		}
		return entry == target
	})
	if !listed {
		return nil, errors.New("not in network")
	}
	addrs, err := net.LookupHost(d.Host)
	if err != nil {
		return nil, err
	}
	var last error
	for _, a := range addrs {
		ip, err := netip.ParseAddr(a)
		if err == nil {
			err = checkAddr(ip.Unmap())
		}
		if err != nil {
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

func checkAddr(ip netip.Addr) error {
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
	return nil
}
