// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package aigateway

import (
	"bytes"
	"encoding/json"
	"mime"
	"net/http"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/llm"
	"github.com/dagucloud/dagu/v2/internal/llm/providers/chatusage"
)

// maxUsageBytes bounds what the relay keeps of an answer, or of one line of
// a streamed answer, to read its usage. Usage past it is not read.
const maxUsageBytes = 4 << 20

// UsageFunc receives the usage that an answer of a model reported: the
// model that the answer names, or "" when it names none, and its token
// counts. The relay calls it once for each answer whose usage it read, from
// the goroutine of the request.
type UsageFunc func(model string, usage llm.Usage)

// usageReader reads the usage that an answer of protocol reports as the
// answer passes through it. A streamed answer reports usage in its events,
// a whole answer in its body.
type usageReader struct {
	protocol connection.Protocol
	stream   bool
	// buf holds the whole answer, or the current line of a stream, unless
	// it outgrew maxUsageBytes.
	buf      []byte
	overflow bool

	model string
	usage *llm.Usage
	// anthropic is the usage of a Messages answer so far: its stream events
	// report counts so far, so the largest of each count stands.
	anthropic *anthropicUsage
}

func newUsageReader(protocol connection.Protocol, header http.Header) *usageReader {
	mediaType, _, _ := mime.ParseMediaType(header.Get("Content-Type"))
	return &usageReader{protocol: protocol, stream: mediaType == "text/event-stream"}
}

// Write takes the next bytes of the answer.
func (r *usageReader) Write(p []byte) (int, error) {
	n := len(p)
	if !r.stream {
		r.keep(p)
		return n, nil
	}
	for {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			r.keep(p)
			return n, nil
		}
		r.keep(p[:i])
		r.endLine()
		p = p[i+1:]
	}
}

// Result returns the model and the usage that the answer reported, or a
// nil usage when it reported none. It reads what the answer left
// unfinished, so it is called once the answer has ended.
func (r *usageReader) Result() (string, *llm.Usage) {
	if r.stream {
		r.endLine()
	} else if !r.overflow {
		r.read(r.buf)
	}
	if r.anthropic != nil {
		usage := r.anthropic.llm()
		r.usage = &usage
	}
	return r.model, r.usage
}

func (r *usageReader) keep(p []byte) {
	if r.overflow {
		return
	}
	if len(r.buf)+len(p) > maxUsageBytes {
		r.buf, r.overflow = nil, true
		return
	}
	r.buf = append(r.buf, p...)
}

// endLine reads the data of the stream line that ended.
func (r *usageReader) endLine() {
	if !r.overflow {
		if data, ok := bytes.CutPrefix(bytes.TrimRight(r.buf, "\r"), []byte("data:")); ok {
			r.read(bytes.TrimSpace(data))
		}
	}
	r.buf, r.overflow = r.buf[:0], false
}

// read reads one JSON document of the answer: the whole answer, or the data
// of one event. A document that is not of the protocol's form, such as the
// [DONE] of a chat stream, changes nothing.
func (r *usageReader) read(data []byte) {
	switch r.protocol {
	case connection.ProtocolAnthropicMessages:
		r.readMessages(data)
	case connection.ProtocolOpenAIChat:
		r.readChat(data)
	case connection.ProtocolOpenAIResponses:
		r.readResponses(data)
	case connection.ProtocolGeminiGenerateContent:
		r.readGemini(data)
	}
}

// anthropicUsage is the usage object of the Messages API, whose
// input_tokens leave out the tokens read from and written to the cache.
type anthropicUsage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
}

func (u anthropicUsage) llm() llm.Usage {
	prompt := u.InputTokens + u.CacheCreationInputTokens + u.CacheReadInputTokens
	return llm.Usage{
		PromptTokens:           prompt,
		CompletionTokens:       u.OutputTokens,
		TotalTokens:            prompt + u.OutputTokens,
		CachedPromptTokens:     u.CacheReadInputTokens,
		CacheWritePromptTokens: u.CacheCreationInputTokens,
	}
}

// readMessages reads a Messages answer, or a message_start or message_delta
// event of its stream.
func (r *usageReader) readMessages(data []byte) {
	var answer struct {
		Model   string          `json:"model"`
		Usage   *anthropicUsage `json:"usage"`
		Message *struct {
			Model string          `json:"model"`
			Usage *anthropicUsage `json:"usage"`
		} `json:"message"`
	}
	if json.Unmarshal(data, &answer) != nil {
		return
	}
	if answer.Message != nil {
		r.setModel(answer.Message.Model)
		r.mergeMessages(answer.Message.Usage)
	}
	r.setModel(answer.Model)
	r.mergeMessages(answer.Usage)
}

func (r *usageReader) mergeMessages(event *anthropicUsage) {
	if event == nil {
		return
	}
	if r.anthropic == nil {
		r.anthropic = &anthropicUsage{}
	}
	r.anthropic.InputTokens = max(r.anthropic.InputTokens, event.InputTokens)
	r.anthropic.OutputTokens = max(r.anthropic.OutputTokens, event.OutputTokens)
	r.anthropic.CacheCreationInputTokens = max(r.anthropic.CacheCreationInputTokens, event.CacheCreationInputTokens)
	r.anthropic.CacheReadInputTokens = max(r.anthropic.CacheReadInputTokens, event.CacheReadInputTokens)
}

// readChat reads a chat completion, or a chunk of its stream; the chunk
// that carries usage comes last.
func (r *usageReader) readChat(data []byte) {
	var answer struct {
		Model string           `json:"model"`
		Usage *chatusage.Usage `json:"usage"`
	}
	if json.Unmarshal(data, &answer) != nil {
		return
	}
	r.setModel(answer.Model)
	if answer.Usage != nil {
		usage := answer.Usage.LLM()
		r.usage = &usage
	}
}

// readResponses reads a response of the Responses API, or an event of its
// stream, whose final response carries the usage.
func (r *usageReader) readResponses(data []byte) {
	type response struct {
		Model string               `json:"model"`
		Usage *chatusage.Responses `json:"usage"`
	}
	var answer struct {
		response
		Response *response `json:"response"`
	}
	if json.Unmarshal(data, &answer) != nil {
		return
	}
	for _, resp := range []*response{&answer.response, answer.Response} {
		if resp == nil {
			continue
		}
		r.setModel(resp.Model)
		if resp.Usage != nil {
			usage := resp.Usage.LLM()
			r.usage = &usage
		}
	}
}

// geminiAnswer is a response of generateContent, or one chunk of a stream
// of streamGenerateContent, whose usage counts the whole answer so far.
type geminiAnswer struct {
	ModelVersion  string `json:"modelVersion"`
	UsageMetadata *struct {
		PromptTokenCount        int `json:"promptTokenCount"`
		ToolUsePromptTokenCount int `json:"toolUsePromptTokenCount"`
		CandidatesTokenCount    int `json:"candidatesTokenCount"`
		ThoughtsTokenCount      int `json:"thoughtsTokenCount"`
		CachedContentTokenCount int `json:"cachedContentTokenCount"`
		TotalTokenCount         int `json:"totalTokenCount"`
	} `json:"usageMetadata"`
}

// readGemini reads a response, a chunk of an SSE stream, or a stream
// without alt=sse, which is one JSON array of chunks.
func (r *usageReader) readGemini(data []byte) {
	var answers []geminiAnswer
	if bytes.HasPrefix(bytes.TrimSpace(data), []byte("[")) {
		if json.Unmarshal(data, &answers) != nil {
			return
		}
	} else {
		var answer geminiAnswer
		if json.Unmarshal(data, &answer) != nil {
			return
		}
		answers = append(answers, answer)
	}
	for _, answer := range answers {
		r.setModel(answer.ModelVersion)
		if u := answer.UsageMetadata; u != nil {
			r.usage = &llm.Usage{
				PromptTokens:       u.PromptTokenCount + u.ToolUsePromptTokenCount,
				CompletionTokens:   u.CandidatesTokenCount + u.ThoughtsTokenCount,
				TotalTokens:        u.TotalTokenCount,
				CachedPromptTokens: u.CachedContentTokenCount,
				ReasoningTokens:    u.ThoughtsTokenCount,
			}
		}
	}
}

func (r *usageReader) setModel(model string) {
	if model != "" {
		r.model = model
	}
}
