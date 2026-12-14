package portsview

import (
	"context"
	"errors"
	"time"

	tui "github.com/cristianradulescu/gocuikit"
	"github.com/jesseduffield/gocui"

	"github.com/cristianradulescu/portview/internal/actions"
	"github.com/cristianradulescu/portview/internal/commands"
	"github.com/cristianradulescu/portview/internal/explain"
	"github.com/cristianradulescu/portview/internal/hostinfo"
	"github.com/cristianradulescu/portview/internal/inventory"
	"github.com/cristianradulescu/portview/internal/procs"
	"github.com/cristianradulescu/portview/internal/sockets"
)

// View names.
const (
	viewList    = "sockets"
	viewDetails = "details"
	viewStatus  = "status"
	viewFilter  = "filter"
	viewHelp    = "help"
	viewDialog  = "dialog"
	viewLog     = "log"
	viewInspect = "inspect"
	viewEvents  = "events"
	viewUnix    = "unix"
)

// defaultTheme is the built-in theme used when Options.Theme is nil.
const defaultTheme = "catppuccin-mocha"

// logMinHeight is the height (in rows) below which the command log is
// hidden to leave room for the details.
const logMinHeight = 20

// detailsMinScreen is the screen width below which the details pane is
// hidden to leave room for the list.
const detailsMinScreen = 110

// Collector produces snapshots; *inventory.Collector implements it.
type Collector interface {
	Collect(ctx context.Context) (*inventory.Snapshot, error)
}

// Options configure the TUI.
type Options struct {
	Collector Collector
	// Details reads details of one process; defaults to procs.Scanner{}.
	Details func(pid int) (*procs.Details, error)
	// Users resolves UIDs to names; defaults to a new inventory.UserCache.
	Users inventory.UserResolver
	// Interval between automatic refreshes.
	Interval time.Duration
	// Filter is the initial filter.
	Filter inventory.Filter
	// Actions carries out the kill action; defaults to an actions.System
	// without Docker.
	Actions actions.Runner
	// DockerSocket is the Docker API socket portview talks to, for the
	// equivalent commands; "" when Docker is disabled or absent.
	DockerSocket string
	// Clipboard copies text and says how; defaults to tui.Copy.
	Clipboard func(text string) (string, error)
	// ReadRaw finds a socket's line in the /proc/net table at path and
	// explains it; defaults to explain.Read on the real /proc.
	ReadRaw func(path string, s sockets.Socket) (*explain.Report, error)
	// Host reads service names and port sysctls; defaults to
	// hostinfo.Read on the real system. Called once per refresh.
	Host func() *hostinfo.Info
	// Cmdline reads a process's command line for the event log;
	// defaults to procs.Scanner{}.Cmdline.
	Cmdline func(pid int) string
	// ReadUnixRaw finds a Unix socket's line in /proc/net/unix; defaults
	// to explain.ReadUnix.
	ReadUnixRaw func(path string, inode uint64) (*explain.Report, error)
	// UnixAccess explains who may connect to a socket file; defaults to
	// explain.UnixAccess.
	UnixAccess func(path string, euid int, groups []int, userName, groupName func(int) string) explain.Access
	// Theme colours the views and popups; defaults to the
	// catppuccin-mocha preset.
	Theme *tui.Theme
}

// App is the portview TUI.
type App struct {
	opts  Options
	g     *gocui.Gui
	model *Model
	keys  tui.Keymap
	theme *tui.Theme

	stack   *tui.Stack
	prompt  *tui.Prompt
	help    *tui.Popup
	inspect *tui.Popup
	dialog  *tui.Dialog

	// ctx is cancelled when the app quits; background work uses it.
	ctx context.Context
	// async runs work off the UI goroutine and its result (a function)
	// back on it. Tests replace it to run synchronously.
	async tui.Background
	// kill is the kill action in progress, if any.
	kill *killFlow
	// graceScale shortens the SIGTERM/SIGKILL waits in tests.
	graceScale float64
	// flash is a message shown in the status bar until flashUntil.
	flash      string
	flashUntil time.Time

	// log is the command log; logShown is whether its panel fits.
	log      commandLog
	logShown bool

	// host is re-read on every refresh; hz is USER_HZ.
	host *hostinfo.Info
	hz   int64

	// tab is what the left panel shows; ev is the event history.
	tab int
	ev  eventLog
	ux  unixList

	// details of processes read during the current snapshot, by PID;
	// cleared on every refresh so they never get older than one interval.
	details map[int]detailsResult
	// detailsOrigin is the scroll offset of the details pane, reset when
	// the selection changes.
	detailsOrigin int
	detailsKey    inventory.Key
	detailsMax    int
	// detailsUnixKey resets the scroll when the Unix selection changes.
	detailsUnixKey unixKey

	refreshed  time.Time
	refreshReq chan struct{}
}

// Run starts the TUI and blocks until the user quits or ctx is cancelled.
func Run(ctx context.Context, opts Options) error {
	g, err := gocui.NewGui(gocui.NewGuiOpts{OutputMode: gocui.OutputTrue})
	if err != nil {
		return err
	}
	defer g.Close()

	a, err := newApp(g, opts)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	a.ctx = ctx
	defer a.endKill()
	go a.refreshLoop(ctx)
	go func() {
		<-ctx.Done()
		g.Update(func(*gocui.Gui) error { return gocui.ErrQuit })
	}()

	// MainLoop only returns on error; ErrQuit is the normal exit.
	if err := g.MainLoop(); !errors.Is(err, gocui.ErrQuit) {
		return err
	}
	return nil
}

func newApp(g *gocui.Gui, opts Options) (*App, error) {
	if opts.Interval <= 0 {
		opts.Interval = 2 * time.Second
	}
	if opts.Details == nil {
		opts.Details = procs.Scanner{}.Details
	}
	if opts.Users == nil {
		opts.Users = inventory.NewUserCache()
	}
	if opts.Actions == nil {
		opts.Actions = &actions.System{Users: opts.Users}
	}
	if opts.Clipboard == nil {
		opts.Clipboard = tui.Copy
	}
	if opts.ReadRaw == nil {
		opts.ReadRaw = defaultReadRaw(opts.Users)
	}
	if opts.Host == nil {
		opts.Host = func() *hostinfo.Info { return hostinfo.Read("") }
	}
	if opts.Cmdline == nil {
		opts.Cmdline = procs.Scanner{}.Cmdline
	}
	if opts.ReadUnixRaw == nil {
		opts.ReadUnixRaw = explain.ReadUnix
	}
	if opts.UnixAccess == nil {
		opts.UnixAccess = explain.UnixAccess
	}
	if opts.Theme == nil {
		t, err := tui.ThemeConfig{Preset: defaultTheme}.Theme()
		if err != nil {
			return nil, err
		}
		opts.Theme = t
	}
	a := &App{
		opts:       opts,
		g:          g,
		theme:      opts.Theme,
		model:      NewModel(opts.Filter),
		details:    make(map[int]detailsResult),
		refreshReq: make(chan struct{}, 1),
		ctx:        context.Background(),
		log:        newCommandLog(),
		hz:         procs.Scanner{}.ClockTicks(),
		ev:         newEventLog(),
		ux:         newUnixList(),
	}
	a.async = tui.NewBackground(g)
	// Popups go on one stack: Keymap.Modal keeps global keys from acting
	// behind them, and closing one returns the focus to where it was.
	a.stack = tui.NewStack(g)
	a.stack.Theme = a.theme
	a.keys.Modal = a.stack.Active
	a.dialog = &tui.Dialog{Name: viewDialog, Stack: a.stack}
	a.prompt = &tui.Prompt{
		Stack: a.stack,
		// Just above the bottom edge of the list panel.
		Place: func(maxX, maxY int) tui.Rect {
			return tui.Rect{X0: 0, Y0: maxY - 4, X1: listRight(maxX), Y1: maxY - 2}
		},
		Name:     viewFilter,
		Title:    " Filter: port, address, process, PID, user · Enter apply · Esc clear ",
		OnChange: a.setFilterText,
		OnSubmit: func(string) error { return a.prompt.Close() },
		OnCancel: func() error {
			a.setFilterText("")
			return a.prompt.Close()
		},
	}
	a.help = &tui.Popup{Name: viewHelp, Title: " Help · Esc to close ", Stack: a.stack}
	a.inspect = &tui.Popup{Name: viewInspect, Title: " Kernel view · j/k scroll · Esc to close ", Stack: a.stack}

	a.theme.Apply(g)
	g.SetManager(gocui.ManagerFunc(a.layout))
	a.registerKeys()
	if err := a.keys.Apply(g); err != nil {
		return nil, err
	}
	return a, nil
}

// --- refresh -------------------------------------------------------------

func (a *App) refreshLoop(ctx context.Context) {
	t := time.NewTicker(a.opts.Interval)
	defer t.Stop()
	for {
		snap, err := a.opts.Collector.Collect(ctx)
		if ctx.Err() != nil {
			return
		}
		a.g.Update(func(*gocui.Gui) error {
			a.apply(snap, err)
			return nil
		})
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-a.refreshReq:
			t.Reset(a.opts.Interval)
		}
	}
}

// apply installs a collection result. It runs on the UI goroutine.
func (a *App) apply(snap *inventory.Snapshot, err error) {
	if err != nil {
		a.model.SetError(err)
		return
	}
	a.recordEvents(a.model.Snapshot(), snap)
	a.model.SetSnapshot(snap)
	a.refreshed = snap.Taken
	clear(a.details)
	a.host = a.opts.Host()
	a.logSnapshot(snap)
}

type detailsResult struct {
	d   *procs.Details
	err error
}

// selectedDetails returns the details of the selected socket's primary
// owner, reading them at most once per snapshot.
func (a *App) selectedDetails() (*procs.Details, error) {
	e := a.model.Selected()
	if e == nil || e.Primary == nil {
		return nil, nil
	}
	return a.detailsFor(e.Primary.PID)
}

// detailsFor reads a process's details at most once per snapshot.
func (a *App) detailsFor(pid int) (*procs.Details, error) {
	r, ok := a.details[pid]
	if !ok {
		r.d, r.err = a.opts.Details(pid)
		a.details[pid] = r
		if pid != a.log.lastDetails {
			a.log.lastDetails = pid
			a.logOps(commands.DetailsRead(pid, r.err))
		}
	}
	return r.d, r.err
}

func (a *App) requestRefresh() {
	select {
	case a.refreshReq <- struct{}{}:
	default: // one is already pending
	}
}

// --- layout --------------------------------------------------------------

func (a *App) layout(g *gocui.Gui) error {
	maxX, maxY := g.Size()
	if maxX < 20 || maxY < 6 {
		return nil
	}
	bottom := maxY - 2
	listX1 := listRight(maxX)
	showDetails := maxX >= detailsMinScreen

	// The left panel shows one tab; only that tab's view exists.
	left := tabViews[a.tab]
	cv := g.CurrentView()
	hadFocus := cv == nil || cv.Name() == left
	for _, other := range tabViews {
		if other == left {
			continue
		}
		if cv != nil && cv.Name() == other {
			hadFocus = true
		}
		if err := tui.DeleteView(g, other); err != nil {
			return err
		}
	}
	list, created, err := tui.SetView(g, left, tui.Rect{X0: 0, Y0: 0, X1: listX1, Y1: bottom})
	if err != nil {
		return err
	}
	if created {
		a.theme.ApplyView(list)
		list.Highlight = true
		list.HighlightInactive = true
		if hadFocus {
			if _, err := g.SetCurrentView(left); err != nil {
				return err
			}
		}
	}
	if cv := g.CurrentView(); !created && (cv == nil || !viewExists(g, cv.Name())) {
		// A popup closed towards the other tab's view (gocui keeps a
		// deleted view as current): focus this one.
		if _, err := g.SetCurrentView(left); err != nil {
			return err
		}
	}
	switch a.tab {
	case tabEvents:
		a.renderEvents(list)
	case tabUnix:
		a.renderUnix(list)
	default:
		a.renderList(list)
	}

	detailsY1 := bottom
	a.logShown = showDetails && bottom >= logMinHeight
	if a.logShown {
		detailsY1 = bottom - min(14, max(6, bottom/3)) - 1
	}
	if showDetails {
		d, created, err := tui.SetView(g, viewDetails, tui.Rect{X0: listX1 + 1, Y0: 0, X1: maxX - 1, Y1: detailsY1})
		if err != nil {
			return err
		}
		if created {
			a.theme.ApplyView(d)
			d.Title = " Details "
		}
		a.renderDetails(d)
	} else {
		if g.CurrentView() != nil && g.CurrentView().Name() == viewDetails {
			if _, err := g.SetCurrentView(viewList); err != nil {
				return err
			}
		}
		if err := tui.DeleteView(g, viewDetails); err != nil {
			return err
		}
	}
	if a.logShown {
		lv, created, err := tui.SetView(g, viewLog, tui.Rect{X0: listX1 + 1, Y0: detailsY1 + 1, X1: maxX - 1, Y1: bottom})
		if err != nil {
			return err
		}
		if created {
			a.theme.ApplyView(lv)
		}
		a.renderLog(lv)
	} else {
		if cv := g.CurrentView(); cv != nil && cv.Name() == viewLog {
			if _, err := g.SetCurrentView(viewList); err != nil {
				return err
			}
		}
		if err := tui.DeleteView(g, viewLog); err != nil {
			return err
		}
	}

	status, created, err := tui.SetView(g, viewStatus, tui.Rect{X0: 0, Y0: maxY - 2, X1: maxX, Y1: maxY})
	if err != nil {
		return err
	}
	if created {
		a.theme.ApplyView(status)
		status.Frame = false
	}
	status.Clear()
	focus := viewList
	if cv := g.CurrentView(); cv != nil {
		focus = cv.Name()
	}
	statusText := statusLeft(a.model, a.refreshed)
	if msg := a.flashMessage(); msg != "" {
		statusText = msg
	}
	hints := a.keys.Hints(focus)
	for i, h := range hints {
		hints[i] = a.theme.Options.Render(h)
	}
	status.WriteString(tui.JoinStatus(statusText, hints, maxX-1))

	return a.stack.Layout(g)
}

// listRight is the right edge of the list panel on a screen maxX wide: the
// details pane takes the rest when the screen is wide enough for it.
func listRight(maxX int) int {
	if maxX >= detailsMinScreen {
		return maxX - min(64, maxX*2/5) - 1
	}
	return maxX - 1
}

func (a *App) renderList(v *gocui.View) {
	w, h := v.InnerSize()
	a.model.SetHeight(h - 1) // first line is the header
	// gocui leaves focus tracking to the app: dim the selection when
	// another view (prompt, help) has the focus.
	v.HighlightInactive = a.g.CurrentView() != v
	v.Tabs, v.TabIndex = a.tabTitles(), tabSockets
	v.Clear()
	v.WriteString(renderList(a.model, w))
	l := a.model.List()
	v.SetOrigin(0, 0)
	v.Highlight = l.Selected >= 0
	if l.Selected >= 0 {
		v.SetCursor(0, 1+l.Selected-l.Origin)
	} else {
		v.SetCursor(0, 0)
	}
}

func (a *App) renderDetails(v *gocui.View) {
	if a.tab != tabSockets {
		w, h := v.InnerSize()
		v.Clear()
		if a.tab == tabEvents {
			v.WriteString(a.renderEventDetails(w))
		} else {
			if a.ux.sel != a.detailsUnixKey {
				a.detailsUnixKey, a.detailsOrigin = a.ux.sel, 0
			}
			v.WriteString(a.renderUnixDetails(w))
		}
		if a.model.Snapshot() != nil {
			v.WriteString("\n" + renderCommands(a.equivalentCommands(), w))
		}
		a.detailsMax = max(0, v.ViewLinesHeight()-h)
		a.detailsOrigin = min(a.detailsOrigin, a.detailsMax)
		v.SetOrigin(0, a.detailsOrigin)
		return
	}
	e := a.model.Selected()
	if e != nil && e.Key() != a.detailsKey {
		a.detailsKey, a.detailsOrigin = e.Key(), 0
	}
	in := detailsInput{entry: e, snap: a.model.Snapshot(), users: a.opts.Users, now: time.Now(), host: a.host, hz: a.hz}
	if in.snap != nil {
		in.privileged = in.snap.Privileged
	}
	in.proc, in.procErr = a.selectedDetails()
	in.width, _ = v.InnerSize()
	v.Clear()
	v.WriteString(renderDetails(in))
	if in.snap != nil {
		v.WriteString("\n" + renderCommands(a.equivalentCommands(), in.width))
	}
	_, h := v.InnerSize()
	a.detailsMax = max(0, v.ViewLinesHeight()-h)
	a.detailsOrigin = min(a.detailsOrigin, a.detailsMax)
	v.SetOrigin(0, a.detailsOrigin)
}

func (a *App) scrollDetails(delta int) {
	a.detailsOrigin = max(0, min(a.detailsOrigin+delta, a.detailsMax))
}

func viewExists(g *gocui.Gui, name string) bool {
	_, err := g.View(name)
	return err == nil
}

func (a *App) focus(view string) error {
	if _, err := a.g.SetCurrentView(view); err != nil {
		if tui.IsUnknownView(err) {
			return nil // e.g. details hidden on a narrow screen
		}
		return err
	}
	return nil
}

// --- actions -------------------------------------------------------------

func (a *App) setFilterText(text string) {
	a.model.UpdateFilter(func(f *inventory.Filter) { f.Text = text })
}

func (a *App) setState(s inventory.StateFilter) {
	a.model.UpdateFilter(func(f *inventory.Filter) { f.State = s })
}

// toggleProto shows only p, or both protocols if only p is already shown.
func (a *App) toggleProto(p sockets.Proto) {
	a.model.UpdateFilter(func(f *inventory.Filter) {
		if f.OnlyProto == p {
			f.OnlyProto = 0
		} else {
			f.OnlyProto = p
		}
	})
}

// toggleFamily shows only fam, or both families if only fam is shown.
func (a *App) toggleFamily(fam sockets.Family) {
	a.model.UpdateFilter(func(f *inventory.Filter) {
		if f.OnlyFamily == fam {
			f.OnlyFamily = 0
		} else {
			f.OnlyFamily = fam
		}
	})
}

func (a *App) openFilter() error {
	return a.prompt.Open(a.model.Filter().Text)
}

func (a *App) openHelp() error {
	return a.help.Open(helpText(&a.keys))
}
