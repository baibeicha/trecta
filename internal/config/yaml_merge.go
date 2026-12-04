package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/baibeicha/trecta/internal/builder"
	"github.com/baibeicha/trectacore"
	"gopkg.in/yaml.v3"
)

// LoadRulesTemplate reads reusable route_groups, rule_profiles, active_rule_profile,
// and optional default_outbound from a YAML file (either top-level or nested under trecta:).
func LoadRulesTemplate(path string) (*builder.RulesTemplate, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("config: read rules file %q: %w", path, err)
	}
	var wrapper struct {
		Trecta *builder.RulesTemplate `yaml:"trecta"`
	}
	if err := yaml.Unmarshal(raw, &wrapper); err != nil {
		return nil, fmt.Errorf("config: parse rules file %q: %w", path, err)
	}
	if wrapper.Trecta != nil && (len(wrapper.Trecta.RouteGroups) > 0 || len(wrapper.Trecta.RuleProfiles) > 0 || wrapper.Trecta.ActiveRuleProfile != "" || wrapper.Trecta.DefaultOutbound != "") {
		return wrapper.Trecta, nil
	}
	var flat builder.RulesTemplate
	if err := yaml.Unmarshal(raw, &flat); err != nil {
		return nil, fmt.Errorf("config: parse rules file %q: %w", path, err)
	}
	if len(flat.RouteGroups) == 0 && len(flat.RuleProfiles) == 0 && flat.ActiveRuleProfile == "" && flat.DefaultOutbound == "" {
		return nil, fmt.Errorf("config: rules file %q contains no route_groups or rule_profiles", path)
	}
	return &flat, nil
}

// MergeOptions controls how MergeAndWriteYAML updates or creates a trecta YAML file.
type MergeOptions struct {
	SourcePath string // Optional base YAML path to read AST from when writing to a different targetPath
	Fresh      bool
	NoBackup   bool
	DryRun     bool
}

// MergeAndWriteYAML merges result into targetPath using a yaml.Node AST so
// existing comments, ${ENV} placeholders, sibling sections (such as flecta),
// and manual outbounds are preserved verbatim.
func MergeAndWriteYAML(targetPath string, result *builder.BuildResult, opts MergeOptions) error {
	if strings.TrimSpace(targetPath) == "" {
		return errors.New("config: empty target yaml path")
	}
	if result == nil {
		return errors.New("config: nil build result")
	}

	rendered, existed, err := RenderMergedYAML(targetPath, result, opts)
	if err != nil {
		return err
	}
	if opts.DryRun {
		return nil
	}

	if dir := filepath.Dir(targetPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("config: create dir for %q: %w", targetPath, err)
		}
	}

	if existed && !opts.NoBackup {
		orig, err := os.ReadFile(targetPath)
		if err != nil {
			return fmt.Errorf("config: read %q for backup: %w", targetPath, err)
		}
		bakPath := targetPath + ".bak"
		if err := os.WriteFile(bakPath, orig, 0o600); err != nil {
			return fmt.Errorf("config: write backup %q: %w", bakPath, err)
		}
	}

	tmpPath := targetPath + ".tmp"
	if err := os.WriteFile(tmpPath, rendered, 0o600); err != nil {
		return fmt.Errorf("config: write temp %q: %w", tmpPath, err)
	}
	if err := os.Rename(tmpPath, targetPath); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("config: rename %q -> %q: %w", tmpPath, targetPath, err)
	}
	return nil
}

// RenderMergedYAML produces the merged YAML bytes without modifying files on disk.
func RenderMergedYAML(targetPath string, result *builder.BuildResult, opts MergeOptions) (data []byte, existed bool, err error) {
	if result == nil {
		return nil, false, errors.New("config: nil build result")
	}

	if targetPath != "" {
		if info, statErr := os.Stat(targetPath); statErr == nil && !info.IsDir() {
			existed = true
		}
	}

	if !opts.Fresh {
		sourcePath := strings.TrimSpace(opts.SourcePath)
		if sourcePath == "" {
			sourcePath = targetPath
		}
		if sourcePath != "" {
			raw, readErr := os.ReadFile(sourcePath)
			if readErr == nil {
				merged, mergeErr := mergeExistingYAMLBytes(raw, result)
				return merged, existed, mergeErr
			}
			if !os.IsNotExist(readErr) {
				return nil, existed, fmt.Errorf("config: read %q: %w", sourcePath, readErr)
			}
		}
	}

	freshBytes, err := renderFreshYAML(result)
	return freshBytes, existed, err
}

func mergeExistingYAMLBytes(raw []byte, result *builder.BuildResult) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("config: parse yaml AST: %w", err)
	}
	if doc.Kind == 0 || len(doc.Content) == 0 {
		return renderFreshYAML(result)
	}

	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil, errors.New("config: expected root YAML mapping")
	}

	trectaNode := findOrCreateMappingKey(root, "trecta")

	// Merge trecta.outbounds preserving non-managed manual nodes verbatim.
	outboundsSeq := findOrCreateSequenceKey(trectaNode, "outbounds")
	keptNodes := make([]*yaml.Node, 0, len(outboundsSeq.Content)+len(result.PublicNodes)+len(result.Pools))
	for _, item := range outboundsSeq.Content {
		name := mappingScalarValue(item, "name")
		if isManagedOutboundName(name, result) {
			continue
		}
		keptNodes = append(keptNodes, item)
	}

	for _, tc := range result.PublicNodes {
		node, err := toYAMLNode(tc.Candidate.Outbound)
		if err != nil {
			return nil, fmt.Errorf("config: encode outbound %q: %w", tc.Candidate.Outbound.Name, err)
		}
		keptNodes = append(keptNodes, node)
	}
	for _, pool := range result.Pools {
		node, err := toYAMLNode(pool)
		if err != nil {
			return nil, fmt.Errorf("config: encode pool %q: %w", pool.Name, err)
		}
		keptNodes = append(keptNodes, node)
	}
	outboundsSeq.Content = keptNodes

	if result.DefaultOutbound != "" {
		if err := setMappingValue(trectaNode, "default_outbound", result.DefaultOutbound); err != nil {
			return nil, err
		}
	}

	if result.SeededRules {
		if len(result.RouteGroups) > 0 {
			if err := setMappingValue(trectaNode, "route_groups", result.RouteGroups); err != nil {
				return nil, err
			}
		}
		if len(result.RuleProfiles) > 0 {
			if err := setMappingValue(trectaNode, "rule_profiles", result.RuleProfiles); err != nil {
				return nil, err
			}
		}
		if result.ActiveRuleProfile != "" {
			if err := setMappingValue(trectaNode, "active_rule_profile", result.ActiveRuleProfile); err != nil {
				return nil, err
			}
		}
	}

	return encodeDocument(&doc)
}

func isManagedOutboundName(name string, result *builder.BuildResult) bool {
	if result.Prefix != "" && strings.HasPrefix(name, result.Prefix) {
		return true
	}
	if builder.IsAutoPoolName(name) {
		return true
	}
	if result.GeneratedPersonal && name == "Personal" {
		return true
	}
	return false
}

type standaloneTrectaDoc struct {
	Trecta standaloneTrectaSection `yaml:"trecta"`
	Flecta standaloneFlectaSection `yaml:"flecta"`
}

type standaloneTrectaSection struct {
	Version           int                            `yaml:"version"`
	Mode              string                         `yaml:"mode"`
	Listeners         []trectacore.ListenerConfig    `yaml:"listeners"`
	DNS               standaloneDNSSection           `yaml:"dns"`
	SSRF              standaloneSSRFSection          `yaml:"ssrf"`
	Outbounds         []trectacore.OutboundConfig    `yaml:"outbounds"`
	RouteGroups       []trectacore.RouteGroupConfig  `yaml:"route_groups,omitempty"`
	RuleProfiles      []trectacore.RuleProfileConfig `yaml:"rule_profiles,omitempty"`
	ActiveRuleProfile string                         `yaml:"active_rule_profile,omitempty"`
	DefaultOutbound   string                         `yaml:"default_outbound"`
}

type standaloneDNSSection struct {
	DefaultUpstreams []string `yaml:"default_upstreams"`
}

type standaloneSSRFSection struct {
	DenyPrivateNetworks bool `yaml:"deny_private_networks"`
}

type standaloneFlectaSection struct {
	HTTP standaloneFlectaHTTP `yaml:"http"`
}

type standaloneFlectaHTTP struct {
	Addr string `yaml:"addr"`
}

func renderFreshYAML(result *builder.BuildResult) ([]byte, error) {
	outbounds := make([]trectacore.OutboundConfig, 0, 1+len(result.PublicNodes)+len(result.Pools))
	outbounds = append(outbounds,
		trectacore.OutboundConfig{Name: "direct", Type: "direct"},
	)
	for _, tc := range result.PublicNodes {
		outbounds = append(outbounds, tc.Candidate.Outbound)
	}
	outbounds = append(outbounds, result.Pools...)

	defOut := result.DefaultOutbound
	if defOut == "" {
		defOut = "direct"
	}

	doc := standaloneTrectaDoc{
		Trecta: standaloneTrectaSection{
			Version: 1,
			Mode:    trectacore.ModeRule,
			Listeners: []trectacore.ListenerConfig{
				{Name: "mixed-local", Type: "mixed", Listen: "127.0.0.1:8080"},
			},
			DNS: standaloneDNSSection{
				DefaultUpstreams: []string{"udp://1.1.1.1:53", "https://dns.google/dns-query"},
			},
			SSRF: standaloneSSRFSection{
				DenyPrivateNetworks: true,
			},
			Outbounds:         outbounds,
			RouteGroups:       result.RouteGroups,
			RuleProfiles:      result.RuleProfiles,
			ActiveRuleProfile: result.ActiveRuleProfile,
			DefaultOutbound:   defOut,
		},
		Flecta: standaloneFlectaSection{
			HTTP: standaloneFlectaHTTP{
				Addr: "127.0.0.1:9091",
			},
		},
	}

	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return nil, fmt.Errorf("config: encode fresh yaml: %w", err)
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func findOrCreateMappingKey(mapping *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			if mapping.Content[i+1].Kind != yaml.MappingNode {
				mapping.Content[i+1] = &yaml.Node{Kind: yaml.MappingNode}
			}
			return mapping.Content[i+1]
		}
	}
	kNode := &yaml.Node{Kind: yaml.ScalarNode, Value: key}
	vNode := &yaml.Node{Kind: yaml.MappingNode}
	mapping.Content = append(mapping.Content, kNode, vNode)
	return vNode
}

func findOrCreateSequenceKey(mapping *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			if mapping.Content[i+1].Kind != yaml.SequenceNode {
				mapping.Content[i+1] = &yaml.Node{Kind: yaml.SequenceNode}
			}
			return mapping.Content[i+1]
		}
	}
	kNode := &yaml.Node{Kind: yaml.ScalarNode, Value: key}
	vNode := &yaml.Node{Kind: yaml.SequenceNode}
	mapping.Content = append(mapping.Content, kNode, vNode)
	return vNode
}

func mappingScalarValue(node *yaml.Node, key string) string {
	if node == nil || node.Kind != yaml.MappingNode {
		return ""
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key && node.Content[i+1].Kind == yaml.ScalarNode {
			return node.Content[i+1].Value
		}
	}
	return ""
}

func setMappingValue(mapping *yaml.Node, key string, val any) error {
	vNode, err := toYAMLNode(val)
	if err != nil {
		return fmt.Errorf("config: encode key %q: %w", key, err)
	}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			mapping.Content[i+1] = vNode
			return nil
		}
	}
	kNode := &yaml.Node{Kind: yaml.ScalarNode, Value: key}
	mapping.Content = append(mapping.Content, kNode, vNode)
	return nil
}

func toYAMLNode(v any) (*yaml.Node, error) {
	var n yaml.Node
	if err := n.Encode(v); err != nil {
		return nil, err
	}
	return &n, nil
}

func encodeDocument(doc *yaml.Node) ([]byte, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return nil, fmt.Errorf("config: encode yaml AST: %w", err)
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
