package app

import (
	"fmt"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func newSimpleSidebarTester(a *App) *ui.Tester {
	a.sbInit()
	p := theme.For(true)
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Width(256).Height(800).Children(func() {
			a.threadListView(c, p, !a.sidebarShown)
		})
	}, 256, 800)
	tt.SetRendering(false)
	return tt
}

func assertSimpleItemsEqual(t *testing.T, label string, got, want []sbSimpleItem) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: got %d items, want %d", label, len(got), len(want))
	}
	for i := range want {
		g, w := got[i], want[i]
		if g.key != w.key || g.isGroup != w.isGroup || g.inGroup != w.inGroup ||
			g.tgFirst != w.tgFirst || g.tgLast != w.tgLast || g.rowIdx != w.rowIdx ||
			g.lgKind != w.lgKind || g.lgDepth != w.lgDepth || g.lgIsLeaf != w.lgIsLeaf {
			t.Fatalf("%s: item %d mismatch:\n got:  %+v\n want: %+v", label, i, g, w)
		}
	}
}

// TestSimpleSidebarMemoSteadyFrames asserts that 10 unchanged UI frames execute
// lgNestIndex and sbBuildSimpleFlatItemsTo only once (on the initial miss),
// reusing cached outputs on the remaining 9 frames.
func TestSimpleSidebarMemoSteadyFrames(t *testing.T) {
	defer func() { inbox = inboxState{} }()
	inbox = inboxState{read: true, open: true}

	a, _ := tlApp(80, 0)
	a.sb.collapsedGroups = map[string]bool{}
	grp := &sbThreadGroup{ID: "g1", Name: "Sprint"}
	for i := 5; i < 12; i++ {
		a.threads[i] = makeGroupedThread(a.threads[i].ID, a.threads[i].Title, grp)
		a.threads[i].UpdatedAt, a.threads[i].CreatedAt = a.threads[0].UpdatedAt, a.threads[0].CreatedAt
	}
	a.sbTouch()

	a.sb.lgNestIdxCalls = 0
	a.sb.simpleItemsCalls = 0

	// NewTester runs frame 1 (cache miss); the loop runs 9 more unchanged frames.
	tt := newSimpleSidebarTester(a)
	for i := 0; i < 9; i++ {
		tt.Invalidate()
		tt.Frame()
	}

	if a.sb.lgNestIdxCalls != 1 {
		t.Fatalf("expected lgNestIndex to run 1 time across 10 steady frames, got %d", a.sb.lgNestIdxCalls)
	}
	if a.sb.simpleItemsCalls != 1 {
		t.Fatalf("expected sbBuildSimpleFlatItemsTo to run 1 time across 10 steady frames, got %d", a.sb.simpleItemsCalls)
	}
}

// TestSimpleSidebarMemoLegionSingleIndex verifies that a single cache-miss
// rebuild runs lgNestIndex exactly once (not twice) when Legion ops are active,
// including when both main and Working trees are populated.
func TestSimpleSidebarMemoLegionSingleIndex(t *testing.T) {
	defer func() { inbox = inboxState{} }()
	inbox = inboxState{read: true, open: true}

	a := New()
	a.threadsReady = true
	a.sidebarShown = true
	a.sb.collapsedGroups = map[string]bool{}
	now := time.Now().UTC()
	at := func(d time.Duration) string { return now.Add(-d).Format(time.RFC3339) }
	a.threads = []api.Thread{
		{ID: "cmd1", Title: "Commander 1", UpdatedAt: at(time.Minute), CreatedAt: at(time.Minute)},
		{ID: "b1", Title: "Bolt: task 1", UpdatedAt: at(2 * time.Minute), CreatedAt: at(2 * time.Minute)},
		{ID: "cmd2", Title: "Commander 2", UpdatedAt: at(3 * time.Minute), CreatedAt: at(3 * time.Minute)},
		{ID: "v1", Title: "Vex: task 2", UpdatedAt: at(4 * time.Minute), CreatedAt: at(4 * time.Minute)},
		{ID: "idle", Title: "Plain chat", UpdatedAt: at(5 * time.Minute), CreatedAt: at(5 * time.Minute)},
	}
	a.current = "idle"
	a.generating["b1"] = true // puts cmd1+b1 Legion tree into Working
	h := a.leadHub()
	h.allAt = time.Now()
	h.all = map[string]api.LeadSummary{
		"alma:cmd1": {
			Ref: "alma:cmd1", Title: "Commander 1", Active: true,
			Children: []string{"alma:b1"},
			ChildItems: []api.LeadSummaryChild{
				{Ref: "alma:b1", N: 1, Agent: "alma", Kind: "alma", Title: "Bolt: task 1", State: "working", Open: api.LeadOpen{ThreadID: "b1"}},
			},
		},
		"alma:cmd2": {
			Ref: "alma:cmd2", Title: "Commander 2", Active: true,
			Children: []string{"alma:v1"},
			ChildItems: []api.LeadSummaryChild{
				{Ref: "alma:v1", N: 1, Agent: "alma", Kind: "alma", Title: "Vex: task 2", State: "done", Open: api.LeadOpen{ThreadID: "v1"}},
			},
		},
	}
	h.legionOps = map[string]api.LegionOp{
		"alma:cmd1": {
			ID: "op1", Lead: "alma:cmd1", State: "active", Task: "op 1",
			Members: []api.LegionMember{{Callsign: "bolt", Role: "eng", Agent: "alma", Ref: "alma:b1", State: "working"}},
		},
		"alma:cmd2": {
			ID: "op2", Lead: "alma:cmd2", State: "active", Task: "op 2",
			Members: []api.LegionMember{{Callsign: "vex", Role: "rev", Agent: "alma", Ref: "alma:v1", State: "done"}},
		},
	}
	h.allVer++
	a.sbStatusTouch()
	a.sbTouch()

	a.sb.lgNestIdxCalls = 0
	tt := newSimpleSidebarTester(a)
	if a.sb.lgNestIdxCalls != 1 {
		t.Fatalf("expected lgNestIndex to run once on Legion cache miss, got %d", a.sb.lgNestIdxCalls)
	}
	if len(a.sb.simple.work) == 0 {
		t.Fatalf("expected Working partition to contain the active Legion tree")
	}

	// Steady frames must not call lgNestIndex again and must keep nest maps intact.
	for i := 0; i < 5; i++ {
		tt.Invalidate()
		tt.Frame()
	}
	if a.sb.lgNestIdxCalls != 1 {
		t.Fatalf("expected lgNestIndex to stay at 1 across steady frames, got %d", a.sb.lgNestIdxCalls)
	}
	if h.nest.kids["cmd1"] == 0 || h.nest.kids["cmd2"] == 0 {
		t.Fatalf("expected h.nest.kids to remain intact on cache hits, got %v", h.nest.kids)
	}
}

// TestSimpleSidebarMemoParityAndInvalidation verifies parity with fresh
// sbBuildSimpleItems across ungrouped, grouped, collapsed, Lead-nested,
// Legion-nested, and Working-split states (including hold expiry).
func TestSimpleSidebarMemoParityAndInvalidation(t *testing.T) {
	defer func() { inbox = inboxState{} }()
	inbox = inboxState{read: true, open: true}

	a := New()
	a.threadsReady = true
	a.sidebarShown = true
	a.sb.collapsedGroups = map[string]bool{}
	now := time.Now().UTC()
	at := func(d time.Duration) string { return now.Add(-d).Format(time.RFC3339) }
	a.threads = []api.Thread{
		{ID: "t0", Title: "Current", UpdatedAt: at(0), CreatedAt: at(0)},
		{ID: "t1", Title: "Lead parent", UpdatedAt: at(time.Minute), CreatedAt: at(time.Minute)},
		{ID: "t2", Title: "Lead child", UpdatedAt: at(2 * time.Minute), CreatedAt: at(2 * time.Minute)},
		{ID: "t3", Title: "Group A", UpdatedAt: at(3 * time.Minute), CreatedAt: at(3 * time.Minute)},
		{ID: "t4", Title: "Group B", UpdatedAt: at(4 * time.Minute), CreatedAt: at(4 * time.Minute)},
		{ID: "t5", Title: "Legion cmd", UpdatedAt: at(5 * time.Minute), CreatedAt: at(5 * time.Minute)},
		{ID: "t6", Title: "Legion member", UpdatedAt: at(6 * time.Minute), CreatedAt: at(6 * time.Minute)},
		{ID: "t7", Title: "Background worker", UpdatedAt: at(7 * time.Minute), CreatedAt: at(7 * time.Minute)},
	}
	a.current = "t0"
	a.sbTouch()

	tt := newSimpleSidebarTester(a)

	verifySteady := func(step string, expectMainRows []int) {
		t.Helper()
		// First frame rebuilds on invalidation; second frame hits cache.
		tt.Invalidate()
		tt.Frame()
		buildsAfterFirst := a.sb.simpleItemsCalls
		tt.Invalidate()
		tt.Frame()
		if a.sb.simpleItemsCalls != buildsAfterFirst {
			t.Fatalf("%s: steady frame unexpectedly rebuilt items (%d -> %d)", step, buildsAfterFirst, a.sb.simpleItemsCalls)
		}
		want := a.sbBuildSimpleItems(expectMainRows)
		// Reset counter increment caused by verification call to sbBuildSimpleItems.
		a.sb.simpleItemsCalls = buildsAfterFirst
		assertSimpleItemsEqual(t, step, a.sb.simpleItems, want)
	}

	// 1. Ungrouped
	verifySteady("ungrouped", a.sbRows())

	// 2. Grouped + toggle collapse
	grp := &sbThreadGroup{ID: "grp1", Name: "Docs"}
	a.threads[3] = makeGroupedThread("t3", "Group A", grp)
	a.threads[4] = makeGroupedThread("t4", "Group B", grp)
	a.sbTouch()
	verifySteady("grouped-open", a.sbRows())

	a.sbToggleGroupCollapsed("grp1")
	verifySteady("grouped-collapsed", a.sbRows())

	// 3. Lead-nested
	h := a.leadHub()
	h.allAt = time.Now()
	h.all = map[string]api.LeadSummary{
		"alma:t1": {Ref: "alma:t1", Title: "Lead parent", Active: true, Children: []string{"alma:t2"}},
	}
	h.allVer++
	verifySteady("lead-nested", a.sbRows())
	if h.nest.depth["t2"] == 0 || h.nest.kids["t1"] == 0 {
		t.Fatalf("lead-nested: expected nest maps to be populated and preserved (depth=%v kids=%v)", h.nest.depth, h.nest.kids)
	}

	// 4. Legion-nested (unfolded so Level-2 Alma leaf populates h.nest.lgLeaf)
	h.all["alma:t5"] = api.LeadSummary{
		Ref: "alma:t5", Title: "Legion cmd", Active: true,
		Children: []string{"alma:t6"},
		ChildItems: []api.LeadSummaryChild{
			{Ref: "alma:t6", N: 1, Agent: "alma", Kind: "alma", Title: "Legion member", State: "done", Open: api.LeadOpen{ThreadID: "t6"}},
		},
	}
	h.legionOps = map[string]api.LegionOp{
		"alma:t5": {
			ID: "op-t5", Lead: "alma:t5", State: "active", Task: "legion",
			Members: []api.LegionMember{{Callsign: "bolt", Role: "eng", Agent: "alma", Ref: "alma:t6", State: "done"}},
		},
	}
	h.allVer++
	a.lgToggleFold(lgCmdFoldKey("alma:t5"), true)
	a.lgToggleFold(lgAgentFoldKey("alma:t5", "bolt"), true)
	verifySteady("legion-nested", a.sbRows())
	if _, ok := h.nest.lgLeaf["t6"]; !ok {
		t.Fatalf("legion-nested: expected h.nest.lgLeaf to preserve leaf entry on cache hit")
	}

	// 5. Collapsed sidebar and back
	a.sidebarShown = false
	tt.Invalidate()
	tt.Frame()
	a.sidebarShown = true
	verifySteady("re-expanded", a.sbRows())

	// 6. Working-split + hold window + hold expiry
	a.generating["t7"] = true
	a.sbStatusTouch()
	tt.Invalidate()
	tt.Frame()
	if len(a.sb.simple.work) != 1 {
		t.Fatalf("working-split: expected 1 working row, got %v", a.sb.simple.work)
	}
	verifySteady("working-split", []int{0, 1, 2, 3, 4, 5, 6})

	// Stop t7: it enters the hold window and stays in Working while hold is active.
	delete(a.generating, "t7")
	a.sbStatusTouch()
	tt.Invalidate()
	tt.Frame()
	if len(a.sb.simple.work) != 1 || a.sb.simple.holdUntil.IsZero() {
		t.Fatalf("working-hold: expected t7 held in Working with non-zero holdUntil, work=%v holdUntil=%v", a.sb.simple.work, a.sb.simple.holdUntil)
	}
	// Steady frame during hold must hit cache.
	buildsDuringHold := a.sb.simpleItemsCalls
	tt.Invalidate()
	tt.Frame()
	if a.sb.simpleItemsCalls != buildsDuringHold {
		t.Fatalf("working-hold: expected cache hit while hold is active")
	}
	// Expire hold and verify cache bypasses automatically.
	inbox.held["t7"] = time.Now().Add(-time.Millisecond)
	tt.Invalidate()
	tt.Frame()
	if len(a.sb.simple.work) != 0 {
		t.Fatalf("working-hold-expired: expected t7 to return to main list, work=%v", a.sb.simple.work)
	}
	verifySteady("working-hold-expired", a.sbRows())
}

// BenchmarkSimpleSidebar measures Simple sidebar threadListView cost on 1,000
// threads across steady frames (memoized cache hit) vs cache-miss rebuilds.
func BenchmarkSimpleSidebar(b *testing.B) {
	defer func() { inbox = inboxState{} }()
	inbox = inboxState{read: true, open: true}

	const nThreads = 1000
	a, _ := tlApp(nThreads, 0)
	a.sb.collapsedGroups = map[string]bool{}
	for g := 0; g < 10; g++ {
		grp := &sbThreadGroup{ID: fmt.Sprintf("grp-%d", g), Name: fmt.Sprintf("Group %d", g)}
		base := 10 + g*8
		for j := 0; j < 6; j++ {
			id := a.threads[base+j].ID
			a.threads[base+j] = makeGroupedThread(id, a.threads[base+j].Title, grp)
			a.threads[base+j].UpdatedAt, a.threads[base+j].CreatedAt = a.threads[0].UpdatedAt, a.threads[0].CreatedAt
		}
	}
	a.sbTouch()

	tt := newSimpleSidebarTester(a)

	b.Run("SteadyFrame_1000Threads", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			tt.Invalidate()
			tt.Frame()
		}
	})

	b.Run("CacheMiss_1000Threads", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			a.sbTouch()
			tt.Invalidate()
			tt.Frame()
		}
	})
}
