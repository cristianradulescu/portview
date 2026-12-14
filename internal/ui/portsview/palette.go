package portsview

import tui "github.com/cristianradulescu/gocuikit"

// The colours portview writes into its views, from the Catppuccin Mocha
// palette (https://catppuccin.com/palette) to match defaultTheme. They are
// SGR codes for tui.Color and need a terminal with 24-bit colour, as the
// theme does.
const (
	fgRed     = "38;2;243;139;168" // red #f38ba8: every interface, removals, failures
	fgYellow  = "38;2;249;226;175" // yellow #f9e2af: warnings, LAN exposure
	fgGreen   = "38;2;166;227;161" // green #a6e3a1: loopback, additions, success
	fgBlue    = "38;2;137;180;250" // blue #89b4fa: established connections
	fgMauve   = "38;2;203;166;247" // mauve #cba6f7: systemd units, special paths
	fgSky     = "38;2;137;220;235" // sky #89dceb: commands, containers, raw kernel text
	fgOverlay = "38;2;127;132;156" // overlay1 #7f849c: secondary text

	// bgSurface is the selected line's background (surface0 #313244),
	// as the theme's selectedLineBgColor.
	bgSurface = "48;2;49;50;68"
	// pill is dark text (base #1e1e2e) on blue, for the state filter in
	// the status bar.
	pill = "38;2;30;30;46;48;2;137;180;250"
)

// dim renders secondary text.
func dim(s string) string { return tui.Color(s, fgOverlay) }
