// Package tui implements the interactive terminal dashboard for trecta
// powered by flecta/goatui.
package tui

import (
	"github.com/baibeicha/flecta"
	fgui "github.com/baibeicha/flecta/goatui"
)

// Run starts the standalone GoatUI dashboard connected to a remote trecta
// Control API at controlURL.
func Run(controlURL string, opts ...fgui.Option) error {
	src := NewRemoteSource(controlURL)
	fgui.Enable(opts...)
	fgui.EnableInspector()

	app := flecta.New(
		flecta.Set("flecta.goatui.title", "trecta"),
		flecta.Set("flecta.goatui.mode", fgui.ModeApp),
		flecta.Set("flecta.goatui.fps", 60),
		flecta.Value[DataSource](src),
		flecta.Of(NewDashboard),
	)
	return fgui.Run(app)
}
