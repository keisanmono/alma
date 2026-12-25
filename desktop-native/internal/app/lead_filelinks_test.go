package app

import (
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/herdr"
	"github.com/yetone/alma/desktop-native/internal/i18n"
)

func leadLinksWrite(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLeadLinksClean(t *testing.T) {
	for in, want := range map[string]string{
		`\\?\C:\proj\src\app.ts`:      `C:\proj\src\app.ts`,
		`//?/C:/proj/src/app.ts`:      `C:/proj/src/app.ts`,
		`\\?\UNC\srv\share\a.md`:      `\\srv\share\a.md`,
		`/C:/proj/src/app.ts`:         `C:/proj/src/app.ts`,
		`/usr/src/app.ts`:             `/usr/src/app.ts`,
		"  src/app.ts \n":             "src/app.ts",
		`C:\proj\src\app.ts`:          `C:\proj\src\app.ts`,
		`\\?\C:\proj\src\app.ts:12:3`: `C:\proj\src\app.ts:12:3`,
	} {
		if got := fileLinkClean(in); got != want {
			t.Errorf("fileLinkClean(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]struct {
		path      string
		line, col int
	}{
		`C:\proj\src\app.ts:12:3`: {`C:\proj\src\app.ts`, 12, 3},
		`C:/proj/src/app.ts:12`:   {`C:/proj/src/app.ts`, 12, 0},
		`C:\proj\src\app.ts`:      {`C:\proj\src\app.ts`, 0, 0},
		`src/app.ts:4:2`:          {`src/app.ts`, 4, 2},
		`C:\proj\src\app.ts#L42`:  {`C:\proj\src\app.ts`, 42, 0},
		`D:\Users\张三\笔记 1.md:7`:   {`D:\Users\张三\笔记 1.md`, 7, 0},
	} {
		p, l, c := hdcSplitLoc(in)
		if p != want.path || l != want.line || c != want.col {
			t.Errorf("hdcSplitLoc(%q) = %q %d %d, want %q %d %d", in, p, l, c, want.path, want.line, want.col)
		}
	}
}

// A lead's reply names `src/app.ts`, a file of the thread it started in
// another folder: it is found there, not refused as outside the lead's
// workspace (X: @Xezn_w). The lead's own folder comes first; an absolute
// path opens wherever it is, in every form Windows writes it.
func TestLeadLinksFind(t *testing.T) {
	lead, child, other := t.TempDir(), t.TempDir(), t.TempDir()
	app := leadLinksWrite(t, filepath.Join(child, "src", "app.ts"))
	leadReadme := leadLinksWrite(t, filepath.Join(lead, "README.md"))
	leadLinksWrite(t, filepath.Join(child, "README.md"))
	out := leadLinksWrite(t, filepath.Join(other, "out", "report.txt"))

	dirs := fileLinkPlaces(lead, []string{child, "", lead})
	if len(dirs) != 2 || dirs[0] != lead || dirs[1] != child {
		t.Fatalf("places = %q, want [lead child]", dirs)
	}
	if abs, tried := fileLinkFind("src/app.ts", dirs, ""); abs != app || len(tried) != 2 || tried[0] != filepath.Join(lead, "src", "app.ts") {
		t.Errorf("src/app.ts: %q tried %q, want %q", abs, tried, app)
	}
	if abs, _ := fileLinkFind("./src/app.ts", dirs, ""); abs != app {
		t.Errorf("./src/app.ts: %q, want %q", abs, app)
	}
	if abs, _ := fileLinkFind("README.md", dirs, ""); abs != leadReadme {
		t.Errorf("README.md: %q, want the lead's own %q", abs, leadReadme)
	}
	if abs, tried := fileLinkFind("nope.md", dirs, ""); abs != "" || len(tried) != 2 {
		t.Errorf("nope.md: %q tried %q", abs, tried)
	}
	// Absolute, outside every workspace: as written, and with / between
	// its folders (C:/Users/… on Windows).
	forms := []string{out, filepath.ToSlash(out)}
	if runtime.GOOS == "windows" {
		forms = append(forms, `\\?\`+out, "//?/"+filepath.ToSlash(out), "/"+filepath.ToSlash(out))
	}
	for _, f := range forms {
		if abs, _ := fileLinkFind(f, dirs, ""); abs != out {
			t.Errorf("%s: %q, want %q", f, abs, out)
		}
		if abs, _ := fileLinkFind(f, nil, ""); abs != out {
			t.Errorf("%s with no folders: %q, want %q", f, abs, out)
		}
	}
	home := t.TempDir()
	notes := leadLinksWrite(t, filepath.Join(home, "notes.md"))
	if abs, _ := fileLinkFind("~/notes.md", dirs, home); abs != notes {
		t.Errorf("~/notes.md: %q, want %q", abs, notes)
	}

	// The link a herdr chat makes, and its click: the thread's folder, at
	// the line; an absolute path at a line, in either slash.
	for _, c := range []struct {
		link      string
		abs       string
		line, col int
	}{
		{hdcFileScheme + url.PathEscape("src/app.ts:12:3"), app, 12, 3},
		{"src/app.ts#L9", app, 9, 0},
		{out + ":7:2", out, 7, 2},
		{filepath.ToSlash(out) + ":7", out, 7, 0},
		{"file:///" + strings.TrimPrefix(filepath.ToSlash(out), "/"), out, 0, 0},
		{"nope.md", "", 0, 0},
	} {
		abs, line, col, _ := hdcFileLinkPathIn(c.link, dirs, "")
		if abs != c.abs || line != c.line || col != c.col {
			t.Errorf("%s: %q %d %d, want %q %d %d", c.link, abs, line, col, c.abs, c.line, c.col)
		}
	}
	text := "Done: `src/app.ts:12` and " + out + "\n"
	got, _ := hdcLinkFilePathsIn(text, dirs, "")
	if !strings.Contains(got, "[`src/app.ts:12`](<"+hdcFileScheme+url.PathEscape("src/app.ts:12")+">)") {
		t.Errorf("the thread's file is no link:\n%s", got)
	}
	if !strings.Contains(got, "]("+"<"+hdcFileScheme+url.PathEscape(out)+">)") {
		t.Errorf("the absolute path is no link:\n%s", got)
	}
	if got, _ := hdcLinkFilePathsIn(text, []string{lead}, ""); strings.Contains(got, "src%2Fapp.ts") {
		t.Errorf("linked from the lead's folder alone:\n%s", got)
	}
}

// An agent in a checkout's subfolder names paths from the checkout's root.
func TestLeadLinksGitRoot(t *testing.T) {
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(repo, "packages", "app")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := leadLinksWrite(t, filepath.Join(repo, "tsconfig.base.json"))
	dirs := fileLinkPlaces(sub, nil)
	if len(dirs) != 2 || dirs[1] != repo {
		t.Fatalf("places = %q, want [sub repo]", dirs)
	}
	if abs, _ := fileLinkFind("tsconfig.base.json", dirs, ""); abs != cfg {
		t.Errorf("tsconfig.base.json: %q, want %q", abs, cfg)
	}
	if d := fileLinkPlaces(repo, nil); len(d) != 1 {
		t.Errorf("the checkout's root twice: %q", d)
	}
}

// The Alma chat leading threads: an Alma thread's workspace and a herdr
// chat's folder are where its references are looked for; one on another
// computer has none here. A miss says where it looked.
func TestLeadLinksAlmaChat(t *testing.T) {
	t.Setenv("ALMA_NATIVE_PREFS", filepath.Join(t.TempDir(), "ui-prefs.json"))
	i18n.SetLanguage("en")
	t.Cleanup(func() { i18n.SetLanguage("en") })
	lead, kidAlma, kidHerdr := t.TempDir(), t.TempDir(), t.TempDir()
	almaFile := leadLinksWrite(t, filepath.Join(kidAlma, "docs", "plan.md"))
	herdrFile := leadLinksWrite(t, filepath.Join(kidHerdr, "src", "app.ts"))

	a := New()
	ws := "ws-kid"
	a.threads = []api.Thread{{ID: "k1", WorkspaceID: &ws}}
	a.sb.workspaces = []api.Workspace{{ID: ws, Path: kidAlma}}
	a.hds.fresh, a.hds.freshHost, a.hds.freshUntil = herdr.Pane{ID: "w1:p2", Cwd: kidHerdr}, herdr.LocalHostID, time.Now().Add(time.Minute)
	a.leadHub().refs["alma:l1"] = &leadRef{ref: "alma:l1", links: &api.LeadLinks{Ref: "alma:l1", Children: []api.LeadChild{
		{Ref: "alma:k1", Kind: "alma", Open: api.LeadOpen{ThreadID: "k1"}},
		{Ref: "herdr:w1:p2", Kind: "herdr", Open: api.LeadOpen{Pane: "w1:p2"}},
		{Ref: "herdr:0123456789abcdef/p9", Kind: "herdr", Open: api.LeadOpen{Pane: "p9", Computer: &api.LeadComputer{ID: "0123456789abcdef"}}},
	}}}
	if got := a.leadChildFolders("alma:l1"); len(got) != 2 || got[0] != kidAlma || got[1] != kidHerdr {
		t.Fatalf("child folders = %q, want [%s %s]", got, kidAlma, kidHerdr)
	}

	s := a.artS()
	s.wsPath, s.threadID = lead, "l1"
	if abs, _ := a.tsLeadFileRef(s, "src/app.ts:4"); abs != herdrFile {
		t.Errorf("src/app.ts: %q, want %q", abs, herdrFile)
	}
	if abs, _ := a.tsLeadFileRef(s, "docs/plan.md"); abs != almaFile {
		t.Errorf("docs/plan.md: %q, want %q", abs, almaFile)
	}
	// Copy path / Show in Explorer: the thread's file, in full.
	if p := a.tsFileRefAbs("src/app.ts"); p != herdrFile {
		t.Errorf("tsFileRefAbs = %q, want %q", p, herdrFile)
	}
	// Not anywhere: the full path in the lead's folder copies, and the
	// click says where it looked.
	if p := a.tsFileRefAbs("gone.md"); filepath.Clean(p) != filepath.Join(lead, "gone.md") {
		t.Errorf("tsFileRefAbs(gone.md) = %q", p)
	}
	_, dirs := a.tsLeadFileRef(s, "gone.md")
	msg := a.tsFileRefNotFound("gone.md", dirs)
	for _, want := range []string{"gone.md", lead, kidAlma, kidHerdr} {
		if !strings.Contains(msg, want) {
			t.Errorf("not-found %q lacks %q", msg, want)
		}
	}
	// A chat leading nothing keeps its message.
	if msg := a.tsFileRefNotFound("gone.md", []string{lead}); msg != "gone.md is not in this workspace" {
		t.Errorf("plain not-found = %q", msg)
	}

	// The click: the dock shows the thread's file, by its full path.
	s.wsID = "ws-lead"
	a.tsOpenFileRef("src/app.ts:4")
	if want := filepath.ToSlash(herdrFile); s.files.selected != want || !s.open {
		t.Errorf("opened %q (dock open %v), want %q", s.files.selected, s.open, want)
	}
	// A file of the lead's own folder the tree hasn't caught up with yet
	// opens as the workspace's.
	leadLinksWrite(t, filepath.Join(lead, "new", "notes.txt"))
	a.tsOpenFileRef("new/notes.txt")
	if s.files.selected != "new/notes.txt" {
		t.Errorf("opened %q, want new/notes.txt", s.files.selected)
	}
}

// An agent names `proj/notes.md` from inside proj: the first folder is
// the workspace's own name, so proj/proj/notes.md is not where it is;
// it is read from proj's parent (Discord: Steven). A folder that was
// renamed since stays in the list and finds nothing.
func TestLeadLinksFindFromParentName(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "第六卷")
	notes := leadLinksWrite(t, filepath.Join(proj, "第六部分草稿.md"))
	dirs := []string{filepath.Join(root, "旧名字"), proj}
	abs, tried := fileLinkFind("第六卷/第六部分草稿.md", dirs, "")
	if abs != notes {
		t.Fatalf("got %q tried %q, want %q", abs, tried, notes)
	}
	if abs, _ := fileLinkFind("别的/第六部分草稿.md", dirs, ""); abs != "" {
		t.Errorf("a folder name no dir has found %q", abs)
	}
}

func TestLeadLinksNonBlockingDirAndGitRootProbes(t *testing.T) {
	fileLinkResetAllCaches()
	t.Cleanup(fileLinkResetAllCaches)

	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(repo, "packages", "app")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	exports := filepath.Join(t.TempDir(), "exports")
	if err := os.MkdirAll(exports, 0o755); err != nil {
		t.Fatal(err)
	}

	var statMu sync.Mutex
	statCounts := map[string]int{}
	const statDelay = 30 * time.Millisecond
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
	restoreRedraw := fileLinkSetRedraw(func() {
		select {
		case redrawCh <- struct{}{}:
		default:
		}
	})
	t.Cleanup(restoreRedraw)

	start := time.Now()
	for range 5 {
		if dirs := fileLinkPlacesCached(sub, nil); len(dirs) != 1 || dirs[0] != sub {
			t.Fatalf("cold fileLinkPlacesCached = %q, want [%s]", dirs, sub)
		}
		if got := fileLinkFolderCached(exports, ""); got != "" {
			t.Fatalf("cold fileLinkFolderCached = %q, want empty", got)
		}
	}
	if elapsed := time.Since(start); elapsed >= statDelay {
		t.Fatalf("cached dir/git-root lookups blocked for %v (statDelay=%v)", elapsed, statDelay)
	}

	deadline := time.Now().Add(2 * time.Second)
	gotRedraw := false
	for time.Now().Before(deadline) {
		select {
		case <-redrawCh:
			gotRedraw = true
		default:
		}
		dirs := fileLinkPlacesCached(sub, nil)
		folder := fileLinkFolderCached(exports, "")
		if len(dirs) == 2 && dirs[1] == repo && folder == exports && gotRedraw {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if dirs := fileLinkPlacesCached(sub, nil); len(dirs) != 2 || dirs[1] != repo {
		t.Fatalf("after probe, fileLinkPlacesCached = %q, want [%s %s]", dirs, sub, repo)
	}
	if folder := fileLinkFolderCached(exports, ""); folder != exports {
		t.Fatalf("after probe, fileLinkFolderCached = %q, want %q", folder, exports)
	}
	if !gotRedraw {
		t.Fatal("expected redraw notification after discovering dir/git root")
	}

	statMu.Lock()
	dirCalls := statCounts[exports]
	gitCalls := statCounts[filepath.Join(sub, ".git")]
	statMu.Unlock()
	if dirCalls != 1 {
		t.Fatalf("expected 1 deduplicated dir probe for %q, got %d", exports, dirCalls)
	}
	if gitCalls != 1 {
		t.Fatalf("expected 1 deduplicated git-root probe for %q, got %d", sub, gitCalls)
	}
}

// Regression test: render-time hdcReplyLinkedIn and fileLinkPlacesCached must
// never block even when os.Stat is stalled on slow disk/network mounts.
func TestLeadLinksRenderDoesNotBlockOnSlowStat(t *testing.T) {
	fileLinkResetAllCaches()
	t.Cleanup(fileLinkResetAllCaches)

	gate := make(chan struct{})
	restoreStat := fileLinkSetStat(func(p string) (os.FileInfo, error) {
		<-gate
		return nil, os.ErrNotExist
	})
	t.Cleanup(func() {
		select {
		case <-gate:
		default:
			close(gate)
		}
		restoreStat()
	})

	start := time.Now()
	_ = fileLinkPlacesCached("/slow-mount/repo/packages/app", nil)
	_ = hdcReplyLinkedIn("Inspect `src/main.go:10` and `/slow-mount/out`", []string{"/slow-mount/repo/packages/app"}, "/slow-mount/home")
	if elapsed := time.Since(start); elapsed > 20*time.Millisecond {
		t.Fatalf("render path blocked on stalled os.Stat: %v", elapsed)
	}
	close(gate)
}

func TestLeadLinksSyncStatReleasesMutexes(t *testing.T) {
	fileLinkResetAllCaches()
	t.Cleanup(fileLinkResetAllCaches)

	// Verify fileLinkIsDir releases fileLinkDirMu during os.Stat.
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
		fileLinkIsDir("/concurrent-dir/a")
		done <- struct{}{}
	}()
	go func() {
		fileLinkIsDir("/concurrent-dir/b")
		done <- struct{}{}
	}()
	for range 2 {
		select {
		case <-entered:
		case <-time.After(time.Second):
			close(release)
			t.Fatal("fileLinkIsDir held fileLinkDirMu across os.Stat")
		}
	}
	close(release)
	for range 2 {
		<-done
	}

	// Verify fileLinkGitRoot releases fileLinkGitMu during os.Stat.
	entered2 := make(chan struct{}, 2)
	release2 := make(chan struct{})
	restoreStat2 := fileLinkSetStat(func(p string) (os.FileInfo, error) {
		select {
		case entered2 <- struct{}{}:
		default:
		}
		<-release2
		return nil, os.ErrNotExist
	})
	defer restoreStat2()

	done2 := make(chan struct{}, 2)
	go func() {
		fileLinkGitRoot("/concurrent-git/a")
		done2 <- struct{}{}
	}()
	go func() {
		fileLinkGitRoot("/concurrent-git/b")
		done2 <- struct{}{}
	}()
	for range 2 {
		select {
		case <-entered2:
		case <-time.After(time.Second):
			close(release2)
			t.Fatal("fileLinkGitRoot held fileLinkGitMu across os.Stat")
		}
	}
	close(release2)
	for range 2 {
		<-done2
	}
}

// Scenario 2 (directory): while a background dir probe is blocked in os.Stat,
// a synchronous fileLinkIsDirSync confirmation must still invalidate caches and
// notify redraw even though the worker later sees the directory already cached.
func TestFileLinkDirSyncConfirmationRaceWithPendingProbe(t *testing.T) {
	fileLinkResetAllCaches()
	t.Cleanup(fileLinkResetAllCaches)

	exports := filepath.Join(t.TempDir(), "exports")
	if err := os.MkdirAll(exports, 0o755); err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int32
	workerEntered := make(chan struct{}, 1)
	workerRelease := make(chan struct{})
	restoreStat := fileLinkSetStat(func(p string) (os.FileInfo, error) {
		if p == exports && calls.Add(1) == 1 {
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

	if got := fileLinkFolderCached(exports, ""); got != "" {
		t.Fatalf("cold fileLinkFolderCached = %q, want empty", got)
	}

	select {
	case <-workerEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for background dir worker to start probing")
	}

	// Synchronous confirmation beats the in-flight worker.
	if !fileLinkIsDir(exports) {
		t.Fatalf("fileLinkIsDir(%q) = false, want true", exports)
	}

	close(workerRelease)

	select {
	case <-redrawCh:
	case <-time.After(2 * time.Second):
		t.Fatal("expected redraw notification when fileLinkIsDirSync beat in-flight probe")
	}

	if got := fileLinkFolderCached(exports, ""); got != exports {
		t.Fatalf("after sync confirmation, fileLinkFolderCached = %q, want %q", got, exports)
	}
}

// Scenario 2 (Git root): while a background git-root probe is blocked in os.Stat,
// a synchronous fileLinkGitRootSync confirmation must still invalidate caches and
// notify redraw even though the worker later sees the git root already cached.
func TestFileLinkGitRootSyncConfirmationRaceWithPendingProbe(t *testing.T) {
	fileLinkResetAllCaches()
	t.Cleanup(fileLinkResetAllCaches)

	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(repo, "packages", "app")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	subGit := filepath.Join(sub, ".git")

	var calls atomic.Int32
	workerEntered := make(chan struct{}, 1)
	workerRelease := make(chan struct{})
	restoreStat := fileLinkSetStat(func(p string) (os.FileInfo, error) {
		if p == subGit && calls.Add(1) == 1 {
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

	if dirs := fileLinkPlacesCached(sub, nil); len(dirs) != 1 || dirs[0] != sub {
		t.Fatalf("cold fileLinkPlacesCached = %q, want [%s]", dirs, sub)
	}

	select {
	case <-workerEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for background git-root worker to start probing")
	}

	// Synchronous confirmation beats the in-flight worker.
	if got := fileLinkGitRoot(sub); got != repo {
		t.Fatalf("fileLinkGitRoot(%q) = %q, want %q", sub, got, repo)
	}

	close(workerRelease)

	select {
	case <-redrawCh:
	case <-time.After(2 * time.Second):
		t.Fatal("expected redraw notification when fileLinkGitRootSync beat in-flight probe")
	}

	if dirs := fileLinkPlacesCached(sub, nil); len(dirs) != 2 || dirs[1] != repo {
		t.Fatalf("after sync confirmation, fileLinkPlacesCached = %q, want [%s %s]", dirs, sub, repo)
	}
}
