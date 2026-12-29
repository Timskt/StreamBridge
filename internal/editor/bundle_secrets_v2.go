//go:build !lite && !liteweb

package editor

import (
	"bytes"
	"encoding/json"
	"net/url"
	"regexp"
	"strings"
)

// Config and workflow fields that carry credentials are handled by the
// schemas. Reject conspicuous credentials in otherwise free-form text too.
var portableCredentialPattern = regexp.MustCompile(`(?i)(-----BEGIN [A-Z ]*PRIVATE KEY-----|\b(?:authorization\s*[:=]\s*|bearer\s+|(?:api[-_]?key|access[-_]?token|refresh[-_]?token|auth[-_]?token|client[-_]?secret|password|passwd|passphrase|secret|x-amz-signature|signature)\s*[:=]\s*)[^\s$"',;{}&]{4,})`)
var portableURLPattern = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*://[^\s"'<>{}]+`)
var portableSecretKeyPattern = regexp.MustCompile(`(?i)^(?:authorization|(?:api|private)[-_]?key|(?:access|refresh|auth)[-_]?token|(?:client[-_]?)?secret|password|passwd|passphrase|signature)$`)

func bundleHasEmbeddedSecret(data []byte) bool {
	if portableCredentialPattern.Match(data) {
		return true
	}
	for _, match := range portableURLPattern.FindAll(data, -1) {
		target, err := url.Parse(strings.TrimRight(string(match), "),]"))
		if err != nil || target.User != nil || target.RawQuery != "" || target.Fragment != "" {
			return true
		}
	}
	return false
}

func portableWorkflowDefinitions(graphs []workflowGraphDefinition) bool {
	for _, graph := range graphs {
		if bundleHasEmbeddedSecret([]byte(graph.Name)) {
			return false
		}
		for _, node := range graph.Nodes {
			if bundleHasEmbeddedSecret([]byte(node.Script)) || workflowValueContainsSecret(node.Payload) || node.When != nil && workflowValueContainsSecret(node.When.Value) {
				return false
			}
		}
	}
	return true
}

func workflowValueContainsSecret(data json.RawMessage) bool {
	if len(data) == 0 {
		return false
	}
	var value any
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	return decoder.Decode(&value) != nil || portableWorkflowValueSecret(value)
}

func portableWorkflowValueSecret(value any) bool {
	switch item := value.(type) {
	case string:
		return bundleHasEmbeddedSecret([]byte(item))
	case []any:
		for _, child := range item {
			if portableWorkflowValueSecret(child) {
				return true
			}
		}
	case map[string]any:
		for key, child := range item {
			if portableSecretKeyPattern.MatchString(key) || portableWorkflowValueSecret(child) {
				return true
			}
		}
	}
	return false
}
