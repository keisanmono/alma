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
)

func TestHdcLinkFilePaths(t *testing.T) {
	old := hdcIsFile
	hdcIsFile = func(p string) bool {
		return p == "/w/src/pages/Chat.tsx" || p == "/w/go.mod" || p == "/h/notes.md" || p == "/abs/x.go"
	}
	t.Cleanup(func() { hdcIsFile = old })
	in := "See `src/pages/Chat.tsx:42` and `go.mod`, not `isTurnTransition` or `missing.ts`.\n" +
		"```\n`src/pages/Chat.tsx`\n```\n`~/notes.md` `/abs/x.go:3:9`"
	out, missed := hdcLinkFilePaths(in, "/w", "/h")
	for _, want := range []string{
		"[`src/pages/Chat.tsx:42`](<alma-file:src%2Fpages%2FChat.tsx:42>)",
		"[`go.mod`](<alma-file:go.mod>)",
		"not `isTurnTransition` or `missing.ts`",
		"```\n`src/pages/Chat.tsx`\n```", // a code block stays
		"[`~/notes.md`](<alma-file:~%2Fnotes.md>)",
		"[`/abs/x.go:3:9`](<alma-file:%2Fabs%2Fx.go:3:9>)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if !missed {
		t.Errorf("missing.ts named no file: missed should be set")
	}
	for _, c := range []struct {
		link      string
		abs       string
		line, col int
	}{
		{"alma-file:src%2Fpages%2FChat.tsx:42", "/w/src/pages/Chat.tsx", 42, 0},
		{"src/pages/Chat.tsx#L42", "/w/src/pages/Chat.tsx", 42, 0},
		{"src/pages/Chat.tsx#L42-L50", "/w/src/pages/Chat.tsx", 42, 0},
		{"/abs/x.go:3:9", "/abs/x.go", 3, 9},
		{"file:///abs/x.go", "/abs/x.go", 0, 0},
		{"https://example.com/go.mod", "", 0, 0},
		{"#heading", "", 0, 0},
		{"nope.ts", "", 0, 0},
	} {
		abs, line, col := hdcFileLinkPath(c.link, "/w", "/h")
		if abs != c.abs || line != c.line || col != c.col {
			t.Errorf("%s: %q %d %d; want %q %d %d", c.link, abs, line, col, c.abs, c.line, c.col)
		}
	}
}

// A path on its own line, as Claude Code lists a picture to look at, is a
// link too (Discord: edc); in code, in a link or in a web address it isn't
// made one again.
func TestHdcLinkBarePaths(t *testing.T) {
	old := hdcIsFile
	png := "/Users/e/code/docs/assets/p2-scenes/tao_po/regeneration-2026-12-07/tao_po_bg.png"
	hdcIsFile = func(p string) bool { return p == png || p == "/h/notes.md" }
	t.Cleanup(func() { hdcIsFile = old })
	in := "1. 打开这张图，看竹林是否像风景：\n" + png + "\n" +
		"见 ~/notes.md。 `" + png + "` [x](" + png + ") https://e.com" + png + " /nope/missing.png"
	out, _ := hdcLinkFilePaths(in, "/w", "/h")
	esc := strings.ReplaceAll(png, "_", `\_`)
	for _, want := range []string{
		"\n[" + esc + "](<alma-file:" + strings.ReplaceAll(png, "/", "%2F") + ">)\n",
		"见 [\\~/notes.md](<alma-file:~%2Fnotes.md>)。",
		"[x](" + png + ")",
		"https://e.com" + png + " ",
		" /nope/missing.png",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Count(out, "alma-file:") != 3 { // the line, ~/notes.md, the code span
		t.Errorf("want 3 file links:\n%s", out)
	}
}

// A picture written again under its name is fetched anew (Discord: edc).
func TestHdcImageVersioned(t *testing.T) {
	old := hdcFileVer
	v := int64(5)
	hdcFileVer = func(string) int64 { return v }
	t.Cleanup(func() { hdcFileVer = old })
	u := "http://127.0.0.1:23001/api/herdr/file?path=%2Fa%2Fb.png"
	a := hdcImageVersioned(u, "/a/b.png", "/h")
	v = 6
	b := hdcImageVersioned(u, "/a/b.png", "/h")
	if a == b || !strings.HasPrefix(a, u+"&v=") {
		t.Errorf("%q %q", a, b)
	}
	if got := hdcImageVersioned("https://e.com/x.png", "https://e.com/x.png", "/h"); got != "https://e.com/x.png" {
		t.Errorf("web picture changed: %q", got)
	}
}

// A WSL pane's paths on Windows are POSIX ones, not filepath.IsAbs there:
// joined under the pane's folder they came out doubled (Discord: Ray).
func TestHdcResolvePosixPathIsNotJoinedUnderCwd(t *testing.T) {
	cwd := "/home/ray/dev/ts/worktrees/ts-ti-all"
	if got := hdcResolvePath(cwd+"/src/a.ts", cwd, ""); got != cwd+"/src/a.ts" {
		t.Errorf("absolute: %q", got)
	}
	if got := hdcResolvePath("src/a.ts", cwd, ""); got != cwd+"/src/a.ts" {
		t.Errorf("relative: %q", got)
	}
	if got := hdcRelPath(cwd+"/src/a.ts", cwd); got != "src/a.ts" {
		t.Errorf("shown: %q", got)
	}
	if got := hdcRelPath("/etc/hosts", cwd); got != "/etc/hosts" {
		t.Errorf("outside: %q", got)
	}
}

func fileLinkResetAllCaches() {
	hdcFileMu.Lock()
	hdcFileExist.clear()
	hdcFileMissed.clear()
	hdcFilePending = map[string]bool{}
	hdcFileNotifyAny = map[string]bool{}
	hdcFileMu.Unlock()

	fileLinkDirMu.Lock()
	fileLinkDirs.clear()
	fileLinkDirMissed.clear()
	fileLinkDirPending = map[string]bool{}
	fileLinkDirNotifyAny = map[string]bool{}
	fileLinkDirMu.Unlock()

	fileLinkGitMu.Lock()
	fileLinkGitRoots.clear()
	fileLinkGitPending = map[string]bool{}
	fileLinkGitMu.Unlock()

	fileLinkProbeDropMu.Lock()
	fileLinkProbeDropped = false
	fileLinkProbeDropMu.Unlock()

	hdcResetLinkedCache()
}

func TestHdcLinkNonBlockingRenderProbeAndRedraw(t *testing.T) {
	fileLinkResetAllCaches()
	t.Cleanup(fileLinkResetAllCaches)

	dir := t.TempDir()
	target := filepath.Join(dir, "src", "app.ts")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("export {}"), 0o644); err != nil {
		t.Fatal(err)
	}

	var statMu sync.Mutex
	statCounts := map[string]int{}
	const statDelay = 40 * time.Millisecond
	restoreStat := fileLinkSetStat(func(p string) (os.FileInfo, error) {
		statMu.Lock()
		statCounts[p]++
		statMu.Unlock()
		time.Sleep(statDelay)
		return os.Stat(p)
	})
	t.Cleanup(restoreStat)

	restoreDelay := fileLinkSetRedrawDelay(5 * time.Millisecond)
	t.Cleanup(restoreDelay)

	redrawCh := make(chan struct{}, 8)
	var redrawCount atomic.Int32
	restoreRedraw := fileLinkSetRedraw(func() {
		redrawCount.Add(1)
		select {
		case redrawCh <- struct{}{}:
		default:
		}
	})
	t.Cleanup(restoreRedraw)

	text := "Check `src/app.ts:42` and `missing.ts`."
	start := time.Now()
	for i := range 5 {
		got := hdcReplyLinkedIn(text+strings.Repeat(" ", i), []string{dir}, "")
		if strings.Contains(got, "alma-file:") {
			t.Fatalf("frame %d linked before background probe finished: %q", i, got)
		}
	}
	if elapsed := time.Since(start); elapsed >= statDelay {
		t.Fatalf("hdcReplyLinkedIn blocked UI thread for %v (statDelay=%v)", elapsed, statDelay)
	}

	select {
	case <-redrawCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for redraw callback after background probe")
	}

	got := hdcReplyLinkedIn(text, []string{dir}, "")
	want := "[`src/app.ts:42`](<alma-file:src%2Fapp.ts:42>)"
	if !strings.Contains(got, want) {
		t.Fatalf("after redraw, reply missing link %q:\n%s", want, got)
	}
	if strings.Contains(got, "missing.ts>") {
		t.Fatalf("missing file was linked:\n%s", got)
	}

	statMu.Lock()
	targetCalls := statCounts[target]
	statMu.Unlock()
	if targetCalls != 1 {
		t.Fatalf("expected 1 deduplicated stat call for %q, got %d", target, targetCalls)
	}
	if n := redrawCount.Load(); n < 1 {
		t.Fatalf("expected at least 1 redraw callback, got %d", n)
	}
}

func TestHdcLinkSyncStatReleasesMutex(t *testing.T) {
	fileLinkResetAllCaches()
	t.Cleanup(fileLinkResetAllCaches)

	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	restoreStat := fileLinkSetStat(func(p string) (os.FileInfo, error) {
		entered <- struct{}{}
		<-release
		return nil, os.ErrNotExist
	})
	t.Cleanup(restoreStat)

	done := make(chan struct{}, 2)
	go func() {
		hdcIsFile("/concurrent/a.go")
		done <- struct{}{}
	}()
	go func() {
		hdcIsFile("/concurrent/b.go")
		done <- struct{}{}
	}()

	for range 2 {
		select {
		case <-entered:
		case <-time.After(time.Second):
			close(release)
			t.Fatal("hdcIsFile held hdcFileMu across os.Stat (concurrent calls serialized)")
		}
	}
	close(release)
	for range 2 {
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for concurrent hdcIsFile calls")
		}
	}
}

func TestHdcLinkFileCacheSizeCap(t *testing.T) {
	fileLinkResetAllCaches()
	t.Cleanup(fileLinkResetAllCaches)

	tmpFile := filepath.Join(t.TempDir(), "real.txt")
	if err := os.WriteFile(tmpFile, []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	realInfo, err := os.Stat(tmpFile)
	if err != nil {
		t.Fatal(err)
	}

	restoreStat := fileLinkSetStat(func(p string) (os.FileInfo, error) {
		if strings.HasPrefix(p, "/cap-exist/") {
			return realInfo, nil
		}
		return nil, os.ErrNotExist
	})
	t.Cleanup(restoreStat)

	for i := range hdcFileExistCap + 25 {
		hdcIsFile(fmt.Sprintf("/cap-exist/%d.go", i))
	}
	for i := range hdcFileMissedCap + 25 {
		hdcIsFile(fmt.Sprintf("/cap-miss/%d.go", i))
	}

	hdcFileMu.Lock()
	existLen := hdcFileExist.len()
	missedLen := hdcFileMissed.len()
	hdcFileMu.Unlock()
	if existLen > hdcFileExistCap {
		t.Fatalf("hdcFileExist grew past cap: %d > %d", existLen, hdcFileExistCap)
	}
	if missedLen > hdcFileMissedCap {
		t.Fatalf("hdcFileMissed grew past cap: %d > %d", missedLen, hdcFileMissedCap)
	}
}

// Scenario 1 (hdcReplyLinkedIn): deterministic barrier test ensuring that if a
// background probe completes, invalidates caches, and schedules a redraw BEFORE
// the UI thread writes back its cold/stale unlinked result into hdcLinked, the
// stale write-back is rejected so the triggered redraw renders the link.
func TestHdcReplyLinkedInWriteBackRace(t *testing.T) {
	fileLinkResetAllCaches()
	t.Cleanup(fileLinkResetAllCaches)

	dir := t.TempDir()
	target := filepath.Join(dir, "src", "app.ts")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("export {}"), 0o644); err != nil {
		t.Fatal(err)
	}

	statEntered := make(chan struct{}, 1)
	statRelease := make(chan struct{})
	restoreStat := fileLinkSetStat(func(p string) (os.FileInfo, error) {
		if p == target {
			select {
			case statEntered <- struct{}{}:
			default:
			}
			<-statRelease
		}
		return os.Stat(p)
	})
	t.Cleanup(restoreStat)

	restoreDelay := fileLinkSetRedrawDelay(0)
	t.Cleanup(restoreDelay)

	redrawDone := make(chan struct{}, 4)
	restoreRedraw := fileLinkRegisterRedraw(func() {
		select {
		case redrawDone <- struct{}{}:
		default:
		}
	})
	t.Cleanup(restoreRedraw)

	var hookOnce sync.Once
	hdcReplyLinkedBeforeStore = func() {
		hookOnce.Do(func() {
			// Wait for the background worker to enter stat, release it, and wait
			// until it has completed invalidation + redraw notification BEFORE
			// hdcReplyLinkedIn writes back its stale result.
			select {
			case <-statEntered:
			case <-time.After(2 * time.Second):
				t.Errorf("timed out waiting for background worker stat")
				return
			}
			close(statRelease)
			select {
			case <-redrawDone:
			case <-time.After(2 * time.Second):
				t.Errorf("timed out waiting for worker redraw notification")
			}
		})
	}
	t.Cleanup(func() { hdcReplyLinkedBeforeStore = nil })

	text := "Inspect `src/app.ts:42`."
	cold := hdcReplyLinkedIn(text, []string{dir}, "")
	if strings.Contains(cold, "alma-file:") {
		t.Fatalf("cold render linked before probe completed: %q", cold)
	}

	// Simulate the triggered redraw: must NOT serve stale unlinked text from hdcLinked.
	redrawn := hdcReplyLinkedIn(text, []string{dir}, "")
	want := "[`src/app.ts:42`](<alma-file:src%2Fapp.ts:42>)"
	if !strings.Contains(redrawn, want) {
		t.Fatalf("after redraw, hdcReplyLinkedIn returned stale unlinked text (got %q, want %q)", redrawn, want)
	}
}

// Scenario 1 (hdcReplyFiles): deterministic barrier test ensuring that if a
// background probe completes and invalidates caches BEFORE hdcReplyFiles writes
// back its cold empty result into hdcCardsM, the stale write-back is rejected so
// the triggered redraw returns the discovered deliverable card.
func TestHdcReplyFilesWriteBackRace(t *testing.T) {
	fileLinkResetAllCaches()
	t.Cleanup(fileLinkResetAllCaches)

	dir := t.TempDir()
	target := filepath.Join(dir, "out", "report.pdf")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("%PDF-1.4"), 0o644); err != nil {
		t.Fatal(err)
	}

	statEntered := make(chan struct{}, 1)
	statRelease := make(chan struct{})
	restoreStat := fileLinkSetStat(func(p string) (os.FileInfo, error) {
		if p == target {
			select {
			case statEntered <- struct{}{}:
			default:
			}
			<-statRelease
		}
		return os.Stat(p)
	})
	t.Cleanup(restoreStat)

	restoreDelay := fileLinkSetRedrawDelay(0)
	t.Cleanup(restoreDelay)

	redrawDone := make(chan struct{}, 4)
	restoreRedraw := fileLinkRegisterRedraw(func() {
		select {
		case redrawDone <- struct{}{}:
		default:
		}
	})
	t.Cleanup(restoreRedraw)

	var hookOnce sync.Once
	hdcReplyFilesBeforeStore = func() {
		hookOnce.Do(func() {
			select {
			case <-statEntered:
			case <-time.After(2 * time.Second):
				t.Errorf("timed out waiting for background worker stat")
				return
			}
			close(statRelease)
			select {
			case <-redrawDone:
			case <-time.After(2 * time.Second):
				t.Errorf("timed out waiting for worker redraw notification")
			}
		})
	}
	t.Cleanup(func() { hdcReplyFilesBeforeStore = nil })

	text := "Exported `out/report.pdf`."
	cold := hdcReplyFiles(text, dir, "")
	if len(cold) != 0 {
		t.Fatalf("cold hdcReplyFiles returned files before probe completed: %v", cold)
	}

	// Simulate the triggered redraw: must NOT serve stale empty slice from hdcCardsM.
	redrawn := hdcReplyFiles(text, dir, "")
	if len(redrawn) != 1 || redrawn[0] != target {
		t.Fatalf("after redraw, hdcReplyFiles = %v, want [%s]", redrawn, target)
	}
}

// Scenario 2 (file): while a background file probe is blocked in os.Stat, a
// synchronous hdcIsFileSync confirmation must still invalidate caches and notify
// redraw even though the worker later sees the file already cached.
func TestHdcFileSyncConfirmationRaceWithPendingProbe(t *testing.T) {
	fileLinkResetAllCaches()
	t.Cleanup(fileLinkResetAllCaches)

	dir := t.TempDir()
	target := filepath.Join(dir, "src", "main.go")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("package main"), 0o644); err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int32
	workerEntered := make(chan struct{}, 1)
	workerRelease := make(chan struct{})
	restoreStat := fileLinkSetStat(func(p string) (os.FileInfo, error) {
		if p == target && calls.Add(1) == 1 {
			workerEntered <- struct{}{}
			<-workerRelease
		}
		return os.Stat(p)
	})
	t.Cleanup(func() {
		select {
		case <-workerRelease:
		default:
			close(workerRelease)
		}
		restoreStat()
	})

	restoreDelay := fileLinkSetRedrawDelay(0)
	t.Cleanup(restoreDelay)

	redrawCh := make(chan struct{}, 4)
	restoreRedraw := fileLinkRegisterRedraw(func() {
		select {
		case redrawCh <- struct{}{}:
		default:
		}
	})
	t.Cleanup(restoreRedraw)

	text := "See `src/main.go:10`."
	if got := hdcReplyLinkedIn(text, []string{dir}, ""); strings.Contains(got, "alma-file:") {
		t.Fatalf("cold render linked before probe: %q", got)
	}

	select {
	case <-workerEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for background worker to start probing")
	}

	// Synchronous confirmation beats the in-flight worker.
	if !hdcIsFile(target) {
		t.Fatalf("hdcIsFile(%q) = false, want true", target)
	}

	// Release worker after sync confirmation so it observes the entry already cached.
	close(workerRelease)

	select {
	case <-redrawCh:
	case <-time.After(2 * time.Second):
		t.Fatal("expected redraw notification when hdcIsFileSync beat in-flight probe")
	}

	got := hdcReplyLinkedIn(text, []string{dir}, "")
	want := "[`src/main.go:10`](<alma-file:src%2Fmain.go:10>)"
	if !strings.Contains(got, want) {
		t.Fatalf("after sync confirmation, reply missing link %q: %q", want, got)
	}
}

// Queue saturation: when all workers are blocked and fileLinkProbeCh is full,
// additional cold lookups must degrade non-blockingly without stranding paths
// in pending sets, and recover cleanly once queue capacity frees up.
func TestFileLinkProbeQueueSaturationAndRecovery(t *testing.T) {
	fileLinkResetAllCaches()
	t.Cleanup(fileLinkResetAllCaches)

	dir := t.TempDir()
	overflowFile := filepath.Join(dir, "overflow.go")
	if err := os.WriteFile(overflowFile, []byte("package p"), 0o644); err != nil {
		t.Fatal(err)
	}

	workersEntered := make(chan struct{}, fileLinkProbeWorkers+4)
	gate := make(chan struct{})
	var drainedCount atomic.Int32
	drained := make(chan struct{}, 1)
	const totalBlockerJobs = fileLinkProbeWorkers + fileLinkProbeCap

	restoreStat := fileLinkSetStat(func(p string) (os.FileInfo, error) {
		if strings.HasPrefix(p, "/sat-block/") {
			select {
			case workersEntered <- struct{}{}:
			default:
			}
			<-gate
			if drainedCount.Add(1) == totalBlockerJobs {
				select {
				case drained <- struct{}{}:
				default:
				}
			}
			return nil, os.ErrNotExist
		}
		return os.Stat(p)
	})
	t.Cleanup(func() {
		select {
		case <-gate:
		default:
			close(gate)
		}
		restoreStat()
	})

	// Occupy all workers first and wait for them to block in stat.
	for i := range fileLinkProbeWorkers {
		hdcIsFileCached(fmt.Sprintf("/sat-block/w-%d.go", i))
	}
	for range fileLinkProbeWorkers {
		select {
		case <-workersEntered:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for probe workers to block")
		}
	}

	// Fill the entire channel buffer.
	for i := range fileLinkProbeCap {
		hdcIsFileCached(fmt.Sprintf("/sat-block/q-%d.go", i))
	}

	// Queue is now full: overflowFile must degrade non-blockingly and not remain pending.
	start := time.Now()
	if hdcIsFileCached(overflowFile) {
		t.Fatal("expected cold overflowFile to return false when queue is saturated")
	}
	if elapsed := time.Since(start); elapsed > 50*time.Millisecond {
		t.Fatalf("hdcIsFileCached blocked on saturated queue for %v", elapsed)
	}
	hdcFileMu.Lock()
	stillPending := hdcFilePending[overflowFile]
	hdcFileMu.Unlock()
	if stillPending {
		t.Fatal("dropped overflow probe was left stranded in hdcFilePending")
	}

	// Release workers and wait for the saturated queue to drain.
	close(gate)
	select {
	case <-drained:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for saturated queue to drain (drained=%d/%d)", drainedCount.Load(), totalBlockerJobs)
	}

	// Once capacity is free, retrying overflowFile must enqueue, probe, and notify redraw.
	restoreDelay := fileLinkSetRedrawDelay(0)
	t.Cleanup(restoreDelay)
	redrawCh := make(chan struct{}, 4)
	restoreRedraw := fileLinkRegisterRedraw(func() {
		select {
		case redrawCh <- struct{}{}:
		default:
		}
	})
	t.Cleanup(restoreRedraw)

	hdcIsFileCached(overflowFile)
	select {
	case <-redrawCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for recovery probe redraw after queue drained")
	}
	if !hdcIsFileCached(overflowFile) {
		t.Fatal("expected overflowFile to be cached true after recovery probe")
	}
}

// Scenario 4A: multi-window redraw fan-out, session switching, clean
// unregistration on window close, and safe handling of stale notifications
// after a window closes.
func TestFileLinkMultiWindowRedrawSessionSwitchAndClose(t *testing.T) {
	fileLinkResetAllCaches()
	t.Cleanup(fileLinkResetAllCaches)
	t.Setenv("ALMA_NATIVE_PREFS", filepath.Join(t.TempDir(), "ui-prefs.json"))

	restoreDelay := fileLinkSetRedrawDelay(0)
	t.Cleanup(restoreDelay)

	mainApp := New()
	secApp := New()
	secApp.nw.parent = mainApp

	var mainRedraws, secRedraws atomic.Int32
	mainCh := make(chan struct{}, 8)
	secCh := make(chan struct{}, 8)
	mainApp.post = func(fn func()) {
		mainRedraws.Add(1)
		fn()
		select {
		case mainCh <- struct{}{}:
		default:
		}
	}
	secApp.post = func(fn func()) {
		secRedraws.Add(1)
		fn()
		select {
		case secCh <- struct{}{}:
		default:
		}
	}

	mainApp.Attach(nil)
	secApp.Attach(nil)
	t.Cleanup(func() {
		secApp.Close()
		mainApp.Close()
	})

	// 1. Discovery fans out to both main and secondary windows.
	dir := t.TempDir()
	f1 := filepath.Join(dir, "first.go")
	if err := os.WriteFile(f1, []byte("package a"), 0o644); err != nil {
		t.Fatal(err)
	}
	hdcIsFileCached(f1)
	for _, tc := range []struct {
		name string
		ch   chan struct{}
	}{{"main", mainCh}, {"secondary", secCh}} {
		select {
		case <-tc.ch:
		case <-time.After(2 * time.Second):
			t.Fatalf("window %s missed redraw notification", tc.name)
		}
	}

	// 2. Session switch while probe is in flight still delivers redraw cleanly.
	f2 := filepath.Join(dir, "second.go")
	if err := os.WriteFile(f2, []byte("package b"), 0o644); err != nil {
		t.Fatal(err)
	}
	statEntered := make(chan struct{}, 1)
	statRelease := make(chan struct{})
	restoreStat := fileLinkSetStat(func(p string) (os.FileInfo, error) {
		if p == f2 {
			select {
			case statEntered <- struct{}{}:
			default:
			}
			<-statRelease
		}
		return os.Stat(p)
	})
	t.Cleanup(func() {
		select {
		case <-statRelease:
		default:
			close(statRelease)
		}
		restoreStat()
	})

	hdcIsFileCached(f2)
	select {
	case <-statEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for f2 probe")
	}
	mainApp.current = "session-B"
	secApp.current = "session-C"
	close(statRelease)
	for _, tc := range []struct {
		name string
		ch   chan struct{}
	}{{"main", mainCh}, {"secondary", secCh}} {
		select {
		case <-tc.ch:
		case <-time.After(2 * time.Second):
			t.Fatalf("window %s missed redraw after session switch", tc.name)
		}
	}

	// 3. Stale snapshotted callback after secondary window closes must be a no-op
	// and closing must cleanly unregister secApp without leaking.
	fileLinkRedrawMu.Lock()
	staleSnapshot := fileLinkSnapshotRedrawsLocked()
	fileLinkRedrawMu.Unlock()

	secApp.Close()
	secCountAtClose := secRedraws.Load()

	fileLinkRedrawMu.Lock()
	_, secStillInAppMap := fileLinkAppRedraws[secApp]
	fileLinkRedrawMu.Unlock()
	if secStillInAppMap {
		t.Fatal("closed secondary App was not removed from fileLinkAppRedraws")
	}

	// Invoke the stale snapshot taken before secApp.Close().
	for _, cb := range staleSnapshot {
		cb()
	}
	if secRedraws.Load() != secCountAtClose {
		t.Fatalf("stale callback invoked closed secondary window (%d -> %d)", secCountAtClose, secRedraws.Load())
	}

	// Subsequent discovery notifies mainApp only.
	mainCountBefore := mainRedraws.Load()
	fileLinkNotifyDiscovered()
	if mainRedraws.Load() <= mainCountBefore {
		t.Fatal("main window did not receive redraw after secondary window closed")
	}
	if secRedraws.Load() != secCountAtClose {
		t.Fatal("closed secondary window received redraw after Close()")
	}

	mainApp.Close()
	fileLinkRedrawMu.Lock()
	_, mainStillInAppMap := fileLinkAppRedraws[mainApp]
	fileLinkRedrawMu.Unlock()
	if mainStillInAppMap {
		t.Fatal("closed main App was not removed from fileLinkAppRedraws")
	}
}

// Scenario 4B: verify unified bounded cache policy across all 5 file-link
// caches (strict capacity caps AND hot-entry retention across rotations instead
// of full-map wipes).
func TestFileLinkUnifiedBoundedCaches(t *testing.T) {
	fileLinkResetAllCaches()
	t.Cleanup(fileLinkResetAllCaches)

	tmpDir := t.TempDir()
	tmpFile := filepath.Join(tmpDir, "real.txt")
	if err := os.WriteFile(tmpFile, []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	fileInfo, err := os.Stat(tmpFile)
	if err != nil {
		t.Fatal(err)
	}
	dirInfo, err := os.Stat(tmpDir)
	if err != nil {
		t.Fatal(err)
	}

	var hotGitStats, hotDirStats, hotFileStats atomic.Int32
	restoreStat := fileLinkSetStat(func(p string) (os.FileInfo, error) {
		switch {
		case p == "/uc-file/hot.go":
			hotFileStats.Add(1)
			return fileInfo, nil
		case p == "/uc-dir/hot":
			hotDirStats.Add(1)
			return dirInfo, nil
		case p == filepath.Join("/uc-repo/hot", ".git"):
			hotGitStats.Add(1)
			return nil, os.ErrNotExist
		case strings.HasPrefix(p, "/uc-file/"):
			return fileInfo, nil
		case strings.HasPrefix(p, "/uc-dir/"):
			return dirInfo, nil
		case strings.HasSuffix(p, string(filepath.Separator)+".git") && strings.HasPrefix(p, "/uc-repo"):
			if filepath.Dir(p) == "/uc-repo" {
				return dirInfo, nil
			}
			return nil, os.ErrNotExist
		default:
			return nil, os.ErrNotExist
		}
	})
	t.Cleanup(restoreStat)

	// 1. fileLinkGitRoots: overflow past cap (256) while keeping hot entry active.
	hotGit := "/uc-repo/hot"
	if got := fileLinkGitRoot(hotGit); got != "/uc-repo" {
		t.Fatalf("hot git root = %q, want /uc-repo", got)
	}
	for i := range fileLinkGitRootsCap + 60 {
		if i%32 == 0 {
			// Touch hot entry so it promotes across generations.
			_ = fileLinkGitRoot(hotGit)
		}
		_ = fileLinkGitRoot(fmt.Sprintf("/uc-repo/sub-%d", i))
	}
	fileLinkGitMu.Lock()
	gitLen := fileLinkGitRoots.len()
	hotGitKept := fileLinkGitRoots.has(hotGit)
	fileLinkGitMu.Unlock()
	if gitLen > fileLinkGitRootsCap {
		t.Fatalf("fileLinkGitRoots grew past cap: %d > %d", gitLen, fileLinkGitRootsCap)
	}
	if !hotGitKept || hotGitStats.Load() != 1 {
		t.Fatalf("hot entry in fileLinkGitRoots was wiped on overflow (kept=%v, stats=%d, want 1)", hotGitKept, hotGitStats.Load())
	}

	// 2. fileLinkDirs & fileLinkDirMissed: strict bounds + hot dir retention.
	hotDir := "/uc-dir/hot"
	if !fileLinkIsDir(hotDir) {
		t.Fatal("expected hotDir to be a dir")
	}
	for i := range fileLinkDirsCap + 40 {
		if i%256 == 0 {
			_ = fileLinkIsDir(hotDir)
		}
		_ = fileLinkIsDir(fmt.Sprintf("/uc-dir/%d", i))
	}
	for i := range fileLinkDirMissedCap + 40 {
		_ = fileLinkIsDir(fmt.Sprintf("/uc-dir-miss/%d", i))
	}
	fileLinkDirMu.Lock()
	dirLen := fileLinkDirs.len()
	dirMissedLen := fileLinkDirMissed.len()
	hotDirKept := fileLinkDirs.has(hotDir)
	fileLinkDirMu.Unlock()
	if dirLen > fileLinkDirsCap {
		t.Fatalf("fileLinkDirs grew past cap: %d > %d", dirLen, fileLinkDirsCap)
	}
	if dirMissedLen > fileLinkDirMissedCap {
		t.Fatalf("fileLinkDirMissed grew past cap: %d > %d", dirMissedLen, fileLinkDirMissedCap)
	}
	if !hotDirKept || hotDirStats.Load() != 1 {
		t.Fatalf("hot entry in fileLinkDirs was wiped on overflow (kept=%v, stats=%d, want 1)", hotDirKept, hotDirStats.Load())
	}

	// 3. hdcFileExist & hdcFileMissed: strict bounds + hot file retention.
	hotFile := "/uc-file/hot.go"
	if !hdcIsFile(hotFile) {
		t.Fatal("expected hotFile to be a file")
	}
	for i := range hdcFileExistCap + 40 {
		if i%256 == 0 {
			_ = hdcIsFile(hotFile)
		}
		_ = hdcIsFile(fmt.Sprintf("/uc-file/%d.go", i))
	}
	for i := range hdcFileMissedCap + 40 {
		_ = hdcIsFile(fmt.Sprintf("/uc-file-miss/%d.go", i))
	}
	hdcFileMu.Lock()
	fileLen := hdcFileExist.len()
	fileMissedLen := hdcFileMissed.len()
	hotFileKept := hdcFileExist.has(hotFile)
	hdcFileMu.Unlock()
	if fileLen > hdcFileExistCap {
		t.Fatalf("hdcFileExist grew past cap: %d > %d", fileLen, hdcFileExistCap)
	}
	if fileMissedLen > hdcFileMissedCap {
		t.Fatalf("hdcFileMissed grew past cap: %d > %d", fileMissedLen, hdcFileMissedCap)
	}
	if !hotFileKept || hotFileStats.Load() != 1 {
		t.Fatalf("hot entry in hdcFileExist was wiped on overflow (kept=%v, stats=%d, want 1)", hotFileKept, hotFileStats.Load())
	}
}
