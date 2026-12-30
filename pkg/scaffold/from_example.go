// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package scaffold

import (
	"bytes"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/examples"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"gopkg.in/yaml.v3"
)

// ErrNotSolutionExample is returned when a requested embedded example is not
// a Solution YAML document (for example, a standalone Config file).
var ErrNotSolutionExample = errors.New("example is not a Solution document")

// ErrMultiFileExample is returned when an embedded example depends on companion
// files or directories and therefore cannot be bootstrapped as a single file.
var ErrMultiFileExample = errors.New("example requires companion files and cannot be bootstrapped as a single file")

// FromExampleOptions configures bootstrapping a solution from an embedded example.
type FromExampleOptions struct {
	// Example is the embedded example name, slug, or path (resolved via examples.ResolveExample).
	Example string `json:"example" doc:"Example name, slug, or embedded path" maxLength:"256" example:"render-config"`
	// Name overrides metadata.name in the bootstrapped solution when non-empty.
	Name string `json:"name,omitempty" doc:"Optional solution name override" maxLength:"60" example:"my-config"`
	// Description overrides metadata.description in the bootstrapped solution when non-empty.
	Description string `json:"description,omitempty" doc:"Optional description override" maxLength:"200" example:"Service configuration generator"`
	// Version overrides metadata.version in the bootstrapped solution when non-empty.
	Version string `json:"version,omitempty" doc:"Optional semantic version override" maxLength:"64" example:"1.0.0"`
	// OutputFile is the destination path passed via --output-file when writing to disk; used to tailor next-step hints.
	OutputFile string `json:"outputFile,omitempty" doc:"Destination file path for next-step hints" maxLength:"1024" example:"./my-config.yaml"`
	// BinaryName is the CLI binary name used in next-step hints (defaults to settings.CliBinaryName).
	BinaryName string `json:"binaryName,omitempty" doc:"CLI binary name for next-step hints" maxLength:"64" example:"scafctl"`
}

// FromExample resolves an embedded example solution and prepares a local
// copy with optional metadata overrides while preserving YAML comments.
func FromExample(opts FromExampleOptions) (*Result, error) {
	query := strings.TrimSpace(opts.Example)
	if query == "" {
		return nil, fmt.Errorf("%w: example name or path is required", examples.ErrExampleNotFound)
	}

	exPath, err := examples.ResolveExample(query)
	if err != nil {
		return nil, err
	}

	companions, err := examples.CompanionFiles(exPath)
	if err != nil {
		return nil, err
	}
	if len(companions) > 0 {
		return nil, fmt.Errorf("%w: %q requires %s", ErrMultiFileExample, exPath, strings.Join(companions, ", "))
	}

	raw, err := examples.Read(exPath)
	if err != nil {
		return nil, err
	}

	return fromExampleFromContent(exPath, raw, opts)
}

func fromExampleFromContent(exPath, raw string, opts FromExampleOptions) (*Result, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(raw), &doc); err != nil {
		return nil, fmt.Errorf("%w: %q (%w)", ErrNotSolutionExample, exPath, err)
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%w: %q", ErrNotSolutionExample, exPath)
	}
	root := doc.Content[0]

	kindVal := scalarValue(mappingValueNode(root, "kind"))
	if kindVal != "Solution" {
		return nil, fmt.Errorf("%w: %q has kind %q", ErrNotSolutionExample, exPath, kindVal)
	}

	metaNode := mappingValueNode(root, "metadata")
	existingName := ""
	if metaNode != nil && metaNode.Kind == yaml.MappingNode {
		existingName = scalarValue(mappingValueNode(metaNode, "name"))
	}

	nameOverride := strings.TrimSpace(opts.Name)
	descOverride := strings.TrimSpace(opts.Description)
	verOverride := strings.TrimSpace(opts.Version)

	effectiveName := nameOverride
	if effectiveName == "" {
		effectiveName = existingName
	}
	if effectiveName == "" {
		base := path.Base(exPath)
		effectiveName = strings.TrimSuffix(base, path.Ext(base))
	}

	outYAML := raw
	if nameOverride != "" || descOverride != "" || verOverride != "" {
		metaNode = ensureMappingKey(root, "metadata")
		if nameOverride != "" {
			setMappingScalar(metaNode, "name", nameOverride, 0)
		}
		if descOverride != "" {
			setMappingScalar(metaNode, "description", descOverride, 0)
		}
		if verOverride != "" {
			setMappingScalar(metaNode, "version", verOverride, yaml.DoubleQuotedStyle)
		}

		var buf bytes.Buffer
		enc := yaml.NewEncoder(&buf)
		enc.SetIndent(2)
		if err := enc.Encode(&doc); err != nil {
			_ = enc.Close()
			return nil, fmt.Errorf("encoding bootstrapped solution YAML: %w", err)
		}
		if err := enc.Close(); err != nil {
			return nil, fmt.Errorf("closing YAML encoder: %w", err)
		}
		outYAML = buf.String()
	}

	baseName := path.Base(exPath)
	filename := fmt.Sprintf("./%s.yaml", effectiveName)
	if nameOverride == "" && isActionsFilename(baseName) {
		filename = "./actions.yaml"
	}

	bin := strings.TrimSpace(opts.BinaryName)
	if bin == "" {
		bin = settings.CliBinaryName
	}

	targetFile := strings.TrimSpace(opts.OutputFile)
	if targetFile == "" {
		targetFile = filename
	}

	var nextSteps []string
	if isActionsFilename(baseName) {
		runCmd := fmt.Sprintf("Run actions locally: %s run action -f %s", bin, targetFile)
		if isAutoDiscoverableActionsPath(targetFile) {
			runCmd = fmt.Sprintf("Run actions locally: %s run action", bin)
		}
		nextSteps = []string{
			fmt.Sprintf("Customize resolvers and actions in %s", targetFile),
			fmt.Sprintf("Validate the actions file: %s validate -f %s", bin, targetFile),
			runCmd,
		}
	} else {
		nextSteps = []string{
			fmt.Sprintf("Customize resolvers and actions in %s", targetFile),
			fmt.Sprintf("Validate the solution: %s validate -f %s", bin, targetFile),
			fmt.Sprintf("Run the solution: %s run solution -f %s", bin, targetFile),
		}
	}

	return &Result{
		Name:      effectiveName,
		YAML:      outYAML,
		Filename:  filename,
		Features:  detectFeaturesFromNode(root),
		NextSteps: nextSteps,
	}, nil
}

func isActionsFilename(base string) bool {
	return strings.EqualFold(base, "actions.yaml") || strings.EqualFold(base, "actions.yml")
}

func isAutoDiscoverableActionsPath(target string) bool {
	slashed := strings.ReplaceAll(filepath.ToSlash(target), "\\", "/")
	clean := path.Clean(slashed)
	if !isActionsFilename(path.Base(clean)) {
		return false
	}
	dir := path.Dir(clean)
	return dir == "." || dir == "scafctl" || dir == ".scafctl"
}

func mappingValueNode(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

func ensureMappingKey(m *yaml.Node, key string) *yaml.Node {
	if existing := mappingValueNode(m, key); existing != nil {
		if existing.Kind != yaml.MappingNode {
			existing.Kind = yaml.MappingNode
			existing.Tag = "!!map"
			existing.Value = ""
			existing.Style = 0
			existing.Content = nil
		}
		return existing
	}
	valNode := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	m.Content = append(m.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key},
		valNode,
	)
	return valNode
}

func setMappingScalar(m *yaml.Node, key, value string, style yaml.Style) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			m.Content[i+1].Kind = yaml.ScalarNode
			m.Content[i+1].Tag = "!!str"
			m.Content[i+1].Value = value
			m.Content[i+1].Style = style
			m.Content[i+1].Content = nil
			return
		}
	}
	m.Content = append(m.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key},
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value, Style: style},
	)
}

func scalarValue(n *yaml.Node) string {
	if n == nil || n.Kind != yaml.ScalarNode {
		return ""
	}
	return n.Value
}

func detectFeaturesFromNode(root *yaml.Node) []string {
	features := make(map[string]bool)
	if composeNode := mappingValueNode(root, "compose"); composeNode != nil && len(composeNode.Content) > 0 {
		features["composition"] = true
	}

	specNode := mappingValueNode(root, "spec")
	if specNode == nil || specNode.Kind != yaml.MappingNode {
		return FeatureKeys(features)
	}

	if resolversNode := mappingValueNode(specNode, "resolvers"); resolversNode != nil && resolversNode.Kind == yaml.MappingNode && len(resolversNode.Content) > 0 {
		features["resolvers"] = true
		for i := 0; i+1 < len(resolversNode.Content); i += 2 {
			rNode := resolversNode.Content[i+1]
			if rNode.Kind != yaml.MappingNode {
				continue
			}
			if hasProviderInPhase(mappingValueNode(rNode, "resolve"), "parameter") {
				features["parameters"] = true
			}
			if tNode := mappingValueNode(rNode, "transform"); tNode != nil {
				if withNode := mappingValueNode(tNode, "with"); withNode != nil && len(withNode.Content) > 0 {
					features["transforms"] = true
				}
			}
			if vNode := mappingValueNode(rNode, "validate"); vNode != nil {
				if withNode := mappingValueNode(vNode, "with"); withNode != nil && len(withNode.Content) > 0 {
					features["validation"] = true
				}
			}
		}
	}

	if wfNode := mappingValueNode(specNode, "workflow"); wfNode != nil && wfNode.Kind == yaml.MappingNode {
		actionsNode := mappingValueNode(wfNode, "actions")
		finallyNode := mappingValueNode(wfNode, "finally")
		if (actionsNode != nil && len(actionsNode.Content) > 0) || (finallyNode != nil && len(finallyNode.Content) > 0) {
			features["actions"] = true
		}
	}

	if testNode := mappingValueNode(specNode, "testing"); testNode != nil && testNode.Kind == yaml.MappingNode && len(testNode.Content) > 0 {
		features["tests"] = true
	}

	return FeatureKeys(features)
}

func hasProviderInPhase(phaseNode *yaml.Node, providerName string) bool {
	if phaseNode == nil || phaseNode.Kind != yaml.MappingNode {
		return false
	}
	withNode := mappingValueNode(phaseNode, "with")
	if withNode == nil || withNode.Kind != yaml.SequenceNode {
		return false
	}
	for _, item := range withNode.Content {
		if item.Kind == yaml.MappingNode && scalarValue(mappingValueNode(item, "provider")) == providerName {
			return true
		}
	}
	return false
}
