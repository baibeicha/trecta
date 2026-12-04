// Package tui implements the interactive terminal dashboard for trecta
// powered by flecta/goatui.
package tui

import (
	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/di"
	fgui "github.com/baibeicha/flecta/goatui"
	"github.com/baibeicha/flecta/web/health"
	"github.com/baibeicha/flecta/web/metrics"
	"github.com/baibeicha/trecta/internal/daemon"
)

// BackendHealthHookDeps injects optional local/remote sources and health registry.
type BackendHealthHookDeps struct {
	di.In

	Daemon *daemon.Daemon   `optional:"true"`
	Source DataSource       `optional:"true"`
	Health *health.Registry `optional:"true"`
	Logs   *fgui.LogBuffer  `optional:"true"`
}

// BackendHealthRegistrar wires trecta backend/TUN/SysProxy health checks and
// remote log streaming into flecta's Inspector during DI container build.
type BackendHealthRegistrar struct{}

type healthCheckRegistrar interface {
	RegisterHealthChecks(r *health.Registry)
}

type logBufferSetter interface {
	SetLogBuffer(buf *fgui.LogBuffer)
}

// NewBackendHealthRegistrar registers backend health checks when *health.Registry is present.
func NewBackendHealthRegistrar(deps BackendHealthHookDeps) *BackendHealthRegistrar {
	if deps.Health != nil {
		switch s := deps.Source.(type) {
		case healthCheckRegistrar:
			s.RegisterHealthChecks(deps.Health)
		default:
			if deps.Daemon != nil {
				deps.Daemon.RegisterHealthChecks(deps.Health)
			}
		}
	}
	if deps.Logs != nil {
		if setter, ok := deps.Source.(logBufferSetter); ok {
			setter.SetLogBuffer(deps.Logs)
		}
	}
	return &BackendHealthRegistrar{}
}

// Run starts the standalone GoatUI dashboard connected to a remote trecta
// Control API at controlURL.
func Run(controlURL string, opts ...fgui.Option) error {
	src := NewRemoteSource(controlURL)
	health.Enable()
	metrics.Enable()
	fgui.Enable(opts...)
	fgui.EnableInspector()

	app := flecta.New(
		flecta.Set("flecta.goatui.title", "trecta"),
		flecta.Set("flecta.goatui.mode", fgui.ModeApp),
		flecta.Set("flecta.goatui.fps", 60),
		flecta.Value[DataSource](src),
		flecta.Of(func() fgui.InspectorProvider { return src }),
		flecta.Of(NewBackendHealthRegistrar),
		flecta.Of(NewDashboard),
	)
	return fgui.Run(app)
}
