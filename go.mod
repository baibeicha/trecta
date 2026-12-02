module github.com/baibeicha/trecta

go 1.27.3

require (
	github.com/baibeicha/flecta v0.0.0
	github.com/baibeicha/flecta/config/yaml v0.0.0
	github.com/baibeicha/flecta/db/sqlite v0.0.0
	github.com/baibeicha/flecta/goatui v0.0.0
	github.com/baibeicha/goatui v0.0.0-20261007082407-321beb4df108
	github.com/baibeicha/trectacore v0.0.0
	github.com/baibeicha/trectacore/tun v0.0.0
	github.com/baibeicha/trectacore/xtransports v0.0.0
	github.com/skip2/go-qrcode v0.0.0-20200617195104-da1b6568686e
	golang.org/x/sys v0.50.0
)

require (
	github.com/andybalholm/brotli v1.0.6 // indirect
	github.com/dustin/go-humanize v1.1.0 // indirect
	github.com/google/btree v1.1.2 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/klauspost/compress v1.17.4 // indirect
	github.com/klauspost/cpuid/v2 v2.0.9 // indirect
	github.com/mattn/go-isatty v0.0.24 // indirect
	github.com/ncruces/go-strftime v1.1.0 // indirect
	github.com/quic-go/qpack v0.6.0 // indirect
	github.com/quic-go/quic-go v0.66.0 // indirect
	github.com/refraction-networking/utls v1.8.2 // indirect
	github.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec // indirect
	golang.org/x/crypto v0.59.0 // indirect
	golang.org/x/exp v0.0.0-20251023183803-a4bb9ffd2546 // indirect
	golang.org/x/net v0.63.0 // indirect
	golang.org/x/text v0.44.0 // indirect
	golang.org/x/time v0.15.0 // indirect
	golang.zx2c4.com/wintun v0.0.0-20230126152724-0fa3db229ce2 // indirect
	golang.zx2c4.com/wireguard v0.0.0-20261024220952-b3bc704ef0ee // indirect
	gopkg.in/yaml.v3 v3.0.1 // indirect
	gvisor.dev/gvisor v0.0.0-20261201175452-c6bccc065a70 // indirect
	lukechampine.com/blake3 v1.5.3 // indirect
	modernc.org/libc v1.80.1 // indirect
	modernc.org/mathutil v1.7.1 // indirect
	modernc.org/memory v1.12.1 // indirect
	modernc.org/sqlite v1.63.0 // indirect
)

replace (
	github.com/baibeicha/flecta => ../../flecta
	github.com/baibeicha/flecta/config/yaml => ../../flecta/config/yaml
	github.com/baibeicha/flecta/db/sqlite => ../../flecta/db/sqlite
	github.com/baibeicha/flecta/goatui => ../../flecta/goatui
	github.com/baibeicha/goatui => ../../goatui
	github.com/baibeicha/trectacore => ../trectacore
	github.com/baibeicha/trectacore/tun => ../trectacore/tun
	github.com/baibeicha/trectacore/xtransports => ../trectacore/xtransports
)
