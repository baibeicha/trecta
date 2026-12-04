package builder

import (
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/baibeicha/trectacore"
)

const (
	defaultPrefix  = "pub:"
	defaultGroupBy = "auto"
	maxTopNodes    = 10
)

// RulesTemplate defines reusable route groups and rule profiles loaded from an external YAML file.
type RulesTemplate struct {
	RouteGroups       []trectacore.RouteGroupConfig  `json:"route_groups,omitempty" yaml:"route_groups,omitempty"`
	RuleProfiles      []trectacore.RuleProfileConfig `json:"rule_profiles,omitempty" yaml:"rule_profiles,omitempty"`
	ActiveRuleProfile string                         `json:"active_rule_profile,omitempty" yaml:"active_rule_profile,omitempty"`
	DefaultOutbound   string                         `json:"default_outbound,omitempty" yaml:"default_outbound,omitempty"`
}

// GroupOptions controls outbound naming, pool hierarchy generation, and
// starter route group seeding.
type GroupOptions struct {
	Prefix         string
	GroupBy        string // "auto" | "protocol" | "source" | "both"
	WithRules      bool
	DefaultToProxy bool
	TestURL        string
	CustomRules    *RulesTemplate
}

// BuildResult holds the generated public outbounds, auto-managed pools,
// and optional starter route groups/profiles ready for YAML merging.
type BuildResult struct {
	Prefix            string
	PublicNodes       []TestedCandidate
	Pools             []trectacore.OutboundConfig
	AutoPoolNames     []string
	GeneratedPersonal bool
	RouteGroups       []trectacore.RouteGroupConfig
	RuleProfiles      []trectacore.RuleProfileConfig
	ActiveRuleProfile string
	DefaultOutbound   string
	SeededRules       bool
}

func (o GroupOptions) withDefaults() GroupOptions {
	if strings.TrimSpace(o.Prefix) == "" {
		o.Prefix = defaultPrefix
	}
	gb := strings.ToLower(strings.TrimSpace(o.GroupBy))
	switch gb {
	case "auto", "protocol", "source", "both":
		o.GroupBy = gb
	default:
		o.GroupBy = defaultGroupBy
	}
	if strings.TrimSpace(o.TestURL) == "" {
		o.TestURL = defaultProbeTestURL
	}
	return o
}

// IsAutoPoolName reports whether name is one of the auto-generated pool names
// managed by builder.
func IsAutoPoolName(name string) bool {
	switch name {
	case "Proxy", "Auto-Best", "Public-VLESS", "Public-SS":
		return true
	}
	return strings.HasPrefix(name, "Src-")
}

// Build assigns unique managed names to kept candidates, constructs the Clash-style
// pool hierarchy while preserving manual/personal outbounds, and optionally seeds
// starter RouteGroups and RuleProfiles.
func Build(existing *trectacore.Config, kept []TestedCandidate, opts GroupOptions) *BuildResult {
	opts = opts.withDefaults()

	res := &BuildResult{
		Prefix: opts.Prefix,
	}

	usedNames := map[string]bool{
		"direct": true,
		"block":  true,
	}

	var (
		hasMyPool         bool
		hasPersonal       bool
		manualProxyNames  []string
		prevProxySelected string
		prevDefault       string
		prevActiveProfile string
		hasExistingRules  bool
	)

	if existing != nil {
		prevDefault = existing.DefaultOutbound
		prevActiveProfile = existing.ActiveRuleProfile
		hasExistingRules = len(existing.RouteGroups) > 0

		for _, ob := range existing.Outbounds {
			if ob.Name == "Proxy" && ob.Pool != nil {
				prevProxySelected = ob.Pool.Selected
			}
			if IsAutoPoolName(ob.Name) || strings.HasPrefix(ob.Name, opts.Prefix) {
				continue
			}
			usedNames[ob.Name] = true
			if ob.Name == "my-pool" {
				hasMyPool = true
			}
			if ob.Name == "Personal" {
				hasPersonal = true
			}
			typ := strings.ToLower(strings.TrimSpace(ob.Type))
			if typ == "http" || typ == "https" || typ == "socks5" || typ == "socks" {
				manualProxyNames = append(manualProxyNames, ob.Name)
			}
		}
	}

	// Reserve auto pool names.
	for _, reserved := range []string{"Proxy", "Auto-Best", "Public-VLESS", "Public-SS"} {
		usedNames[reserved] = true
	}

	// Assign unique sanitized names to surviving public candidates.
	publicNodes := make([]TestedCandidate, len(kept))
	allNodeNames := make([]string, 0, len(kept))
	vlessNames := make([]string, 0)
	ssNames := make([]string, 0)
	sourceOrder := make([]string, 0)
	sourceMembers := make(map[string][]string)

	for i, tc := range kept {
		finalName := assignManagedName(tc, opts.Prefix, usedNames)
		tc.Candidate.Outbound.Name = finalName
		tc.Result.Outbound = finalName
		publicNodes[i] = tc
		allNodeNames = append(allNodeNames, finalName)

		typ := strings.ToLower(strings.TrimSpace(tc.Candidate.Outbound.Type))
		switch typ {
		case "vless", "vless-reality":
			vlessNames = append(vlessNames, finalName)
		case "shadowsocks", "ss":
			ssNames = append(ssNames, finalName)
		}

		srcName := sanitizeIdentifier(tc.Candidate.SourceName)
		if srcName == "" {
			srcName = "default"
		}
		if _, exists := sourceMembers[srcName]; !exists {
			sourceOrder = append(sourceOrder, srcName)
		}
		sourceMembers[srcName] = append(sourceMembers[srcName], finalName)
	}
	res.PublicNodes = publicNodes

	// Personal pool handling: preserve my-pool or Personal if present; otherwise
	// create Personal if user has manual http/https/socks5 outbounds.
	personalPoolName := ""
	if hasMyPool {
		personalPoolName = "my-pool"
	} else if hasPersonal {
		personalPoolName = "Personal"
	} else if len(manualProxyNames) > 0 {
		personalPoolName = "Personal"
		res.GeneratedPersonal = true
		usedNames["Personal"] = true
		res.Pools = append(res.Pools, trectacore.OutboundConfig{
			Name: "Personal",
			Type: "pool",
			Pool: &trectacore.PoolConfig{
				Strategy: "least-latency",
				Members:  append([]string(nil), manualProxyNames...),
			},
		})
		res.AutoPoolNames = append(res.AutoPoolNames, "Personal")
	}

	proxyMembers := make([]string, 0, 16)

	if len(allNodeNames) > 0 {
		res.Pools = append(res.Pools, trectacore.OutboundConfig{
			Name: "Auto-Best",
			Type: "pool",
			Pool: &trectacore.PoolConfig{
				Strategy:  "url-test",
				URL:       opts.TestURL,
				Interval:  30 * time.Second,
				Timeout:   5 * time.Second,
				Tolerance: 50,
				Members:   append([]string(nil), allNodeNames...),
			},
		})
		res.AutoPoolNames = append(res.AutoPoolNames, "Auto-Best")
		proxyMembers = append(proxyMembers, "Auto-Best")
	}

	if personalPoolName != "" {
		proxyMembers = append(proxyMembers, personalPoolName)
	}

	if opts.GroupBy == "auto" || opts.GroupBy == "protocol" || opts.GroupBy == "both" {
		if len(vlessNames) > 0 {
			res.Pools = append(res.Pools, trectacore.OutboundConfig{
				Name: "Public-VLESS",
				Type: "pool",
				Pool: &trectacore.PoolConfig{
					Strategy:  "url-test",
					URL:       opts.TestURL,
					Interval:  30 * time.Second,
					Timeout:   5 * time.Second,
					Tolerance: 50,
					Members:   append([]string(nil), vlessNames...),
				},
			})
			res.AutoPoolNames = append(res.AutoPoolNames, "Public-VLESS")
			proxyMembers = append(proxyMembers, "Public-VLESS")
		}
		if len(ssNames) > 0 {
			res.Pools = append(res.Pools, trectacore.OutboundConfig{
				Name: "Public-SS",
				Type: "pool",
				Pool: &trectacore.PoolConfig{
					Strategy:  "url-test",
					URL:       opts.TestURL,
					Interval:  30 * time.Second,
					Timeout:   5 * time.Second,
					Tolerance: 50,
					Members:   append([]string(nil), ssNames...),
				},
			})
			res.AutoPoolNames = append(res.AutoPoolNames, "Public-SS")
			proxyMembers = append(proxyMembers, "Public-SS")
		}
	}

	if opts.GroupBy == "source" || opts.GroupBy == "both" {
		for _, srcName := range sourceOrder {
			members := sourceMembers[srcName]
			if len(members) == 0 {
				continue
			}
			poolName := "Src-" + srcName
			if usedNames[poolName] {
				continue
			}
			usedNames[poolName] = true
			res.Pools = append(res.Pools, trectacore.OutboundConfig{
				Name: poolName,
				Type: "pool",
				Pool: &trectacore.PoolConfig{
					Strategy:  "url-test",
					URL:       opts.TestURL,
					Interval:  30 * time.Second,
					Timeout:   5 * time.Second,
					Tolerance: 50,
					Members:   append([]string(nil), members...),
				},
			})
			res.AutoPoolNames = append(res.AutoPoolNames, poolName)
			proxyMembers = append(proxyMembers, poolName)
		}
	}

	topLimit := maxTopNodes
	if len(allNodeNames) < topLimit {
		topLimit = len(allNodeNames)
	}
	proxyMembers = append(proxyMembers, allNodeNames[:topLimit]...)

	hasProxyPool := false
	if len(proxyMembers) > 0 {
		hasProxyPool = true
		selected := ""
		if prevProxySelected != "" && containsString(proxyMembers, prevProxySelected) {
			selected = prevProxySelected
		} else if containsString(proxyMembers, "Auto-Best") {
			selected = "Auto-Best"
		} else {
			selected = proxyMembers[0]
		}
		res.Pools = append(res.Pools, trectacore.OutboundConfig{
			Name: "Proxy",
			Type: "pool",
			Pool: &trectacore.PoolConfig{
				Strategy: "select",
				Selected: selected,
				Members:  proxyMembers,
			},
		})
		res.AutoPoolNames = append(res.AutoPoolNames, "Proxy")
	}

	if opts.CustomRules != nil {
		res.RouteGroups = append([]trectacore.RouteGroupConfig(nil), opts.CustomRules.RouteGroups...)
		res.RuleProfiles = append([]trectacore.RuleProfileConfig(nil), opts.CustomRules.RuleProfiles...)
		if opts.CustomRules.ActiveRuleProfile != "" {
			res.ActiveRuleProfile = opts.CustomRules.ActiveRuleProfile
		} else if len(res.RuleProfiles) > 0 {
			res.ActiveRuleProfile = res.RuleProfiles[0].Name
		}
		res.SeededRules = len(res.RouteGroups) > 0 || len(res.RuleProfiles) > 0 || res.ActiveRuleProfile != ""
	} else if !hasExistingRules && (opts.WithRules || existing == nil) {
		devOutbound := "Proxy"
		if personalPoolName != "" {
			devOutbound = personalPoolName
		} else if !hasProxyPool {
			devOutbound = "direct"
		}

		proxyTarget := "Proxy"
		if !hasProxyPool {
			proxyTarget = "direct"
		}

		res.RouteGroups = defaultRouteGroups(proxyTarget, devOutbound)
		res.RuleProfiles = defaultRuleProfiles(proxyTarget, personalPoolName)
		if prevActiveProfile != "" {
			res.ActiveRuleProfile = prevActiveProfile
		} else {
			res.ActiveRuleProfile = "Balanced"
		}
		res.SeededRules = true
	} else if existing != nil {
		res.RouteGroups = existing.RouteGroups
		res.RuleProfiles = existing.RuleProfiles
		res.ActiveRuleProfile = existing.ActiveRuleProfile
	}

	if opts.CustomRules != nil && strings.TrimSpace(opts.CustomRules.DefaultOutbound) != "" {
		res.DefaultOutbound = strings.TrimSpace(opts.CustomRules.DefaultOutbound)
	} else if hasProxyPool && (prevDefault == "" || prevDefault == "direct" || opts.DefaultToProxy) {
		res.DefaultOutbound = "Proxy"
	} else if prevDefault != "" {
		res.DefaultOutbound = prevDefault
	} else {
		res.DefaultOutbound = "direct"
	}

	return res
}

func defaultRouteGroups(proxyOutbound, devOutbound string) []trectacore.RouteGroupConfig {
	return []trectacore.RouteGroupConfig{
		{
			Name:        "Private-Local",
			Description: "Bypass proxy for private networks and local hostnames",
			Enabled:     true,
			Outbound:    "direct",
			Locked:      true,
			Routes: []trectacore.RouteConfig{
				{
					Match: trectacore.MatchRule{
						DestCIDRs: []string{
							"10.0.0.0/8",
							"172.16.0.0/12",
							"192.168.0.0/16",
							"127.0.0.0/8",
							"::1/128",
							"fc00::/7",
							"fe80::/10",
						},
					},
					Outbound: "direct",
				},
				{
					Match: trectacore.MatchRule{
						DomainSuffix: []string{".local", ".localhost"},
					},
					Outbound: "direct",
				},
				{
					Match: trectacore.MatchRule{
						GeoIP: []string{"private"},
					},
					Outbound: "direct",
				},
				{
					Match: trectacore.MatchRule{
						GeoSite: []string{"private"},
					},
					Outbound: "direct",
				},
			},
		},
		{
			Name:        "RU-Direct",
			Description: "Direct access for Russian domains and IPs",
			Enabled:     true,
			Outbound:    "direct",
			Routes: []trectacore.RouteConfig{
				{
					Match: trectacore.MatchRule{
						DomainSuffix: []string{".ru", ".su", ".xn--p1ai"},
					},
					Outbound: "direct",
				},
				{
					Match: trectacore.MatchRule{
						GeoSite: []string{"ru", "category-ru", "category-gov-ru", "yandex", "vk", "mailru"},
					},
					Outbound: "direct",
				},
				{
					Match: trectacore.MatchRule{
						GeoIP: []string{"ru"},
					},
					Outbound: "direct",
				},
			},
		},
		{
			Name:        "AI-Services",
			Description: "Route AI services through proxy",
			Enabled:     true,
			Outbound:    proxyOutbound,
			Routes: []trectacore.RouteConfig{
				{
					Match: trectacore.MatchRule{
						DomainSuffix: []string{
							".openai.com",
							".chatgpt.com",
							".anthropic.com",
							".claude.ai",
							".gemini.google.com",
						},
					},
					Outbound: proxyOutbound,
				},
				{
					Match: trectacore.MatchRule{
						GeoSite: []string{"category-ai-!cn", "openai", "anthropic", "google-gemini", "xai", "ai"},
					},
					Outbound: proxyOutbound,
				},
			},
		},
		{
			Name:        "Telegram",
			Description: "Route Telegram domains through proxy",
			Enabled:     true,
			Outbound:    proxyOutbound,
			Routes: []trectacore.RouteConfig{
				{
					Match: trectacore.MatchRule{
						DomainSuffix: []string{".t.me", ".telegram.org", ".tdesktop.com"},
					},
					Outbound: proxyOutbound,
				},
				{
					Match: trectacore.MatchRule{
						GeoSite: []string{"telegram"},
					},
					Outbound: proxyOutbound,
				},
				{
					Match: trectacore.MatchRule{
						GeoIP: []string{"telegram"},
					},
					Outbound: proxyOutbound,
				},
			},
		},
		{
			Name:        "Dev-Tools",
			Description: "Developer tools and code hosting",
			Enabled:     false,
			Outbound:    devOutbound,
			Routes: []trectacore.RouteConfig{
				{
					Match: trectacore.MatchRule{
						DomainSuffix: []string{".github.com", ".githubusercontent.com", ".golang.org"},
					},
					Outbound: devOutbound,
				},
				{
					Match: trectacore.MatchRule{
						GeoSite: []string{"github"},
					},
					Outbound: devOutbound,
				},
			},
		},
		{
			Name:        "Ads-Block",
			Description: "Block common advertising domains",
			Enabled:     false,
			Outbound:    "block",
			Routes: []trectacore.RouteConfig{
				{
					Match: trectacore.MatchRule{
						DomainSuffix: []string{".doubleclick.net", ".googlesyndication.com", ".googleadservices.com"},
					},
					Outbound: "block",
				},
				{
					Match: trectacore.MatchRule{
						GeoSite: []string{"category-ads-all", "ads"},
					},
					Outbound: "block",
				},
			},
		},
	}
}

func defaultRuleProfiles(proxyOutbound, personalPool string) []trectacore.RuleProfileConfig {
	personalOrProxy := proxyOutbound
	if personalPool != "" {
		personalOrProxy = personalPool
	}
	return []trectacore.RuleProfileConfig{
		{
			Name:            "Balanced",
			Description:     "Direct local/RU traffic, proxy AI and Telegram",
			EnabledGroups:   []string{"Private-Local", "RU-Direct", "AI-Services", "Telegram"},
			DefaultOutbound: proxyOutbound,
			Mode:            trectacore.ModeRule,
		},
		{
			Name:            "All-Proxy",
			Description:     "Proxy all non-private traffic",
			EnabledGroups:   []string{"Private-Local"},
			DefaultOutbound: proxyOutbound,
			Mode:            trectacore.ModeRule,
		},
		{
			Name:          "Personal-First",
			Description:   "Prefer personal pool for AI, dev tools, and default egress",
			EnabledGroups: []string{"Private-Local", "RU-Direct", "AI-Services", "Telegram", "Dev-Tools"},
			GroupOutbounds: map[string]string{
				"AI-Services": personalOrProxy,
				"Dev-Tools":   personalOrProxy,
			},
			DefaultOutbound: personalOrProxy,
			Mode:            trectacore.ModeRule,
		},
		{
			Name:            "Direct-Bypass",
			Description:     "Send traffic direct",
			EnabledGroups:   []string{"Private-Local", "RU-Direct"},
			DefaultOutbound: "direct",
			Mode:            trectacore.ModeDirect,
		},
	}
}

func assignManagedName(tc TestedCandidate, prefix string, used map[string]bool) string {
	raw := strings.TrimSpace(tc.Candidate.Tag)
	if raw == "" {
		raw = strings.TrimSpace(tc.Candidate.Outbound.Name)
	}
	base := sanitizeIdentifier(raw)
	if base == "" || isGenericNodeName(base) {
		typ := strings.ToLower(strings.TrimSpace(tc.Candidate.Outbound.Type))
		if typ == "" {
			typ = "node"
		}
		addr := strings.TrimSpace(tc.Candidate.Outbound.Addr)
		if addr == "" {
			addr = strings.TrimSpace(tc.Candidate.Outbound.Endpoint)
		}
		addrPart := sanitizeIdentifier(addr)
		if addrPart != "" {
			base = typ + "-" + addrPart
		} else {
			base = typ
		}
	}

	candidate := prefix + base
	if !used[candidate] {
		used[candidate] = true
		return candidate
	}
	for n := 2; ; n++ {
		numbered := fmt.Sprintf("%s-%d", candidate, n)
		if !used[numbered] {
			used[numbered] = true
			return numbered
		}
	}
}

func sanitizeIdentifier(raw string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range raw {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			if r <= 127 {
				b.WriteRune(r)
				prevDash = false
			} else if !prevDash {
				b.WriteByte('-')
				prevDash = true
			}
		case r == '-' || r == '_' || r == '.':
			b.WriteRune(r)
			prevDash = false
		default:
			if !prevDash && b.Len() > 0 {
				b.WriteByte('-')
				prevDash = true
			}
		}
	}
	out := strings.Trim(b.String(), "-_.")
	if len(out) > 48 {
		out = strings.Trim(out[:48], "-_.")
	}
	return out
}

func containsString(slice []string, target string) bool {
	for _, item := range slice {
		if item == target {
			return true
		}
	}
	return false
}
