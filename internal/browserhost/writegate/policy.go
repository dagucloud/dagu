// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package writegate

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"mime"
	"mime/multipart"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/dagucloud/dagu/v3/internal/cmn/hostpattern"
	"github.com/dagucloud/dagu/v3/internal/cmn/masking"
	"golang.org/x/net/publicsuffix"
	"golang.org/x/text/encoding/htmlindex"
)

// Resource types, as DevTools names them, of requests that are not the
// page's own work.
const (
	resourcePing      = "Ping"
	resourceCSPReport = "CSPViolationReport"
	resourceDocument  = "Document"
)

// telemetry are endpoints that only collect a page's analytics or error
// reports, which a page sends by itself without anyone saving anything.
var telemetry = []Rule{
	{Host: hostpattern.Any, Path: "/cdn-cgi/rum"}, // Cloudflare Web Analytics, on the site's own host
	{Host: "*.google-analytics.com"},
	{Host: "*.analytics.google.com"},
	{Host: "*.clarity.ms"},
	{Host: "*.nr-data.net"},
	{Host: "*.ingest.sentry.io"},
	{Host: "*.ingest.us.sentry.io"},
	{Host: "*.ingest.de.sentry.io"},
}

// hidden replaces a sensitive value.
const hidden = masking.DefaultMaskString

// request is what the gate knows of a paused request.
type request struct {
	Method       string
	URL          string
	ResourceType string
	ContentType  string
	// Body is the start of the body; BodyBytes is its whole size, which is
	// larger when the body was cut.
	Body      []byte
	BodyBytes int64
}

// complete reports whether Body is the whole body.
func (r request) complete() bool { return int64(len(r.Body)) >= r.BodyBytes }

// rules is a policy ready to classify requests, with the values of the
// secrets its sign-in rules name.
type rules struct {
	policy  Policy
	secrets map[string]string
	masker  *masking.Masker
}

func newRules(policy Policy, secrets map[string]string) *rules {
	var entries []string
	for name, value := range secrets {
		for _, form := range encodings(value) {
			entries = append(entries, name+"="+form)
		}
	}
	return &rules{policy: policy, secrets: secrets, masker: masking.NewMasker(masking.SourcedEnvVars{Secrets: entries})}
}

// encodings returns value as it is and as a form, a URL, or JSON encodes it.
// It leaves out the line breaks at the end of value, which a page can drop, and
// returns nothing for a value with nothing else.
func encodings(value string) []string {
	value = strings.TrimRight(value, "\r\n")
	if value == "" {
		return nil
	}
	quoted, _ := json.Marshal(value)
	return []string{value, url.QueryEscape(value), url.PathEscape(value), string(quoted[1 : len(quoted)-1])}
}

// classify returns the class of a request and whether it is a write at
// all. A request that only reads has no class.
func (r *rules) classify(req request, person bool) (string, bool) {
	u, err := url.Parse(req.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return "", false
	}
	if !IsWrite(req.Method) && !matchAny(r.policy.Writes, u, req, nil) {
		return "", false
	}
	switch {
	case person:
		return ClassPerson, true
	case IsWrite(req.Method) && matchAny(r.policy.SignIn, u, req, r.secrets):
		return ClassSignIn, true
	case req.ResourceType == resourcePing || req.ResourceType == resourceCSPReport ||
		hostpattern.MatchAny(u.Hostname(), r.policy.NoiseHosts) || matchAny(telemetry, u, req, nil):
		return ClassNoise, true
	}
	return ClassWrite, true
}

// foreign reports whether a write of the work is one a page sends by
// itself to another site, as an ad or a measuring script does: it loads no
// document, its host is on none of sites, the sites of the open pages, and
// no rule of the policy names its host. With no page open, no write is
// foreign.
func (r *rules) foreign(req request, sites map[string]bool) bool {
	u, err := url.Parse(req.URL)
	if err != nil || req.ResourceType == resourceDocument || len(sites) == 0 || sites[siteOf(u.Hostname())] {
		return false
	}
	for _, rule := range slices.Concat(r.policy.SignIn, r.policy.Writes) {
		if hostpattern.Match(u.Hostname(), rule.Host) {
			return false
		}
	}
	return true
}

// siteOf returns the site of host: its registrable domain, such as
// example.co.jp for app.example.co.jp, or the host itself when it has
// none, as an IP address or a single name.
func siteOf(host string) string {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if net.ParseIP(host) != nil {
		return host
	}
	if site, err := publicsuffix.EffectiveTLDPlusOne(host); err == nil {
		return site
	}
	return host
}

// matchAny reports whether a rule matches the request. A rule naming a
// secret matches only a request whose body carries the secret's value.
func matchAny(list []Rule, u *url.URL, req request, secrets map[string]string) bool {
	for _, rule := range list {
		if !hostpattern.Match(u.Hostname(), rule.Host) || !pathMatches(u.Path, rule.Path) {
			continue
		}
		if rule.Secret == "" || carries(req.Body, secrets[rule.Secret]) {
			return true
		}
	}
	return false
}

func pathMatches(path, pattern string) bool {
	if prefix, ok := strings.CutSuffix(pattern, "*"); ok {
		return strings.HasPrefix(path, prefix)
	}
	return pattern == "" || path == pattern
}

// carries reports whether body holds value as a form, a URL, or JSON
// would encode it.
func carries(body []byte, value string) bool {
	for _, form := range encodings(value) {
		if bytes.Contains(body, []byte(form)) {
			return true
		}
	}
	return false
}

// description is what an event reports of a write.
type description struct {
	// URL and Body hide sensitive values.
	URL       string
	Body      string
	Fields    []string
	Signature string
}

// describe returns what an event reports of a write.
func (r *rules) describe(req request) description {
	address := r.maskURL(req.URL)
	u, err := url.Parse(req.URL)
	if err != nil {
		return description{URL: address, Signature: req.Method + " " + address}
	}
	fields, discriminators := bodyFields(req.ContentType, req.Body, req.complete())
	return description{
		URL:       address,
		Body:      r.masker.MaskString(strings.ToValidUTF8(string(maskBody(req.ContentType, req.Body)), "\uFFFD")),
		Fields:    fields,
		Signature: signature(req.Method, u, fields, discriminators),
	}
}

// describeResponse returns the start of an answer's body as text, with
// sensitive values hidden.
func (r *rules) describeResponse(body string, base64Encoded bool, contentType string) string {
	data := []byte(body)
	if base64Encoded {
		// A cut body ends inside a group of four.
		data, _ = base64.StdEncoding.DecodeString(body[:len(body)/4*4])
		// A secret sent in another charset than the one named is hidden as
		// it was sent, before decoding changes its bytes.
		data = decodeCharset(contentType, []byte(r.masker.MaskString(string(data))))
	}
	return r.masker.MaskString(strings.ToValidUTF8(string(maskBody(contentType, data)), "\uFFFD"))
}

// decodeCharset decodes data from the charset contentType names, such as
// Shift_JIS, into UTF-8. Data whose charset is not named or not known is
// returned as it is.
func decodeCharset(contentType string, data []byte) []byte {
	_, params, err := mime.ParseMediaType(contentType)
	if err != nil || params["charset"] == "" {
		return data
	}
	charset, err := htmlindex.Get(params["charset"])
	if err != nil {
		return data
	}
	decoded, err := charset.NewDecoder().Bytes(data)
	if err != nil {
		return data
	}
	return decoded
}

// sensitiveWords are the words of a field name whose value is always
// hidden.
var sensitiveWords = map[string]bool{
	"password": true, "passwd": true, "pass": true, "pwd": true, "pin": true, "otp": true, "totp": true,
	"mfa": true, "token": true, "csrf": true, "xsrf": true, "secret": true, "cvc": true, "cvv": true,
	"viewstate": true, "eventvalidation": true, "viewstategenerator": true,
}

// sensitiveField reports whether a field's value is hidden: its name holds
// a sensitive word, split at punctuation and at a change of case.
func sensitiveField(name string) bool {
	lower := strings.ToLower(name)
	for _, word := range []string{"password", "token", "secret", "csrf", "viewstate"} {
		if strings.Contains(lower, word) {
			return true
		}
	}
	var word []rune
	flush := func() bool {
		hit := sensitiveWords[strings.ToLower(string(word))]
		word = word[:0]
		return hit
	}
	prev := rune(0)
	for _, c := range name {
		switch {
		case !unicode.IsLetter(c) && !unicode.IsDigit(c):
			if flush() {
				return true
			}
		case unicode.IsUpper(c) && unicode.IsLower(prev):
			if flush() {
				return true
			}
			word = append(word, c)
		default:
			word = append(word, c)
		}
		prev = c
	}
	return flush()
}

// maskURL returns an address without its credentials, with the values of
// its sensitive query fields and of the secrets hidden. An address that
// does not parse has only the secrets hidden.
func (r *rules) maskURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return r.masker.MaskString(raw)
	}
	// Credentials are dropped rather than masked, as a URL would print the
	// mask escaped.
	u.User = nil
	u.RawQuery = string(maskFormEncoded([]byte(u.RawQuery)))
	return r.masker.MaskString(u.String())
}

// maskFormEncoded hides the values of the sensitive fields of form-encoded
// text. A name that does not decode is judged as written.
func maskFormEncoded(body []byte) []byte {
	return formPair.ReplaceAllFunc(body, func(m []byte) []byte {
		parts := formPair.FindSubmatch(m)
		name, err := url.QueryUnescape(string(parts[2]))
		if err != nil {
			name = string(parts[2])
		}
		if !sensitiveField(name) {
			return m
		}
		return slices.Concat(parts[1], parts[2], []byte("="+hidden))
	})
}

var (
	formPair      = regexp.MustCompile(`(^|&)([^=&]*)=([^&]*)`)
	multipartPart = regexp.MustCompile(`(?s)(name="([^"]*)"[^\r\n]*\r\n(?:[^\r\n]+\r\n)*\r\n)(.*?)(\r\n--|$)`)
)

// maskBody hides the values of a body's sensitive fields. It works on the
// text, so a body cut short is masked too.
func maskBody(contentType string, body []byte) []byte {
	mediaType, _, _ := mime.ParseMediaType(contentType)
	switch {
	case strings.HasPrefix(mediaType, "multipart/"):
		return multipartPart.ReplaceAllFunc(body, func(m []byte) []byte {
			parts := multipartPart.FindSubmatch(m)
			if !sensitiveField(string(parts[2])) {
				return m
			}
			return slices.Concat(parts[1], []byte(hidden), parts[4])
		})
	case mediaType == "application/x-www-form-urlencoded":
		return maskFormEncoded(body)
	}
	trimmed := bytes.TrimSpace(body)
	if strings.Contains(mediaType, "json") || len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[') {
		return maskJSON(body)
	}
	return body
}

// maskJSON hides the values of a JSON text's sensitive keys. From a stray
// quote on, the text's strings cannot be told apart, so the rest is hidden.
func maskJSON(body []byte) []byte {
	out := make([]byte, 0, len(body))
	s := newJSONScanner(body)
	shown := 0
	for s.next() {
		if !sensitiveField(s.key) || s.pos == len(body) {
			continue
		}
		out = append(out, body[shown:s.pos]...)
		out = append(out, `"`+hidden+`"`...)
		s.skipValue()
		shown = s.pos
	}
	out = append(out, body[shown:s.pos]...)
	if s.pos < len(body) {
		out = append(out, hidden...)
	}
	return out
}

// scanJSONKeys returns the keys of a JSON text as they appear, up to a
// stray quote.
func scanJSONKeys(body []byte) []string {
	var keys []string
	s := newJSONScanner(body)
	for s.next() {
		keys = append(keys, s.key)
	}
	return keys
}

// jsonScanner walks the keys of a JSON text, or of its start when the text
// is cut. A string begins only where JSON lets one: at the start, or after
// '{', '[', ',' or ':'. A quote anywhere else is stray. Reading it as the
// start of a string would pair it with the next key's opening quote and
// leave that key's value unread, so the walk stops there.
type jsonScanner struct {
	data []byte
	// pos is the offset of the next byte to read; after next, of the key's
	// value.
	pos int
	key string
	// canOpen reports whether a string can begin at the next byte that is
	// not space.
	canOpen bool
}

func newJSONScanner(data []byte) *jsonScanner {
	return &jsonScanner{data: data, canOpen: true}
}

// next moves to the value of the next key and reports whether there is
// one. It reports false at the end of the text, or with pos at a stray
// quote.
func (s *jsonScanner) next() bool {
	for s.pos < len(s.data) {
		switch c := s.data[s.pos]; {
		case c == '"':
			if !s.canOpen {
				return false
			}
			end := scanJSONString(s.data, s.pos)
			colon := skipJSONSpace(s.data, end)
			if colon < len(s.data) && s.data[colon] == ':' {
				s.key = decodeJSONString(s.data[s.pos:end])
				s.pos = skipJSONSpace(s.data, colon+1)
				return true
			}
			s.pos, s.canOpen = end, false
		case isJSONSpace(c):
			s.pos++
		default:
			s.canOpen = c == '{' || c == '[' || c == ',' || c == ':'
			s.pos++
		}
	}
	return false
}

// skipValue moves past the value of the current key.
func (s *jsonScanner) skipValue() {
	s.pos, s.canOpen = skipJSONValue(s.data, s.pos), false
}

// scanJSONString returns the offset just past the string that starts at
// start, or the end of b when the string is cut.
func scanJSONString(b []byte, start int) int {
	for i := start + 1; i < len(b); i++ {
		if b[i] == '\\' {
			i++
			continue
		}
		if b[i] == '"' {
			return i + 1
		}
	}
	return len(b)
}

func isJSONSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n'
}

func skipJSONSpace(b []byte, i int) int {
	for i < len(b) && isJSONSpace(b[i]) {
		i++
	}
	return i
}

// skipJSONValue returns the offset just past the value that starts at
// start, or the end of b when the value is cut.
func skipJSONValue(b []byte, start int) int {
	if start >= len(b) {
		return start
	}
	switch b[start] {
	case '"':
		return scanJSONString(b, start)
	case '{', '[':
		depth := 0
		for i := start; i < len(b); {
			switch b[i] {
			case '"':
				i = scanJSONString(b, i)
			case '{', '[':
				depth++
				i++
			case '}', ']':
				depth--
				i++
				if depth == 0 {
					return i
				}
			default:
				i++
			}
		}
		return len(b)
	default:
		i := start
		for i < len(b) && b[i] != ',' && b[i] != '}' && b[i] != ']' && !isJSONSpace(b[i]) {
			i++
		}
		return i
	}
}

// decodeJSONString returns the text of a quoted JSON string, or the bytes
// between its quotes when it is not valid JSON.
func decodeJSONString(quoted []byte) string {
	var s string
	if json.Unmarshal(quoted, &s) != nil {
		return string(quoted[1 : len(quoted)-1])
	}
	return s
}

// Discriminators: fields whose value, not only their name, tells one kind
// of write from another.
const (
	eventTargetField   = "__EVENTTARGET"
	operationNameField = "operationName"
)

// bodyFields returns the sorted names of a body's fields, and the values of
// the fields that tell writes apart. complete reports whether body is the
// whole body; the fields of a cut JSON body are its keys as they appear.
func bodyFields(contentType string, body []byte, complete bool) ([]string, []string) {
	names := map[string]bool{}
	var discriminators []string
	mediaType, params, _ := mime.ParseMediaType(contentType)
	switch {
	case strings.HasPrefix(mediaType, "multipart/"):
		reader := multipart.NewReader(bytes.NewReader(body), params["boundary"])
		for {
			part, err := reader.NextPart()
			if err != nil {
				break
			}
			name := templateName(part.FormName())
			if part.FileName() != "" {
				name += "(file)"
			}
			names[name] = true
		}
	case mediaType == "application/x-www-form-urlencoded":
		values, _ := url.ParseQuery(string(body))
		for name := range values {
			names[templateName(name)] = true
		}
		if target := values.Get(eventTargetField); target != "" {
			discriminators = append(discriminators, eventTargetField+"="+target)
		}
	default:
		trimmed := bytes.TrimSpace(body)
		if !strings.Contains(mediaType, "json") && (len(trimmed) == 0 || trimmed[0] != '{' && trimmed[0] != '[') {
			break
		}
		var value any
		if complete && json.Unmarshal(body, &value) == nil {
			flattenJSON("", value, names)
			if object, ok := value.(map[string]any); ok {
				if op, ok := object[operationNameField].(string); ok && op != "" {
					discriminators = append(discriminators, operationNameField+"="+op)
				}
			}
			break
		}
		for _, key := range scanJSONKeys(body) {
			names[templateKey(key)] = true
		}
	}
	return sortedKeys(names), discriminators
}

func flattenJSON(prefix string, value any, names map[string]bool) {
	switch v := value.(type) {
	case map[string]any:
		for key, child := range v {
			path := templateKey(key)
			if prefix != "" {
				path = prefix + "." + path
			}
			flattenJSON(path, child, names)
		}
	case []any:
		for _, child := range v {
			flattenJSON(prefix+"[]", child, names)
		}
	default:
		if prefix != "" {
			names[prefix] = true
		}
	}
}

// signature identifies a kind of write: its method, origin, templated
// path, the names of its query and body fields, and its discriminators.
func signature(method string, u *url.URL, fields, discriminators []string) string {
	query := map[string]bool{}
	for name := range u.Query() {
		query[templateName(name)] = true
	}
	var b strings.Builder
	b.WriteString(method + " " + u.Scheme + "://" + u.Host + templatePath(u.EscapedPath()))
	b.WriteString("?" + strings.Join(sortedKeys(query), "&"))
	b.WriteString(" {" + strings.Join(fields, ",") + "}")
	for _, d := range discriminators {
		b.WriteString(" " + d)
	}
	return b.String()
}

var (
	numberSegment = regexp.MustCompile(`^\d+$`)
	uuidSegment   = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	hexSegment    = regexp.MustCompile(`^[0-9a-fA-F]{8,}$`)
	tokenSegment  = regexp.MustCompile(`^[A-Za-z0-9]{6,}$`)
	indexInName   = regexp.MustCompile(`\[\d+\]`)
)

// templatePath replaces the path segments that change between writes of
// one kind: numbers with {n}, and identifiers with {id}.
func templatePath(path string) string {
	segments := strings.Split(path, "/")
	for i, segment := range segments {
		switch {
		case numberSegment.MatchString(segment):
			segments[i] = "{n}"
		case identifier(segment):
			segments[i] = "{id}"
		}
	}
	return strings.Join(segments, "/")
}

// identifier reports whether a segment looks generated: a UUID, a long hex
// string, or a run of letters and digits that holds several digits among
// its letters, or mixes case other than as words in camel case do.
func identifier(segment string) bool {
	if uuidSegment.MatchString(segment) || hexSegment.MatchString(segment) {
		return true
	}
	if !tokenSegment.MatchString(segment) {
		return false
	}
	digits := 0
	var upper, lower bool
	for _, c := range segment {
		switch {
		case unicode.IsDigit(c):
			digits++
		case unicode.IsUpper(c):
			upper = true
		default:
			lower = true
		}
	}
	letters := upper || lower
	return digits >= 2 && letters || upper && lower && !camelCase.MatchString(segment)
}

// camelCase matches words joined in camel case, such as accountItemId.
var camelCase = regexp.MustCompile(`^[A-Za-z][a-z]+(?:[A-Z][a-z]+)*[A-Z]?$`)

// templateName replaces the indexes of a form field's name, as in
// rows[3][amount].
func templateName(name string) string { return indexInName.ReplaceAllString(name, "[]") }

// templateKey replaces a JSON key that is an identifier or a number.
func templateKey(key string) string {
	if numberSegment.MatchString(key) || identifier(key) {
		return "{key}"
	}
	return key
}

func sortedKeys(set map[string]bool) []string {
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}
