// Package builder deduplicates, probes, and groups proxy candidates into a
// structured trectacore configuration.
package builder

import (
	"fmt"
	"strings"

	"github.com/baibeicha/trecta/internal/sub"
	"github.com/baibeicha/trectacore"
)

// CanonicalKey returns a normalized identity key for an OutboundConfig so
// cosmetic duplicates (such as differing uTLS fingerprints or raw vs tcp
// transport aliases on the same VLESS server) collapse to a single entry.
func CanonicalKey(ob trectacore.OutboundConfig) string {
	typ := strings.ToLower(strings.TrimSpace(ob.Type))
	addr := strings.ToLower(strings.TrimSpace(ob.Addr))
	if addr == "" {
		addr = strings.ToLower(strings.TrimSpace(ob.Endpoint))
	}

	switch typ {
	case "vless", "vless-reality":
		tr := normalizeTransport(ob.Transport)
		tlsFlag := ob.TLS || strings.TrimSpace(ob.PublicKey) != ""
		return strings.Join([]string{
			"vless",
			addr,
			strings.TrimSpace(ob.UUID),
			tr,
			fmt.Sprintf("%t", tlsFlag),
			strings.ToLower(strings.TrimSpace(ob.ServerName)),
			strings.TrimSpace(ob.PublicKey),
			strings.TrimSpace(ob.ShortID),
			strings.TrimSpace(ob.Flow),
			strings.TrimSpace(ob.Path),
			strings.ToLower(strings.TrimSpace(ob.HostHeader)),
		}, "|")

	case "shadowsocks", "ss":
		plugin := ""
		if ob.Options != nil {
			if p, ok := ob.Options["plugin"]; ok {
				plugin = fmt.Sprintf("%v", p)
			}
			if po, ok := ob.Options["plugin_opts"]; ok {
				plugin += ";" + fmt.Sprintf("%v", po)
			}
		}
		return strings.Join([]string{
			"ss",
			addr,
			strings.ToLower(strings.TrimSpace(ob.Method)),
			ob.Password,
			strings.TrimSpace(plugin),
		}, "|")

	default:
		return strings.Join([]string{
			typ,
			addr,
			strings.TrimSpace(ob.Username),
			ob.Password,
			strings.ToLower(strings.TrimSpace(ob.ServerName)),
			strings.ToLower(strings.TrimSpace(ob.Transport)),
			strings.TrimSpace(ob.Path),
		}, "|")
	}
}

func normalizeTransport(tr string) string {
	s := strings.ToLower(strings.TrimSpace(tr))
	if s == "" || s == "raw" {
		return "tcp"
	}
	return s
}

// Deduplicate collapses candidates with identical CanonicalKey, retaining the
// highest-quality candidate per key and preserving first-seen key order.
func Deduplicate(candidates []sub.LoadedCandidate) (kept []sub.LoadedCandidate, dropped int) {
	if len(candidates) == 0 {
		return nil, 0
	}

	order := make([]string, 0, len(candidates))
	bestByKey := make(map[string]sub.LoadedCandidate, len(candidates))

	for _, c := range candidates {
		key := CanonicalKey(c.Outbound)
		prev, exists := bestByKey[key]
		if !exists {
			order = append(order, key)
			bestByKey[key] = c
			continue
		}
		dropped++
		if isBetterCandidate(c, prev) {
			bestByKey[key] = c
		}
	}

	kept = make([]sub.LoadedCandidate, 0, len(order))
	for _, k := range order {
		kept = append(kept, bestByKey[k])
	}
	return kept, dropped
}

func isBetterCandidate(a, b sub.LoadedCandidate) bool {
	fpA := fingerprintRank(a.Outbound.Fingerprint)
	fpB := fingerprintRank(b.Outbound.Fingerprint)
	if fpA != fpB {
		return fpA > fpB
	}

	trA := transportRank(a.Outbound.Transport)
	trB := transportRank(b.Outbound.Transport)
	if trA != trB {
		return trA > trB
	}

	nameA := candidateName(a)
	nameB := candidateName(b)
	genA := isGenericNodeName(nameA)
	genB := isGenericNodeName(nameB)
	if genA != genB {
		return !genA
	}
	if nameA != "" && nameB == "" {
		return true
	}
	if nameA == "" && nameB != "" {
		return false
	}
	if len(nameA) != len(nameB) {
		return len(nameA) < len(nameB)
	}
	return nameA < nameB
}

func fingerprintRank(fp string) int {
	switch strings.ToLower(strings.TrimSpace(fp)) {
	case "chrome":
		return 6
	case "firefox":
		return 5
	case "safari":
		return 4
	case "ios":
		return 3
	case "random":
		return 2
	case "":
		return 0
	default:
		return 1
	}
}

func transportRank(tr string) int {
	switch strings.ToLower(strings.TrimSpace(tr)) {
	case "tcp":
		return 2
	case "raw":
		return 1
	case "":
		return 0
	default:
		return 2
	}
}

func candidateName(c sub.LoadedCandidate) string {
	if s := strings.TrimSpace(c.Tag); s != "" {
		return s
	}
	return strings.TrimSpace(c.Outbound.Name)
}

func isGenericNodeName(name string) bool {
	return strings.HasPrefix(strings.ToLower(name), "node-")
}
