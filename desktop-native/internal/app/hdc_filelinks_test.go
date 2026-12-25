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
	hdcFileExist = map[string]bool{}
	hdcFileMissed = map[string]time.Time{}
	hdcFilePending = map[string]bool{}
	hdcFileMu.Unlock()

	fileLinkDirMu.Lock()
	fileLinkDirs = map[string]bool{}
	fileLinkDirMissed = map[string]time.Time{}
	fileLinkDirPending = map[string]bool{}
	fileLinkDirMu.Unlock()

	fileLinkGitMu.Lock()
	fileLinkGitRoots = map[string]string{}
	fileLinkGitPending = map[string]bool{}
	fileLinkGitMu.Unlock()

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
	existLen := len(hdcFileExist)
	missedLen := len(hdcFileMissed)
	hdcFileMu.Unlock()
	if existLen > hdcFileExistCap {
		t.Fatalf("hdcFileExist grew past cap: %d > %d", existLen, hdcFileExistCap)
	}
	if missedLen > hdcFileMissedCap {
		t.Fatalf("hdcFileMissed grew past cap: %d > %d", missedLen, hdcFileMissedCap)
	}
}
