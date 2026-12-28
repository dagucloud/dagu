// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package masking

import (
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestMasker_MaskString(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		sources  SourcedEnvVars
		input    string
		expected string
	}{
		{
			name: "single value",
			sources: SourcedEnvVars{
				Secrets: []string{"API_KEY=secret123"},
			},
			input:    "The API key is secret123",
			expected: "The API key is *******",
		},
		{
			name: "multiple values",
			sources: SourcedEnvVars{
				Secrets: []string{
					"API_KEY=secret123",
					"PASSWORD=pass456",
				},
			},
			input:    "Key: secret123, Pass: pass456",
			expected: "Key: *******, Pass: *******",
		},
		{
			name: "overlapping values",
			sources: SourcedEnvVars{
				Secrets: []string{"SHORT=abc", "LONG=abcdef"},
			},
			input:    "Value: abcdef",
			expected: "Value: *******",
		},
		{
			name: "values overlapping at different offsets",
			sources: SourcedEnvVars{
				Secrets: []string{"USER_PASS=x-t", "TOKEN=token-password"},
			},
			input:    "x-token-password",
			expected: "*******",
		},
		{
			name: "shorter value starting first",
			sources: SourcedEnvVars{
				Secrets: []string{"OLD=db-pass", "NEW=pass-2026-rotated"},
			},
			input:    "PGPASSWORD=db-pass-2026-rotated psql",
			expected: "PGPASSWORD=******* psql",
		},
		{
			name: "values that only touch",
			sources: SourcedEnvVars{
				Secrets: []string{"A=abc", "B=def"},
			},
			input:    "abcdef",
			expected: "**************",
		},
		{
			name: "no match",
			sources: SourcedEnvVars{
				Secrets: []string{"API_KEY=secret123"},
			},
			input:    "This has no secrets",
			expected: "This has no secrets",
		},
		{
			name: "empty secret value does not mask everything",
			sources: SourcedEnvVars{
				Secrets: []string{
					"EMPTY_SECRET=",
					"REAL_SECRET=actual_value",
				},
			},
			input:    "Testing empty secrets with actual_value here",
			expected: "Testing empty secrets with ******* here",
		},
		{
			name: "only empty secrets",
			sources: SourcedEnvVars{
				Secrets: []string{"EMPTY1=", "EMPTY2="},
			},
			input:    "This should not be masked at all",
			expected: "This should not be masked at all",
		},
		{
			name: "plain secret in JSON text",
			sources: SourcedEnvVars{
				Secrets: []string{"API_KEY=secret123"},
			},
			input:    `{"key":"secret123"}`,
			expected: `{"key":"*******"}`,
		},
		{
			name: "quoted secret escaped in JSON text",
			sources: SourcedEnvVars{
				Secrets: []string{`API_KEY=secret-"quoted"-value`},
			},
			input:    `{"error":"bad key secret-\"quoted\"-value"} secret-"quoted"-value`,
			expected: `{"error":"bad key *******"} *******`,
		},
		{
			name: "backslash secret escaped in JSON text",
			sources: SourcedEnvVars{
				Secrets: []string{`PATH_SECRET=C:\secret\dir`},
			},
			input:    `{"path":"C:\\secret\\dir"}`,
			expected: `{"path":"*******"}`,
		},
		{
			name: "newline secret escaped in JSON text",
			sources: SourcedEnvVars{
				Secrets: []string{"PEM=line one\nline two"},
			},
			input:    `{"pem":"line one\nline two"}`,
			expected: `{"pem":"*******"}`,
		},
		// Editors end a file with a line break, and $(...) in a shell drops it.
		{
			name: "secret with a line break at its end",
			sources: SourcedEnvVars{
				Secrets: []string{"TOKEN=secret123\n", "DOS=secret456\r\n"},
			},
			input:    "a secret123 b\nsecret123\n" + `{"t":"secret123","whole":"secret123\n"}` + "\nsecret456;\r\n",
			expected: "a ******* b\n*******\n" + `{"t":"*******","whole":"*******\n"}` + "\n*******;\r\n",
		},
		{
			name: "secret of line breaks only",
			sources: SourcedEnvVars{
				Secrets: []string{"BLANK=\r\n\n"},
			},
			input:    "one\r\n\ntwo\n",
			expected: "one\r\n\ntwo\n",
		},
		{
			name: "non-ASCII secret as unicode escapes",
			sources: SourcedEnvVars{
				Secrets: []string{"TOKEN=héllo🔑"},
			},
			input:    `{"literal":"héllo🔑","ascii":"h\u00e9llo\ud83d\udd11"}`,
			expected: `{"literal":"*******","ascii":"*******"}`,
		},
		{
			name: "HTML characters as unicode escapes",
			sources: SourcedEnvVars{
				Secrets: []string{"TOKEN=a<b&c>"},
			},
			input:    `{"literal":"a<b&c>","go":"a\u003cb\u0026c\u003e"}`,
			expected: `{"literal":"*******","go":"*******"}`,
		},
		{
			name: "non-ASCII and HTML characters as unicode escapes",
			sources: SourcedEnvVars{
				Secrets: []string{"TOKEN=héllo<🔑>"},
			},
			input:    `{"ascii_html":"h\u00e9llo\u003c\ud83d\udd11\u003e","html":"héllo\u003c🔑\u003e","ascii":"h\u00e9llo<\ud83d\udd11>"}`,
			expected: `{"ascii_html":"*******","html":"*******","ascii":"*******"}`,
		},
		// Dagu quotes the value of a double-quoted reference this way, as in
		// the params of a child run.
		{
			name: "secret as a quoted Go string",
			sources: SourcedEnvVars{
				Secrets: []string{"TOKEN=hé\u00a0llo\x1b\u3000\v"},
			},
			input:    `PW="hé\u00a0llo\x1b\u3000\v" NEXT="1"`,
			expected: `PW="*******" NEXT="1"`,
		},
		{
			name: "secret that ends in a backslash as a quoted param",
			sources: SourcedEnvVars{
				Secrets: []string{`TOKEN=a"b\`},
			},
			input:    `PW="a\"b\x5c" NEXT="1"`,
			expected: `PW="*******" NEXT="1"`,
		},
		// The output of dag.enqueue holds the params of the child as JSON.
		{
			name: "secrets in quoted params inside JSON text",
			sources: SourcedEnvVars{
				Secrets: []string{`ONE=a"b\c<é`, `TWO=d"e\`},
			},
			input:    `{"params":"A=\"a\\\"b\\\\c<é\" B=\"d\\\"e\\x5c\""} {"html":"a\\\"b\\\\c\u003cé"}`,
			expected: `{"params":"A=\"*******\" B=\"*******\""} {"html":"*******"}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			m := NewMasker(tt.sources)
			output := m.MaskString(tt.input)

			assert.Equal(t, tt.expected, output)
		})
	}
}

// A pattern match and a value that overlap are masked as one span.
// Matches finds a value in each spelling that MaskString masks, a value that
// equals the mask included, and nothing else.
func TestMasker_Matches(t *testing.T) {
	t.Parallel()

	m := NewValueMasker([]string{`s3cr3t/"v"`, DefaultMaskString})
	assert.True(t, m.Matches(`token s3cr3t/"v" here`))
	assert.True(t, m.Matches(`{"token":"s3cr3t/\"v\""}`), "a JSON spelling")
	assert.True(t, m.Matches("x"+DefaultMaskString+"y"), "a value equal to the mask")
	assert.False(t, m.Matches("plain text"))
	assert.False(t, NewValueMasker(nil).Matches("anything"))
}

func TestMasker_Ranges(t *testing.T) {
	t.Parallel()

	m := NewValueMasker([]string{"abc", "cde", `q"`})
	assert.Equal(t, [][2]int{{1, 6}, {7, 10}, {11, 14}}, m.Ranges(`-abcde-abc-q\"`), "overlaps join, and a JSON spelling counts")
	assert.Empty(t, m.Ranges("plain text"))
}

func TestNewValueMasker_JoinsPatternMatches(t *testing.T) {
	t.Parallel()

	m := NewValueMasker([]string{"key-tok_"}, regexp.MustCompile(`tok_[a-z]+`))

	assert.Equal(t, "use *******!", m.MaskString("use key-tok_abc!"))
}

func TestMasker_Add(t *testing.T) {
	t.Parallel()

	m := NewValueMasker([]string{"first"})
	m.Add("", `later"value`)

	assert.Equal(t, `******* ******* {"k":"*******"}`, m.MaskString(`first later"value {"k":"later\"value"}`))
}

func TestMasker_Remove(t *testing.T) {
	t.Parallel()

	m := NewValueMasker([]string{"first", "second"})
	m.Remove("first", "unknown")
	assert.Equal(t, "first *******", m.MaskString("first second"))
}

// Masking goroutines keep hiding the values held before Add while Add runs,
// and the race detector checks that Add is safe beside them. Add starts
// only once every goroutine masks, so the two overlap.
func TestMasker_AddWhileMasking(t *testing.T) {
	t.Parallel()

	m := NewValueMasker([]string{"first"})
	added := []string{"second", "third", "fourth"}
	text := "first " + strings.Join(added, " ")
	stop := make(chan struct{})
	var started, wg sync.WaitGroup
	for range 4 {
		started.Add(1)
		wg.Go(func() {
			markStarted := sync.OnceFunc(started.Done)
			for {
				masked := assert.NotContains(t, m.MaskString(text), "first")
				markStarted()
				if !masked {
					return
				}
				select {
				case <-stop:
					return
				default:
				}
			}
		})
	}

	started.Wait()
	for _, value := range added {
		m.Add(value)
	}
	close(stop)
	wg.Wait()

	assert.Equal(t, "******* ******* ******* *******", m.MaskString(text))
}

func TestMasker_MaskBytes(t *testing.T) {
	t.Parallel()

	sources := SourcedEnvVars{
		Secrets: []string{"API_KEY=secret123"},
	}

	m := NewMasker(sources)
	input := []byte("The API key is secret123")
	output := m.MaskBytes(input)

	assert.Equal(t, []byte("The API key is *******"), output)
}

func TestSplitEnv(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		input   string
		wantKey string
		wantVal string
	}{
		{
			name:    "valid env var",
			input:   "API_KEY=secret123",
			wantKey: "API_KEY",
			wantVal: "secret123",
		},
		{
			name:    "value with equals sign",
			input:   "BASE64=YWJjZGVm==",
			wantKey: "BASE64",
			wantVal: "YWJjZGVm==",
		},
		{
			name:    "no equals sign",
			input:   "INVALID",
			wantKey: "",
			wantVal: "",
		},
		{
			name:    "empty value",
			input:   "EMPTY=",
			wantKey: "EMPTY",
			wantVal: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			key, val := splitEnv(tt.input)

			assert.Equal(t, tt.wantKey, key)
			assert.Equal(t, tt.wantVal, val)
		})
	}
}
