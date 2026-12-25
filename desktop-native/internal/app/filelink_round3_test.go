package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/herdr"
	"github.com/yetone/alma/desktop-native/internal/i18n"
)

func round3SaturateProbeQueue(t *testing.T, prefix string) (release func(), drained <-chan struct{}) {
	t.Helper()

	workersEntered := make(chan struct{}, fileLinkProbeWorkers+4)
	gate := make(chan struct{})
	var drainedCount atomic.Int32
	drainedCh := make(chan struct{}, 1)
	const totalBlockerJobs = fileLinkProbeWorkers + fileLinkProbeCap

	restoreStat := fileLinkSetStat(func(p string) (os.FileInfo, error) {
		if strings.HasPrefix(p, prefix) {
			select {
			case workersEntered <- struct{}{}:
			default:
			}
			<-gate
			if drainedCount.Add(1) == totalBlockerJobs {
				select {
				case drainedCh <- struct{}{}:
				default:
				}
			}
			return nil, os.ErrNotExist
		}
		return os.Stat(p)
	})

	var closeOnce sync.Once
	releaseFn := func() {
		closeOnce.Do(func() {
			close(gate)
		})
	}
	t.Cleanup(func() {
		releaseFn()
		restoreStat()
	})

	for i := range fileLinkProbeWorkers {
		hdcIsFileCached(fmt.Sprintf("%sw-%d.go", prefix, i))
	}
	for range fileLinkProbeWorkers {
		select {
		case <-workersEntered:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for probe workers to block")
		}
	}
	for i := range fileLinkProbeCap {
		hdcIsFileCached(fmt.Sprintf("%sq-%d.go", prefix, i))
	}

	return releaseFn, drainedCh
}

// Scenario 1: Multi-workspace priority & left/right-click consistency.
// When primary/README.md is unprobed while secondary/README.md is already cached
// as existing, rendering must never mistakenly pick secondary/README.md during
// probing or queue saturation, and left-click vs right-click must always agree.
func TestRound3Scenario1_MultiWorkspacePriorityAndClickConsistency(t *testing.T) {
	t.Setenv("ALMA_NATIVE_PREFS", filepath.Join(t.TempDir(), "ui-prefs.json"))
	i18n.SetLanguage("en")
	t.Cleanup(func() { i18n.SetLanguage("en") })

	setupMultiWorkspaceApp := func(t *testing.T, primary, secondary string) (*App, *hdcSel) {
		t.Helper()
		a := New()
		wsChild := "ws-secondary"
		a.threads = []api.Thread{{ID: "t-child", WorkspaceID: &wsChild}}
		a.sb.workspaces = []api.Workspace{{ID: wsChild, Path: secondary}}
		sel := &hdcSel{
			HostID: herdr.LocalHostID,
			Pane:   herdr.ChatPane{ID: "p-lead", Cwd: primary},
		}
		a.leadHub().refs[leadSelRef(sel)] = &leadRef{
			ref: leadSelRef(sel),
			links: &api.LeadLinks{
				Ref: leadSelRef(sel),
				Children: []api.LeadChild{
					{Ref: "alma:t-child", Kind: "alma", Open: api.LeadOpen{ThreadID: "t-child"}},
				},
			},
		}
		oldSelect := hdcTestSelect
		hdcTestSelect = func(*App) *hdcSel { return sel }
		t.Cleanup(func() { hdcTestSelect = oldSelect })
		return a, sel
	}

	menuCopyPath := func(t *testing.T, items []ui.LinkMenuItem) string {
		t.Helper()
		var copied string
		oldCopy := brLinkCopy
		brLinkCopy = func(s string) { copied = s }
		defer func() { brLinkCopy = oldCopy }()
		for _, it := range items {
			if it.Label == i18n.T("chat.endResource.copyPath", "Copy path") {
				it.Run()
				return copied
			}
		}
		t.Fatalf("Copy path item not found in menu: %+v", items)
		return ""
	}

	t.Run("PrimaryExists_DuringProbingAndAfter", func(t *testing.T) {
		fileLinkResetAllCaches()
		t.Cleanup(fileLinkResetAllCaches)

		primary, secondary := t.TempDir(), t.TempDir()
		primaryReadme := leadLinksWrite(t, filepath.Join(primary, "README.md"))
		secondaryReadme := leadLinksWrite(t, filepath.Join(secondary, "README.md"))
		a, sel := setupMultiWorkspaceApp(t, primary, secondary)

		// Pre-warm secondary/README.md in cache; leave primary/README.md cold.
		if !hdcIsFile(secondaryReadme) {
			t.Fatal("failed to warm secondary/README.md")
		}

		restoreDelay := fileLinkSetRedrawDelay(0)
		t.Cleanup(restoreDelay)
		redrawCh := make(chan struct{}, 8)
		restoreRedraw := fileLinkRegisterRedraw(func() {
			select {
			case redrawCh <- struct{}{}:
			default:
			}
		})
		t.Cleanup(restoreRedraw)

		primaryEntered := make(chan struct{}, 4)
		primaryRelease := make(chan struct{})
		restoreStat := fileLinkSetStat(func(p string) (os.FileInfo, error) {
			if p == primaryReadme {
				select {
				case primaryEntered <- struct{}{}:
				default:
				}
				<-primaryRelease
			}
			return os.Stat(p)
		})
		var releaseOnce sync.Once
		releasePrimary := func() { releaseOnce.Do(func() { close(primaryRelease) }) }
		t.Cleanup(func() {
			releasePrimary()
			restoreStat()
		})

		dirs := a.hdcLinkDirsCached(sel)
		if len(dirs) < 2 || dirs[0] != primary || dirs[1] != secondary {
			t.Fatalf("hdcLinkDirsCached = %v, want [%s %s ...]", dirs, primary, secondary)
		}

		// Cold render while primary/README.md is unprobed: must NOT pick secondary/README.md.
		if abs, _ := fileLinkFindCached("README.md", dirs, ""); abs != "" {
			t.Fatalf("during cold probe, fileLinkFindCached picked %q instead of waiting for primary", abs)
		}
		if abs, _, _, _ := hdcFileLinkPathInCached("README.md", dirs, ""); abs != "" {
			t.Fatalf("during cold probe, hdcFileLinkPathInCached picked %q instead of waiting for primary", abs)
		}
		if got := hdcReplyLinkedIn("See `README.md`.", dirs, ""); strings.Contains(got, "alma-file:") {
			t.Fatalf("during cold probe, hdcReplyLinkedIn linked prematurely: %q", got)
		}

		select {
		case <-primaryEntered:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for background probe of primary/README.md")
		}

		// Still in flight: must still NOT pick secondary/README.md.
		if abs, _ := fileLinkFindCached("README.md", dirs, ""); abs != "" {
			t.Fatalf("while primary probe in flight, fileLinkFindCached picked %q", abs)
		}

		// Release primary probe and wait for redraw notification.
		releasePrimary()
		select {
		case <-redrawCh:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for redraw after primary/README.md probe")
		}

		// After probe: cached lookup, reply linking, right-click menu, and left-click all resolve to primary/README.md.
		if abs, _ := fileLinkFindCached("README.md", dirs, ""); abs != primaryReadme {
			t.Fatalf("after probe, fileLinkFindCached = %q, want %q", abs, primaryReadme)
		}
		if got := hdcReplyLinkedIn("See `README.md`.", dirs, ""); !strings.Contains(got, "alma-file:README.md") {
			t.Fatalf("after probe, hdcReplyLinkedIn did not link README.md: %q", got)
		}

		// Verify left-click (hdcOpenFileLink) and right-click (hdcFileLinkMenu) both resolve to primaryReadme.
		if !a.hdcOpenFileLink(hdcFileScheme+"README.md", 0) {
			t.Fatal("hdcOpenFileLink returned false")
		}
		leftTarget := a.artS().files.pending
		if leftTarget == "" {
			leftTarget = a.artS().files.selected
		}
		if leftTarget != primaryReadme {
			t.Fatalf("left-click resolved to %q, want %q", leftTarget, primaryReadme)
		}

		// Right-click with both bound menu link and raw/alma-file link.
		boundLink := hdcMenuLink(primaryReadme, 0, 0)
		itemsBound, ok := a.hdcFileLinkMenu(boundLink)
		if !ok {
			t.Fatal("hdcFileLinkMenu(boundLink) returned false")
		}
		if got := menuCopyPath(t, itemsBound); got != primaryReadme {
			t.Fatalf("right-click copy path (bound) = %q, want %q", got, primaryReadme)
		}
		itemsRaw, ok := a.hdcFileLinkMenu("README.md")
		if !ok {
			t.Fatal("hdcFileLinkMenu(raw) returned false")
		}
		if got := menuCopyPath(t, itemsRaw); got != primaryReadme {
			t.Fatalf("right-click copy path (raw) = %q, want %q", got, primaryReadme)
		}
	})

	t.Run("PrimaryMissing_FallsThroughAfterProbe", func(t *testing.T) {
		fileLinkResetAllCaches()
		t.Cleanup(fileLinkResetAllCaches)

		primary, secondary := t.TempDir(), t.TempDir()
		primaryReadme := filepath.Join(primary, "README.md") // genuinely does NOT exist
		secondaryReadme := leadLinksWrite(t, filepath.Join(secondary, "README.md"))
		a, sel := setupMultiWorkspaceApp(t, primary, secondary)

		if !hdcIsFile(secondaryReadme) {
			t.Fatal("failed to warm secondary/README.md")
		}

		restoreDelay := fileLinkSetRedrawDelay(0)
		t.Cleanup(restoreDelay)
		redrawCh := make(chan struct{}, 8)
		restoreRedraw := fileLinkRegisterRedraw(func() {
			select {
			case redrawCh <- struct{}{}:
			default:
			}
		})
		t.Cleanup(restoreRedraw)

		primaryEntered := make(chan struct{}, 4)
		primaryRelease := make(chan struct{})
		restoreStat := fileLinkSetStat(func(p string) (os.FileInfo, error) {
			if p == primaryReadme {
				select {
				case primaryEntered <- struct{}{}:
				default:
				}
				<-primaryRelease
			}
			return os.Stat(p)
		})
		var releaseOnce sync.Once
		releasePrimary := func() { releaseOnce.Do(func() { close(primaryRelease) }) }
		t.Cleanup(func() {
			releasePrimary()
			restoreStat()
		})

		dirs := a.hdcLinkDirsCached(sel)
		// Before primary is confirmed missing, must NOT pick secondary.
		if abs, _ := fileLinkFindCached("README.md", dirs, ""); abs != "" {
			t.Fatalf("before primary confirmed missing, fileLinkFindCached picked %q", abs)
		}
		select {
		case <-primaryEntered:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for primary/README.md stat")
		}

		// Release primary stat -> returns ErrNotExist -> must notify redraw so secondary becomes active.
		releasePrimary()
		select {
		case <-redrawCh:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for redraw after primary/README.md resolved missing")
		}

		if abs, _ := fileLinkFindCached("README.md", dirs, ""); abs != secondaryReadme {
			t.Fatalf("after primary confirmed missing, fileLinkFindCached = %q, want %q", abs, secondaryReadme)
		}
		if got := hdcReplyLinkedIn("See `README.md`.", dirs, ""); !strings.Contains(got, "alma-file:README.md") {
			t.Fatalf("after primary confirmed missing, hdcReplyLinkedIn = %q, want linked", got)
		}

		// Both left-click and right-click must resolve to secondaryReadme.
		if !a.hdcOpenFileLink(hdcFileScheme+"README.md", 0) {
			t.Fatal("hdcOpenFileLink returned false")
		}
		leftTarget := a.artS().files.pending
		if leftTarget == "" {
			leftTarget = a.artS().files.selected
		}
		if leftTarget != secondaryReadme {
			t.Fatalf("left-click resolved to %q, want %q", leftTarget, secondaryReadme)
		}
		items, ok := a.hdcFileLinkMenu(hdcFileScheme + "README.md")
		if !ok {
			t.Fatal("hdcFileLinkMenu returned false")
		}
		if got := menuCopyPath(t, items); got != secondaryReadme {
			t.Fatalf("right-click copy path = %q, want %q", got, secondaryReadme)
		}
	})

	t.Run("QueueSaturation_NeverPicksSecondaryAndClickMatches", func(t *testing.T) {
		fileLinkResetAllCaches()
		t.Cleanup(fileLinkResetAllCaches)

		primary, secondary := t.TempDir(), t.TempDir()
		primaryReadme := leadLinksWrite(t, filepath.Join(primary, "README.md"))
		secondaryReadme := leadLinksWrite(t, filepath.Join(secondary, "README.md"))
		a, sel := setupMultiWorkspaceApp(t, primary, secondary)

		if !hdcIsFile(secondaryReadme) {
			t.Fatal("failed to warm secondary/README.md")
		}

		releaseQueue, drained := round3SaturateProbeQueue(t, "/r3-s1-sat/")

		dirs := a.hdcLinkDirsCached(sel)
		// Queue is full: primary/README.md cannot enqueue; must NOT pick secondary/README.md.
		if abs, _ := fileLinkFindCached("README.md", dirs, ""); abs != "" {
			t.Fatalf("under queue saturation, fileLinkFindCached picked %q instead of deferring", abs)
		}
		if abs, _, _, _ := hdcFileLinkPathInCached("README.md", dirs, ""); abs != "" {
			t.Fatalf("under queue saturation, hdcFileLinkPathInCached picked %q", abs)
		}

		// Right-click on unbound link and left-click must both resolve to primaryReadme.
		items, ok := a.hdcFileLinkMenu("README.md")
		if !ok {
			t.Fatal("hdcFileLinkMenu(raw) returned false")
		}
		if got := menuCopyPath(t, items); got != primaryReadme {
			t.Fatalf("right-click copy path under saturation = %q, want %q", got, primaryReadme)
		}
		if !a.hdcOpenFileLink("README.md", 0) {
			t.Fatal("hdcOpenFileLink returned false")
		}
		leftTarget := a.artS().files.pending
		if leftTarget == "" {
			leftTarget = a.artS().files.selected
		}
		if leftTarget != primaryReadme {
			t.Fatalf("left-click under saturation = %q, want %q", leftTarget, primaryReadme)
		}

		releaseQueue()
		select {
		case <-drained:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for saturated queue to drain")
		}
	})
}

// Scenario 2: Automatic recovery from dropped probes when queue is full.
// Without manually clearing caches, mutating the message, or calling low-level
// probe helpers, both hdcReplyFiles, outLinkMemo, and the Outputs panel
// (hdcOutputs & artOutputs) must recover automatically once the queue drains.
func TestRound3Scenario2_DroppedProbeAutoRecoveryOnQueueFull(t *testing.T) {
	t.Setenv("ALMA_NATIVE_PREFS", filepath.Join(t.TempDir(), "ui-prefs.json"))

	runCase := func(t *testing.T, name string, warmA bool, prefix string) {
		t.Run(name, func(t *testing.T) {
			fileLinkResetAllCaches()
			t.Cleanup(fileLinkResetAllCaches)

			dir := t.TempDir()
			fileA := leadLinksWrite(t, filepath.Join(dir, "out", "A.pdf"))
			fileB := leadLinksWrite(t, filepath.Join(dir, "out", "B.pdf"))
			replyText := "Deliverables: `out/A.pdf` and `out/B.pdf`."

			if warmA {
				if !hdcIsFile(fileA) {
					t.Fatal("failed to warm A.pdf")
				}
			}

			restoreDelay := fileLinkSetRedrawDelay(0)
			t.Cleanup(restoreDelay)
			redrawCh := make(chan struct{}, 16)
			restoreRedraw := fileLinkRegisterRedraw(func() {
				select {
				case redrawCh <- struct{}{}:
				default:
				}
			})
			t.Cleanup(restoreRedraw)

			releaseQueue, drained := round3SaturateProbeQueue(t, prefix)

			// Set up real Outputs panel state (both Herdr hdcOutputs and Alma artOutputs).
			a := New()
			ps := hdcPaneSt{
				sel: &hdcSel{
					HostID: herdr.LocalHostID,
					Pane:   herdr.ChatPane{ID: "p1", Cwd: dir},
				},
			}
			now := time.Now()
			hdItems := []herdr.ChatItem{
				{ID: "msg-1", Kind: herdr.KindAssistant, Text: replyText, Time: now},
			}

			s := a.artS()
			s.wsID, s.wsPath = "ws1", dir
			almaMsgs := []api.Message{
				{
					ID: "am-1",
					Message: api.UIMessage{
						Role:  "assistant",
						Parts: []api.Part{{Type: "text", Text: replyText}},
					},
					CreatedAt: now.Format(time.RFC3339),
				},
			}

			var memo outLinkMemo

			// Frame 1 under full queue: B.pdf (and A.pdf if cold) is dropped on queue full.
			cards1 := hdcReplyFiles(replyText, dir, "")
			memo1 := memo.links("msg-1", replyText, dir, "")
			hdOut1, _ := a.hdcOutputs(&ps, hdItems)
			artOut1, _ := a.artOutputs(s, "t1", almaMsgs)

			if warmA {
				if len(cards1) != 1 || cards1[0] != fileA {
					t.Fatalf("frame 1 hdcReplyFiles = %v, want [%s]", cards1, fileA)
				}
				if len(memo1) != 1 || memo1[0] != fileA {
					t.Fatalf("frame 1 outLinkMemo = %v, want [%s]", memo1, fileA)
				}
				if len(hdOut1) != 1 || hdOut1[0].abs != fileA {
					t.Fatalf("frame 1 hdcOutputs = %+v, want 1 file (%s)", hdOut1, fileA)
				}
				if len(artOut1) != 1 || artOut1[0].abs != fileA {
					t.Fatalf("frame 1 artOutputs = %+v, want 1 file (%s)", artOut1, fileA)
				}
			} else {
				if len(cards1) != 0 || len(memo1) != 0 || len(hdOut1) != 0 || len(artOut1) != 0 {
					t.Fatalf("frame 1 expected all empty on full queue, got cards=%v memo=%v hd=%d art=%d",
						cards1, memo1, len(hdOut1), len(artOut1))
				}
			}

			// Release queue blockers (all non-existent -> ZERO new discoveries).
			releaseQueue()
			select {
			case <-drained:
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for saturated queue to drain")
			}

			// Production recovery must automatically fire redraw notifications so
			// re-rendering with UNCHANGED text & session discovers and shows both files.
			hasBothPaths := func(paths []string) bool {
				hasA, hasB := false, false
				for _, p := range paths {
					if p == fileA {
						hasA = true
					}
					if p == fileB {
						hasB = true
					}
				}
				return hasA && hasB
			}
			hasBothOutFiles := func(files []outFile) bool {
				hasA, hasB := false, false
				for _, f := range files {
					if f.abs == fileA {
						hasA = true
					}
					if f.abs == fileB {
						hasB = true
					}
				}
				return hasA && hasB
			}

			deadline := time.After(5 * time.Second)
			for step := 0; step < 6; step++ {
				select {
				case <-redrawCh:
				case <-deadline:
					t.Fatalf("timed out waiting for automatic redraw recovery (step %d)", step)
				}
				cards := hdcReplyFiles(replyText, dir, "")
				links := memo.links("msg-1", replyText, dir, "")
				hdOut, _ := a.hdcOutputs(&ps, hdItems)
				artOut, _ := a.artOutputs(s, "t1", almaMsgs)
				if hasBothPaths(cards) && hasBothPaths(links) && hasBothOutFiles(hdOut) && hasBothOutFiles(artOut) {
					return
				}
			}

			t.Fatalf("did not recover both files after redraws: cards=%v memo=%v hd=%+v art=%+v",
				hdcReplyFiles(replyText, dir, ""),
				memo.links("msg-1", replyText, dir, ""),
				ps.out.files,
				s.outputs.threadCache("t1").files)
		})
	}

	runCase(t, "PartialHit_A_Cached_B_Dropped", true, "/r3-s2-partial/")
	runCase(t, "InitialEmpty_AllDropped", false, "/r3-s2-empty/")
}

// Scenario 3: No transient loss of confirmed regular-file state during >5s TTL re-probe.
// An already confirmed external regular file re-rendered after >5s while its
// background re-probe is still in flight must NOT transiently lose preview,
// arrow, or applicable download actions from srcIsExternalLocalDir / w5FileActsOf.
func TestRound3Scenario3_NoTransientLossDuringTTLReprobe(t *testing.T) {
	t.Setenv("ALMA_NATIVE_PREFS", filepath.Join(t.TempDir(), "ui-prefs.json"))
	fileLinkResetAllCaches()
	t.Cleanup(fileLinkResetAllCaches)

	root := t.TempDir()
	ws := filepath.Join(root, "ws")
	extDir := filepath.Join(root, "exports")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(extDir, 0o755); err != nil {
		t.Fatal(err)
	}
	extFile := leadLinksWrite(t, filepath.Join(root, "report.pdf"))

	// Injectable deterministic clock.
	var clockMu sync.Mutex
	curTime := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	restoreNow := fileLinkSetNow(func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	})
	t.Cleanup(restoreNow)
	advanceClock := func(d time.Duration) {
		clockMu.Lock()
		curTime = curTime.Add(d)
		clockMu.Unlock()
	}

	restoreDelay := fileLinkSetRedrawDelay(0)
	t.Cleanup(restoreDelay)
	redrawCh := make(chan struct{}, 8)
	restoreRedraw := fileLinkRegisterRedraw(func() {
		select {
		case redrawCh <- struct{}{}:
		default:
		}
	})
	t.Cleanup(restoreRedraw)

	a := New()
	s := a.artS()
	s.wsID, s.wsPath = "ws1", ws

	// Initial cold probe for extFile.
	if !a.srcIsExternalLocalDir(extFile) {
		t.Fatal("cold extFile should conservatively report true until probed")
	}
	select {
	case <-redrawCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for initial probe of extFile")
	}
	if a.srcIsExternalLocalDir(extFile) {
		t.Fatal("confirmed regular extFile should report srcIsExternalLocalDir=false")
	}

	// Confirm baseline actions before TTL expiry.
	var baseActs w5FileActs
	tt := ui.NewTester(func(c *ui.Context) {
		baseActs = a.w5FileActsOf(c, extFile, ws)
	}, 400, 200)
	tt.Frame()
	if baseActs.isDir || baseActs.arrow == nil {
		t.Fatalf("baseline w5FileActsOf(extFile) = {isDir:%v arrow:%v}, want regular file with arrow", baseActs.isDir, baseActs.arrow != nil)
	}

	// Block the >5s background re-probe of extFile so we can inspect UI state mid-flight.
	reprobeEntered := make(chan struct{}, 4)
	reprobeRelease := make(chan struct{})
	restoreStat := fileLinkSetStat(func(p string) (os.FileInfo, error) {
		if p == extFile {
			select {
			case reprobeEntered <- struct{}{}:
			default:
			}
			<-reprobeRelease
		}
		return os.Stat(p)
	})
	var releaseOnce sync.Once
	releaseReprobe := func() { releaseOnce.Do(func() { close(reprobeRelease) }) }
	t.Cleanup(func() {
		releaseReprobe()
		restoreStat()
	})

	// Advance clock past 5s TTL.
	advanceClock(6 * time.Second)

	// Re-render while re-probe is triggered & in flight: must NOT transiently lose state!
	if a.srcIsExternalLocalDir(extFile) {
		t.Fatal("confirmed regular extFile transiently reported srcIsExternalLocalDir=true after >5s TTL")
	}
	select {
	case <-reprobeEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for >5s background re-probe to start")
	}

	// Still in flight: check srcIsExternalLocalDir, desktop w5FileActsOf, and webFileUI download action.
	if a.srcIsExternalLocalDir(extFile) {
		t.Fatal("srcIsExternalLocalDir transiently flipped to true while re-probe was in flight")
	}
	var midActs w5FileActs
	tt2 := ui.NewTester(func(c *ui.Context) {
		midActs = a.w5FileActsOf(c, extFile, ws)
	}, 400, 200)
	tt2.Frame()
	if midActs.isDir {
		t.Fatal("w5FileActsOf transiently marked confirmed regular file as isDir during re-probe")
	}
	if midActs.arrow == nil {
		t.Fatal("w5FileActsOf transiently lost arrow action during >5s TTL re-probe")
	}
	// Clicking open must still route to sidebar preview (sets s.files.pending).
	s.files.pending = ""
	midActs.open()
	if s.files.pending != extFile {
		t.Fatalf("w5FileActsOf.open during re-probe did not preview in sidebar (pending=%q, want %q)", s.files.pending, extFile)
	}

	// Verify webFileUI download action is also preserved during >5s TTL re-probe.
	oldWeb := webFileUI
	webFileUI = true
	t.Cleanup(func() { webFileUI = oldWeb })
	var webActs w5FileActs
	ttWeb := ui.NewTester(func(c *ui.Context) {
		webActs = a.w5FileActsOf(c, extFile, ws)
	}, 400, 200)
	ttWeb.Frame()
	if webActs.arrow == nil || webActs.arrowLabel != webDownloadLabel() {
		t.Fatalf("webFileUI w5FileActsOf transiently lost download arrow during re-probe: arrow=%v label=%q", webActs.arrow != nil, webActs.arrowLabel)
	}
	webFileUI = oldWeb

	releaseReprobe()

	// Preserve external directory behavior.
	if !a.srcIsExternalLocalDir(extDir) {
		t.Fatal("external directory must report srcIsExternalLocalDir=true")
	}
	if !fileLinkIsDir(extDir) {
		t.Fatal("expected extDir to be confirmed as dir")
	}
	var dirActs w5FileActs
	ttDir := ui.NewTester(func(c *ui.Context) {
		dirActs = a.w5FileActsOf(c, extDir, ws)
	}, 400, 200)
	ttDir.Frame()
	if !dirActs.isDir {
		t.Fatal("external directory should report isDir=true in w5FileActsOf")
	}

	// Preserve SSH/remote workspace behavior (never misclassifies local dirs / never stats locally).
	remoteApp := New()
	rs := remoteApp.artS()
	rs.wsID, rs.wsPath, rs.wsRemoteHostID = "ws-ssh", "/srv/remote-proj", "ssh-host-1"
	if remoteApp.srcIsExternalLocalDir(extDir) {
		t.Fatal("SSH/remote workspace must return srcIsExternalLocalDir=false")
	}
}

// Scenario 4: No unrelated global cache invalidation across 5s TTL re-renders.
// Repeatedly re-rendering the same unchanged external regular file across 5s TTL
// boundaries must NOT bump fileLinkProbeGen or wipe link, card, and Outputs
// caches for unrelated sessions. Genuine state changes (file disappears,
// becomes a directory, or a new file is discovered) must still refresh.
func TestRound3Scenario4_NoUnrelatedGlobalCacheInvalidationAcrossTTL(t *testing.T) {
	t.Setenv("ALMA_NATIVE_PREFS", filepath.Join(t.TempDir(), "ui-prefs.json"))
	fileLinkResetAllCaches()
	t.Cleanup(fileLinkResetAllCaches)

	root := t.TempDir()
	wsA := filepath.Join(root, "wsA")
	wsB := filepath.Join(root, "wsB")
	if err := os.MkdirAll(wsA, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(wsB, 0o755); err != nil {
		t.Fatal(err)
	}
	extFileA := leadLinksWrite(t, filepath.Join(root, "unchanged.pdf"))
	morphFile := leadLinksWrite(t, filepath.Join(root, "morph.txt"))
	fileB := leadLinksWrite(t, filepath.Join(wsB, "out", "sessionB.pdf"))

	var clockMu sync.Mutex
	curTime := time.Date(2026, 12, 24, 13, 0, 0, 0, time.UTC)
	restoreNow := fileLinkSetNow(func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	})
	t.Cleanup(restoreNow)
	advanceClock := func(d time.Duration) {
		clockMu.Lock()
		curTime = curTime.Add(d)
		clockMu.Unlock()
	}

	restoreDelay := fileLinkSetRedrawDelay(0)
	t.Cleanup(restoreDelay)
	var redrawCount atomic.Int32
	redrawCh := make(chan struct{}, 16)
	restoreRedraw := fileLinkRegisterRedraw(func() {
		redrawCount.Add(1)
		select {
		case redrawCh <- struct{}{}:
		default:
		}
	})
	t.Cleanup(restoreRedraw)

	// Synchronize deterministically on worker job completion (zero time.Sleep).
	jobDone := make(chan fileLinkProbeJob, 16)
	fileLinkProbeAfterJobMu.Lock()
	oldAfterJob := fileLinkProbeAfterJob
	fileLinkProbeAfterJob = func(job fileLinkProbeJob) {
		if job.path == extFileA || job.path == morphFile {
			select {
			case jobDone <- job:
			default:
			}
		}
	}
	fileLinkProbeAfterJobMu.Unlock()
	t.Cleanup(func() {
		fileLinkProbeAfterJobMu.Lock()
		fileLinkProbeAfterJob = oldAfterJob
		fileLinkProbeAfterJobMu.Unlock()
	})

	// Confirm extFileA initially as a regular file.
	a := New()
	s := a.artS()
	s.wsID, s.wsPath = "wsA", wsA
	_ = a.srcIsExternalLocalDir(extFileA)
	select {
	case <-redrawCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for initial extFileA probe")
	}
	select {
	case <-jobDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for initial extFileA job completion")
	}

	// Warm unrelated Session B caches: hdcReplyLinkedIn, hdcReplyFiles, outLinkMemo, hdcOutputs.
	if !hdcIsFile(fileB) {
		t.Fatal("failed to warm sessionB.pdf")
	}
	replyB := "Session B output: `out/sessionB.pdf`."
	if got := hdcReplyLinkedIn(replyB, []string{wsB}, ""); !strings.Contains(got, "alma-file:out%2FsessionB.pdf") {
		t.Fatalf("session B link setup failed: %q", got)
	}
	if cards := hdcReplyFiles(replyB, wsB, ""); len(cards) != 1 || cards[0] != fileB {
		t.Fatalf("session B cards setup failed: %v", cards)
	}
	psB := hdcPaneSt{
		sel: &hdcSel{HostID: herdr.LocalHostID, Pane: herdr.ChatPane{ID: "pB", Cwd: wsB}},
	}
	itemsB := []herdr.ChatItem{{ID: "b1", Kind: herdr.KindAssistant, Text: replyB, Time: curTime}}
	if outB, _ := a.hdcOutputs(&psB, itemsB); len(outB) != 1 || outB[0].abs != fileB {
		t.Fatalf("session B outputs setup failed: %+v", outB)
	}
	sigB := psB.out.sig
	linkedKeyB := hdcReplyLinkKey{dirs: wsB, home: "", text: replyB}
	cardsKeyB := hdcReplyFilesKey{cwd: wsB, home: "", text: replyB}

	// Drain any redraws from setup.
	for len(redrawCh) > 0 {
		<-redrawCh
	}
	genBefore := fileLinkProbeGen.Load()
	redrawsBefore := redrawCount.Load()

	// Repeatedly re-render unchanged extFileA across 3 consecutive >5s TTL boundaries.
	for round := range 3 {
		advanceClock(6 * time.Second)
		if a.srcIsExternalLocalDir(extFileA) {
			t.Fatalf("round %d: unchanged extFileA reported srcIsExternalLocalDir=true", round)
		}
		// Wait deterministically for the background re-probe worker job to finish completely.
		select {
		case job := <-jobDone:
			if job.path != extFileA {
				t.Fatalf("unexpected probe job path %q", job.path)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("round %d: timed out waiting for TTL re-probe worker completion", round)
		}

		if gotGen := fileLinkProbeGen.Load(); gotGen != genBefore {
			t.Fatalf("round %d: unchanged extFileA bumped fileLinkProbeGen from %d to %d", round, genBefore, gotGen)
		}
		if gotRedraws := redrawCount.Load(); gotRedraws != redrawsBefore {
			t.Fatalf("round %d: unchanged extFileA triggered spurious redraws (%d -> %d)", round, redrawsBefore, gotRedraws)
		}
		hdcLinkedMu.Lock()
		_, hasLinkedB := hdcLinked[linkedKeyB]
		hdcLinkedMu.Unlock()
		if !hasLinkedB {
			t.Fatalf("round %d: unrelated session B hdcLinked cache was invalidated", round)
		}
		hdcCardsMu.Lock()
		_, hasCardsB := hdcCardsM[cardsKeyB]
		hdcCardsMu.Unlock()
		if !hasCardsB {
			t.Fatalf("round %d: unrelated session B hdcCardsM cache was invalidated", round)
		}
		if gotSig := hdcOutSig(wsB, true, itemsB); gotSig != sigB {
			t.Fatalf("round %d: unrelated session B Outputs sig changed (%d -> %d)", round, sigB, gotSig)
		}
	}

	// Genuine state change 1: extFileA disappears -> must bump gen & trigger redraw.
	if err := os.Remove(extFileA); err != nil {
		t.Fatal(err)
	}
	advanceClock(6 * time.Second)
	_ = a.srcIsExternalLocalDir(extFileA)
	select {
	case <-redrawCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for redraw when extFileA disappeared")
	}
	if fileLinkProbeGen.Load() <= genBefore {
		t.Fatalf("fileLinkProbeGen did not increment when extFileA disappeared")
	}

	// Genuine state change 2: morphFile (confirmed regular file) becomes a directory.
	_ = a.srcIsExternalLocalDir(morphFile)
	select {
	case <-redrawCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for initial morphFile probe")
	}
	if a.srcIsExternalLocalDir(morphFile) {
		t.Fatal("morphFile should initially be confirmed regular file")
	}
	genBeforeMorph := fileLinkProbeGen.Load()
	if err := os.Remove(morphFile); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(morphFile, 0o755); err != nil {
		t.Fatal(err)
	}
	advanceClock(6 * time.Second)
	_ = a.srcIsExternalLocalDir(morphFile)
	select {
	case <-redrawCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for redraw when morphFile became a directory")
	}
	if fileLinkProbeGen.Load() <= genBeforeMorph {
		t.Fatal("fileLinkProbeGen did not increment when morphFile became a directory")
	}
	if !a.srcIsExternalLocalDir(morphFile) {
		t.Fatal("morphFile became a directory, expected srcIsExternalLocalDir=true")
	}

	// Genuine state change 3: new file discovery still increments gen & triggers redraw.
	genBeforeNew := fileLinkProbeGen.Load()
	newFile := leadLinksWrite(t, filepath.Join(wsB, "brandnew.go"))
	if hdcIsFileCached(newFile) {
		t.Fatal("expected cold newFile to return false")
	}
	select {
	case <-redrawCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for redraw on new file discovery")
	}
	if fileLinkProbeGen.Load() <= genBeforeNew {
		t.Fatal("fileLinkProbeGen did not increment on new file discovery")
	}
	if !hdcIsFileCached(newFile) {
		t.Fatal("expected newFile to be cached after discovery")
	}
}
