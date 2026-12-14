// Package auditlog implements a high-density, columnar binary, Zstandard-compressed
// audit log with per-chunk Bloom filters, WAL crash recovery, and automatic
// 365-day retention for Trecta nodes.
package auditlog

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net/netip"
	"sort"
	"strings"
)

const (
	chunkMagic      = "TLG1"
	chunkVersion    = 1
	chunkHeaderSize = 304
	bloomBytes      = 128 // 1024 bits per Bloom filter
	bloomBits       = bloomBytes * 8

	maxChunkPayloadBytes = 64 << 20 // 64 MiB safety cap against corrupt headers
)

var (
	castagnoliTable = crc32.MakeTable(crc32.Castagnoli)

	errCorruptChunk = errors.New("auditlog: corrupt chunk header or checksum")
)

const (
	OutcomeOK      uint8 = 0
	OutcomeBlocked uint8 = 1
	OutcomeError   uint8 = 2
)

// Record describes a single auditable proxy connection or policy decision.
type Record struct {
	TimestampMS int64
	DurationMS  uint64
	UserID      string
	Username    string
	ClientIP    netip.Addr
	ClientPort  uint16
	TargetIP    netip.Addr
	TargetPort  uint16
	Host        string
	Protocol    string
	Outcome     uint8
	BytesIn     uint64
	BytesOut    uint64
}

// OutcomeString returns the canonical text form of r.Outcome.
func (r Record) OutcomeString() string {
	switch r.Outcome {
	case OutcomeBlocked:
		return "blocked"
	case OutcomeError:
		return "error"
	default:
		return "ok"
	}
}

// ClientAddrString formats ClientIP and ClientPort as host:port or IP.
func (r Record) ClientAddrString() string {
	return formatAddrPort(r.ClientIP, r.ClientPort)
}

// TargetAddrString formats TargetIP and TargetPort as host:port or IP.
func (r Record) TargetAddrString() string {
	return formatAddrPort(r.TargetIP, r.TargetPort)
}

func formatAddrPort(ip netip.Addr, port uint16) string {
	if !ip.IsValid() {
		if port > 0 {
			return fmt.Sprintf(":%d", port)
		}
		return ""
	}
	if port > 0 {
		return netip.AddrPortFrom(ip.Unmap(), port).String()
	}
	return ip.Unmap().String()
}

type chunkHeader struct {
	Version       uint8
	Flags         uint8
	RecordCount   uint32
	MinTsMS       int64
	MaxTsMS       int64
	RawLen        uint32
	CompressedLen uint32
	CRC32C        uint32
	SrcBloom      [bloomBytes]byte
	DstBloom      [bloomBytes]byte
}

func (h chunkHeader) marshal() [chunkHeaderSize]byte {
	var buf [chunkHeaderSize]byte
	copy(buf[0:4], chunkMagic)
	buf[4] = h.Version
	buf[5] = h.Flags
	binary.LittleEndian.PutUint32(buf[6:10], h.RecordCount)
	binary.LittleEndian.PutUint64(buf[10:18], uint64(h.MinTsMS))
	binary.LittleEndian.PutUint64(buf[18:26], uint64(h.MaxTsMS))
	binary.LittleEndian.PutUint32(buf[26:30], h.RawLen)
	binary.LittleEndian.PutUint32(buf[30:34], h.CompressedLen)
	binary.LittleEndian.PutUint32(buf[34:38], h.CRC32C)
	// buf[38:48] reserved zeros
	copy(buf[48:176], h.SrcBloom[:])
	copy(buf[176:304], h.DstBloom[:])
	return buf
}

func unmarshalChunkHeader(buf []byte) (chunkHeader, error) {
	if len(buf) < chunkHeaderSize {
		return chunkHeader{}, io.ErrUnexpectedEOF
	}
	if string(buf[0:4]) != chunkMagic || buf[4] != chunkVersion {
		return chunkHeader{}, errCorruptChunk
	}
	var h chunkHeader
	h.Version = buf[4]
	h.Flags = buf[5]
	h.RecordCount = binary.LittleEndian.Uint32(buf[6:10])
	h.MinTsMS = int64(binary.LittleEndian.Uint64(buf[10:18]))
	h.MaxTsMS = int64(binary.LittleEndian.Uint64(buf[18:26]))
	h.RawLen = binary.LittleEndian.Uint32(buf[26:30])
	h.CompressedLen = binary.LittleEndian.Uint32(buf[30:34])
	h.CRC32C = binary.LittleEndian.Uint32(buf[34:38])
	copy(h.SrcBloom[:], buf[48:176])
	copy(h.DstBloom[:], buf[176:304])
	if h.CompressedLen == 0 || h.CompressedLen > maxChunkPayloadBytes || h.RawLen > maxChunkPayloadBytes {
		return chunkHeader{}, errCorruptChunk
	}
	return h, nil
}

// --- Per-chunk Bloom filters (k=3 double hashing) ---

func bloomAdd(filter *[bloomBytes]byte, key string) {
	if key == "" {
		return
	}
	h1, h2 := hashPair(key)
	for k := uint64(0); k < 3; k++ {
		bit := (h1 + k*h2) % bloomBits
		filter[bit>>3] |= 1 << (bit & 7)
	}
}

func bloomMayContain(filter *[bloomBytes]byte, key string) bool {
	if key == "" {
		return true
	}
	h1, h2 := hashPair(key)
	for k := uint64(0); k < 3; k++ {
		bit := (h1 + k*h2) % bloomBits
		if filter[bit>>3]&(1<<(bit&7)) == 0 {
			return false
		}
	}
	return true
}

func bloomAddDomainAndSuffixes(filter *[bloomBytes]byte, host string) {
	h := normalizeHostKey(host)
	if h == "" {
		return
	}
	bloomAdd(filter, "h:"+h)
	// Add parent domain suffixes so querying "google.com" matches "www.google.com".
	for i := 0; i < len(h); i++ {
		if h[i] == '.' && i+1 < len(h) {
			bloomAdd(filter, "h:"+h[i+1:])
		}
	}
}

func normalizeHostKey(host string) string {
	h := strings.TrimSpace(strings.ToLower(host))
	h = strings.TrimSuffix(h, ".")
	h = strings.TrimPrefix(h, "[")
	h = strings.TrimSuffix(h, "]")
	return h
}

func hashPair(s string) (uint64, uint64) {
	const (
		offset64 = 14695981039346656037
		prime64  = 1099511628211
	)
	var h uint64 = offset64
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= prime64
	}
	h1 := splitMix64(h)
	h2 := splitMix64(h1 ^ 0x9e3779b97f4a7c15)
	if h2 == 0 {
		h2 = 1
	}
	return h1, h2
}

func splitMix64(x uint64) uint64 {
	x += 0x9e3779b97f4a7c15
	x = (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9
	x = (x ^ (x >> 27)) * 0x94d049bb133111eb
	return x ^ (x >> 31)
}

// --- Compact protocol enum ---

var protoNames = [...]string{
	"",
	"tcp",
	"udp",
	"vless",
	"trojan",
	"ss2022",
	"mixed",
	"http",
	"https",
	"socks5",
	"socks4",
}

func encodeProtoCode(proto string) uint8 {
	switch strings.ToLower(strings.TrimSpace(proto)) {
	case "tcp":
		return 1
	case "udp":
		return 2
	case "vless", "vless-reality":
		return 3
	case "trojan":
		return 4
	case "ss2022", "ss", "shadowsocks":
		return 5
	case "mixed":
		return 6
	case "http":
		return 7
	case "https", "https-proxy":
		return 8
	case "socks5":
		return 9
	case "socks4":
		return 10
	default:
		return 0
	}
}

func decodeProtoCode(code uint8) string {
	if int(code) < len(protoNames) {
		return protoNames[code]
	}
	return ""
}

// --- Columnar Block Serialization ---

type userPair struct {
	id   string
	name string
}

// encodeChunkColumnar packs recs into a sorted, dictionary-encoded columnar binary
// block ready for Zstd compression, returning raw bytes and populated Bloom/time metadata.
func encodeChunkColumnar(recs []Record, dst []byte) ([]byte, chunkHeader, error) {
	var hdr chunkHeader
	hdr.Version = chunkVersion
	if len(recs) == 0 {
		return dst[:0], hdr, nil
	}

	sorted := append([]Record(nil), recs...)
	sort.SliceStable(sorted, func(i, j int) bool {
		return sorted[i].TimestampMS < sorted[j].TimestampMS
	})

	hdr.RecordCount = uint32(len(sorted))
	hdr.MinTsMS = sorted[0].TimestampMS
	hdr.MaxTsMS = sorted[len(sorted)-1].TimestampMS

	// Build compact per-chunk dictionaries (0 always means empty/unset).
	userMap := make(map[string]uint32, 32)
	users := make([]userPair, 0, 32)

	ipMap := make(map[netip.Addr]uint32, 64)
	ips := make([]netip.Addr, 0, 64)

	hostMap := make(map[string]uint32, 128)
	hosts := make([]string, 0, 128)

	var extraProtos []string
	var extraProtoMap map[string]uint8

	n := len(sorted)
	userIdx := make([]uint32, n)
	cIPIdx := make([]uint32, n)
	tIPIdx := make([]uint32, n)
	hostIdx := make([]uint32, n)
	protoOutcome := make([]byte, n)

	for i := range sorted {
		r := &sorted[i]

		// User dictionary + SrcBloom
		if r.UserID != "" || r.Username != "" {
			key := r.UserID + "\x00" + r.Username
			idx, ok := userMap[key]
			if !ok {
				idx = uint32(len(users) + 1)
				userMap[key] = idx
				users = append(users, userPair{id: r.UserID, name: r.Username})
				if r.UserID != "" {
					bloomAdd(&hdr.SrcBloom, "u:"+strings.ToLower(r.UserID))
				}
				if r.Username != "" {
					bloomAdd(&hdr.SrcBloom, "n:"+strings.ToLower(r.Username))
				}
			}
			userIdx[i] = idx
		}

		// Client IP
		if r.ClientIP.IsValid() {
			ip := r.ClientIP.Unmap()
			idx, ok := ipMap[ip]
			if !ok {
				idx = uint32(len(ips) + 1)
				ipMap[ip] = idx
				ips = append(ips, ip)
			}
			cIPIdx[i] = idx
			bloomAdd(&hdr.SrcBloom, "c:"+ip.String())
		}

		// Target IP
		if r.TargetIP.IsValid() {
			ip := r.TargetIP.Unmap()
			idx, ok := ipMap[ip]
			if !ok {
				idx = uint32(len(ips) + 1)
				ipMap[ip] = idx
				ips = append(ips, ip)
			}
			tIPIdx[i] = idx
			bloomAdd(&hdr.DstBloom, "t:"+ip.String())
		}

		// Host / SNI
		if normH := normalizeHostKey(r.Host); normH != "" {
			idx, ok := hostMap[normH]
			if !ok {
				idx = uint32(len(hosts) + 1)
				hostMap[normH] = idx
				hosts = append(hosts, normH)
				bloomAddDomainAndSuffixes(&hdr.DstBloom, normH)
			}
			hostIdx[i] = idx
		}

		pCode := encodeProtoCode(r.Protocol)
		if pCode == 0 && r.Protocol != "" {
			if extraProtoMap == nil {
				extraProtoMap = make(map[string]uint8)
			}
			lowP := strings.ToLower(strings.TrimSpace(r.Protocol))
			if ep, ok := extraProtoMap[lowP]; ok {
				pCode = ep
			} else if len(extraProtos) < 4 {
				pCode = uint8(11 + len(extraProtos))
				extraProtoMap[lowP] = pCode
				extraProtos = append(extraProtos, lowP)
			}
		}
		protoOutcome[i] = (pCode & 0x0F) | ((r.Outcome & 0x0F) << 4)
	}

	buf := dst[:0]
	var tmp [binary.MaxVarintLen64]byte
	putUvarint := func(v uint64) {
		k := binary.PutUvarint(tmp[:], v)
		buf = append(buf, tmp[:k]...)
	}
	putString := func(s string) {
		putUvarint(uint64(len(s)))
		buf = append(buf, s...)
	}

	// Dictionaries
	putUvarint(uint64(len(users)))
	for _, u := range users {
		putString(u.id)
		putString(u.name)
	}

	putUvarint(uint64(len(ips)))
	for _, ip := range ips {
		if ip.Is4() {
			a4 := ip.As4()
			buf = append(buf, 4)
			buf = append(buf, a4[:]...)
		} else {
			a16 := ip.As16()
			buf = append(buf, 16)
			buf = append(buf, a16[:]...)
		}
	}

	putUvarint(uint64(len(hosts)))
	for _, h := range hosts {
		putString(h)
	}

	putUvarint(uint64(len(extraProtos)))
	for _, ep := range extraProtos {
		putString(ep)
	}

	// Columns (grouped by field for high Zstd compression ratio)
	prevTs := hdr.MinTsMS
	for i := 0; i < n; i++ {
		delta := uint64(sorted[i].TimestampMS - prevTs)
		prevTs = sorted[i].TimestampMS
		putUvarint(delta)
	}
	for i := 0; i < n; i++ {
		putUvarint(sorted[i].DurationMS)
	}
	for i := 0; i < n; i++ {
		putUvarint(uint64(userIdx[i]))
	}
	for i := 0; i < n; i++ {
		putUvarint(uint64(cIPIdx[i]))
	}
	for i := 0; i < n; i++ {
		putUvarint(uint64(sorted[i].ClientPort))
	}
	for i := 0; i < n; i++ {
		putUvarint(uint64(tIPIdx[i]))
	}
	for i := 0; i < n; i++ {
		putUvarint(uint64(sorted[i].TargetPort))
	}
	for i := 0; i < n; i++ {
		putUvarint(uint64(hostIdx[i]))
	}
	buf = append(buf, protoOutcome...)
	for i := 0; i < n; i++ {
		putUvarint(sorted[i].BytesIn)
	}
	for i := 0; i < n; i++ {
		putUvarint(sorted[i].BytesOut)
	}

	hdr.RawLen = uint32(len(buf))
	return buf, hdr, nil
}

func decodeChunkColumnar(raw []byte, hdr chunkHeader) ([]Record, error) {
	n := int(hdr.RecordCount)
	if n == 0 {
		return nil, nil
	}
	br := bytes.NewReader(raw)
	readUvarint := func() (uint64, error) {
		return binary.ReadUvarint(br)
	}
	readString := func() (string, error) {
		l, err := readUvarint()
		if err != nil {
			return "", err
		}
		if l > uint64(br.Len()) {
			return "", io.ErrUnexpectedEOF
		}
		if l == 0 {
			return "", nil
		}
		b := make([]byte, int(l))
		if _, err := io.ReadFull(br, b); err != nil {
			return "", err
		}
		return string(b), nil
	}

	nUsers, err := readUvarint()
	if err != nil {
		return nil, err
	}
	if nUsers > uint64(n)+1 {
		return nil, errCorruptChunk
	}
	users := make([]userPair, int(nUsers))
	for i := range users {
		id, err := readString()
		if err != nil {
			return nil, err
		}
		name, err := readString()
		if err != nil {
			return nil, err
		}
		users[i] = userPair{id: id, name: name}
	}

	nIPs, err := readUvarint()
	if err != nil {
		return nil, err
	}
	if nIPs > uint64(2*n)+1 {
		return nil, errCorruptChunk
	}
	ips := make([]netip.Addr, int(nIPs))
	for i := range ips {
		ipLen, err := br.ReadByte()
		if err != nil {
			return nil, err
		}
		switch ipLen {
		case 4:
			var a4 [4]byte
			if _, err := io.ReadFull(br, a4[:]); err != nil {
				return nil, err
			}
			ips[i] = netip.AddrFrom4(a4)
		case 16:
			var a16 [16]byte
			if _, err := io.ReadFull(br, a16[:]); err != nil {
				return nil, err
			}
			ips[i] = netip.AddrFrom16(a16).Unmap()
		default:
			return nil, errCorruptChunk
		}
	}

	nHosts, err := readUvarint()
	if err != nil {
		return nil, err
	}
	if nHosts > uint64(n)+1 {
		return nil, errCorruptChunk
	}
	hosts := make([]string, int(nHosts))
	for i := range hosts {
		h, err := readString()
		if err != nil {
			return nil, err
		}
		hosts[i] = h
	}

	nExtraProtos, err := readUvarint()
	if err != nil {
		return nil, err
	}
	if nExtraProtos > 8 {
		return nil, errCorruptChunk
	}
	extraProtos := make([]string, int(nExtraProtos))
	for i := range extraProtos {
		p, err := readString()
		if err != nil {
			return nil, err
		}
		extraProtos[i] = p
	}

	recs := make([]Record, n)

	prevTs := hdr.MinTsMS
	for i := 0; i < n; i++ {
		delta, err := readUvarint()
		if err != nil {
			return nil, err
		}
		prevTs += int64(delta)
		recs[i].TimestampMS = prevTs
	}
	for i := 0; i < n; i++ {
		v, err := readUvarint()
		if err != nil {
			return nil, err
		}
		recs[i].DurationMS = v
	}
	for i := 0; i < n; i++ {
		idx, err := readUvarint()
		if err != nil {
			return nil, err
		}
		if idx > 0 {
			if int(idx) > len(users) {
				return nil, errCorruptChunk
			}
			u := users[idx-1]
			recs[i].UserID = u.id
			recs[i].Username = u.name
		}
	}
	for i := 0; i < n; i++ {
		idx, err := readUvarint()
		if err != nil {
			return nil, err
		}
		if idx > 0 {
			if int(idx) > len(ips) {
				return nil, errCorruptChunk
			}
			recs[i].ClientIP = ips[idx-1]
		}
	}
	for i := 0; i < n; i++ {
		p, err := readUvarint()
		if err != nil {
			return nil, err
		}
		recs[i].ClientPort = uint16(p)
	}
	for i := 0; i < n; i++ {
		idx, err := readUvarint()
		if err != nil {
			return nil, err
		}
		if idx > 0 {
			if int(idx) > len(ips) {
				return nil, errCorruptChunk
			}
			recs[i].TargetIP = ips[idx-1]
		}
	}
	for i := 0; i < n; i++ {
		p, err := readUvarint()
		if err != nil {
			return nil, err
		}
		recs[i].TargetPort = uint16(p)
	}
	for i := 0; i < n; i++ {
		idx, err := readUvarint()
		if err != nil {
			return nil, err
		}
		if idx > 0 {
			if int(idx) > len(hosts) {
				return nil, errCorruptChunk
			}
			recs[i].Host = hosts[idx-1]
		}
	}

	poBuf := make([]byte, n)
	if _, err := io.ReadFull(br, poBuf); err != nil {
		return nil, err
	}
	for i := 0; i < n; i++ {
		b := poBuf[i]
		pCode := b & 0x0F
		recs[i].Outcome = (b >> 4) & 0x0F
		if pCode >= 11 {
			eIdx := int(pCode - 11)
			if eIdx < len(extraProtos) {
				recs[i].Protocol = extraProtos[eIdx]
			}
		} else {
			recs[i].Protocol = decodeProtoCode(pCode)
		}
	}

	for i := 0; i < n; i++ {
		v, err := readUvarint()
		if err != nil {
			return nil, err
		}
		recs[i].BytesIn = v
	}
	for i := 0; i < n; i++ {
		v, err := readUvarint()
		if err != nil {
			return nil, err
		}
		recs[i].BytesOut = v
	}

	if br.Len() != 0 {
		return nil, errCorruptChunk
	}
	return recs, nil
}
