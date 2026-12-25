package app

import (
	"fmt"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// TestSbRowBufReuse: the sidebar builds its rows into last frame's arrays
// (a.sb.flatBuf, a.sb.itemsBuf). Each frame's rows must still be exactly
// what a fresh build makes, as the list grows, groups and shrinks, and a
// steady list must not allocate new arrays.
func TestSbRowBufReuse(t *testing.T) {
	a, _ := tlApp(60, 0)
	a.sb.collapsedGroups = map[string]bool{}
	tt := ui.NewTester(a.View, 1200, 800)
	tt.SetRendering(false)
	check := func(step string) {
		t.Helper()
		tt.Invalidate()
		tt.Advance(50 * time.Millisecond)
		got := a.sb.simpleItems
		want := a.sbBuildSimpleItems(a.sbRows())
		if len(got) != len(want) {
			t.Fatalf("%s: %d rows, a fresh build makes %d", step, len(got), len(want))
		}
		for i := range want {
			if got[i].key != want[i].key || got[i].isGroup != want[i].isGroup || got[i].inGroup != want[i].inGroup ||
				got[i].tgFirst != want[i].tgFirst || got[i].tgLast != want[i].tgLast || got[i].rowIdx != want[i].rowIdx {
				t.Fatalf("%s: row %d is %+v, a fresh build makes %+v", step, i, got[i], want[i])
			}
		}
		for _, it := range got[len(got):cap(got)] {
			if it.key != "" || it.lgTree != nil {
				t.Fatalf("%s: a stale row past the end: %+v", step, it)
			}
		}
	}
	check("first")
	arr := &a.sb.itemsBuf[:1][0]
	check("again")
	if &a.sb.itemsBuf[:1][0] != arr {
		t.Errorf("a steady sidebar made a new array of rows")
	}
	grp := &sbThreadGroup{ID: "g1", Name: "Group"}
	for i := 3; i < 9; i++ {
		a.threads[i] = makeGroupedThread(a.threads[i].ID, a.threads[i].Title, grp)
		a.threads[i].UpdatedAt, a.threads[i].CreatedAt = a.threads[0].UpdatedAt, a.threads[0].CreatedAt
	}
	a.sbTouch()
	check("grouped")
	a.sb.collapsedGroups["g1"] = true
	check("folded")
	a.threads = a.threads[:20]
	check("shrunk")
	for i := 20; i < 90; i++ {
		ws := "w0"
		th := a.threads[0]
		th.ID, th.Title, th.WorkspaceID = fmt.Sprintf("n%d", i), fmt.Sprintf("New %d", i), &ws
		a.threads = append(a.threads, th)
	}
	check("grown")
}
