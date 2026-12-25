// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mailer

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"golang.org/x/oauth2"
)

// Client is a mailer that sends emails.
type Client struct {
	host          string
	port          string
	username      string
	password      string
	token         func(context.Context) (*oauth2.Token, error)
	security      string
	skipTLSVerify bool
	tlsCertSHA256 string
	// requireAttachments makes every listed attachment mandatory.
	requireAttachments bool
}

// Security modes for Config.Security.
const (
	// SecurityTLS connects with TLS from the first byte.
	SecurityTLS = "tls"
	// SecurityStartTLS upgrades a plain connection and fails without STARTTLS.
	SecurityStartTLS = "starttls"
)

// Config is a config for SMTP mailer.
type Config struct {
	Host     string
	Port     string
	Username string
	Password string
	Token    func(context.Context) (*oauth2.Token, error)
	// Security is SecurityTLS, SecurityStartTLS, or empty to use STARTTLS
	// whenever an authenticated session's server offers it.
	Security string
	// SkipTLSVerify accepts any server certificate.
	SkipTLSVerify bool
	// TLSCertSHA256 accepts only the server certificate with this SHA-256
	// hash, without chain verification.
	TLSCertSHA256 string
	// RequireAttachments fails a send whose listed attachment cannot be read,
	// and attaches empty files as they are. Without it, such files are skipped,
	// which suits optional attachments such as step logs.
	RequireAttachments bool
}

func New(cfg Config) *Client {
	return &Client{
		host:               cfg.Host,
		port:               cfg.Port,
		username:           cfg.Username,
		password:           cfg.Password,
		token:              cfg.Token,
		security:           cfg.Security,
		skipTLSVerify:      cfg.SkipTLSVerify,
		tlsCertSHA256:      cfg.TLSCertSHA256,
		requireAttachments: cfg.RequireAttachments,
	}
}

var (
	replacer = strings.NewReplacer(
		"\r\n", "", "\r", "", "\n", "", "%0a", "", "%0d", "",
	)
	errFileEmpty = errors.New("file is empty")
	mailTimeout  = 30 * time.Second
	maxHeaderLen = 256
	// maxReferences bounds the References header of a reply.
	maxReferences = 10
)

const (
	// fallbackMessageIDDomain is used when the sender address carries no usable
	// domain.
	fallbackMessageIDDomain = "dagu.local"
)

// SendMail sends an email.
func (m *Client) Send(
	ctx context.Context,
	from string,
	to []string,
	subject, body string,
	attachments []string,
) error {
	return m.SendWithRecipients(ctx, from, to, nil, nil, subject, body, attachments)
}

func (m *Client) SendWithRecipients(
	ctx context.Context,
	from string,
	to []string,
	cc []string,
	bcc []string,
	subject, body string,
	attachments []string,
) error {
	return m.SendMessage(ctx, Message{
		From: from, To: to, Cc: cc, Bcc: bcc, Subject: subject, Body: body, Attachments: attachments,
	})
}

// Message is an email to send.
type Message struct {
	From        string
	To          []string
	Cc          []string
	Bcc         []string
	Subject     string
	Body        string
	Attachments []string
	// InReplyTo and References thread the message as a reply. They hold
	// Message-IDs without angle brackets; References lists the thread's
	// earlier messages, oldest first.
	InReplyTo  string
	References []string
}

// SendMessage sends msg.
func (m *Client) SendMessage(ctx context.Context, msg Message) error {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, mailTimeout)
	defer cancel()

	logger.Info(ctx, "Sending email", slog.Any("to", msg.To), tag.Subject(msg.Subject))
	if m.username == "" && m.password == "" && m.token == nil {
		return m.send(ctx, msg, false)
	}
	return m.send(ctx, msg, true)
}

// Compose returns msg as the RFC 5322 message SendMessage delivers. Bcc
// recipients are not part of it.
func (m *Client) Compose(msg Message) ([]byte, error) {
	return m.composeMessage(sanitizeAddresses(msg.To), sanitizeAddresses(msg.Cc),
		sanitizeHeaderField(msg.From), sanitizeHeaderField(msg.Subject), processEmailBody(msg.Body),
		msg.Attachments, threadHeaders(msg.InReplyTo, msg.References))
}

func (m *Client) send(ctx context.Context, msg Message, useAuth bool) error {
	// The message is built before connecting, so attachments are read once and
	// a problem with one stops the send before the server sees anything.
	recipients := sanitizeAddresses(append(append(append([]string{}, msg.To...), msg.Cc...), msg.Bcc...))
	safeFrom := sanitizeHeaderField(msg.From)
	payload, err := m.Compose(msg)
	if err != nil {
		return fmt.Errorf("failed to compose email: %w", err)
	}

	dialer := &net.Dialer{
		Timeout: mailTimeout,
	}
	address := net.JoinHostPort(m.host, m.port)
	var conn net.Conn
	if m.security == SecurityTLS {
		var cfg *tls.Config
		if cfg, err = m.tlsConfig(); err != nil {
			return err
		}
		conn, err = (&tls.Dialer{NetDialer: dialer, Config: cfg}).DialContext(ctx, "tcp", address)
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", address)
	}
	if err != nil {
		return err
	}
	defer func() {
		_ = conn.Close()
	}()

	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			return err
		}
	}

	c, err := smtp.NewClient(conn, m.host)
	if err != nil {
		return err
	}
	defer func() {
		_ = c.Close()
	}()

	if useAuth {
		if err := m.prepareSession(ctx, c); err != nil {
			return err
		}
	} else if m.security == SecurityStartTLS {
		if err := m.negotiateStartTLS(c); err != nil {
			return err
		}
	}

	if err := c.Mail(envelopeAddress(safeFrom)); err != nil {
		return fmt.Errorf("MAIL FROM failed: %w", err)
	}
	for _, recipient := range recipients {
		if err := c.Rcpt(envelopeAddress(recipient)); err != nil {
			return fmt.Errorf("RCPT TO failed: %w", err)
		}
	}

	wc, err := c.Data()
	if err != nil {
		return fmt.Errorf("DATA command failed: %w", err)
	}
	_, err = wc.Write(payload)
	if err != nil {
		return fmt.Errorf("failed to write email body: %w", err)
	}
	if err := wc.Close(); err != nil {
		return fmt.Errorf("failed to close data writer: %w", err)
	}

	if err := c.Quit(); err != nil {
		return fmt.Errorf("QUIT failed: %w", err)
	}
	return nil
}

func sanitizeAddresses(addresses []string) []string {
	if len(addresses) == 0 {
		return nil
	}
	cleaned := make([]string, len(addresses))
	for i, address := range addresses {
		cleaned[i] = replacer.Replace(address)
	}
	return cleaned
}

func sanitizeHeaderField(value string) string {
	value = replacer.Replace(value)
	var b strings.Builder
	b.Grow(min(len(value), maxHeaderLen))
	for _, r := range value {
		if r != '\t' && (r < 0x20 || r == 0x7f) {
			continue
		}
		size := utf8.RuneLen(r)
		if size < 0 || b.Len()+size > maxHeaderLen {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

// prepareSession negotiates STARTTLS and authenticates authenticated sessions.
func (m *Client) prepareSession(ctx context.Context, c *smtp.Client) error {
	if err := m.negotiateStartTLS(c); err != nil {
		return err
	}
	if err := m.authenticate(ctx, c); err != nil {
		return fmt.Errorf("authentication failed: %w", err)
	}
	return nil
}

// negotiateStartTLS greets the server and upgrades the connection with
// STARTTLS as the security mode requires.
func (m *Client) negotiateStartTLS(c *smtp.Client) error {
	if err := c.Hello("localhost"); err != nil {
		return fmt.Errorf("HELO failed: %w", err)
	}

	if m.security != SecurityTLS {
		if ok, _ := c.Extension("STARTTLS"); ok {
			cfg, err := m.tlsConfig()
			if err != nil {
				return err
			}
			if err := c.StartTLS(cfg); err != nil {
				return fmt.Errorf("STARTTLS failed: %w", err)
			}
		} else if m.security == SecurityStartTLS {
			return errors.New("SMTP server does not offer STARTTLS")
		} else if m.token != nil {
			return errors.New("SMTP OAuth requires STARTTLS")
		}
	}
	return nil
}

func (m *Client) tlsConfig() (*tls.Config, error) {
	cfg := &tls.Config{
		ServerName: m.host,
		MinVersion: tls.VersionTLS12,
		// Operators opt in per server, for self-signed certificates.
		InsecureSkipVerify: m.skipTLSVerify, //nolint:gosec
	}
	if err := ApplyCertPin(cfg, m.tlsCertSHA256); err != nil {
		return nil, err
	}
	return cfg, nil
}

// authenticate signs in with LOGIN auth, or with PLAIN auth when the server
// offers PLAIN but not LOGIN.
func (m *Client) authenticate(ctx context.Context, c *smtp.Client) error {
	if m.token != nil {
		return m.authenticateOAuth(ctx, c)
	}

	// Check if server advertises AUTH extension
	ok, mechanisms := c.Extension("AUTH")
	if !ok {
		// Server doesn't advertise AUTH - this is unusual for servers requiring auth
		// but we'll let the mail commands fail naturally if auth was actually required
		logger.Debug(ctx, "SMTP server does not advertise AUTH extension",
			slog.String("host", m.host), slog.String("port", m.port))
		return nil
	}

	// smtp.Client ends the session when an authentication fails, so the
	// mechanism is chosen up front instead of by trying one after the other.
	if !advertisesMechanism(mechanisms, "LOGIN") && advertisesMechanism(mechanisms, "PLAIN") {
		if err := c.Auth(smtp.PlainAuth("", m.username, m.password, m.host)); err != nil {
			return fmt.Errorf("PLAIN auth failed: %w", err)
		}
		return nil
	}
	if err := c.Auth(&loginAuth{username: m.username, password: m.password}); err != nil {
		return fmt.Errorf("LOGIN auth failed: %w", err)
	}
	return nil
}

// advertisesMechanism reports whether mechanisms, the parameters of the
// server's AUTH extension, lists name.
func advertisesMechanism(mechanisms, name string) bool {
	return slices.ContainsFunc(strings.Fields(mechanisms), func(mechanism string) bool {
		return strings.EqualFold(mechanism, name)
	})
}

func (m *Client) authenticateOAuth(ctx context.Context, c *smtp.Client) error {
	ok, mechanisms := c.Extension("AUTH")
	if !ok || !advertisesMechanism(mechanisms, "XOAUTH2") {
		return errors.New("SMTP server does not advertise AUTH XOAUTH2 after STARTTLS")
	}
	token, err := m.token(ctx)
	if err != nil {
		return fmt.Errorf("acquire SMTP OAuth token: %w", err)
	}
	if token == nil || strings.TrimSpace(token.AccessToken) == "" {
		return errors.New("SMTP OAuth token is empty")
	}
	auth := &xoauth2Auth{username: m.username, token: token.AccessToken}
	if err := c.Auth(auth); err != nil {
		err = markRejected(err)
		if auth.challenge != "" {
			return fmt.Errorf("XOAUTH2 auth failed: %w (server: %s)", err, auth.challenge)
		}
		return fmt.Errorf("XOAUTH2 auth failed: %w", err)
	}
	return nil
}

// loginAuth implements smtp.Auth interface for LOGIN authentication mechanism.
// LOGIN auth is different from PLAIN auth - it sends username and password
// in separate base64-encoded exchanges rather than combined.
type loginAuth struct {
	username string
	password string
}

func (a *loginAuth) Start(server *smtp.ServerInfo) (string, []byte, error) {
	// LOGIN auth can work over TLS or on localhost
	if !server.TLS {
		// Check for localhost
		if server.Name != "localhost" && server.Name != "127.0.0.1" && server.Name != "::1" {
			return "", nil, errors.New("LOGIN auth requires TLS connection")
		}
	}
	return "LOGIN", nil, nil
}

func (a *loginAuth) Next(fromServer []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}

	prompt := strings.ToLower(string(fromServer))
	switch {
	case strings.Contains(prompt, "username"):
		return []byte(a.username), nil
	case strings.Contains(prompt, "password"):
		return []byte(a.password), nil
	default:
		return nil, fmt.Errorf("unexpected server prompt: %s", fromServer)
	}
}

func (*Client) composeHeader(
	to []string, cc []string, from string, subject string, contentType string, thread string,
) string {
	to = sanitizeAddresses(to)
	cc = sanitizeAddresses(cc)
	from = sanitizeHeaderField(from)
	subject = sanitizeHeaderField(subject)
	header := "To: " + addressListHeader(to) + "\r\n"
	if len(cc) > 0 {
		header += "Cc: " + addressListHeader(cc) + "\r\n"
	}
	return header +
		"From: " + encodeAddressHeader(from) + "\r\n" +
		"Subject: " + mime.QEncoding.Encode("utf-8", subject) + "\r\n" +
		"Date: " + time.Now().Format(time.RFC1123Z) + "\r\n" +
		"Message-ID: " + newMessageID(from) + "\r\n" +
		thread +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: " + contentType + "\r\n"
}

// envelopeAddress returns the mailbox of addr for SMTP MAIL FROM and RCPT TO,
// without the display name and angle brackets. A local part that needs quotes
// keeps them.
func envelopeAddress(addr string) string {
	parsed, err := mail.ParseAddress(addr)
	if err != nil {
		return addr
	}
	mailbox := (&mail.Address{Address: parsed.Address}).String()
	return strings.TrimSuffix(strings.TrimPrefix(mailbox, "<"), ">")
}

// addressListHeader returns addresses as a To or Cc field body. Each address
// is on its own folded line, so encoded display names keep every line within
// the RFC 5322 length limit.
func addressListHeader(addresses []string) string {
	encoded := make([]string, len(addresses))
	for i, addr := range addresses {
		encoded[i] = encodeAddressHeader(addr)
	}
	return strings.Join(encoded, ",\r\n ")
}

func encodeAddressHeader(value string) string {
	if !hasNonASCII(value) {
		return value
	}
	if parsed, err := mail.ParseAddress(value); err == nil {
		return parsed.String()
	}
	return mime.QEncoding.Encode("utf-8", value)
}

func hasNonASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return true
		}
	}
	return false
}

func (m *Client) composeMail(
	to []string,
	cc []string,
	from, subject, body string,
	attachments []string,
) ([]byte, error) {
	return m.composeMessage(to, cc, from, subject, body, attachments, "")
}

// composeMessage builds the message; thread holds the reply headers, if any.
func (m *Client) composeMessage(
	to []string,
	cc []string,
	from, subject, body string,
	attachments []string,
	thread string,
) ([]byte, error) {
	loadedAttachments, err := loadAttachments(attachments, m.requireAttachments)
	if err != nil {
		return nil, err
	}
	if len(loadedAttachments) == 0 {
		return m.composeSinglePartMail(to, cc, from, subject, body, thread)
	}
	return m.composeMultipartMail(to, cc, from, subject, body, loadedAttachments, thread)
}

// threadHeaders returns the In-Reply-To and References lines of a reply to
// the message inReplyTo. A Message-ID that could break the header is left
// out, and long threads keep their first message and the newest ones.
func threadHeaders(inReplyTo string, references []string) string {
	if !safeMessageID(inReplyTo) {
		return ""
	}
	ids := make([]string, 0, len(references)+1)
	for _, id := range references {
		if safeMessageID(id) && id != inReplyTo {
			ids = append(ids, "<"+id+">")
		}
	}
	ids = append(ids, "<"+inReplyTo+">")
	if len(ids) > maxReferences {
		ids = append(ids[:1], ids[len(ids)-maxReferences+1:]...)
	}
	return "In-Reply-To: <" + inReplyTo + ">\r\n" +
		"References: " + strings.Join(ids, " ") + "\r\n"
}

// safeMessageID reports whether id, without angle brackets, can be written
// into a header as it is.
func safeMessageID(id string) bool {
	if id == "" {
		return false
	}
	for _, r := range id {
		if r <= ' ' || r > '~' || r == '<' || r == '>' {
			return false
		}
	}
	return true
}

type attachment struct {
	name        string
	contentType string
	data        []byte
}

// loadAttachments reads the listed files. Unless require is set, files that
// are unreadable or empty are skipped.
func loadAttachments(fileNames []string, require bool) ([]attachment, error) {
	attachments := make([]attachment, 0, len(fileNames))
	for _, fileName := range fileNames {
		data, err := readFile(fileName)
		switch {
		case err == nil:
		case require && errors.Is(err, errFileEmpty):
			data = []byte{}
		case require:
			return nil, fmt.Errorf("attachment %q: %w", fileName, err)
		default:
			continue
		}
		name := filepath.Base(fileName)
		attachments = append(attachments, attachment{
			name:        name,
			contentType: attachmentContentType(name, data),
			data:        data,
		})
	}
	return attachments, nil
}

// attachmentContentType takes the type from the file name, or from the
// content when the name implies none.
func attachmentContentType(name string, data []byte) string {
	if contentType := mime.TypeByExtension(strings.ToLower(filepath.Ext(name))); contentType != "" {
		return contentType
	}
	return http.DetectContentType(data)
}

func (m *Client) composeSinglePartMail(
	to []string,
	cc []string,
	from, subject, body string,
	thread string,
) ([]byte, error) {
	var buf bytes.Buffer
	contentType := mime.FormatMediaType("text/html", map[string]string{"charset": "UTF-8"})
	buf.WriteString(m.composeHeader(to, cc, from, subject, contentType, thread))
	buf.WriteString("Content-Transfer-Encoding: base64\r\n\r\n")
	if err := writeBase64(&buf, []byte(body)); err != nil {
		return nil, err
	}
	buf.WriteString("\r\n")
	return buf.Bytes(), nil
}

func (m *Client) composeMultipartMail(
	to []string,
	cc []string,
	from, subject, body string,
	attachments []attachment,
	thread string,
) ([]byte, error) {
	var content bytes.Buffer
	writer := multipart.NewWriter(&content)

	bodyHeader := make(textproto.MIMEHeader)
	bodyHeader.Set("Content-Type", mime.FormatMediaType("text/html", map[string]string{"charset": "UTF-8"}))
	bodyHeader.Set("Content-Transfer-Encoding", "base64")
	bodyPart, err := writer.CreatePart(bodyHeader)
	if err != nil {
		return nil, err
	}
	if err := writeBase64(bodyPart, []byte(body)); err != nil {
		return nil, err
	}

	for _, attachment := range attachments {
		attachmentHeader := make(textproto.MIMEHeader)
		attachmentHeader.Set("Content-Type", attachment.contentType)
		attachmentHeader.Set("Content-Transfer-Encoding", "base64")
		attachmentHeader.Set(
			"Content-Disposition",
			mime.FormatMediaType("attachment", map[string]string{"filename": attachment.name}),
		)
		part, err := writer.CreatePart(attachmentHeader)
		if err != nil {
			return nil, err
		}
		if err := writeBase64(part, attachment.data); err != nil {
			return nil, err
		}
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}

	contentType := mime.FormatMediaType("multipart/mixed", map[string]string{"boundary": writer.Boundary()})
	var message bytes.Buffer
	message.WriteString(m.composeHeader(to, cc, from, subject, contentType, thread))
	message.WriteString("\r\n")
	message.Write(content.Bytes())
	return message.Bytes(), nil
}

func newMessageID(from string) string {
	domain := messageIDDomain(from)
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return fmt.Sprintf("<%d@%s>", time.Now().UnixNano(), domain)
	}
	return "<" + hex.EncodeToString(random[:]) + "@" + domain + ">"
}

// messageIDDomain derives the Message-ID right-hand side from the sender
// address. Spam filters score a Message-ID aligned with the From domain more
// favorably than an unrelated literal.
func messageIDDomain(from string) string {
	address := from
	if parsed, err := mail.ParseAddress(from); err == nil {
		address = parsed.Address
	}
	index := strings.LastIndex(address, "@")
	if index < 0 {
		return fallbackMessageIDDomain
	}
	domain := strings.TrimRight(address[index+1:], ">")
	if !isDotAtom(domain) {
		return fallbackMessageIDDomain
	}
	return domain
}

// isDotAtom reports whether value is usable unquoted in a structured header
// field, per the dot-atom production of RFC 5322.
func isDotAtom(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if r <= ' ' || r >= 0x7f || strings.ContainsRune(`()<>[]:;@\,"`, r) {
			return false
		}
	}
	return true
}

func writeBase64(w io.Writer, data []byte) error {
	encoded := base64.StdEncoding.EncodeToString(data)
	for len(encoded) > 76 {
		if _, err := io.WriteString(w, encoded[:76]+"\r\n"); err != nil {
			return err
		}
		encoded = encoded[76:]
	}
	_, err := io.WriteString(w, encoded)
	return err
}

func newlineToBrTag(body string) string {
	return strings.NewReplacer(
		`\r\n`, "<br />", `\r`, "<br />", `\n`, "<br />", "\r\n", "<br />", "\r", "<br />", "\n", "<br />",
	).Replace(body)
}

// isHTMLContent detects if the body content is HTML by checking for DOCTYPE declaration
// This is a restrictive check to ensure we only skip newline conversion for proper HTML documents
func isHTMLContent(body string) bool {
	body = strings.TrimSpace(strings.ToLower(body))
	return strings.HasPrefix(body, "<!doctype html")
}

// processEmailBody converts newlines to <br /> tags for non-HTML (plain text) content.
func processEmailBody(body string) string {
	if !isHTMLContent(body) {
		return newlineToBrTag(body)
	}
	return body
}

func readFile(fileName string) (data []byte, err error) {
	data, err = os.ReadFile(fileName) //nolint:gosec
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, errFileEmpty
	}

	return data, nil
}

// NormalizeCertSHA256 returns the lowercase hex form of a SHA-256 certificate
// fingerprint. It accepts upper or lower case, and colons between bytes as
// `openssl x509 -fingerprint` prints them.
func NormalizeCertSHA256(fingerprint string) (string, error) {
	raw, err := hex.DecodeString(strings.ReplaceAll(strings.TrimSpace(fingerprint), ":", ""))
	if err != nil || len(raw) != sha256.Size {
		return "", errors.New("must be a SHA-256 fingerprint of 64 hex characters")
	}
	return hex.EncodeToString(raw), nil
}

// ApplyCertPin makes cfg accept only the leaf certificate whose SHA-256 hash is
// fingerprint. It skips chain verification and checks the hash instead, so it
// replaces any InsecureSkipVerify setting. The check is in VerifyConnection,
// which also runs when a session is resumed (VerifyPeerCertificate does not).
// An empty fingerprint leaves cfg as is.
func ApplyCertPin(cfg *tls.Config, fingerprint string) error {
	if fingerprint == "" {
		return nil
	}
	want, err := NormalizeCertSHA256(fingerprint)
	if err != nil {
		return fmt.Errorf("tls_cert_sha256 %w", err)
	}
	cfg.InsecureSkipVerify = true //nolint:gosec // the pinned hash is checked in VerifyConnection
	cfg.VerifyConnection = func(state tls.ConnectionState) error {
		if len(state.PeerCertificates) == 0 {
			return errors.New("server presented no certificate")
		}
		sum := sha256.Sum256(state.PeerCertificates[0].Raw)
		if got := hex.EncodeToString(sum[:]); got != want {
			return fmt.Errorf("server certificate SHA-256 %s does not match tls_cert_sha256", got)
		}
		return nil
	}
	return nil
}
