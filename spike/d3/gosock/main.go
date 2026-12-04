//go:build windows

// Command gosock is a spike D3 probe: an HTTP server and client over an
// AF_UNIX socket on Windows, with the socket in a folder whose DACL grants
// only the current user.
package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"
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
	case "tlsescape":
		if err := tlsEscape(os.Args[2]); err != nil {
			fmt.Println("TLS_ESCAPE_ERR", err)
			os.Exit(1)
		}
	}
}

// tlsEscape writes a self-signed certificate for dagu.localhost to certPath
// and serves HTTPS on loopback port 443, logging every request that reaches
// it: with the certificate trusted, a request WebView2 did not intercept
// arrives here with its path.
func tlsEscape(certPath string) error {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	ca := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "D3 spike CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		return err
	}
	if err := os.WriteFile(certPath, caDER, 0o644); err != nil {
		return err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "dagu.localhost"},
		DNSNames:     []string{"dagu.localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, ca, &key.PublicKey, caKey)
	if err != nil {
		return err
	}
	cert := tls.Certificate{Certificate: [][]byte{der, caDER}, PrivateKey: key}
	stamp := func() int64 { return time.Now().UnixMilli() % 100_000_000 }
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Printf("%d ESCAPED-REQUEST %s %s upgrade=%q fetch-dest=%q\n", stamp(), r.Method, r.URL.RequestURI(), r.Header.Get("Upgrade"), r.Header.Get("Sec-Fetch-Dest"))
		http.NotFound(w, r)
	})
	errs := make(chan error, 2)
	for _, addr := range []string{"127.0.0.1:443", "[::1]:443"} {
		ln, err := tls.Listen("tcp", addr, &tls.Config{Certificates: []tls.Certificate{cert}})
		if err != nil {
			return err
		}
		fmt.Println("TLS_ESCAPE_LISTENING", addr)
		srv := &http.Server{Handler: handler, ConnState: func(c net.Conn, s http.ConnState) {
			if s == http.StateNew {
				fmt.Printf("%d ESCAPED-CONN %s\n", stamp(), c.RemoteAddr())
			}
		}}
		go func() { errs <- srv.Serve(ln) }()
	}
	return <-errs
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
