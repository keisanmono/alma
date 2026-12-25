package app

import (
	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/i18n"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

// A reply that fails while the user is elsewhere is marked in the sidebar
// as one that finishes is, but red: the unread dot says a thread needs a
// look, and this one says it needs fixing. Like the unread dot it clears
// when the thread is opened, and the thread's next turn clears it too
// (T3Code #28616 clears a failed badge once the thread is opened; Alma
// had no failed badge at all — a failed background run looked finished).

// ux26OnError is generation_error's mark.
func (a *App) ux26OnError(id string) {
	if id == "" || a.qwQuickChat() {
		return
	}
	st := a.w8()
	if id == a.current && st.focused {
		return
	}
	if st.failed == nil {
		st.failed = map[string]bool{}
	}
	st.failed[id] = true
	a.unread[id] = true
	a.sbStatusTouch()
}

// ux26Failed reports whether id's unread mark is a failure's.
func (a *App) ux26Failed(id string) bool {
	return a.unread[id] && a.w8().failed[id]
}

// ux26Clear is a new turn on id: whatever failed before is behind it.
func (a *App) ux26Clear(id string) {
	if a.w8().failed[id] {
		delete(a.w8().failed, id)
		a.sbStatusTouch()
	}
}

// ux26DotColor is id's unread dot: sky, or red when the reply failed.
func (a *App) ux26DotColor(p *theme.Palette, id string) ui.Color {
	if a.ux26Failed(id) {
		return p.Destructive.Alpha(0.85)
	}
	return sbSky.Alpha(0.7)
}

// ux26DotTip is the dot's tooltip.
func (a *App) ux26DotTip(id string) string {
	if a.ux26Failed(id) {
		return i18n.T("sidebar.unreadFailed", "Failed — unread")
	}
	return i18n.T("sidebar.unreadCompletion", "Finished — unread")
}
