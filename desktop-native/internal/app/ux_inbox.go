package app

import (
	"strconv"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/i18n"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

// The time-sorted sidebar is an inbox, after T3Code's: a thread an agent
// is working on in the background folds into a Working group at the top,
// so a fleet of agents moving through their steps
// doesn't keep reshuffling the list under the user. A thread leaves the
// group when it needs the user: its run ends (it is back at the top of the
// list, unread), or it asks for an approval or an answer, or it failed.
// The open thread never folds, and a thread that has just stopped stays
// folded inboxHold longer, so one that goes straight into its next step
// (a background wake, a queued message) doesn't flicker out and back.
//
// The open thread is never hidden by the fold, yet it still counts: while
// it runs the Working header stays and counts it, and with the group
// expanded it sits in the group. Without that, opening the running
// thread took the header (and its spinner) away, and opening any other
// thread brought it back.
//
// Closing the group by hand folds the open thread too, while it runs: with
// it the only thread at work, the chevron only moved it between the group
// and the list, so closing seemed to do nothing and the running thread
// stayed in sight (tangcuyu, Linux). A thread that starts running while
// open, with the group closed, still stays in the list.
//
// The group starts expanded, so what is running is in sight (Discord:
// Alex, "进行中默认自动打开"); closing it is remembered (inboxOpenPref).

const inboxHold = 2 * time.Second

// inboxOpenPref remembers the Working group closed ("0") or open.
const inboxOpenPref = "alma.sidebar.workingOpen"

type inboxState struct {
	open   bool                 // the group shown expanded
	read   bool                 // open was read from inboxOpenPref
	extra  int                  // the open thread, working but shown in the list
	shut   string               // the open thread, folded with the group by hand
	held   map[string]time.Time // stopped working, folded until then
	folded map[string]bool      // last frame's fold
	timer  *time.Timer          // redraws when a hold runs out
	work   []int                // this frame's folded rows
	rest   []int                // this frame's other rows
}

var inbox inboxState

// inboxFolds reports whether thread id folds into Working now.
func (a *App) inboxFolds(id string, now time.Time) bool {
	if id == a.current {
		return false
	}
	return a.inboxWorking(id, now)
}

// inboxWorking reports whether thread id belongs in Working, the open
// thread included.
func (a *App) inboxWorking(id string, now time.Time) bool {
	if id == "" {
		return false
	}
	if sbWaitingCounts != nil {
		if ap, q := sbWaitingCounts(a, id); ap > 0 || q > 0 {
			return false // it needs the user
		}
	}
	if a.ux26Failed(id) {
		return false
	}
	if a.sbThreadWorking(id) {
		return true
	}
	until, ok := inbox.held[id]
	return ok && now.Before(until)
}

// inboxEarliestHold returns the earliest active hold expiry timestamp in
// inbox.held, or the zero Time when no thread is in the hold window.
func inboxEarliestHold() time.Time {
	if len(inbox.held) == 0 {
		return time.Time{}
	}
	var earliest time.Time
	for _, until := range inbox.held {
		if earliest.IsZero() || until.Before(earliest) {
			earliest = until
		}
	}
	return earliest
}

// inboxSplit parts the rows into the Working group and the rest, keeping
// nested lead/legion/fork trees united so a running member never detaches
// from its commander as a standalone row.
func (a *App) inboxSplit(rows []int) (work, rest []int) {
	return a.inboxSplitWith(rows, a.lgNestIndex(rows))
}

// inboxSplitWith is inboxSplit reusing a precomputed *lgNestIdx so the caller
// does not rebuild the Legion index twice in the same frame.
func (a *App) inboxSplitWith(rows []int, lgIdx *lgNestIdx) (work, rest []int) {
	st := &inbox
	if !st.read {
		st.read = true
		var v string
		artPrefGet(inboxOpenPref, &v)
		st.open = v != "0"
	}
	if st.held == nil {
		st.held, st.folded = map[string]time.Time{}, map[string]bool{}
	}
	now := time.Now()
	work, rest = st.work[:0], st.rest[:0]
	st.extra = 0
	next := map[string]bool{}

	parent := a.sbNestParents()
	var lgGroup map[string]string
	if lgIdx != nil {
		lgGroup = lgIdx.groupOf
	}
	grouped := len(parent) > 0 || len(lgGroup) > 0

	if !grouped {
		for _, ri := range rows {
			if ri < 0 || ri >= len(a.threads) { // a ghost: a deleted row lifting away
				rest = append(rest, ri)
				continue
			}
			id := a.threads[ri].ID
			if st.folded[id] && !a.sbThreadWorking(id) {
				if _, ok := st.held[id]; !ok {
					st.held[id] = now.Add(inboxHold)
					a.inboxWake()
				}
			} else if a.sbThreadWorking(id) {
				delete(st.held, id)
			}
			if a.inboxFolds(id, now) {
				work = append(work, ri)
				next[id] = true
			} else if id == a.current && a.inboxWorking(id, now) {
				if st.open || st.shut == id {
					work = append(work, ri) // expanded: it stays where it was opened
				} else {
					rest = append(rest, ri)
					st.extra++
				}
			} else {
				rest = append(rest, ri)
			}
		}
	} else {
		inRows := make(map[string]bool, len(rows))
		for _, ri := range rows {
			if ri >= 0 && ri < len(a.threads) {
				id := a.threads[ri].ID
				inRows[id] = true
				if st.folded[id] && !a.sbThreadWorking(id) {
					if _, ok := st.held[id]; !ok {
						st.held[id] = now.Add(inboxHold)
						a.inboxWake()
					}
				} else if a.sbThreadWorking(id) {
					delete(st.held, id)
				}
			}
		}
		type treeAgg struct {
			anyWork    bool
			anyNeed    bool
			hasCurrent bool
		}
		agg := make(map[string]*treeAgg, len(rows))
		rootOf := make(map[string]string, len(rows))
		for _, ri := range rows {
			if ri < 0 || ri >= len(a.threads) {
				continue
			}
			id := a.threads[ri].ID
			rk := a.sbTreeRoot(id, parent, inRows, lgGroup)
			rootOf[id] = rk
			g := agg[rk]
			if g == nil {
				g = &treeAgg{}
				agg[rk] = g
			}
			if id == a.current {
				g.hasCurrent = true
			}
			if sbWaitingCounts != nil {
				if ap, q := sbWaitingCounts(a, id); ap > 0 || q > 0 {
					g.anyNeed = true
				}
			}
			if a.ux26Failed(id) {
				g.anyNeed = true
			}
			if a.inboxWorking(id, now) {
				g.anyWork = true
			}
		}
		foldTree := make(map[string]bool, len(agg))
		for rk, g := range agg {
			if !g.anyWork || g.anyNeed {
				continue
			}
			if g.hasCurrent {
				if st.open || (a.current != "" && st.shut == a.current) {
					foldTree[rk] = true
				} else {
					st.extra++
				}
				continue
			}
			foldTree[rk] = true
		}
		for _, ri := range rows {
			if ri < 0 || ri >= len(a.threads) {
				rest = append(rest, ri)
				continue
			}
			id := a.threads[ri].ID
			if foldTree[rootOf[id]] {
				work = append(work, ri)
				if a.inboxWorking(id, now) {
					next[id] = true
				}
			} else {
				rest = append(rest, ri)
			}
		}
	}

	for id, until := range st.held {
		if !now.Before(until) || !next[id] {
			delete(st.held, id)
		}
	}
	if st.shut != "" && (st.shut != a.current || !a.inboxWorking(st.shut, now)) {
		st.shut = ""
	}
	st.folded, st.work, st.rest = next, work, rest
	return work, rest
}

// inboxWake asks for a frame once the hold runs out.
func (a *App) inboxWake() {
	if inbox.timer != nil {
		inbox.timer.Stop()
	}
	inbox.timer = time.AfterFunc(inboxHold+50*time.Millisecond, func() { a.update(func() {}) })
}

// inboxHeader is the Working group's row: chevron, spinner, label, count.
func (a *App) inboxHeader(c *ui.Context, p *theme.Palette, n int) {
	label := i18n.T("sidebar.working", "Working")
	b := ui.ButtonBase(c.Key("inbox-working")).Radius(radiusXl).Padding(4.875, 9.75).Gap(6.5).AlignItems(ui.Center).Label(label).Margin(0, 0, 3.25, 0)
	fg := p.MutedForeground
	if b.Hovered() {
		fg = p.Foreground
	}
	b.Transition(colorFade(hoverDuration))
	fg = fadeColor(b, fgKey{}, fg, hoverDuration)
	b.Children(func() {
		ch := sbIChevronRight
		if inbox.open {
			ch = sbIChevronDown
		}
		ui.Icon(c, ch).Size(12, 12).TextColor(fg).Shrink(0)
		ui.Text(c, label).Grow(1).TextAlign(ui.Start).MaxLines(1).Ellipsis("…").FontSize(textXs).LineHeight(lhXs).FontWeight(500).TextColor(fg)
		ui.Spinner(c).FontSize(textXs).LineHeight(lhXs).TextColor(fg)
		ui.Text(c, strconv.Itoa(n)).FontSize(10).LineHeight(1.3).FontFeatures("tnum").TextColor(fg).NoWrap()
	})
	if b.Clicked() {
		inbox.open = !inbox.open
		inbox.shut = ""
		v := "0"
		if inbox.open {
			v = "1"
		}
		artPrefSet(inboxOpenPref, v)
		if !inbox.open && a.inboxWorking(a.current, time.Now()) {
			inbox.shut = a.current
		}
		a.sbStatusTouch()
	}
}
