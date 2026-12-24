// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mailer

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"mime"
	"mime/multipart"
	"net"
	"net/mail"
	"net/smtp"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/mailer/oauthconfig"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
)

func TestXOAUTH2Auth(t *testing.T) {
	t.Parallel()

	auth := &xoauth2Auth{username: "sender@example.com", token: "access-token"}
	mechanism, response, err := auth.Start(&smtp.ServerInfo{Name: "smtp.example.com", TLS: true})
	require.NoError(t, err)
	assert.Equal(t, "XOAUTH2", mechanism)
	assert.Equal(t, "user=sender@example.com\x01auth=Bearer access-token\x01\x01", string(response))

	response, err = auth.Next([]byte(`{"status":"401"}`), true)
	require.NoError(t, err)
	require.NotNil(t, response)
	assert.Empty(t, response)
	assert.Equal(t, `{"status":"401"}`, auth.challenge)

	_, _, err = auth.Start(&smtp.ServerInfo{Name: "smtp.example.com", TLS: false})
	assert.ErrorContains(t, err, "requires a TLS connection")
}

func TestBuildConfigWithOAuth(t *testing.T) {
	t.Parallel()

	oauthConfig := &oauthconfig.Config{
		Provider:     oauthconfig.ProviderMicrosoft,
		TenantID:     "tenant",
		ClientID:     "client",
		ClientSecret: "secret",
	}
	config, err := BuildConfig("", "", "sender@example.com", "", oauthConfig)
	require.NoError(t, err)
	assert.Equal(t, "smtp.office365.com", config.Host)
	assert.Equal(t, "587", config.Port)
	assert.Equal(t, "sender@example.com", config.Username)
	assert.NotNil(t, config.Token)

	_, err = BuildConfig("smtp.example.com", "587", "sender@example.com", "", oauthConfig)
	assert.ErrorContains(t, err, "requires host")
	_, err = BuildConfig("smtp.office365.com", "25", "sender@example.com", "", oauthConfig)
	assert.ErrorContains(t, err, "requires port")
	_, err = BuildConfig("", "", "sender@example.com", "password", oauthConfig)
	assert.ErrorContains(t, err, "mutually exclusive")
	_, err = BuildConfig("", "", "", "", oauthConfig)
	assert.ErrorContains(t, err, "username is required")
	_, err = BuildConfig("", "", "sender@example.com", "", &oauthconfig.Config{
		Provider: oauthconfig.ProviderGoogleServiceAccount, ServiceAccountJSON: "{}",
	})
	assert.ErrorContains(t, err, "invalid Google service account JSON")
}

func TestAuthenticateOAuthPreservesServerChallenge(t *testing.T) {
	t.Parallel()

	clientConn, serverConn := net.Pipe()
	setPipeDeadline(t, clientConn, serverConn)
	certificate := newTestTLSCertificate(t)
	serverDone := make(chan error, 1)
	authPayload := make(chan string, 1)
	challenge := `{"status":"401","schemes":"bearer"}`
	go func() {
		defer func() { _ = serverConn.Close() }()
		reader := bufio.NewReader(serverConn)
		writer := bufio.NewWriter(serverConn)
		write := func(response string) error {
			if _, err := writer.WriteString(response); err != nil {
				return err
			}
			return writer.Flush()
		}
		readPrefix := func(prefix string) (string, error) {
			line, err := reader.ReadString('\n')
			if err != nil {
				return "", err
			}
			if !strings.HasPrefix(line, prefix) {
				return "", fmt.Errorf("expected %q, got %q", prefix, line)
			}
			return line, nil
		}

		if err := write("220 mock.server ESMTP\r\n"); err != nil {
			serverDone <- err
			return
		}
		if _, err := readPrefix("EHLO"); err != nil {
			serverDone <- err
			return
		}
		if err := write("250-mock.server\r\n250-STARTTLS\r\n250 AUTH LOGIN\r\n"); err != nil {
			serverDone <- err
			return
		}
		if _, err := readPrefix("STARTTLS"); err != nil {
			serverDone <- err
			return
		}
		if err := write("220 Ready to start TLS\r\n"); err != nil {
			serverDone <- err
			return
		}

		tlsConn := tls.Server(serverConn, &tls.Config{
			Certificates: []tls.Certificate{certificate},
			MinVersion:   tls.VersionTLS12,
		})
		if err := tlsConn.Handshake(); err != nil {
			serverDone <- err
			return
		}
		reader = bufio.NewReader(tlsConn)
		writer = bufio.NewWriter(tlsConn)
		if _, err := readPrefix("EHLO"); err != nil {
			serverDone <- err
			return
		}
		if err := write("250-mock.server\r\n250 AUTH XOAUTH2\r\n"); err != nil {
			serverDone <- err
			return
		}
		authLine, err := readPrefix("AUTH XOAUTH2 ")
		if err != nil {
			serverDone <- err
			return
		}
		parts := strings.Fields(authLine)
		if len(parts) != 3 {
			serverDone <- fmt.Errorf("unexpected AUTH command %q", authLine)
			return
		}
		payload, err := base64.StdEncoding.DecodeString(parts[2])
		if err != nil {
			serverDone <- err
			return
		}
		authPayload <- string(payload)
		if err := write("334 " + base64.StdEncoding.EncodeToString([]byte(challenge)) + "\r\n"); err != nil {
			serverDone <- err
			return
		}
		line, err := reader.ReadString('\n')
		if err != nil {
			serverDone <- err
			return
		}
		if strings.TrimSpace(line) != "" {
			serverDone <- fmt.Errorf("expected empty challenge response, got %q", line)
			return
		}
		if err := write("535 5.7.8 Authentication failed\r\n"); err != nil {
			serverDone <- err
			return
		}
		if _, err := readPrefix("*"); err != nil {
			serverDone <- err
			return
		}
		if err := write("501 Authentication canceled\r\n"); err != nil {
			serverDone <- err
			return
		}
		if _, err := readPrefix("QUIT"); err != nil {
			serverDone <- err
			return
		}
		serverDone <- write("221 Bye\r\n")
	}()

	client, err := smtp.NewClient(clientConn, "localhost")
	require.NoError(t, err)
	require.NoError(t, client.Hello("localhost"))
	require.NoError(t, client.StartTLS(&tls.Config{ //nolint:gosec // the test server uses an ephemeral self-signed certificate.
		InsecureSkipVerify: true,
		MinVersion:         tls.VersionTLS12,
	}))
	tokenCalls := 0
	mailer := &Client{
		host: "localhost", port: "587", username: "sender@example.com",
		token: func(context.Context) (*oauth2.Token, error) {
			tokenCalls++
			return &oauth2.Token{AccessToken: "access-token"}, nil
		},
	}
	err = mailer.authenticateOAuth(context.Background(), client)
	require.ErrorIs(t, err, ErrTokenRejected)
	assert.ErrorContains(t, err, "535")
	assert.ErrorContains(t, err, challenge)
	assert.Equal(t, 1, tokenCalls)
	assert.Equal(t, "user=sender@example.com\x01auth=Bearer access-token\x01\x01", <-authPayload)
	require.NoError(t, <-serverDone)
}

func TestAuthenticateOAuthRequiresAdvertisedXOAUTH2BeforeToken(t *testing.T) {
	t.Parallel()

	for _, response := range []string{
		"250 mock.server\r\n",
		"250-mock.server\r\n250 AUTH LOGIN PLAIN\r\n",
	} {
		clientConn, serverConn := net.Pipe()
		setPipeDeadline(t, clientConn, serverConn)
		go func() {
			defer func() { _ = serverConn.Close() }()
			reader := bufio.NewReader(serverConn)
			writer := bufio.NewWriter(serverConn)
			_, _ = writer.WriteString("220 mock.server ESMTP\r\n")
			_ = writer.Flush()
			_, _ = reader.ReadString('\n')
			_, _ = writer.WriteString(response)
			_ = writer.Flush()
		}()

		client, err := smtp.NewClient(clientConn, "localhost")
		require.NoError(t, err)
		require.NoError(t, client.Hello("localhost"))
		tokenCalls := 0
		mailer := &Client{token: func(context.Context) (*oauth2.Token, error) {
			tokenCalls++
			return &oauth2.Token{AccessToken: "token"}, nil
		}}
		err = mailer.authenticateOAuth(context.Background(), client)
		assert.ErrorContains(t, err, "does not advertise AUTH XOAUTH2")
		assert.Zero(t, tokenCalls)
		_ = client.Close()
	}
}

func TestPrepareSessionRequiresSTARTTLSBeforeOAuthToken(t *testing.T) {
	t.Parallel()

	clientConn, serverConn := net.Pipe()
	setPipeDeadline(t, clientConn, serverConn)
	go func() {
		defer func() { _ = serverConn.Close() }()
		reader := bufio.NewReader(serverConn)
		writer := bufio.NewWriter(serverConn)
		_, _ = writer.WriteString("220 mock.server ESMTP\r\n")
		_ = writer.Flush()
		_, _ = reader.ReadString('\n')
		_, _ = writer.WriteString("250-mock.server\r\n250 AUTH XOAUTH2\r\n")
		_ = writer.Flush()
	}()

	client, err := smtp.NewClient(clientConn, "localhost")
	require.NoError(t, err)
	tokenCalls := 0
	mailer := &Client{token: func(context.Context) (*oauth2.Token, error) {
		tokenCalls++
		return &oauth2.Token{AccessToken: "token"}, nil
	}}
	err = mailer.prepareSession(context.Background(), client)
	assert.ErrorContains(t, err, "requires STARTTLS")
	assert.Zero(t, tokenCalls)
	_ = client.Close()
}

func newTestTLSCertificate(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "localhost"},
		NotBefore:    time.Now().Add(-time.Minute),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
	}
	certificateDER, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)
	certificatePEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificateDER})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	certificate, err := tls.X509KeyPair(certificatePEM, keyPEM)
	require.NoError(t, err)
	return certificate
}

func setPipeDeadline(t *testing.T, connections ...net.Conn) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for _, connection := range connections {
		require.NoError(t, connection.SetDeadline(deadline))
	}
}

func TestIsHTMLContent(t *testing.T) {
	tests := []struct {
		name     string
		content  string
		expected bool
	}{
		{
			name:     "HTMLDocumentWithDOCTYPE",
			content:  "<!DOCTYPE html><html><body><h1>Test</h1></body></html>",
			expected: true,
		},
		{
			name:     "HTMLDocumentWithoutDOCTYPE",
			content:  "<html><body><h1>Test</h1></body></html>",
			expected: false,
		},
		{
			name:     "PlainTextWithNewlines",
			content:  "This is plain text\nwith some\nline breaks",
			expected: false,
		},
		{
			name:     "PlainTextSingleLine",
			content:  "This is just plain text",
			expected: false,
		},
		{
			name:     "HTMLWithWhitespace",
			content:  "  \n  <!DOCTYPE html>\n<html>\n<body>Test</body></html>  ",
			expected: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := isHTMLContent(tt.content)
			assert.Equal(t, tt.expected, result, "Content: %q", tt.content)
		})
	}
}

func TestNewlineToBrTag(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "UnixNewlines",
			input:    "Line 1\nLine 2\nLine 3",
			expected: "Line 1<br />Line 2<br />Line 3",
		},
		{
			name:     "WindowsNewlines",
			input:    "Line 1\r\nLine 2\r\nLine 3",
			expected: "Line 1<br />Line 2<br />Line 3",
		},
		{
			name:     "MacNewlines",
			input:    "Line 1\rLine 2\rLine 3",
			expected: "Line 1<br />Line 2<br />Line 3",
		},
		{
			name:     "MixedNewlines",
			input:    "Line 1\nLine 2\r\nLine 3\rLine 4",
			expected: "Line 1<br />Line 2<br />Line 3<br />Line 4",
		},
		{
			name:     "EscapedNewlines",
			input:    "Line 1\\nLine 2\\r\\nLine 3",
			expected: "Line 1<br />Line 2<br />Line 3",
		},
		{
			name:     "NoNewlines",
			input:    "Single line text",
			expected: "Single line text",
		},
		{
			name:     "EmptyString",
			input:    "",
			expected: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := newlineToBrTag(tt.input)
			assert.Equal(t, tt.expected, result)
		})
	}
}

// TestMailerContentTypeDetection tests that the mailer correctly applies
// newlineToBrTag only to plain text content and leaves HTML content unchanged
func TestMailerContentTypeDetection(t *testing.T) {
	tests := []struct {
		name                   string
		emailBody              string
		expectNewlineProcessed bool
		description            string
	}{
		{
			name: "PlainTextEmailWithNewlines",
			emailBody: `Hello,

This is a plain text email.
It has multiple lines.

Best regards,
Dagu Team`,
			expectNewlineProcessed: true,
			description:            "Plain text should have newlines converted to <br /> tags",
		},
		{
			name: "HTMLEmailWithTable",
			emailBody: `<!DOCTYPE html>
<html>
<head>
    <style>
        table { border-collapse: collapse; width: 100%; }
        th, td { border: 1px solid #ddd; padding: 8px; }
    </style>
</head>
<body>
<table>
<thead>
<tr><th>Step</th><th>Status</th></tr>
</thead>
<tbody>
<tr><td>Build</td><td>Success</td></tr>
<tr><td>Test</td><td>Failed</td></tr>
</tbody>
</table>
</body>
</html>`,
			expectNewlineProcessed: false,
			description:            "HTML content should not have newlines converted to <br /> tags",
		},
		{
			name: "ErrorMessageWithAngleBrackets",
			emailBody: `Error occurred during execution:

File not found: <missing.txt>
Expected value: <100
Actual value: >200

Please check the configuration.`,
			expectNewlineProcessed: true,
			description:            "Plain text with angle brackets should still have newlines converted",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			isHTML := isHTMLContent(tt.emailBody)
			assert.Equal(t, !tt.expectNewlineProcessed, isHTML,
				"isHTMLContent should return %v for: %s", !tt.expectNewlineProcessed, tt.description)

			originalBody := tt.emailBody
			processedBody := tt.emailBody

			processedBody = processEmailBody(processedBody)

			if tt.expectNewlineProcessed {
				// For plain text, we expect <br /> tags to be added
				assert.Contains(t, processedBody, "<br />",
					"Plain text should contain <br /> tags after processing")
				assert.NotEqual(t, originalBody, processedBody,
					"Plain text body should be modified")
			} else {
				// For HTML, the body should remain unchanged
				assert.Equal(t, originalBody, processedBody,
					"HTML body should remain unchanged")

				// Verify that no additional <br /> tags were added between HTML elements
				// Count original <br> tags vs processed <br> tags
				originalBrCount := strings.Count(strings.ToLower(originalBody), "<br")
				processedBrCount := strings.Count(strings.ToLower(processedBody), "<br")
				assert.Equal(t, originalBrCount, processedBrCount,
					"HTML should not have additional <br /> tags added")
			}
		})
	}
}

func TestComposeMailSanitizesHeaders(t *testing.T) {
	t.Parallel()

	client := New(Config{})
	payloadBytes, err := client.composeMail(
		[]string{"to@example.com\r\nX-Dagu-To: injected"},
		nil,
		"from@example.com\r\nX-Dagu-From: injected",
		"subject\r\nX-Dagu-Subject: injected",
		"body",
		nil,
	)
	require.NoError(t, err)
	payload := string(payloadBytes)

	assert.NotContains(t, payload, "\r\nX-Dagu-To:")
	assert.NotContains(t, payload, "\r\nX-Dagu-From:")
	assert.NotContains(t, payload, "\r\nX-Dagu-Subject:")
	assert.Contains(t, payload, "To: to@example.comX-Dagu-To: injected")
	assert.Contains(t, payload, "From: from@example.comX-Dagu-From: injected")
	assert.Contains(t, payload, "Subject: subjectX-Dagu-Subject: injected")
}

func TestComposeMailEncodesNonASCIIHeaders(t *testing.T) {
	t.Parallel()

	client := New(Config{})
	payload, err := client.composeMail(
		[]string{"to@example.com"},
		nil,
		"ダグ通知 <sender@example.com>",
		"ジョブ失敗: daily-report",
		"body",
		nil,
	)
	require.NoError(t, err)

	message, err := mail.ReadMessage(bytes.NewReader(payload))
	require.NoError(t, err)

	rawSubject := message.Header.Get("Subject")
	assertASCIIHeader(t, "Subject", rawSubject)
	decodedSubject, err := new(mime.WordDecoder).DecodeHeader(rawSubject)
	require.NoError(t, err)
	assert.Equal(t, "ジョブ失敗: daily-report", decodedSubject)

	rawFrom := message.Header.Get("From")
	assertASCIIHeader(t, "From", rawFrom)
	parsedFrom, err := mail.ParseAddress(rawFrom)
	require.NoError(t, err)
	assert.Equal(t, "ダグ通知", parsedFrom.Name)
	assert.Equal(t, "sender@example.com", parsedFrom.Address)
}

func TestSendNonASCIIFromDisplayNameAndSubject(t *testing.T) {
	t.Parallel()

	server, err := newSMTPRecordingServer()
	require.NoError(t, err)
	defer func() {
		_ = server.Close()
	}()

	go server.Serve()

	host, port, err := net.SplitHostPort(server.Address())
	require.NoError(t, err)

	client := New(Config{Host: host, Port: port})
	err = client.Send(
		context.Background(),
		"ダグ通知 <sender@example.com>",
		[]string{"to@example.com"},
		"ジョブ失敗: daily-report",
		"Body",
		nil,
	)
	require.NoError(t, err)

	assert.Equal(t, []string{"sender@example.com"}, server.RecordedMailFrom())

	payloads := server.RecordedDataBodies()
	require.Len(t, payloads, 1)
	message, err := mail.ReadMessage(bytes.NewReader([]byte(payloads[0])))
	require.NoError(t, err)

	rawSubject := message.Header.Get("Subject")
	assertASCIIHeader(t, "Subject", rawSubject)
	decodedSubject, err := new(mime.WordDecoder).DecodeHeader(rawSubject)
	require.NoError(t, err)
	assert.Equal(t, "ジョブ失敗: daily-report", decodedSubject)

	rawFrom := message.Header.Get("From")
	assertASCIIHeader(t, "From", rawFrom)
	parsedFrom, err := mail.ParseAddress(rawFrom)
	require.NoError(t, err)
	assert.Equal(t, "ダグ通知", parsedFrom.Name)
	assert.Equal(t, "sender@example.com", parsedFrom.Address)
}

// MAIL FROM must keep the quotes of a local part that SMTP cannot accept bare.
func TestSendQuotedSenderEnvelope(t *testing.T) {
	t.Parallel()

	for _, from := range []string{
		`"daily reports"@example.com`,
		`Reports <"daily reports"@example.com>`,
	} {
		t.Run(from, func(t *testing.T) {
			t.Parallel()

			server, err := newSMTPRecordingServer()
			require.NoError(t, err)
			defer func() {
				_ = server.Close()
			}()

			go server.Serve()

			host, port, err := net.SplitHostPort(server.Address())
			require.NoError(t, err)

			client := New(Config{Host: host, Port: port})
			err = client.Send(context.Background(), from, []string{"to@example.com"}, "Subject", "Body", nil)
			require.NoError(t, err)

			assert.Equal(t, []string{`"daily reports"@example.com`}, server.RecordedMailFrom())
		})
	}
}

func TestSendRecipientEnvelopesAndNonASCIIHeaders(t *testing.T) {
	t.Parallel()

	server, err := newSMTPRecordingServer()
	require.NoError(t, err)
	defer func() {
		_ = server.Close()
	}()

	go server.Serve()

	host, port, err := net.SplitHostPort(server.Address())
	require.NoError(t, err)

	client := New(Config{Host: host, Port: port})
	err = client.SendWithRecipients(
		context.Background(),
		"sender@example.com",
		[]string{"ダグ通知 <to@example.com>"},
		[]string{"Alice <cc@example.com>", "報告 <cc2@example.com>"},
		[]string{`Reports <"daily reports"@example.com>`},
		"Subject",
		"Body",
		nil,
	)
	require.NoError(t, err)

	assert.Equal(t, []string{
		"to@example.com",
		"cc@example.com",
		"cc2@example.com",
		`"daily reports"@example.com`,
	}, server.RecordedRecipients())

	payloads := server.RecordedDataBodies()
	require.Len(t, payloads, 1)
	message, err := mail.ReadMessage(bytes.NewReader([]byte(payloads[0])))
	require.NoError(t, err)

	rawTo := message.Header.Get("To")
	assertASCIIHeader(t, "To", rawTo)
	toList, err := mail.ParseAddressList(rawTo)
	require.NoError(t, err)
	require.Len(t, toList, 1)
	assert.Equal(t, "ダグ通知", toList[0].Name)
	assert.Equal(t, "to@example.com", toList[0].Address)

	rawCc := message.Header.Get("Cc")
	assertASCIIHeader(t, "Cc", rawCc)
	ccList, err := mail.ParseAddressList(rawCc)
	require.NoError(t, err)
	require.Len(t, ccList, 2)
	assert.Equal(t, "Alice", ccList[0].Name)
	assert.Equal(t, "cc@example.com", ccList[0].Address)
	assert.Equal(t, "報告", ccList[1].Name)
	assert.Equal(t, "cc2@example.com", ccList[1].Address)
}

// Encoding triples the length of CJK display names, so a few recipients pass
// the RFC 5322 limit of 998 characters per line unless To and Cc are folded.
func TestComposeFoldsRecipientHeaders(t *testing.T) {
	t.Parallel()

	const maxLineLen = 998
	name := strings.Repeat("報告担当", 5)
	recipients := make([]string, 6)
	for i := range recipients {
		recipients[i] = fmt.Sprintf("%s <user%d@example.com>", name, i)
	}

	raw, err := New(Config{}).Compose(Message{
		From: "sender@example.com", To: recipients, Cc: recipients, Subject: "Subject", Body: "Body",
	})
	require.NoError(t, err)

	header, _, _ := bytes.Cut(raw, []byte("\r\n\r\n"))
	for line := range strings.SplitSeq(string(header), "\r\n") {
		assert.LessOrEqual(t, len(line), maxLineLen, line)
	}

	message, err := mail.ReadMessage(bytes.NewReader(raw))
	require.NoError(t, err)
	for _, field := range []string{"To", "Cc"} {
		list, err := message.Header.AddressList(field)
		require.NoError(t, err)
		require.Len(t, list, len(recipients))
		for i, addr := range list {
			assert.Equal(t, name, addr.Name)
			assert.Equal(t, fmt.Sprintf("user%d@example.com", i), addr.Address)
		}
	}
}

func assertASCIIHeader(t *testing.T, name, value string) {
	t.Helper()
	for i := 0; i < len(value); i++ {
		if value[i] >= 0x80 {
			t.Errorf("%s header contains non-ASCII byte 0x%x: %q", name, value[i], value)
			return
		}
	}
}

func TestComposeMailMessageIDUsesFromDomain(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		from   string
		suffix string
	}{
		{name: "bare address", from: "sender@example.com", suffix: "@example.com>"},
		{name: "display name", from: "Daily Digest <sender@example.com>", suffix: "@example.com>"},
		{name: "subdomain", from: "sender@mail.example.co.jp", suffix: "@mail.example.co.jp>"},
		{name: "no domain", from: "sender", suffix: "@dagu.local>"},
		{name: "empty domain", from: "sender@", suffix: "@dagu.local>"},
	}

	client := New(Config{})
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			payload, err := client.composeMail(
				[]string{"to@example.com"},
				nil,
				tt.from,
				"subject",
				"body",
				nil,
			)
			require.NoError(t, err)

			message, err := mail.ReadMessage(bytes.NewReader(payload))
			require.NoError(t, err)
			messageID := message.Header.Get("Message-ID")
			require.True(t, strings.HasPrefix(messageID, "<"), "got %q", messageID)
			assert.True(t, strings.HasSuffix(messageID, tt.suffix), "got %q", messageID)
		})
	}
}

func TestComposeMailWithoutAttachmentsIsSinglePart(t *testing.T) {
	t.Parallel()

	client := New(Config{})
	body := "<!DOCTYPE html><html><body>Hello</body></html>"
	payload, err := client.composeMail(
		[]string{"to@example.com"},
		nil,
		"from@example.com",
		"subject",
		body,
		nil,
	)
	require.NoError(t, err)

	message, err := mail.ReadMessage(bytes.NewReader(payload))
	require.NoError(t, err)
	require.Equal(t, "1.0", message.Header.Get("MIME-Version"))
	require.NotEmpty(t, message.Header.Get("Message-ID"))
	_, err = mail.ParseDate(message.Header.Get("Date"))
	require.NoError(t, err)

	mediaType, params, err := mime.ParseMediaType(message.Header.Get("Content-Type"))
	require.NoError(t, err)
	assert.Equal(t, "text/html", mediaType)
	assert.Empty(t, params["boundary"])

	encodedBody, err := io.ReadAll(message.Body)
	require.NoError(t, err)
	decodedBody, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(encodedBody)))
	require.NoError(t, err)
	assert.Equal(t, body, string(decodedBody))
}

func TestComposeMailWithoutReadableAttachmentsIsSinglePart(t *testing.T) {
	t.Parallel()

	client := New(Config{})
	payload, err := client.composeMail(
		[]string{"to@example.com"},
		nil,
		"from@example.com",
		"subject",
		"body",
		[]string{filepath.Join(t.TempDir(), "missing.txt")},
	)
	require.NoError(t, err)

	message, err := mail.ReadMessage(bytes.NewReader(payload))
	require.NoError(t, err)
	mediaType, params, err := mime.ParseMediaType(message.Header.Get("Content-Type"))
	require.NoError(t, err)
	assert.Equal(t, "text/html", mediaType)
	assert.Empty(t, params["boundary"])
}

func TestComposeMailWithAttachmentsUsesUniqueBoundaries(t *testing.T) {
	t.Parallel()

	attachment := filepath.Join(t.TempDir(), "attachment.txt")
	require.NoError(t, os.WriteFile(attachment, []byte("hello"), 0600))

	client := New(Config{})
	boundaries := make([]string, 2)
	messageIDs := make([]string, 2)
	for i := range boundaries {
		payload, err := client.composeMail(
			[]string{"to@example.com"},
			nil,
			"from@example.com",
			"subject",
			"body",
			[]string{attachment},
		)
		require.NoError(t, err)
		message, err := mail.ReadMessage(bytes.NewReader(payload))
		require.NoError(t, err)
		require.Equal(t, "1.0", message.Header.Get("MIME-Version"))
		messageIDs[i] = message.Header.Get("Message-ID")
		require.NotEmpty(t, messageIDs[i])
		_, err = mail.ParseDate(message.Header.Get("Date"))
		require.NoError(t, err)
		mediaType, params, err := mime.ParseMediaType(message.Header.Get("Content-Type"))
		require.NoError(t, err)
		require.Equal(t, "multipart/mixed", mediaType)
		boundaries[i] = params["boundary"]
		require.NotEmpty(t, boundaries[i])

		parts := multipart.NewReader(message.Body, boundaries[i])
		partCount := 0
		for {
			_, err := parts.NextPart()
			if err == io.EOF {
				break
			}
			require.NoError(t, err)
			partCount++
		}
		assert.Equal(t, 2, partCount)
	}

	assert.NotEqual(t, boundaries[0], boundaries[1])
	assert.NotEqual(t, messageIDs[0], messageIDs[1])
}

func TestSanitizeHeaderFieldRemovesControlCharactersAndTruncates(t *testing.T) {
	t.Parallel()

	value := strings.Repeat("a", 300) + "\r\n" + "b" + string([]byte{0x00, 0x1f, 0x7f}) + "\t"
	sanitized := sanitizeHeaderField(value)

	require.Len(t, sanitized, 256)
	require.NotContains(t, sanitized, "\r")
	require.NotContains(t, sanitized, "\n")
	for _, r := range sanitized {
		require.False(t, r < 0x20 && r != '\t')
		require.NotEqual(t, rune(0x7f), r)
	}
}

func TestComposeMailAttachmentTransferEncodingHeaderAppearsOncePerPart(t *testing.T) {
	t.Parallel()

	attachment := filepath.Join(t.TempDir(), "attachment.txt")
	require.NoError(t, os.WriteFile(attachment, []byte("hello"), 0600))

	client := New(Config{})
	payloadBytes, err := client.composeMail(
		[]string{"to@example.com"},
		nil,
		"from@example.com",
		"subject",
		"body",
		[]string{attachment},
	)
	require.NoError(t, err)
	payload := string(payloadBytes)

	require.Equal(t, 2, strings.Count(payload, "Content-Transfer-Encoding: base64"))
}

func TestComposeMultipartMailEndsWithClosingBoundary(t *testing.T) {
	t.Parallel()

	attachment := filepath.Join(t.TempDir(), "attachment.txt")
	require.NoError(t, os.WriteFile(attachment, []byte("hello"), 0600))

	client := New(Config{})
	payload, err := client.composeMail(
		[]string{"to@example.com"},
		nil,
		"from@example.com",
		"subject",
		"body",
		[]string{attachment},
	)
	require.NoError(t, err)
	message, err := mail.ReadMessage(bytes.NewReader(payload))
	require.NoError(t, err)
	_, params, err := mime.ParseMediaType(message.Header.Get("Content-Type"))
	require.NoError(t, err)
	boundary := params["boundary"]
	require.NotEmpty(t, boundary)

	require.True(t, strings.HasSuffix(string(payload), "--"+boundary+"--\r\n"))
	require.NotContains(t, string(payload), "--"+boundary+"--\r\n\r\n")
}

// Attachments carry the type their name implies, or their content when the
// name implies none, so a PDF report is not delivered as plain text.
func TestComposeMultipartMailTypesAttachments(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	files := map[string][]byte{
		"report.pdf":           []byte("%PDF-1.7 report"),
		"chart.png":            []byte("\x89PNG\r\n\x1a\nchart"),
		"step-output.dagu-log": []byte("step finished\n"),
	}
	var paths []string
	for name, data := range files {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, data, 0600))
		paths = append(paths, path)
	}

	payload, err := New(Config{}).composeMail(
		[]string{"to@example.com"}, nil, "from@example.com", "subject", "body", paths,
	)
	require.NoError(t, err)

	message, err := mail.ReadMessage(bytes.NewReader(payload))
	require.NoError(t, err)
	_, params, err := mime.ParseMediaType(message.Header.Get("Content-Type"))
	require.NoError(t, err)
	reader := multipart.NewReader(message.Body, params["boundary"])
	types := map[string]string{}
	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		if name := part.FileName(); name != "" {
			types[name] = part.Header.Get("Content-Type")
		}
	}
	assert.Equal(t, map[string]string{
		"report.pdf":           "application/pdf",
		"chart.png":            "image/png",
		"step-output.dagu-log": "text/plain; charset=utf-8",
	}, types)
}

func TestSendWithoutAuthSkipsStartTLS(t *testing.T) {
	t.Parallel()

	server, err := newSMTPRecordingServer()
	require.NoError(t, err)
	server.advertiseSTARTTLS = true
	defer func() {
		_ = server.Close()
	}()

	go server.Serve()

	host, port, err := net.SplitHostPort(server.Address())
	require.NoError(t, err)

	mailer := New(Config{Host: host, Port: port})
	err = mailer.Send(
		context.Background(),
		"from@example.com",
		[]string{"to@example.com"},
		"Subject",
		"Body",
		nil,
	)
	require.NoError(t, err)
	require.Zero(t, server.StartTLSCount())
}

func TestSendWrapsSMTPCommandErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		configure      func(*smtpRecordingServer)
		expectedSubstr string
	}{
		{
			name: "MailFrom",
			configure: func(server *smtpRecordingServer) {
				server.mailFromResponse = "550 sender rejected\r\n"
			},
			expectedSubstr: "MAIL FROM failed",
		},
		{
			name: "RcptTo",
			configure: func(server *smtpRecordingServer) {
				server.rcptToResponse = "550 recipient rejected\r\n"
			},
			expectedSubstr: "RCPT TO failed",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server, err := newSMTPRecordingServer()
			require.NoError(t, err)
			tt.configure(server)
			defer func() {
				_ = server.Close()
			}()

			go server.Serve()

			host, port, err := net.SplitHostPort(server.Address())
			require.NoError(t, err)

			mailer := New(Config{Host: host, Port: port})
			err = mailer.Send(
				context.Background(),
				"from@example.com",
				[]string{"to@example.com"},
				"Subject",
				"Body",
				nil,
			)
			require.Error(t, err)
			require.ErrorContains(t, err, tt.expectedSubstr)
		})
	}
}

func TestSendSanitizesHeaders(t *testing.T) {
	t.Parallel()

	server, err := newSMTPRecordingServer()
	require.NoError(t, err)
	defer func() {
		_ = server.Close()
	}()

	go server.Serve()

	host, port, err := net.SplitHostPort(server.Address())
	require.NoError(t, err)

	mailer := New(Config{Host: host, Port: port})
	err = mailer.Send(
		context.Background(),
		"from@example.com\r\nX-Dagu-From: injected",
		[]string{"to@example.com\r\nX-Dagu-To: injected"},
		"Subject\r\nX-Dagu-Subject: injected",
		"Body",
		nil,
	)
	require.NoError(t, err)

	payloads := server.RecordedDataBodies()
	require.Len(t, payloads, 1)
	payload := payloads[0]
	require.NotContains(t, payload, "\r\nX-Dagu-From:")
	require.NotContains(t, payload, "\r\nX-Dagu-To:")
	require.NotContains(t, payload, "\r\nX-Dagu-Subject:")
	require.Contains(t, payload, "From: from@example.comX-Dagu-From: injected")
	require.Contains(t, payload, "To: to@example.comX-Dagu-To: injected")
	require.Contains(t, payload, "Subject: SubjectX-Dagu-Subject: injected")
}

func TestSendWithRecipientsAddsCcHeaderAndOmitsBccHeader(t *testing.T) {
	t.Parallel()

	server, err := newSMTPRecordingServer()
	require.NoError(t, err)
	defer func() {
		_ = server.Close()
	}()

	go server.Serve()

	host, port, err := net.SplitHostPort(server.Address())
	require.NoError(t, err)

	// The blind copy's address has letters that are not hex digits, so the
	// random hex Message-ID, which ends in the sender's domain, can never
	// spell it by chance.
	const hidden = "hidden@example.com"
	mailer := New(Config{Host: host, Port: port})
	err = mailer.SendWithRecipients(
		context.Background(),
		"from@example.com",
		[]string{"to@example.com"},
		[]string{"cc@example.com"},
		[]string{hidden},
		"Subject",
		"Body",
		nil,
	)
	require.NoError(t, err)

	payloads := server.RecordedDataBodies()
	require.Len(t, payloads, 1)
	payload := payloads[0]
	require.Contains(t, payload, "To: to@example.com")
	require.Contains(t, payload, "Cc: cc@example.com")
	require.NotContains(t, payload, "\r\nBcc:")
	require.NotContains(t, payload, hidden)
	assert.ElementsMatch(t, []string{
		"to@example.com",
		"cc@example.com",
		hidden,
	}, server.RecordedRecipients())
}

// smtp.Client ends the session after a refused AUTH LOGIN, so a server that
// offers only PLAIN must get PLAIN at the first attempt.
func TestSendWithPlainAuthOnly(t *testing.T) {
	t.Parallel()

	server, err := newSMTPRecordingServer()
	require.NoError(t, err)
	server.authMechanisms = "CRAM-MD5 PLAIN"
	t.Cleanup(func() { _ = server.Close() })
	go server.Serve()
	host, port, err := net.SplitHostPort(server.Address())
	require.NoError(t, err)

	client := New(Config{Host: host, Port: port, Username: "user", Password: "secret"})
	err = client.Send(context.Background(), "from@example.com", []string{"to@example.com"}, "Subject", "Body", nil)
	require.NoError(t, err)

	credentials := base64.StdEncoding.EncodeToString([]byte("\x00user\x00secret"))
	assert.Equal(t, []string{"AUTH PLAIN " + credentials}, server.RecordedAuth())
	assert.Equal(t, []string{"to@example.com"}, server.RecordedRecipients())
}

// The recording server accepts only PLAIN, so a send that picks LOGIN fails.
func TestSendPicksAuthMechanism(t *testing.T) {
	t.Parallel()

	plain := "AUTH PLAIN " + base64.StdEncoding.EncodeToString([]byte("\x00user\x00secret"))
	tests := []struct {
		name       string
		mechanisms string
		wantAuth   string
		wantErr    string
	}{
		{name: "LowercasePlain", mechanisms: "cram-md5 plain", wantAuth: plain},
		{name: "LoginBeforePlain", mechanisms: "LOGIN PLAIN", wantAuth: "AUTH LOGIN", wantErr: "LOGIN auth failed"},
		{name: "PlainBeforeLogin", mechanisms: "PLAIN LOGIN", wantAuth: "AUTH LOGIN", wantErr: "LOGIN auth failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			server, err := newSMTPRecordingServer()
			require.NoError(t, err)
			server.authMechanisms = tt.mechanisms
			t.Cleanup(func() { _ = server.Close() })
			go server.Serve()
			host, port, err := net.SplitHostPort(server.Address())
			require.NoError(t, err)

			client := New(Config{Host: host, Port: port, Username: "user", Password: "secret"})
			err = client.Send(context.Background(), "from@example.com", []string{"to@example.com"}, "Subject", "Body", nil)
			if tt.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tt.wantErr)
			}
			assert.Equal(t, []string{tt.wantAuth}, server.RecordedAuth())
		})
	}
}

type smtpRecordingServer struct {
	listener           net.Listener
	leafDER            []byte
	advertiseSTARTTLS  bool
	authMechanisms     string      // when set, advertised with AUTH; only PLAIN is accepted
	upgradeTLS         *tls.Config // when set, STARTTLS really upgrades the connection
	mailFromResponse   string
	rcptToResponse     string
	startTLSResponse   string
	mu                 sync.Mutex
	startTLSCount      int
	recordedDataBodies []string
	recordedMailFrom   []string
	recordedRecipients []string
	recordedAuth       []string
}

func newSMTPRecordingServer() (*smtpRecordingServer, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	return &smtpRecordingServer{
		listener:         listener,
		mailFromResponse: "250 OK\r\n",
		rcptToResponse:   "250 OK\r\n",
		startTLSResponse: "454 TLS not available\r\n",
	}, nil
}

func (s *smtpRecordingServer) Address() string {
	return s.listener.Addr().String()
}

func (s *smtpRecordingServer) Close() error {
	return s.listener.Close()
}

func (s *smtpRecordingServer) StartTLSCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.startTLSCount
}

func (s *smtpRecordingServer) RecordedDataBodies() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.recordedDataBodies...)
}

func (s *smtpRecordingServer) RecordedMailFrom() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.recordedMailFrom...)
}

func (s *smtpRecordingServer) RecordedRecipients() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.recordedRecipients...)
}

func (s *smtpRecordingServer) RecordedAuth() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.recordedAuth...)
}

func smtpPathAddress(line, command string) string {
	address := strings.TrimSpace(strings.TrimPrefix(line, command))
	address = strings.Trim(address, "<>")
	return strings.TrimSpace(address)
}

func (s *smtpRecordingServer) Serve() {
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			return
		}
		go s.handleConnection(conn)
	}
}

func (s *smtpRecordingServer) handleConnection(conn net.Conn) {
	defer func() {
		_ = conn.Close()
	}()

	writer := bufio.NewWriter(conn)
	reader := bufio.NewReader(conn)

	_, _ = writer.WriteString("220 mock.server ESMTP\r\n")
	_ = writer.Flush()

	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}

		switch {
		case strings.HasPrefix(line, "HELO") || strings.HasPrefix(line, "EHLO"):
			_, _ = writer.WriteString("250-mock.server\r\n")
			if s.advertiseSTARTTLS {
				_, _ = writer.WriteString("250-STARTTLS\r\n")
			}
			if s.authMechanisms != "" {
				_, _ = writer.WriteString("250-AUTH " + s.authMechanisms + "\r\n")
			}
			_, _ = writer.WriteString("250 OK\r\n")
		case s.authMechanisms != "" && strings.HasPrefix(line, "AUTH "):
			s.mu.Lock()
			s.recordedAuth = append(s.recordedAuth, strings.TrimSpace(line))
			s.mu.Unlock()
			if strings.HasPrefix(line, "AUTH PLAIN ") {
				_, _ = writer.WriteString("235 Authentication succeeded\r\n")
			} else {
				_, _ = writer.WriteString("504 Unrecognized authentication type\r\n")
			}
		case strings.HasPrefix(line, "STARTTLS"):
			s.mu.Lock()
			s.startTLSCount++
			s.mu.Unlock()
			if s.upgradeTLS != nil {
				_, _ = writer.WriteString("220 Ready to start TLS\r\n")
				_ = writer.Flush()
				conn = tls.Server(conn, s.upgradeTLS)
				reader = bufio.NewReader(conn)
				writer = bufio.NewWriter(conn)
				continue
			}
			_, _ = writer.WriteString(s.startTLSResponse)
		case strings.HasPrefix(line, "MAIL FROM:"):
			s.mu.Lock()
			s.recordedMailFrom = append(s.recordedMailFrom, smtpPathAddress(line, "MAIL FROM:"))
			s.mu.Unlock()
			_, _ = writer.WriteString(s.mailFromResponse)
		case strings.HasPrefix(line, "RCPT TO:"):
			s.mu.Lock()
			s.recordedRecipients = append(s.recordedRecipients, smtpPathAddress(line, "RCPT TO:"))
			s.mu.Unlock()
			_, _ = writer.WriteString(s.rcptToResponse)
		case strings.HasPrefix(line, "DATA"):
			_, _ = writer.WriteString("354 Start mail input\r\n")
			_ = writer.Flush()

			var payload bytes.Buffer
			for {
				dataLine, err := reader.ReadString('\n')
				if err != nil {
					return
				}
				if strings.TrimSpace(dataLine) == "." {
					s.mu.Lock()
					s.recordedDataBodies = append(s.recordedDataBodies, payload.String())
					s.mu.Unlock()
					_, _ = writer.WriteString("250 OK\r\n")
					break
				}
				payload.WriteString(dataLine)
			}
		case strings.HasPrefix(line, "QUIT"):
			_, _ = writer.WriteString("221 Bye\r\n")
			_ = writer.Flush()
			return
		default:
			_, _ = writer.WriteString("500 Unknown command\r\n")
		}
		_ = writer.Flush()
	}
}

func (m *Client) sendWithNoAuth(
	from string,
	to []string,
	subject, body string,
	attachments []string,
) error {
	ctx, cancel := context.WithTimeout(context.Background(), mailTimeout)
	defer cancel()
	return m.send(ctx, Message{From: from, To: to, Subject: subject, Body: body, Attachments: attachments}, false)
}

func (m *Client) sendWithAuth(
	from string,
	to []string,
	subject, body string,
	attachments []string,
) error {
	ctx, cancel := context.WithTimeout(context.Background(), mailTimeout)
	defer cancel()
	return m.send(ctx, Message{From: from, To: to, Subject: subject, Body: body, Attachments: attachments}, true)
}

// mockSMTPServer creates a mock SMTP server for testing
type mockSMTPServer struct {
	listener      net.Listener
	delay         time.Duration
	acceptDelay   time.Duration
	responseDelay time.Duration
}

func newMockSMTPServer(delay, acceptDelay, responseDelay time.Duration) (*mockSMTPServer, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	return &mockSMTPServer{
		listener:      listener,
		delay:         delay,
		acceptDelay:   acceptDelay,
		responseDelay: responseDelay,
	}, nil
}

func (s *mockSMTPServer) Address() string {
	return s.listener.Addr().String()
}

func (s *mockSMTPServer) Close() error {
	return s.listener.Close()
}

func (s *mockSMTPServer) Serve() {
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			return
		}
		go s.handleConnection(conn)
	}
}

func (s *mockSMTPServer) handleConnection(conn net.Conn) {
	defer func() {
		_ = conn.Close()
	}()

	if s.acceptDelay > 0 {
		time.Sleep(s.acceptDelay)
	}

	writer := bufio.NewWriter(conn)
	reader := bufio.NewReader(conn)

	// Send initial greeting
	_, _ = writer.WriteString("220 mock.server ESMTP\r\n")
	_ = writer.Flush()

	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}

		// Simulate delay for all responses
		if s.responseDelay > 0 {
			time.Sleep(s.responseDelay)
		}

		// Simulate overall delay
		if s.delay > 0 {
			time.Sleep(s.delay)
		}

		// Simple SMTP command handling
		switch {
		case strings.HasPrefix(line, "HELO") || strings.HasPrefix(line, "EHLO"):
			_, _ = writer.WriteString("250 OK\r\n")
		case strings.HasPrefix(line, "MAIL FROM:"):
			_, _ = writer.WriteString("250 OK\r\n")
		case strings.HasPrefix(line, "RCPT TO:"):
			_, _ = writer.WriteString("250 OK\r\n")
		case strings.HasPrefix(line, "DATA"):
			_, _ = writer.WriteString("354 Start mail input\r\n")
			_ = writer.Flush()
			// Read until we get a line with just "."
			for {
				dataLine, err := reader.ReadString('\n')
				if err != nil {
					return
				}
				if strings.TrimSpace(dataLine) == "." {
					_, _ = writer.WriteString("250 OK\r\n")
					break
				}
			}
		case strings.HasPrefix(line, "QUIT"):
			_, _ = writer.WriteString("221 Bye\r\n")
			_ = writer.Flush()
			return
		default:
			_, _ = writer.WriteString("500 Unknown command\r\n")
		}
		_ = writer.Flush()
	}
}

// silentSMTPServer returns the host and port of a server that accepts
// connections and never sends the SMTP greeting, until the test ends.
func silentSMTPServer(t *testing.T) (host, port string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	done := make(chan struct{})
	t.Cleanup(func() {
		close(done)
		_ = listener.Close()
	})
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				<-done
				_ = conn.Close()
			}()
		}
	}()
	host, port, err = net.SplitHostPort(listener.Addr().String())
	require.NoError(t, err)
	return host, port
}

func TestMailerTimeout(t *testing.T) {
	// Save original timeout and restore after test
	originalTimeout := mailTimeout
	defer func() {
		mailTimeout = originalTimeout
	}()

	// The servers that never answer hold a request past a timeout this short.
	const shortTimeout = 200 * time.Millisecond

	t.Run("SendWithNoAuthTimeoutOnConnection", func(t *testing.T) {
		mailTimeout = shortTimeout
		host, port := silentSMTPServer(t)

		mailer := New(Config{
			Host: host,
			Port: port,
		})

		err := mailer.sendWithNoAuth(
			"from@example.com",
			[]string{"to@example.com"},
			"Test Subject",
			"Test Body",
			nil,
		)

		assert.Error(t, err)
		assert.Contains(t, err.Error(), "timeout")
	})

	t.Run("SendWithNoAuthTimeoutDuringSMTPSession", func(t *testing.T) {
		mailTimeout = shortTimeout
		// Create a mock server that delays responses
		server, err := newMockSMTPServer(0, 0, 5*shortTimeout)
		require.NoError(t, err)
		defer func() {
			_ = server.Close()
		}()

		go server.Serve()

		host, port, err := net.SplitHostPort(server.Address())
		require.NoError(t, err)

		mailer := New(Config{
			Host: host,
			Port: port,
		})

		err = mailer.sendWithNoAuth(
			"from@example.com",
			[]string{"to@example.com"},
			"Test Subject",
			"Test Body",
			nil,
		)

		assert.Error(t, err)
		// Should timeout due to slow responses
		assert.True(t, strings.Contains(err.Error(), "timeout") ||
			strings.Contains(err.Error(), "deadline exceeded"))
	})

	t.Run("SendWithNoAuthSuccessfulWithinTimeout", func(t *testing.T) {
		mailTimeout = 2 * time.Second
		// Create a mock server that responds quickly
		server, err := newMockSMTPServer(0, 0, 0)
		require.NoError(t, err)
		defer func() {
			_ = server.Close()
		}()

		go server.Serve()

		host, port, err := net.SplitHostPort(server.Address())
		require.NoError(t, err)

		mailer := New(Config{
			Host: host,
			Port: port,
		})

		// This should succeed as the server responds quickly
		err = mailer.sendWithNoAuth(
			"from@example.com",
			[]string{"to@example.com"},
			"Test Subject",
			"Test Body",
			nil,
		)

		// The mock server doesn't implement full SMTP, so we might get an error,
		// but it shouldn't be a timeout error
		if err != nil {
			assert.NotContains(t, err.Error(), "timeout")
			assert.NotContains(t, err.Error(), "deadline exceeded")
		}
	})

	t.Run("SendWithAuthTimeout", func(t *testing.T) {
		// Set an even shorter timeout for this test
		mailTimeout = 100 * time.Millisecond
		host, port := silentSMTPServer(t)

		mailer := New(Config{
			Host:     host,
			Port:     port,
			Username: "user",
			Password: "pass",
		})

		start := time.Now()
		err := mailer.sendWithAuth(
			"from@example.com",
			[]string{"to@example.com"},
			"Test Subject",
			"Test Body",
			nil,
		)
		elapsed := time.Since(start)

		require.Error(t, err)
		assert.Contains(t, err.Error(), "timeout")
		// Should timeout quickly
		assert.Less(t, elapsed, 500*time.Millisecond)
	})

	t.Run("SendMethodRoutesCorrectly", func(t *testing.T) {
		// Test that Send method correctly routes to sendWithAuth when credentials are provided
		mailer := New(Config{
			Host:     "invalid.host",
			Port:     "25",
			Username: "user",
			Password: "pass",
		})

		ctx := context.Background()
		err := mailer.Send(ctx, "from@example.com", []string{"to@example.com"}, "Subject", "Body", nil)
		assert.Error(t, err)

		// Test that Send method correctly routes to sendWithNoAuth when no credentials
		mailer = New(Config{
			Host: "invalid.host",
			Port: "25",
		})

		err = mailer.Send(ctx, "from@example.com", []string{"to@example.com"}, "Subject", "Body", nil)
		assert.Error(t, err)
	})
}

func newTLSRecordingServer(t *testing.T) *smtpRecordingServer {
	t.Helper()
	server, err := newSMTPRecordingServer()
	require.NoError(t, err)
	cert := newTestTLSCertificate(t)
	server.leafDER = cert.Certificate[0]
	server.listener = tls.NewListener(server.listener, &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
	})
	t.Cleanup(func() { _ = server.Close() })
	go server.Serve()
	return server
}

func TestSendWithImplicitTLS(t *testing.T) {
	t.Parallel()

	server := newTLSRecordingServer(t)
	host, port, err := net.SplitHostPort(server.Address())
	require.NoError(t, err)
	client := New(Config{
		Host: host, Port: port, Username: "sender@example.com", Password: "secret",
		Security: SecurityTLS, SkipTLSVerify: true,
	})

	err = client.Send(context.Background(), "sender@example.com", []string{"to@example.com"}, "Subject", "Body", nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"to@example.com"}, server.RecordedRecipients())
}

func TestSendWithImplicitTLSVerifiesCertificate(t *testing.T) {
	t.Parallel()

	server := newTLSRecordingServer(t)
	host, port, err := net.SplitHostPort(server.Address())
	require.NoError(t, err)
	client := New(Config{
		Host: host, Port: port, Username: "sender@example.com", Password: "secret", Security: SecurityTLS,
	})

	err = client.Send(context.Background(), "sender@example.com", []string{"to@example.com"}, "Subject", "Body", nil)
	var certErr *tls.CertificateVerificationError
	require.ErrorAs(t, err, &certErr)
	assert.Empty(t, server.RecordedRecipients())
}

func TestApplyCertPin(t *testing.T) {
	t.Parallel()

	want := strings.Repeat("ab", 32)
	for _, in := range []string{want, strings.ToUpper(want), " " + want + " ", strings.TrimSuffix(strings.Repeat("AB:", 32), ":")} {
		got, err := NormalizeCertSHA256(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got)
	}
	for _, in := range []string{"", "abc", strings.Repeat("ab", 31), strings.Repeat("ab", 33), strings.Repeat("zz", 32)} {
		_, err := NormalizeCertSHA256(in)
		assert.Error(t, err, in)
	}

	cfg := &tls.Config{}
	require.NoError(t, ApplyCertPin(cfg, ""))
	assert.False(t, cfg.InsecureSkipVerify)
	assert.Nil(t, cfg.VerifyConnection)
	require.ErrorContains(t, ApplyCertPin(cfg, "nope"), "tls_cert_sha256 must be")

	leaf := []byte("leaf certificate")
	sum := sha256.Sum256(leaf)
	require.NoError(t, ApplyCertPin(cfg, hex.EncodeToString(sum[:])))
	assert.True(t, cfg.InsecureSkipVerify)
	peers := func(raws ...[]byte) tls.ConnectionState {
		state := tls.ConnectionState{}
		for _, raw := range raws {
			state.PeerCertificates = append(state.PeerCertificates, &x509.Certificate{Raw: raw})
		}
		return state
	}
	assert.NoError(t, cfg.VerifyConnection(peers(leaf, []byte("intermediate"))))
	assert.ErrorContains(t, cfg.VerifyConnection(peers([]byte("other"))), "does not match")
	// Only the leaf counts: a matching certificate further down the chain is not enough.
	assert.ErrorContains(t, cfg.VerifyConnection(peers([]byte("other"), leaf)), "does not match")
	assert.ErrorContains(t, cfg.VerifyConnection(peers()), "no certificate")
}

// A pinned certificate is accepted without chain verification; any other
// certificate fails the handshake before the server sees a message.
func TestSendWithPinnedCertificate(t *testing.T) {
	t.Parallel()

	server := newTLSRecordingServer(t)
	host, port, err := net.SplitHostPort(server.Address())
	require.NoError(t, err)
	sum := sha256.Sum256(server.leafDER)
	send := func(pin string) error {
		client := New(Config{
			Host: host, Port: port, Username: "sender@example.com", Password: "secret",
			Security: SecurityTLS, TLSCertSHA256: pin,
		})
		return client.Send(context.Background(), "sender@example.com", []string{"to@example.com"}, "Subject", "Body", nil)
	}

	require.ErrorContains(t, send(strings.Repeat("00", 32)), "does not match tls_cert_sha256")
	assert.Empty(t, server.RecordedRecipients())
	require.ErrorContains(t, send("zz"), "tls_cert_sha256 must be a SHA-256 fingerprint")

	require.NoError(t, send(strings.ToUpper(hex.EncodeToString(sum[:]))))
	assert.Equal(t, []string{"to@example.com"}, server.RecordedRecipients())
}

// The pin also applies to the certificate the server presents after STARTTLS.
func TestSendWithPinnedCertificateAfterSTARTTLS(t *testing.T) {
	t.Parallel()

	server, err := newSMTPRecordingServer()
	require.NoError(t, err)
	cert := newTestTLSCertificate(t)
	server.advertiseSTARTTLS = true
	server.upgradeTLS = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	t.Cleanup(func() { _ = server.Close() })
	go server.Serve()
	host, port, err := net.SplitHostPort(server.Address())
	require.NoError(t, err)
	sum := sha256.Sum256(cert.Certificate[0])
	send := func(pin string) error {
		client := New(Config{
			Host: host, Port: port, Username: "sender@example.com", Password: "secret",
			Security: SecurityStartTLS, TLSCertSHA256: pin,
		})
		return client.Send(context.Background(), "sender@example.com", []string{"to@example.com"}, "Subject", "Body", nil)
	}

	require.ErrorContains(t, send(strings.Repeat("00", 32)), "does not match tls_cert_sha256")
	assert.Empty(t, server.RecordedRecipients())

	require.NoError(t, send(hex.EncodeToString(sum[:])))
	assert.Equal(t, []string{"to@example.com"}, server.RecordedRecipients())
}

func TestSendWithRequiredSTARTTLSRefusesPlainServer(t *testing.T) {
	t.Parallel()

	server, err := newSMTPRecordingServer()
	require.NoError(t, err)
	t.Cleanup(func() { _ = server.Close() })
	go server.Serve()
	host, port, err := net.SplitHostPort(server.Address())
	require.NoError(t, err)
	client := New(Config{
		Host: host, Port: port, Username: "sender@example.com", Password: "secret", Security: SecurityStartTLS,
	})

	err = client.Send(context.Background(), "sender@example.com", []string{"to@example.com"}, "Subject", "Body", nil)
	require.ErrorContains(t, err, "SMTP server does not offer STARTTLS")
	assert.Empty(t, server.RecordedRecipients())
}

// Required STARTTLS also applies without credentials: a server that does not
// offer it receives no message.
func TestSendNoAuthStartTLSRefusesPlain(t *testing.T) {
	t.Parallel()

	server, err := newSMTPRecordingServer()
	require.NoError(t, err)
	t.Cleanup(func() { _ = server.Close() })
	go server.Serve()
	host, port, err := net.SplitHostPort(server.Address())
	require.NoError(t, err)

	client := New(Config{
		Host: host, Port: port, Security: SecurityStartTLS,
	})

	err = client.Send(context.Background(), "sender@example.com", []string{"to@example.com"}, "Subject", "Body", nil)
	require.ErrorContains(t, err, "SMTP server does not offer STARTTLS")
	assert.Empty(t, server.RecordedRecipients())
}

// Without credentials, required STARTTLS upgrades the connection and checks
// the certificate pin before the message is sent.
func TestSendNoAuthStartTLSUpgradesPin(t *testing.T) {
	t.Parallel()

	server, err := newSMTPRecordingServer()
	require.NoError(t, err)
	cert := newTestTLSCertificate(t)
	server.advertiseSTARTTLS = true
	server.upgradeTLS = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	t.Cleanup(func() { _ = server.Close() })
	go server.Serve()
	host, port, err := net.SplitHostPort(server.Address())
	require.NoError(t, err)
	sum := sha256.Sum256(cert.Certificate[0])

	send := func(pin string) error {
		client := New(Config{
			Host: host, Port: port, Security: SecurityStartTLS, TLSCertSHA256: pin,
		})
		return client.Send(context.Background(), "sender@example.com", []string{"to@example.com"}, "Subject", "Body", nil)
	}

	require.ErrorContains(t, send(strings.Repeat("00", 32)), "does not match tls_cert_sha256")
	assert.Empty(t, server.RecordedRecipients())

	require.NoError(t, send(hex.EncodeToString(sum[:])))
	assert.GreaterOrEqual(t, server.StartTLSCount(), 1)
	assert.Equal(t, []string{"to@example.com"}, server.RecordedRecipients())
}

// With RequireAttachments, a listed file that cannot be read fails the send
// before the server sees anything, and an empty file is attached as it is.
func TestSendRequireAttachments(t *testing.T) {
	t.Parallel()

	server, err := newSMTPRecordingServer()
	require.NoError(t, err)
	t.Cleanup(func() { _ = server.Close() })
	go server.Serve()
	host, port, err := net.SplitHostPort(server.Address())
	require.NoError(t, err)
	client := New(Config{Host: host, Port: port, RequireAttachments: true})

	missing := filepath.Join(t.TempDir(), "missing.pdf")
	err = client.Send(context.Background(), "from@example.com", []string{"to@example.com"}, "Subject", "Body", []string{missing})
	require.ErrorContains(t, err, fmt.Sprintf("attachment %q", missing))
	assert.Empty(t, server.RecordedRecipients(), "nothing is sent")

	empty := filepath.Join(t.TempDir(), "empty.csv")
	require.NoError(t, os.WriteFile(empty, nil, 0600))
	err = client.Send(context.Background(), "from@example.com", []string{"to@example.com"}, "Subject", "Body", []string{empty})
	require.NoError(t, err)
	bodies := server.RecordedDataBodies()
	require.Len(t, bodies, 1)
	assert.Contains(t, bodies[0], `filename=empty.csv`)
}

func TestSendMessageThreadsReply(t *testing.T) {
	t.Parallel()

	server, err := newSMTPRecordingServer()
	require.NoError(t, err)
	t.Cleanup(func() { _ = server.Close() })
	go server.Serve()
	host, port, err := net.SplitHostPort(server.Address())
	require.NoError(t, err)

	err = New(Config{Host: host, Port: port}).SendMessage(context.Background(), Message{
		From:       "support@example.com",
		To:         []string{"carol@example.com"},
		Subject:    "Re: Printer is down",
		Body:       "On it.",
		InReplyTo:  "question-2@example.com",
		References: []string{"question-0@example.com", "question-1@example.com"},
	})
	require.NoError(t, err)

	bodies := server.RecordedDataBodies()
	require.Len(t, bodies, 1)
	message, err := mail.ReadMessage(strings.NewReader(bodies[0]))
	require.NoError(t, err)
	assert.Equal(t, "<question-2@example.com>", message.Header.Get("In-Reply-To"))
	assert.Equal(t, "<question-0@example.com> <question-1@example.com> <question-2@example.com>",
		message.Header.Get("References"))
}

func TestAttachmentContentTypeCaseInsensitiveExtension(t *testing.T) {
	t.Parallel()

	// mime.TypeByExtension only knows lowercase extensions, so an
	// uppercase attachment name must still resolve a content type.
	assert.Equal(t, "application/json", attachmentContentType("report.JSON", []byte(`{"a":1}`)))
	assert.Equal(t, "image/png", attachmentContentType("image.PNG", []byte("png-data")))
}

func TestThreadHeaders(t *testing.T) {
	t.Parallel()

	assert.Empty(t, threadHeaders("", []string{"a@example.com"}), "no reply without the answered Message-ID")
	assert.Empty(t, threadHeaders("bad\r\nBcc: x@example.com", nil), "an ID that could break the header is dropped")
	assert.Equal(t, "In-Reply-To: <b@example.com>\r\nReferences: <a@example.com> <b@example.com>\r\n",
		threadHeaders("b@example.com", []string{"a@example.com", "bad id", "b@example.com"}))

	// Long threads keep the first reference and the newest ones.
	var references []string
	for i := range 15 {
		references = append(references, fmt.Sprintf("r%d@example.com", i))
	}
	header := threadHeaders("new@example.com", references)
	assert.Contains(t, header, "References: <r0@example.com> <r7@example.com>")
	assert.Equal(t, maxReferences, strings.Count(header, "<")-1, "In-Reply-To plus the kept references")
}
