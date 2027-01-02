// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package solution

import (
	"strings"

	"gopkg.in/yaml.v3"
)

// MayBeSolutionYAML reports whether data may be a solution or action document
// when inspecting shared filenames (such as actions.yaml or taskfile.yaml)
// during automatic discovery or directory/glob target expansion. Explicit
// non-glob -f file targets do not call this check.
//
// Lookups unwrap YAML aliases and resolve YAML merge keys (<<) with explicit
// keys taking precedence over merged mappings, matching Solution.FromYAML.
//
// Rules (evaluated in order):
//  1. Keep broken YAML so loading or validation surfaces the syntax error;
//     skip empty documents or documents whose root is not a mapping.
//  2. Keep when apiVersion starts with "scafctl.io/" or "scafctl/" (any case),
//     or kind is "Solution" (any case).
//  3. Skip when any other apiVersion is set.
//  4. When only kind is set, keep when compose, spec.workflow, or
//     spec.resolvers is present.
//  5. When neither apiVersion nor kind is set, keep when a spec or compose
//     key is present, even if empty.
func MayBeSolutionYAML(data []byte) bool {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return true
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return false
	}
	root := unwrapAliasNode(doc.Content[0])
	if root == nil || root.Kind != yaml.MappingNode {
		return false
	}
	if hasDuplicateMappingKeys(root, nil) {
		return true
	}

	apiVersion, hasAPIVersion := mappingHeaderString(root, "apiVersion")
	kind, hasKind := mappingHeaderString(root, "kind")

	if hasAPIVersion && hasScafctlAPIVersionPrefix(apiVersion) {
		return true
	}
	if hasKind && strings.EqualFold(kind, SolutionKind) {
		return true
	}
	if hasAPIVersion {
		return false
	}
	if hasKind {
		if mappingHasKey(root, "compose") {
			return true
		}
		if specNode := mappingValueNode(root, "spec"); specNode != nil && specNode.Kind == yaml.MappingNode {
			return mappingHasKey(specNode, "workflow") || mappingHasKey(specNode, "resolvers")
		}
		return false
	}
	return mappingHasKey(root, "spec") || mappingHasKey(root, "compose")
}

func unwrapAliasNode(n *yaml.Node) *yaml.Node {
	var seen map[*yaml.Node]bool
	for n != nil && n.Kind == yaml.AliasNode {
		if seen[n] {
			return nil
		}
		if seen == nil {
			seen = make(map[*yaml.Node]bool)
		}
		seen[n] = true
		n = n.Alias
	}
	return n
}

func isMergeKey(n *yaml.Node) bool {
	return n != nil && n.Kind == yaml.ScalarNode && n.Value == "<<" &&
		(n.Tag == "" || n.Tag == "!" || n.ShortTag() == "!!merge")
}

func hasDuplicateMappingKeys(n *yaml.Node, visited map[*yaml.Node]bool) bool {
	n = unwrapAliasNode(n)
	if n == nil || visited[n] {
		return false
	}
	if visited == nil {
		visited = make(map[*yaml.Node]bool)
	}
	visited[n] = true

	switch n.Kind {
	case yaml.MappingNode:
		var seenScalarKeys map[string]bool
		for i := 0; i+1 < len(n.Content); i += 2 {
			rawKey := n.Content[i]
			val := n.Content[i+1]
			if k := unwrapAliasNode(rawKey); k != nil && k.Kind == yaml.ScalarNode {
				if seenScalarKeys[k.Value] {
					return true
				}
				if seenScalarKeys == nil {
					seenScalarKeys = make(map[string]bool, len(n.Content)/2)
				}
				seenScalarKeys[k.Value] = true
			}
			if hasDuplicateMappingKeys(rawKey, visited) || hasDuplicateMappingKeys(val, visited) {
				return true
			}
		}
	case yaml.DocumentNode, yaml.SequenceNode:
		for _, child := range n.Content {
			if hasDuplicateMappingKeys(child, visited) {
				return true
			}
		}
	case yaml.ScalarNode, yaml.AliasNode:
	}
	return false
}

func mappingLookup(m *yaml.Node, key string, visited map[*yaml.Node]bool) (*yaml.Node, bool) {
	m = unwrapAliasNode(m)
	if m == nil || m.Kind != yaml.MappingNode || visited[m] {
		return nil, false
	}
	if visited == nil {
		visited = make(map[*yaml.Node]bool)
	}
	visited[m] = true

	var mergeNode *yaml.Node
	for i := 0; i+1 < len(m.Content); i += 2 {
		k := m.Content[i]
		if isMergeKey(k) {
			mergeNode = m.Content[i+1]
			continue
		}
		k = unwrapAliasNode(k)
		if k != nil && k.Kind == yaml.ScalarNode && k.Value == key {
			return unwrapAliasNode(m.Content[i+1]), true
		}
	}

	mergeTarget := unwrapAliasNode(mergeNode)
	if mergeTarget == nil {
		return nil, false
	}
	switch mergeTarget.Kind {
	case yaml.MappingNode:
		return mappingLookup(mergeTarget, key, visited)
	case yaml.SequenceNode:
		for _, elem := range mergeTarget.Content {
			if val, ok := mappingLookup(elem, key, visited); ok {
				return val, true
			}
		}
	case yaml.DocumentNode, yaml.ScalarNode, yaml.AliasNode:
	}
	return nil, false
}

func mappingValueNode(m *yaml.Node, key string) *yaml.Node {
	val, _ := mappingLookup(m, key, nil)
	return val
}

func mappingHasKey(m *yaml.Node, key string) bool {
	_, ok := mappingLookup(m, key, nil)
	return ok
}

func mappingHeaderString(m *yaml.Node, key string) (string, bool) {
	v := mappingValueNode(m, key)
	if v == nil || v.Kind != yaml.ScalarNode || v.ShortTag() == "!!null" {
		return "", false
	}
	s := strings.TrimSpace(v.Value)
	if s == "" {
		return "", false
	}
	return s, true
}

func hasScafctlAPIVersionPrefix(apiVersion string) bool {
	lower := strings.ToLower(apiVersion)
	return strings.HasPrefix(lower, "scafctl.io/") || strings.HasPrefix(lower, "scafctl/")
}
