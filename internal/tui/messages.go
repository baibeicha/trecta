package tui

import (
	"github.com/baibeicha/trecta/internal/daemon"
	"github.com/baibeicha/trectacore"
	"github.com/baibeicha/trectacore/pipeline"
)

type trafficEventMsg struct {
	ev pipeline.TrafficEvent
}

type trafficSnapshotMsg struct {
	events []pipeline.TrafficEvent
}

type statusMsg struct {
	snap trectacore.StatsSnapshot
	err  string
}

type routesMsg struct {
	routes daemon.RoutesSnapshot
	err    string
}

type settingsMsg struct {
	settings daemon.SettingsSnapshot
	err      string
}

type probeMsg struct {
	probe daemon.ProbeOverview
	err   string
}

type clearTrafficMsg struct{}

type refreshRequestMsg struct{}

type reloadResultMsg struct {
	err error
}
