// Copyright The Dagu Authors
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

// maxRemoteEventBytes bounds one event of a remote stream, not the stream.
const maxRemoteEventBytes = 16 << 20

var (
	errRemoteEventTooLarge = errors.New("remote event exceeds the size limit")
	// A browser also ends a line at a bare CR, so a line that holds one would
	// reach it as fields this parser never saw. A Dagu node ends lines with LF.
	errRemoteEventBareCR = errors.New("remote event has a bare CR")
)

// streamRemoteEvents forwards each event of a remote stream once it is
// complete, with the payload of each dag topic message rewritten by redact.
// An event that cannot be parsed or redacted ends the stream unsent.
func streamRemoteEvents(ctx context.Context, w io.Writer, flusher http.Flusher, body io.Reader, redact func(context.Context, []byte) ([]byte, error)) error {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(nil, maxRemoteEventBytes)
	var (
		lines [][]byte
		size  int
	)
	for scanner.Scan() {
		line := scanner.Bytes()
		// ScanLines drops the CR of a CRLF, so any CR left is bare.
		if bytes.IndexByte(line, '\r') >= 0 {
			return errRemoteEventBareCR
		}
		if len(line) > 0 {
			if size += len(line); size > maxRemoteEventBytes {
				return errRemoteEventTooLarge
			}
			lines = append(lines, bytes.Clone(line))
			continue
		}
		if len(lines) == 0 {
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
		lines, size = lines[:0], 0
	}
	return scanner.Err()
}

// redactRemoteEvent returns the frame of the event that lines hold, with the
// payload of a dag topic message rewritten by redact.
func redactRemoteEvent(ctx context.Context, lines [][]byte, redact func(context.Context, []byte) ([]byte, error)) ([]byte, error) {
	var (
		event, data []byte
		hasData     bool
	)
	for _, line := range lines {
		switch field, value := eventField(line); field {
		case "event":
			event = value
		case "data":
			if hasData {
				data = append(data, '\n')
			}
			data = append(data, value...)
			hasData = true
		}
	}
	if !hasData || (len(event) > 0 && string(event) != "message") {
		return eventFrame(lines, nil), nil
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(data, &envelope); err != nil {
		return nil, err
	}
	var topic string
	if err := json.Unmarshal(envelope["topic"], &topic); err != nil {
		return nil, err
	}
	if topicType, _, _ := strings.Cut(topic, ":"); TopicType(topicType) != TopicTypeDAG {
		return eventFrame(lines, nil), nil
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
	return eventFrame(lines, masked), nil
}

// eventFrame joins lines into the frame of an event. With data, one line that
// carries it takes the place of the data lines.
func eventFrame(lines [][]byte, data []byte) []byte {
	var frame bytes.Buffer
	written := false
	for _, line := range lines {
		if field, _ := eventField(line); data != nil && field == "data" {
			if !written {
				frame.WriteString("data: ")
				frame.Write(data)
				frame.WriteByte('\n')
				written = true
			}
			continue
		}
		frame.Write(line)
		frame.WriteByte('\n')
	}
	frame.WriteByte('\n')
	return frame.Bytes()
}

// eventField splits a line of an event stream into its field name and value.
func eventField(line []byte) (string, []byte) {
	field, value, found := bytes.Cut(line, []byte(":"))
	if !found {
		return string(line), nil
	}
	return string(field), bytes.TrimPrefix(value, []byte(" "))
}
