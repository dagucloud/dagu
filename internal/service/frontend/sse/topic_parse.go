// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sse

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

var topicTypePattern = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// dagHistoryWithBackfill is the one query a DAG history topic takes: it
// lists the DAG's backfill runs too.
const dagHistoryWithBackfill = "includeBackfill=true"

// dagRunChangesIdentifier is the one identifier of the change feed topic. It
// is not empty so that a server that does not know the topic type answers
// unsupported_topic for this topic alone; an empty identifier fails the whole
// subscription there.
const dagRunChangesIdentifier = "all"

// connectionAttentionIdentifier is the only identifier of the connection
// attention topic, whose subscribers each see their own workspaces.
const connectionAttentionIdentifier = "all"

// dagRunNoticesIdentifier is the identifier of the topic of the latest
// changes of the runs of the stream's namespace.
const dagRunNoticesIdentifier = "all"

// dagRunNoticesEveryNamespace is the identifier of the topic of the latest
// changes of the runs of every namespace, whose subscribers each see the
// namespaces they can.
const dagRunNoticesEveryNamespace = "allnamespaces"

// ParsedTopic is the canonical representation of a topic string.
type ParsedTopic struct {
	Type       TopicType
	Identifier string
	Key        string
}

// scopeIn returns the scope of the topic on a stream of scope: the stream's
// own, or EveryNamespaceScope for a topic of every namespace.
func (p ParsedTopic) scopeIn(scope string) string {
	if p.Type == TopicTypeDAGRunNotices && p.Identifier == dagRunNoticesEveryNamespace {
		return EveryNamespaceScope
	}
	return scope
}

// ParseTopic validates and canonicalizes a raw topic string.
func ParseTopic(raw string) (ParsedTopic, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ParsedTopic{}, fmt.Errorf("topic must not be empty")
	}

	topicType, identifier, ok := strings.Cut(raw, ":")
	if !ok || topicType == "" {
		return ParsedTopic{}, fmt.Errorf("invalid topic format: %q", raw)
	}
	if !topicTypePattern.MatchString(topicType) {
		return ParsedTopic{}, fmt.Errorf("invalid topic type: %q", topicType)
	}

	canonicalIdentifier, err := canonicalizeTopicIdentifier(TopicType(topicType), identifier)
	if err != nil {
		return ParsedTopic{}, err
	}

	return ParsedTopic{
		Type:       TopicType(topicType),
		Identifier: canonicalIdentifier,
		Key:        string(TopicType(topicType)) + ":" + canonicalIdentifier,
	}, nil
}

func canonicalizeTopicIdentifier(topicType TopicType, identifier string) (string, error) {
	identifier = strings.TrimSpace(identifier)

	switch topicType {
	case TopicTypeDAGRuns, TopicTypeDAGRunActivity, TopicTypeQueues, TopicTypeDAGsList, TopicTypeServiceDAGs, TopicTypeWikiTree, TopicTypeLegacyDocTree:
		identifier = strings.TrimPrefix(identifier, "?")
		return parseAndSanitizeQuery(identifier)
	case TopicTypeDAGRunLogs, TopicTypeWikiPage, TopicTypeLegacyDoc:
		pathPart, queryPart, hasQuery := strings.Cut(identifier, "?")
		pathPart = strings.TrimSpace(pathPart)
		if pathPart == "" {
			return "", fmt.Errorf("topic %q requires an identifier", topicType)
		}
		if !hasQuery {
			return pathPart, nil
		}
		queryPart, err := parseAndSanitizeQuery(queryPart)
		if err != nil {
			return "", err
		}
		if queryPart == "" {
			return pathPart, nil
		}
		return pathPart + "?" + queryPart, nil
	case TopicTypeDAG:
		return canonicalizeDAGFile(topicType, identifier)
	case TopicTypeDAGHistory:
		fileName, query, hasQuery := strings.Cut(identifier, "?")
		fileName, err := canonicalizeDAGFile(topicType, fileName)
		if err != nil || !hasQuery {
			return fileName, err
		}
		if query != dagHistoryWithBackfill {
			return "", fmt.Errorf("topic %q takes only %s", topicType, dagHistoryWithBackfill)
		}
		return fileName + "?" + query, nil
	case TopicTypeDAGRunChanges:
		if identifier != dagRunChangesIdentifier {
			return "", fmt.Errorf("topic %q takes only the identifier %q", topicType, dagRunChangesIdentifier)
		}
		return identifier, nil
	case TopicTypeDAGRunNotices:
		if identifier != dagRunNoticesIdentifier && identifier != dagRunNoticesEveryNamespace {
			return "", fmt.Errorf("topic %q takes only the identifier %q or %q", topicType, dagRunNoticesIdentifier, dagRunNoticesEveryNamespace)
		}
		return identifier, nil
	case TopicTypeConnectionAttention:
		if identifier != connectionAttentionIdentifier {
			return "", fmt.Errorf("topic %q takes only the identifier %q", topicType, connectionAttentionIdentifier)
		}
		return identifier, nil
	case TopicTypeDAGRun, TopicTypeSubDAGRun, TopicTypeStepLog, TopicTypeStepErrorLog, TopicTypeQueueItems, TopicTypeBackfill:
		if identifier == "" {
			return "", fmt.Errorf("topic %q requires an identifier", topicType)
		}
		return identifier, nil
	default:
		// Keep unknown topic types parseable for forward compatibility,
		// but still require a non-empty identifier to avoid ambiguous routing.
		if identifier == "" {
			return "", fmt.Errorf("topic %q requires an identifier", topicType)
		}
		return identifier, nil
	}
}

func canonicalizeDAGFile(topicType TopicType, fileName string) (string, error) {
	if fileName == "" {
		return "", fmt.Errorf("topic %q requires an identifier", topicType)
	}
	if err := ir.ValidateDAGName(fileName); err != nil {
		return "", fmt.Errorf("invalid DAG file name: %w", err)
	}
	return fileName, nil
}
