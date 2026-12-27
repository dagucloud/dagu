// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package writegate

import (
	"encoding/base64"
	"testing"

	cmnconfig "github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/unicode"
)

func TestClassify(t *testing.T) {
	t.Parallel()

	r := newRules(Policy{
		SignIn: []Rule{
			{Host: "login.example.com", Path: "/session", Secret: "PW"},
			{Host: "login.example.com", Path: "/file", Secret: "FILE"},
			{Host: "login.example.com", Path: "/blank", Secret: "BLANK"},
			{Host: "sso.example.com", Path: "/oauth/*"},
		},
		Writes:     []Rule{{Host: "app.example.com", Path: "/items/delete"}},
		NoiseHosts: []string{"*.stats.example.com"},
	}, map[string]string{"PW": "p@ss word", "FILE": "p@ss file\n", "BLANK": "\n"})
	cases := []struct {
		name  string
		req   request
		class string
		write bool
	}{
		{"read", request{Method: "GET", URL: "https://app.example.com/items"}, "", false},
		{"post", request{Method: "POST", URL: "https://app.example.com/items"}, ClassWrite, true},
		{"delete", request{Method: "DELETE", URL: "https://app.example.com/items/1"}, ClassWrite, true},
		{"declared read", request{Method: "GET", URL: "https://app.example.com/items/delete?id=1"}, ClassWrite, true},
		{"sign-in with its secret", request{Method: "POST", URL: "https://login.example.com/session", Body: []byte("pw=p%40ss+word")}, ClassSignIn, true},
		{"sign-in without it", request{Method: "POST", URL: "https://login.example.com/session", Body: []byte("pw=guess")}, ClassWrite, true},
		{"sign-in elsewhere", request{Method: "POST", URL: "https://login.example.com/profile", Body: []byte("pw=p@ss word")}, ClassWrite, true},
		{"sign-in without the line break of its secret", request{Method: "POST", URL: "https://login.example.com/file", Body: []byte("pw=p%40ss+file")}, ClassSignIn, true},
		{"sign-in with a blank secret", request{Method: "POST", URL: "https://login.example.com/blank", Body: []byte("pw=guess")}, ClassWrite, true},
		{"sign-in under a path", request{Method: "POST", URL: "https://sso.example.com/oauth/token"}, ClassSignIn, true},
		{"beacon", request{Method: "POST", URL: "https://app.example.com/log", ResourceType: "Ping"}, ClassNoise, true},
		{"report", request{Method: "POST", URL: "https://app.example.com/csp", ResourceType: "CSPViolationReport"}, ClassNoise, true},
		{"noise host", request{Method: "POST", URL: "https://eu.stats.example.com/collect"}, ClassNoise, true},
		// A page's analytics sent by script are noise, not the work's saves.
		{"site analytics", request{Method: "POST", URL: "https://app.example.com/cdn-cgi/rum", ResourceType: "XHR"}, ClassNoise, true},
		{"analytics host", request{Method: "POST", URL: "https://region1.google-analytics.com/g/collect?v=2", ResourceType: "Fetch"}, ClassNoise, true},
		{"error report", request{Method: "POST", URL: "https://o4507.ingest.us.sentry.io/api/12/envelope/", ResourceType: "Fetch"}, ClassNoise, true},
		// The analytics product's own pages save like any other site.
		{"analytics product", request{Method: "POST", URL: "https://analytics.google.com/analytics/web/save"}, ClassWrite, true},
		{"not the web", request{Method: "POST", URL: "chrome-extension://abc/x"}, "", false},
	}
	for _, tc := range cases {
		class, write := r.classify(tc.req, false)
		assert.Equal(t, tc.class, class, tc.name)
		assert.Equal(t, tc.write, write, tc.name)
	}
	class, write := r.classify(request{Method: "POST", URL: "https://app.example.com/items"}, true)
	assert.Equal(t, ClassPerson, class)
	assert.True(t, write)
}

// A write is foreign when a page's script sends it to a site no open page
// shows and no policy rule names.
func TestForeign(t *testing.T) {
	t.Parallel()

	r := newRules(Policy{
		SignIn: []Rule{{Host: "login.idp.example", Path: "/session"}},
		Writes: []Rule{{Host: "*.vendor.example", Path: "/items/delete"}},
	}, nil)
	sites := map[string]bool{siteOf("www.shop.co.jp"): true, siteOf("10.0.0.5"): true}
	cases := []struct {
		name    string
		req     request
		sites   map[string]bool
		foreign bool
	}{
		{"another site", request{Method: "POST", URL: "https://insight.ads.example/track", ResourceType: "Fetch"}, sites, true},
		{"the page's host", request{Method: "POST", URL: "https://www.shop.co.jp/cart", ResourceType: "XHR"}, sites, false},
		{"the page's site", request{Method: "POST", URL: "https://api.shop.co.jp/cart", ResourceType: "XHR"}, sites, false},
		{"another site under the suffix", request{Method: "POST", URL: "https://ads.co.jp/track", ResourceType: "XHR"}, sites, true},
		{"the page's address", request{Method: "POST", URL: "http://10.0.0.5:8080/save", ResourceType: "XHR"}, sites, false},
		{"another address", request{Method: "POST", URL: "http://10.0.0.6/save", ResourceType: "XHR"}, sites, true},
		{"a page load", request{Method: "POST", URL: "https://pay.example/checkout", ResourceType: "Document"}, sites, false},
		{"a host a writes rule names", request{Method: "POST", URL: "https://api.vendor.example/items", ResourceType: "Fetch"}, sites, false},
		{"a host a sign-in rule names", request{Method: "POST", URL: "https://login.idp.example/mfa", ResourceType: "Fetch"}, sites, false},
		{"no page open", request{Method: "POST", URL: "https://insight.ads.example/track", ResourceType: "Fetch"}, nil, false},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.foreign, r.foreign(tc.req, tc.sites), tc.name)
	}
}

// The writes of one kind sign alike however their values change between
// runs, and writes of other kinds sign apart. A body cut short signs by the
// keys it shows, nested ones too.
func TestSignatureStaysAcrossRuns(t *testing.T) {
	t.Parallel()

	r := newRules(Policy{}, nil)
	runs := [][]request{
		{
			{Method: "POST", URL: "https://app.example.com/api/companies/1234/deals/9b2f6c1e-7a3d-4e5f-8a9b-0c1d2e3f4a5b?_=1761460000&company_id=1234",
				ContentType: "application/json", Body: []byte(`{"company_id":1234,"issueDate":"2026-10-26","nonce":"a1b2","details":[{"amount":1000},{"amount":50}]}`)},
			{Method: "POST", URL: "https://app.example.com/Default.aspx?sid=4f2a9c", ContentType: "application/x-www-form-urlencoded",
				Body: []byte(`__EVENTTARGET=ctl00%24Save&__VIEWSTATE=abc123&rows%5B0%5D%5Bamount%5D=1`)},
			{Method: "POST", URL: "https://app.example.com/graphql", ContentType: "application/json",
				Body: []byte(`{"operationName":"CreateDeal","variables":{"input":{"ref":"Xk9fQ2LmPz"}}}`)},
			{Method: "PUT", URL: "https://app.example.com/api/r/MRCgAOBiKR/rows/fe2949", ContentType: "application/json",
				Body: []byte(`{"rows":{"YMDiNH":{"amount":1}}}`)},
			{Method: "POST", URL: "https://app.example.com/api/notes", ContentType: "application/json",
				Body: []byte(`{"note":{"title":"Q3","tags":["a"]},"text":"Long te`), BodyBytes: 1 << 20},
		},
		{
			{Method: "POST", URL: "https://app.example.com/api/companies/987/deals/1f0e2d3c-4b5a-6978-8a9b-abcdefabcdef?_=1761469999&company_id=987",
				ContentType: "application/json", Body: []byte(`{"company_id":987,"issueDate":"2026-10-27","nonce":"ffee","details":[{"amount":7}]}`)},
			{Method: "POST", URL: "https://app.example.com/Default.aspx?sid=0b1c2d", ContentType: "application/x-www-form-urlencoded",
				Body: []byte(`__EVENTTARGET=ctl00%24Save&__VIEWSTATE=zzz999&rows%5B3%5D%5Bamount%5D=9`)},
			{Method: "POST", URL: "https://app.example.com/graphql", ContentType: "application/json",
				Body: []byte(`{"operationName":"CreateDeal","variables":{"input":{"ref":"Qr7tUv0WxY"}}}`)},
			{Method: "PUT", URL: "https://app.example.com/api/r/bHLLPDa9il/rows/7d4527", ContentType: "application/json",
				Body: []byte(`{"rows":{"Z5Igg4":{"amount":2}}}`)},
			{Method: "POST", URL: "https://app.example.com/api/notes", ContentType: "application/json",
				Body: []byte(`{"note":{"title":"Q4 plan","tags":["b","c"]},"text":"Other te`), BodyBytes: 1 << 20},
		},
	}
	sign := func(reqs []request) []string {
		var out []string
		for _, req := range reqs {
			out = append(out, r.describe(req).Signature)
		}
		return out
	}
	first := sign(runs[0])
	assert.Equal(t, first, sign(runs[1]))
	assert.Equal(t, []string{
		"POST https://app.example.com/api/companies/{n}/deals/{id}?_&company_id {company_id,details[].amount,issueDate,nonce}",
		"POST https://app.example.com/Default.aspx?sid {__EVENTTARGET,__VIEWSTATE,rows[][amount]} __EVENTTARGET=ctl00$Save",
		"POST https://app.example.com/graphql? {operationName,variables.input.ref} operationName=CreateDeal",
		"PUT https://app.example.com/api/r/{id}/rows/{id}? {rows.{key}.amount}",
		"POST https://app.example.com/api/notes? {note,tags,text,title}",
	}, first)

	other := r.describe(request{Method: "POST", URL: "https://app.example.com/graphql", ContentType: "application/json",
		Body: []byte(`{"operationName":"DeleteDeal","variables":{"input":{"ref":"x"}}}`)}).Signature
	assert.NotEqual(t, first[2], other)
}

func TestDescribeHidesSensitiveValues(t *testing.T) {
	t.Parallel()

	r := newRules(Policy{}, map[string]string{"KEY": "sk-live-42", "FILE": "p@ss file\n"})
	cases := []struct {
		name, contentType, body, url, keeps, hides string
	}{
		{"json", "application/json", `{"user":"a","password":"hunter2","otp":123456,"note":"sk-live-42"}`, "https://x/y", `"user":"a"`, "hunter2"},
		{"json otp", "application/json", `{"user":"a","otp":123456}`, "https://x/y", `"user":"a"`, "123456"},
		{"form", "application/x-www-form-urlencoded", "user=a&csrf_token=abc&pin=0000", "https://x/y", "user=a", "abc"},
		{"form pin", "application/x-www-form-urlencoded", "user=a&pin=0000", "https://x/y", "user=a", "0000"},
		{"multipart", "multipart/form-data; boundary=B", "--B\r\nContent-Disposition: form-data; name=\"title\"\r\n\r\nhello\r\n--B\r\nContent-Disposition: form-data; name=\"authenticity_token\"\r\n\r\nzzz\r\n--B--\r\n", "https://x/y", "hello", "zzz"},
		{"cut json", "application/json", `{"user":"a","password":"hunt`, "https://x/y", `"user":"a"`, "hunt"},
		{"nested json object", "application/json", `{"auth":{"user":"a","password":"hunter2"}}`, "https://x/y", `"user":"a"`, "hunter2"},
		{"nested json first key", "application/json", `{"auth":{"password":"hunter2"},"user":"a"}`, "https://x/y", `"user":"a"`, "hunter2"},
		{"nested json spaced", "application/json", `{"auth": {"password": "hunter2", "user": "a"}}`, "https://x/y", `"user": "a"`, "hunter2"},
		{"nested json array", "application/json", `{"items":[{"user":"a","token":"secret-jwt","otp":123456}]}`, "https://x/y", `"user":"a"`, "secret-jwt"},
		{"nested json array otp", "application/json", `{"items":[{"user":"a","token":"secret-jwt","otp":123456}]}`, "https://x/y", `"user":"a"`, "123456"},
		{"sensitive json object value", "application/json", `{"user":"a","token":{"access":"abc-secret","refresh":"xyz-secret"}}`, "https://x/y", `"user":"a"`, "xyz-secret"},
		{"cut nested json", "application/json", `{"auth":{"user":"a","password":"hunt`, "https://x/y", `"user":"a"`, "hunt"},
		{"stray quote in json", "application/json", `{"user":"a","note":ab"c, "password":"hunter2"}`, "https://x/y", `"user":"a"`, "hunter2"},
		{"query", "", "", "https://x/y?user=a&access_token=abc", "user=a", "abc"},
		{"query malformed escape", "", "", "https://x/y?user=a&access_token=secret-tok&bad=%ZZ", "user=a", "secret-tok"},
		{"url userinfo", "", "", "https://alice:hunter2@x/y?user=a", "user=a", "hunter2"},
		{"url userinfo username", "", "", "https://alice:hunter2@x/y?user=a", "user=a", "alice"},
		{"form malformed key escape", "application/x-www-form-urlencoded", "user=a&password%ZZ=hunter2", "https://x/y", "user=a", "hunter2"},
		{"secret", "text/plain", "key is sk-live-42", "https://x/y?k=sk-live-42", "key is", "sk-live-42"},
		{"encoded secret without its line break", "application/x-www-form-urlencoded", "user=a&note=p%40ss+file", "https://x/y", "user=a", "p%40ss"},
	}
	for _, tc := range cases {
		d := r.describe(request{Method: "POST", URL: tc.url, ContentType: tc.contentType, Body: []byte(tc.body), BodyBytes: int64(len(tc.body))})
		assert.Contains(t, d.URL+" "+d.Body, tc.keeps, tc.name)
		assert.NotContains(t, d.URL+" "+d.Body, tc.hides, tc.name)
	}

	// An unparseable URL still masks configured secrets in Signature as well as URL.
	bad := r.describe(request{Method: "POST", URL: "https://x/y?k=sk-live-42\x7f"})
	assert.NotContains(t, bad.URL, "sk-live-42")
	assert.NotContains(t, bad.Signature, "sk-live-42")
}

// An answer the browser hands over as bytes reads as text in the charset
// its content type names, as a site in Shift_JIS sends it, with sensitive
// values still hidden, also a secret sent in another charset than the one
// named. An answer handed over as text is text already.
func TestDescribeResponseReadsItsCharset(t *testing.T) {
	t.Parallel()

	r := newRules(Policy{}, map[string]string{"NOTE": "café", "WORD": "入札秘密"})
	bytesIn := func(t *testing.T, enc encoding.Encoding, text string) string {
		t.Helper()
		data, err := enc.NewEncoder().String(text)
		require.NoError(t, err)
		return base64.StdEncoding.EncodeToString([]byte(data))
	}
	for name, tc := range map[string]struct {
		body          string
		base64Encoded bool
		contentType   string
		keeps, hides  string
	}{
		"shift_jis":                 {bytesIn(t, japanese.ShiftJIS, "<p>入札予定</p>"), true, "text/html;charset=Windows-31J", "<p>入札予定</p>", ""},
		"euc-jp json":               {bytesIn(t, japanese.EUCJP, `{"件名":"入札","password":"hunter2"}`), true, "application/json; charset=EUC-JP", `"件名":"入札"`, "hunter2"},
		"utf-8":                     {bytesIn(t, unicode.UTF8, "<p>入札</p>"), true, "text/html; charset=utf-8", "<p>入札</p>", ""},
		"no charset":                {bytesIn(t, unicode.UTF8, `{"ok":"入札"}`), true, "application/json", `{"ok":"入札"}`, ""},
		"text already":              {"<p>入札</p>", false, "text/html; charset=Shift_JIS", "<p>入札</p>", ""},
		"shift_jis secret":          {bytesIn(t, japanese.ShiftJIS, "<p>合言葉は入札秘密</p>"), true, "text/html; charset=Shift_JIS", "<p>合言葉は", "入札秘密"},
		"secret in another charset": {bytesIn(t, unicode.UTF8, `{"note":"café"}`), true, "text/plain; charset=windows-1252", `{"note":`, "caf"},
	} {
		got := r.describeResponse(tc.body, tc.base64Encoded, tc.contentType)
		assert.Contains(t, got, tc.keeps, name)
		if tc.hides != "" {
			assert.NotContains(t, got, tc.hides, name)
		}
	}
}

func TestStricter(t *testing.T) {
	t.Parallel()

	assert.Equal(t, ModeRehearse, Stricter(ModeOff, ModeRehearse))
	assert.Equal(t, ModeRehearse, Stricter(ModeRehearse, ModeOff))
	assert.Equal(t, ModeOff, Stricter(ModeOff, ModeOff))
	assert.Equal(t, ModeRecord, Stricter(ModeOff, ModeRecord))
	assert.Equal(t, ModeRehearse, Stricter(ModeRecord, ModeRehearse))
	assert.Equal(t, ModeAsk, Stricter(ModeAsk, ModeRecord))
	assert.Equal(t, ModeRehearse, Stricter(ModeAsk, ModeRehearse))
	_, err := ParseMode("loose")
	assert.Error(t, err)
}

// A declared write needs no secret; one naming a secret is refused, since
// it would never match.
func TestPolicyRefusesASecretOnAWrite(t *testing.T) {
	t.Parallel()

	assert.NoError(t, Policy{SignIn: []Rule{{Host: "login.example.com", Secret: "PW"}}}.Validate())
	err := Policy{Writes: []Rule{{Host: "app.example.com", Path: "/delete", Secret: "PW"}}}.Validate()
	assert.ErrorContains(t, err, "only sign_in rules take one")
}

// The host config takes exactly the modes the gate has.
func TestModesMatchTheHostConfig(t *testing.T) {
	t.Parallel()

	for _, mode := range cmnconfig.BrowserWriteGateModes {
		_, err := ParseMode(mode)
		assert.NoError(t, err, mode)
	}
	assert.ElementsMatch(t, []string{ModeOff, ModeRecord, ModeAsk, ModeRehearse}, cmnconfig.BrowserWriteGateModes)
}
