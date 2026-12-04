//go:build windows

// Command gosock is a spike D3 probe: an HTTP server and client over an
// AF_UNIX socket on Windows, with the socket in a folder whose DACL grants
// only the current user.
package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

func main() {
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "usage: gosock serve <dir> private|inherit | get <socket>")
		os.Exit(2)
	}
	switch os.Args[1] {
	case "serve":
		if err := serve(os.Args[2], os.Args[3] == "private"); err != nil {
			fmt.Println("GO_SERVE_ERR", err)
			os.Exit(1)
		}
	case "get":
		fmt.Println("GO_CLIENT_AS", accountName())
		os.Exit(get(os.Args[2]))
	}
}

func serve(dir string, private bool) error {
	if private {
		if err := createPrivateDir(dir); err != nil {
			return fmt.Errorf("create private folder: %w", err)
		}
	} else if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	path := filepath.Join(dir, "dagu.sock")
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	fmt.Println("GO_LISTENING", path, "as", accountName())
	return http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, "served-by=%s", accountName())
	}))
}

// accountName returns the account of this process's token.
func accountName() string {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "err:" + err.Error()
	}
	account, _, _, err := user.User.Sid.LookupAccount("")
	if err != nil {
		return user.User.Sid.String()
	}
	return account
}

// createPrivateDir creates dir with a protected DACL that grants full
// control to the current user only, inherited by everything created in it.
func createPrivateDir(dir string) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		return err
	}
	sa := &windows.SecurityAttributes{
		Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		SecurityDescriptor: sd,
	}
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	return windows.CreateDirectory(p, sa)
}

func get(path string) int {
	client := http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", path)
		},
	}}
	resp, err := client.Get("http://localhost/whoami")
	if err != nil {
		fmt.Println("GO_GET_ERR", err)
		return 1
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	fmt.Println("GO_GET_OK", resp.Status, string(body))
	return 0
}
