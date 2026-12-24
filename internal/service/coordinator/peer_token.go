// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	appconfig "github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

const (
	// peerTokenMetadataKey carries the peer token on coordinator calls.
	peerTokenMetadataKey = "dagu-peer-token" //nolint:gosec // A metadata key name, not a credential.
	// peerTokenRereadInterval bounds how long a client keeps a token read from
	// the token file, so it picks up a token the coordinator regenerated.
	peerTokenRereadInterval = 30 * time.Second
	// peerTokenRetryInterval bounds how often a client without a token reads
	// the file again, such as one that dialed before the coordinator wrote it.
	peerTokenRetryInterval = time.Second
	// uncredentialedLogInterval bounds how often the coordinator logs the
	// calls of one host that prove no credential.
	uncredentialedLogInterval = 10 * time.Minute
	// maxUncredentialedLogs bounds the lines about such calls that the
	// coordinator remembers, and so logs, within the interval.
	maxUncredentialedLogs = 64
	// authorityMetadataKey carries the address that the caller dialed.
	authorityMetadataKey = ":authority"
	// grpcHealthMethodPrefix names the health service, which probes call
	// without credentials.
	grpcHealthMethodPrefix = "/grpc.health.v1.Health/"
	// peerTokenMismatchMessage and peerTokenMissingMessage refuse a call
	// with a wrong peer token, and an administration call without one.
	peerTokenMismatchMessage = "the peer token does not match the coordinator's peer token" //nolint:gosec // A message, not a credential.
	peerTokenMissingMessage  = "the coordinator requires a peer token: set peer.token"
	// credentialMissingMessage refuses any other call without a credential.
	credentialMissingMessage = "the coordinator requires a credential, and this call has none"
	// expiredWorkerCertificateMessage refuses a call with a worker
	// certificate past its expiry, also on a connection opened before it.
	expiredWorkerCertificateMessage = "the worker certificate expired: enroll the worker again"
)

// peerTokenOnlyMethods take only the peer token, whatever
// coordinator.require_token says, since they serve administration rather than
// workers.
var peerTokenOnlyMethods = map[string]bool{
	coordinatorv1.CoordinatorService_GetJoinReadiness_FullMethodName: true,
	coordinatorv1.CoordinatorService_CreateInvite_FullMethodName:     true,
	coordinatorv1.CoordinatorService_ListInvites_FullMethodName:      true,
	coordinatorv1.CoordinatorService_DeleteInvite_FullMethodName:     true,
	coordinatorv1.CoordinatorService_RemoveWorker_FullMethodName:     true,
	coordinatorv1.CoordinatorService_WatchScreens_FullMethodName:     true,
}

// LoadOrCreatePeerToken returns the peer token stored in path, generating and
// storing one first when the file does not exist. Coordinators that share the
// file agree on one token.
func LoadOrCreatePeerToken(path string) (string, error) {
	token, err := readPeerToken(path)
	if !errors.Is(err, fs.ErrNotExist) {
		return token, err
	}

	token, err = newPeerToken()
	if err != nil {
		return "", err
	}
	if err := fileutil.MkdirAll(filepath.Dir(path), peerDirMode); err != nil {
		return "", fmt.Errorf("create peer token directory: %w", err)
	}
	err = fileutil.WriteFileAtomicExclusive(path, []byte(token+"\n"), peerFileMode)
	if errors.Is(err, fs.ErrExist) {
		return readPeerToken(path)
	}
	if err != nil {
		return "", fmt.Errorf("write peer token: %w", err)
	}
	return token, nil
}

// newPeerToken returns a random token of 64 lowercase hex characters.
func newPeerToken() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate peer token: %w", err)
	}
	return hex.EncodeToString(raw), nil
}

func readPeerToken(path string) (string, error) {
	data, err := fileutil.ReadFile(path)
	if err != nil {
		return "", err
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", fmt.Errorf("peer token file %s is empty", path)
	}
	if err := appconfig.ValidatePeerToken(token); err != nil {
		return "", fmt.Errorf("peer token file %s %w", path, err)
	}
	return token, nil
}

// peerTokenCredentials attaches the peer token to every call: the configured
// token, or the content of the token file when this process can read it.
type peerTokenCredentials struct {
	configured string
	file       string

	mu     sync.Mutex
	token  string
	readAt time.Time
}

func newPeerTokenCredentials(configured, file string) *peerTokenCredentials {
	return &peerTokenCredentials{configured: configured, file: file}
}

func (c *peerTokenCredentials) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	token := c.current()
	if token == "" {
		return nil, nil
	}
	return map[string]string{peerTokenMetadataKey: token}, nil
}

// RequireTransportSecurity returns false because peers connect over plaintext
// h2c unless TLS is configured.
func (*peerTokenCredentials) RequireTransportSecurity() bool {
	return false
}

func (c *peerTokenCredentials) current() string {
	if c.configured != "" {
		return c.configured
	}
	if c.file == "" {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	interval := peerTokenRereadInterval
	if c.token == "" {
		interval = peerTokenRetryInterval
	}
	if !c.readAt.IsZero() && time.Since(c.readAt) < interval {
		return c.token
	}
	// A failed read keeps the last token, so a passing file error does not
	// leave calls without one.
	if token, err := readPeerToken(c.file); err == nil {
		c.token = token
	}
	c.readAt = time.Now()
	return c.token
}

// PeerTokenAuth checks the credential of coordinator calls. A call proves one
// of these:
//
//   - the coordinator's peer token
//   - a worker certificate that is neither revoked nor expired
//   - a client certificate that peer.client_ca_file verified, on a
//     coordinator with own certificates
//
// A call that proves none fails when a credential is required, and when it
// carries another token than a configured one: only a generated token can
// differ between coordinators that do not share a data directory. Otherwise
// it passes. The coordinator logs a warning for either.
//
// Administration calls, such as GetJoinReadiness, always need the peer token.
// Enroll needs no credential, since its invite admits it.
type PeerTokenAuth struct {
	token      string
	configured bool
	require    bool
	// workerCA issues the worker certificates, or is nil on a coordinator
	// without a peer CA, which has none.
	workerCA *x509.Certificate
	// removals refuses the worker certificates that were revoked.
	removals *workerRemovals
	// now reads the time that worker certificate expiries are checked at.
	now func() time.Time

	logMu sync.Mutex
	// logged holds when the coordinator last logged each uncredentialedCall.
	logged map[uncredentialedCall]time.Time
}

// uncredentialedCall is what one log line is about: its message, and a remote
// host, without the port.
type uncredentialedCall struct {
	message string
	host    string
}

// NewPeerTokenAuth returns a check for token. configured reports whether the
// token came from peer.token, and require whether calls must prove a credential.
func NewPeerTokenAuth(token string, configured, require bool) *PeerTokenAuth {
	return &PeerTokenAuth{token: token, configured: configured, require: require, logged: make(map[uncredentialedCall]time.Time)}
}

// AcceptWorkerCertificates makes a call over TLS with a client certificate
// that the peer CA of h issued prove a credential, unless h revoked the
// certificate or it expired. Administration calls refuse such a call with
// PermissionDenied. It does nothing when h has no peer CA, and must be called
// before the server serves.
func (a *PeerTokenAuth) AcceptWorkerCertificates(h *Handler) {
	if h.peerCA == nil {
		return
	}
	a.workerCA = h.peerCA.cert
	a.removals = &h.removals
	a.now = func() time.Time { return h.clock() }
}

// UnaryInterceptor checks the credential of unary calls.
func (a *PeerTokenAuth) UnaryInterceptor() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		ctx, err := a.authorize(ctx, info.FullMethod)
		if err != nil {
			return nil, err
		}
		return handler(ctx, req)
	}
}

// StreamInterceptor checks the credential of streaming calls. Their handlers
// cannot ask callerAuthenticated, and none needs to.
func (a *PeerTokenAuth) StreamInterceptor() grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		if _, err := a.authorize(ss.Context(), info.FullMethod); err != nil {
			return err
		}
		return handler(srv, ss)
	}
}

// peerAuthenticatedKey marks the context of a call that proved a credential,
// as opposed to one that passed only because none is required.
type peerAuthenticatedKey struct{}

func withPeerAuthenticated(ctx context.Context) context.Context {
	return context.WithValue(ctx, peerAuthenticatedKey{}, true)
}

// callerAuthenticated reports whether the call of ctx proved a credential, as
// PeerTokenAuth defines it.
func callerAuthenticated(ctx context.Context) bool {
	authenticated, _ := ctx.Value(peerAuthenticatedKey{}).(bool)
	return authenticated
}

// authorize checks the credential of a call. The context it returns satisfies
// callerAuthenticated when the call proved one.
func (a *PeerTokenAuth) authorize(ctx context.Context, method string) (context.Context, error) {
	// Health probes carry no data and answer whatever credential they
	// come with, so a removed worker learns of its removal from its real
	// calls, not from a coordinator that looks down.
	if strings.HasPrefix(method, grpcHealthMethodPrefix) {
		return ctx, nil
	}
	cert := workerCertificate(ctx, a.workerCA)
	if cert != nil {
		if err := a.removals.refusal(cert.Subject.CommonName); err != nil {
			return ctx, err
		}
	}
	if method == coordinatorv1.CoordinatorService_Enroll_FullMethodName {
		return ctx, nil
	}
	administration := peerTokenOnlyMethods[method]
	if cert != nil {
		// The handshake checks the expiry only when a connection opens.
		if a.now().After(cert.NotAfter) {
			return ctx, status.Error(codes.Unauthenticated, expiredWorkerCertificateMessage)
		}
		if administration {
			return ctx, status.Error(codes.PermissionDenied, "this call needs the peer token; a worker certificate cannot make it")
		}
		return withPeerAuthenticated(ctx), nil
	}
	token := incomingValue(ctx, peerTokenMetadataKey)
	if a.isPeerToken(token) || !administration && a.hasOwnCertificate(ctx) {
		return withPeerAuthenticated(ctx), nil
	}
	mismatched := token != ""
	required := administration || a.require || mismatched && a.configured
	if !required {
		a.logUncredentialed(ctx, "Coordinator accepted a call without a credential", method, slog.String("hint",
			credentialRemedy(ctx, a.workerCA != nil)+". Once every caller has a credential, set coordinator.require_token: true"))
		return ctx, nil
	}
	err := a.refusal(ctx, administration, mismatched)
	a.logUncredentialed(ctx, "Coordinator refused a call", method, slog.String("reason", status.Convert(err).Message()))
	return ctx, err
}

func (a *PeerTokenAuth) isPeerToken(token string) bool {
	return token != "" && a.token != "" && subtle.ConstantTimeCompare([]byte(token), []byte(a.token)) == 1
}

// hasOwnCertificate reports whether the caller proved a client certificate on
// a coordinator with own certificates. Without a peer CA, only
// peer.client_ca_file verifies one.
func (a *PeerTokenAuth) hasOwnCertificate(ctx context.Context) bool {
	return a.workerCA == nil && len(verifiedChains(ctx)) > 0
}

// refusal is the answer to a call without the credential it needs.
func (a *PeerTokenAuth) refusal(ctx context.Context, administration, mismatched bool) error {
	reason, message := reasonPeerAuthMissing, credentialMissingMessage
	switch {
	case mismatched:
		reason, message = reasonPeerAuthMismatch, peerTokenMismatchMessage
	case administration:
		message = peerTokenMissingMessage
	}
	if !administration {
		message += ". " + credentialRemedy(ctx, a.workerCA != nil)
	}
	return reasonedRefusal(codes.Unauthenticated, reason, message)
}

// credentialRemedy says how to give the caller of ctx a credential. A
// coordinator without a peer CA takes no invites. The text does not say where
// the coordinator keeps its peer token, since anyone may read it.
func credentialRemedy(ctx context.Context, invites bool) string {
	if !invites {
		return "Set peer.token to the coordinator's peer token, or set peer.client_ca_file on the coordinator and peer.cert_file and peer.key_file on this process"
	}
	address := incomingValue(ctx, authorityMetadataKey)
	if !ValidInviteAddress(address) {
		address = "<host:port>"
	} else if strings.HasPrefix(address, "[") {
		// A shell takes the brackets of an IPv6 address for a pattern.
		address = strconv.Quote(address)
	}
	return fmt.Sprintf("For a worker, run 'dagu worker invite --address %s' on the coordinator's host, and start the worker with the command it prints. "+
		"For any other process, set peer.token to the coordinator's peer token", address)
}

// incomingValue returns the first value of key in the metadata of a call, or
// "".
func incomingValue(ctx context.Context, key string) string {
	if values := metadata.ValueFromIncomingContext(ctx, key); len(values) > 0 {
		return values[0]
	}
	return ""
}

// verifiedChains returns the chains that the connection of a call verified the
// caller's client certificate with, or nil.
func verifiedChains(ctx context.Context) [][]*x509.Certificate {
	p, ok := peer.FromContext(ctx)
	if !ok {
		return nil
	}
	info, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok {
		return nil
	}
	return info.State.VerifiedChains
}

// workerCertificate returns the client certificate of a call over TLS when
// it chains to ca, or nil.
func workerCertificate(ctx context.Context, ca *x509.Certificate) *x509.Certificate {
	if ca == nil {
		return nil
	}
	for _, chain := range verifiedChains(ctx) {
		if len(chain) > 1 && chain[len(chain)-1].Equal(ca) {
			return chain[0]
		}
	}
	return nil
}

// logUncredentialed logs message about a call without the credential it needs,
// once per host within the interval.
func (a *PeerTokenAuth) logUncredentialed(ctx context.Context, message, method string, detail slog.Attr) {
	remote := "unknown"
	if p, ok := peer.FromContext(ctx); ok && p.Addr != nil {
		remote = p.Addr.String()
	}
	host := remote
	if h, _, err := net.SplitHostPort(remote); err == nil {
		host = h
	}
	if a.logDue(uncredentialedCall{message: message, host: host}) {
		logger.Warn(ctx, message, slog.String("method", method), slog.String("peer", remote), detail)
	}
}

// logDue reports whether call has not been logged within the interval, and
// notes that it is now.
func (a *PeerTokenAuth) logDue(call uncredentialedCall) bool {
	now := time.Now()
	a.logMu.Lock()
	defer a.logMu.Unlock()
	if at, ok := a.logged[call]; ok && now.Sub(at) < uncredentialedLogInterval {
		return false
	}
	maps.DeleteFunc(a.logged, func(_ uncredentialedCall, at time.Time) bool {
		return now.Sub(at) >= uncredentialedLogInterval
	})
	if len(a.logged) >= maxUncredentialedLogs {
		return false
	}
	a.logged[call] = now
	return true
}
