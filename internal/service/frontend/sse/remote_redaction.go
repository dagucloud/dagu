// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package sse

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

// Bound one remote event, not the lifetime of the stream. Oversized or
// malformed events end the proxy stream without forwarding a partial payload.
const maxRemoteEventBytes = 16 << 20

func streamRemoteDAGResponse(ctx context.Context, w io.Writer, flusher http.Flusher, body io.Reader, redact func(context.Context, []byte) ([]byte, error)) error {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 4096), maxRemoteEventBytes)
	scanner.Split(splitRemoteEventLine())
	var lines [][]byte
	size := 0
	for scanner.Scan() {
		line := bytes.Clone(scanner.Bytes())
		size += len(line)
		if size > maxRemoteEventBytes {
			return errors.New("remote event exceeds size limit")
		}
		lines = append(lines, line)
		if len(bytes.TrimRight(line, "\r\n")) != 0 {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		frame, err := redactRemoteEvent(ctx, lines, redact)
		if err != nil {
			return err
		}
		if _, err := w.Write(frame); err != nil {
			return err
		}
		flusher.Flush()
		lines, size = nil, 0
	}
	// An event without its final blank line is incomplete and not dispatched.
	return scanner.Err()
}

// Recognize CR immediately, even when the upstream stays open without sending
// another byte. A following LF belongs to that CR, not to a new empty line.
func splitRemoteEventLine() bufio.SplitFunc {
	skipLF := false
	return func(data []byte, atEOF bool) (int, []byte, error) {
		offset := 0
		if skipLF && len(data) > 0 {
			skipLF = false
			if data[0] == '\n' {
				offset = 1
				data = data[1:]
			}
		}
		for i, b := range data {
			if b != '\r' && b != '\n' {
				continue
			}
			end := i + 1
			if b == '\r' {
				if end < len(data) && data[end] == '\n' {
					end++
				} else if end == len(data) {
					skipLF = true
				}
			}
			return offset + end, data[:end], nil
		}
		if atEOF && len(data) > 0 {
			return offset + len(data), data, nil
		}
		return offset, nil, nil
	}
}

// Normalize delimiters even for passthrough frames: an optional LF consumed
// after a fragmented CR must not coalesce with the next logical line ending.
func joinRemoteEventLines(lines [][]byte) []byte {
	var frame bytes.Buffer
	for _, line := range lines {
		frame.Write(bytes.TrimRight(line, "\r\n"))
		frame.WriteByte('\n')
	}
	return frame.Bytes()
}

func remoteEventField(line []byte) (string, []byte) {
	line = bytes.TrimRight(line, "\r\n")
	field, value, _ := bytes.Cut(line, []byte(":"))
	value = bytes.TrimPrefix(value, []byte(" "))
	return string(field), value
}

func redactRemoteEvent(ctx context.Context, lines [][]byte, redact func(context.Context, []byte) ([]byte, error)) ([]byte, error) {
	var data bytes.Buffer
	event := ""
	hasData := false
	for _, line := range lines {
		field, value := remoteEventField(line)
		switch field {
		case "event":
			event = string(value)
		case "data":
			if hasData {
				data.WriteByte('\n')
			}
			data.Write(value)
			hasData = true
		}
	}
	if !hasData || (event != "" && event != "message") {
		return joinRemoteEventLines(lines), nil
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(data.Bytes(), &envelope); err != nil {
		return nil, err
	}
	var topic string
	if err := json.Unmarshal(envelope["topic"], &topic); err != nil {
		return nil, err
	}
	topicType, _, _ := strings.Cut(topic, ":")
	if TopicType(topicType) != TopicTypeDAG {
		return joinRemoteEventLines(lines), nil
	}
	payload, err := redact(ctx, envelope["payload"])
	if err != nil {
		return nil, err
	}
	envelope["payload"] = payload
	masked, err := json.Marshal(envelope)
	if err != nil {
		return nil, err
	}
	var frame bytes.Buffer
	written := false
	for _, line := range lines {
		field, _ := remoteEventField(line)
		if field != "data" {
			frame.Write(bytes.TrimRight(line, "\r\n"))
			frame.WriteByte('\n')
			continue
		}
		if !written {
			frame.WriteString("data: ")
			frame.Write(masked)
			// Use consistent delimiters: removing data lines must not join
			// a retained CR and a later LF into a single line ending.
			frame.WriteByte('\n')
			written = true
		}
	}
	return frame.Bytes(), nil
}
