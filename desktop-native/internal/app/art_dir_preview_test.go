package app

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/i18n"
)

func TestArtPreviewKindBundlesAndBinaries(t *testing.T) {
	for p, want := range map[string]string{
		"/Applications/TailRemote.app": artKindUnsupported,
		"/Library/Foo.framework":       artKindUnsupported,
		"/work/App.xcodeproj":          artKindUnsupported,
		"/work/App.xcworkspace":        artKindUnsupported,
		"/tmp/Alma.dmg":                artKindUnsupported,
		"/tmp/installer.pkg":           artKindUnsupported,
		"/tmp/setup.exe":               artKindUnsupported,
		"/tmp/app.apk":                 artKindUnsupported,
		"/work/certs/server.key":       artKindText, // PEM private keys stay text
		"/work/notes.md":               artKindText,
		"/work/photo.png":              artKindImage,
		"/work/report.pdf":             artKindPDF,
		"/work/legacy.doc":             artKindUnsupported,
	} {
		if got := artPreviewKind(p); got != want {
			t.Errorf("artPreviewKind(%q) = %q, want %q", p, got, want)
		}
	}
	if !artIsBundleExt("/Applications/TailRemote.app") || artIsBundleExt("/tmp/Alma.dmg") || artIsBundleExt("/work/server.key") {
		t.Errorf("artIsBundleExt mismatch")
	}
}

func TestArtIsDirErr(t *testing.T) {
	for _, c := range []struct {
		err  error
		want bool
	}{
		{&api.Error{Status: 400, Message: "Path is a directory"}, true},
		{&api.Error{Status: 400, Message: "Not a file: /Applications/TailRemote.app"}, true},
		{&api.Error{Status: 500, Message: "Failed to get file content: EISDIR: illegal operation on a directory, read"}, true},
		{&api.Error{Status: 404, Message: "File not found"}, false},
		{&api.Error{Status: 500, Message: "Failed to get file content: EACCES: permission denied"}, false},
	} {
		if got := artIsDirErr(c.err); got != c.want {
			t.Errorf("artIsDirErr(%v) = %v, want %v", c.err, got, c.want)
		}
	}
}

// Local directories and macOS .app bundles never issue a doomed /api/files-abs
// text request and never render a red 500 EISDIR error with Retry.
func TestArtLoadFileLocalBundleAndDirectory(t *testing.T) {
	t.Setenv("ALMA_NATIVE_PREFS", filepath.Join(t.TempDir(), "ui-prefs.json"))
	i18n.SetLanguage("en")
	t.Cleanup(func() { i18n.SetLanguage("en") })

	root := t.TempDir()
	appBundle := filepath.Join(root, "TailRemote.app")
	plainDir := filepath.Join(root, "exports")
	wsDir := filepath.Join(root, "ws")
	for _, d := range []string{appBundle, plainDir, wsDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(500)
		_, _ = w.Write([]byte(`{"error":"Failed to get file content: EISDIR: illegal operation on a directory, read"}`))
	}))
	t.Cleanup(srv.Close)

	a := New()
	a.client = api.NewClient(srv.URL)
	s := a.artS()
	s.wsID, s.wsPath = "ws1", wsDir

	// .app bundle: classified unsupported immediately, no HTTP hit, no double dot in copy.
	a.artLoadFile(s, appBundle, false)
	if v := &s.files.view; v.kind != artKindUnsupported || v.loading || v.err != "" || hits.Load() != 0 {
		t.Fatalf(".app view = %+v, hits = %d", v, hits.Load())
	}
	tt := ui.NewTester(func(c *ui.Context) {
		p := a.palette(c)
		ui.Column(c).Fill().Children(func() { a.artPreview(c, p, s) })
	}, 600, 400)
	tt.Frame()
	if !tt.HasText("Preview not available") && !tt.HasText("Preview unavailable") {
		t.Fatalf(".app missing unavailable title; texts: %v", tt.Texts())
	}
	for _, txt := range tt.Texts() {
		if strings.Contains(txt, "..app") {
			t.Fatalf("double dot in unsupported label: %q", txt)
		}
		if strings.Contains(txt, "EISDIR") || txt == "Retry" {
			t.Fatalf("unexpected error UI for .app: %q", txt)
		}
	}

	// Plain external directory: detected on disk before HTTP, renders folder state.
	a.artLoadFile(s, plainDir, false)
	if v := &s.files.view; v.kind != artKindDir || v.loading || v.err != "" || hits.Load() != 0 {
		t.Fatalf("dir view = %+v, hits = %d", v, hits.Load())
	}
	tt.Frame()
	if !tt.HasText("Folders can't be previewed here") {
		t.Fatalf("dir missing folder state; texts: %v", tt.Texts())
	}
	if tt.HasText("Retry") {
		t.Fatalf("dir should not show Retry; texts: %v", tt.Texts())
	}
}

// Remote directories (where local os.Stat cannot see them) transition cleanly
// into artKindDir on either 400 "Path is a directory" or legacy 500 EISDIR.
func TestArtLoadFileRemoteDirError(t *testing.T) {
	t.Setenv("ALMA_NATIVE_PREFS", filepath.Join(t.TempDir(), "ui-prefs.json"))
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"400-dir", 400, `{"error":"Path is a directory"}`},
		{"legacy-500-eisdir", 500, `{"error":"Failed to get file content: EISDIR: illegal operation on a directory, read"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			t.Cleanup(srv.Close)

			done := make(chan struct{}, 1)
			a := New()
			a.post = func(fn func()) {
				fn()
				select {
				case done <- struct{}{}:
				default:
				}
			}
			cl := api.NewClient(srv.URL)
			cl.Remote = true
			a.client = cl
			s := a.artS()
			s.wsID, s.wsPath = "ws1", "/srv/proj"
			s.hd, s.client = true, cl // marks artSide(s).remote = true

			a.artLoadFile(s, "/srv/other/output-dir", false)
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				t.Fatal("timed out waiting for external load")
			}
			if v := &s.files.view; v.kind != artKindDir || v.err != "" || v.loading || v.missing {
				t.Fatalf("remote dir view = %+v, want kind=%q err=\"\"", v, artKindDir)
			}
		})
	}
}

// Clicking an external .app bundle or external folder from chat links, end
// resource cards, Outputs & Sources, or document chips opens/reveals it in
// Finder rather than loading it as text in the Files preview (and never
// launches a .app bundle on a plain click).
func TestDirAndAppBundleEntryPoints(t *testing.T) {
	t.Setenv("ALMA_NATIVE_PREFS", filepath.Join(t.TempDir(), "ui-prefs.json"))
	i18n.SetLanguage("en")
	t.Cleanup(func() { i18n.SetLanguage("en") })

	root := t.TempDir()
	ws := filepath.Join(root, "ws")
	sub := filepath.Join(ws, "src")
	appBundle := filepath.Join(root, "TailRemote.app")
	plainDir := filepath.Join(root, "exports")
	for _, d := range []string{ws, sub, appBundle, plainDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	var openedDirs, revealed []string
	oldOpen, oldReveal := mxOpenDirHook, fileReveal
	mxOpenDirHook = func(p string) { openedDirs = append(openedDirs, p) }
	fileReveal = func(p string) { revealed = append(revealed, p) }
	t.Cleanup(func() { mxOpenDirHook, fileReveal = oldOpen, oldReveal })

	a := New()
	s := a.artS()
	s.wsID, s.wsPath = "ws1", ws
	s.files.tree = []*api.ArtFileNode{{Name: "src", Path: "src", Type: "directory"}}

	// 1. tsOpenFileRef: .app reveals in Finder (does NOT launch via mxOpenDir, does NOT open in dock).
	a.tsOpenFileRef(appBundle)
	if len(revealed) != 1 || revealed[0] != appBundle || len(openedDirs) != 0 || s.files.selected != "" {
		t.Fatalf("tsOpenFileRef(.app): revealed=%v opened=%v selected=%q", revealed, openedDirs, s.files.selected)
	}
	// Context menu for .app says Show in Finder (not Open in Finder).
	items := mxDirLinkMenu(appBundle)
	if len(items) != 2 || items[0].Label != fileRevealLabel() {
		t.Fatalf("mxDirLinkMenu(.app) = %+v, want %q", items, fileRevealLabel())
	}

	// 2. w5ReviewInSidebar: external .app reveals, external plain folder opens in Finder.
	revealed, openedDirs = nil, nil
	a.w5ReviewInSidebar(appBundle, "", false, true)
	if len(revealed) != 1 || revealed[0] != appBundle || s.files.pending != "" {
		t.Fatalf("w5ReviewInSidebar(.app): revealed=%v pending=%q", revealed, s.files.pending)
	}
	a.w5ReviewInSidebar(plainDir, "", false, true)
	if len(openedDirs) != 1 || openedDirs[0] != plainDir || s.files.pending != "" {
		t.Fatalf("w5ReviewInSidebar(dir): opened=%v pending=%q", openedDirs, s.files.pending)
	}

	// 3. srcIsExternalLocalDir & srcOpenInSidebar.
	// srcIsExternalLocalDir is non-blocking on cold paths; poll briefly for plainDir's background probe.
	deadline := time.Now().Add(time.Second)
	for !a.srcIsExternalLocalDir(plainDir) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !a.srcIsExternalLocalDir(appBundle) || !a.srcIsExternalLocalDir(plainDir) {
		t.Fatalf("external dirs must report srcIsExternalLocalDir=true")
	}
	if a.srcIsExternalLocalDir(ws) || a.srcIsExternalLocalDir(sub) {
		t.Fatalf("workspace root / in-tree dir must report srcIsExternalLocalDir=false")
	}
	revealed, openedDirs = nil, nil
	a.srcOpenInSidebar(appBundle)
	if len(revealed) != 1 || revealed[0] != appBundle || s.files.pending != "" {
		t.Fatalf("srcOpenInSidebar(.app): revealed=%v pending=%q", revealed, s.files.pending)
	}
	// Workspace root unfolds explorer instead of opening wsPath as a file.
	s.explorerCollapsed = true
	a.srcOpenInSidebar(ws)
	if s.explorerCollapsed || s.files.pending != "" {
		t.Fatalf("srcOpenInSidebar(ws): collapsed=%v pending=%q", s.explorerCollapsed, s.files.pending)
	}

	// 4. w4OpenFileRefLive falls back for local directories / .app bundles instead of opening in sidebar.
	fellBack := false
	a.w4OpenFileRefLive(appBundle, func() { fellBack = true })
	if !fellBack || s.files.selected != "" {
		t.Fatalf("w4OpenFileRefLive(.app): fellBack=%v selected=%q", fellBack, s.files.selected)
	}
}

func TestSSHRemoteWorkspaceDoesNotMisclassifyLocalDirs(t *testing.T) {
	// Local disk happens to have directories at the same paths as files in
	// an SSH remote workspace accessed through the local backend.
	tmp := t.TempDir()
	localCollidingConfig := filepath.Join(tmp, "config")
	localCollidingUntracked := filepath.Join(tmp, "untracked")
	if err := os.Mkdir(localCollidingConfig, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(localCollidingUntracked, 0o755); err != nil {
		t.Fatal(err)
	}

	var fetched []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetched = append(fetched, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"content":"remote-data","language":"plaintext","size":11,"tooLarge":false,"truncated":false}`))
	}))
	defer srv.Close()

	a := New()
	done := make(chan struct{}, 4)
	a.post = func(fn func()) {
		fn()
		select {
		case done <- struct{}{}:
		default:
		}
	}
	a.client = api.NewClient(srv.URL)
	s := a.artS()
	s.wsID, s.wsPath, s.wsRemoteHostID = "ws-ssh", tmp, "ssh-host-1"
	s.files.tree = []*api.ArtFileNode{
		{Name: "config", Path: "config", Type: "file"},
	}

	if a.artSide(s).remote {
		t.Fatalf("precondition: SSH workspace through local backend has artSide(s).remote=false")
	}
	if !a.artWorkspaceIsRemote(s) {
		t.Fatalf("artWorkspaceIsRemote(s) = false, want true when wsRemoteHostID is set")
	}
	if a.artPathIsDir(s, "config") || a.artPathIsDir(s, "untracked") {
		t.Fatalf("artPathIsDir must not misclassify SSH workspace files using local os.Stat")
	}

	// Loading both the tree-listed file and an untracked file hits the backend and loads text.
	for _, rel := range []string{"config", "untracked"} {
		a.artLoadFile(s, rel, false)
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for SSH load %q", rel)
		}
		if s.files.view.kind != artKindText || s.files.view.content == nil || s.files.view.content.Content != "remote-data" {
			t.Fatalf("SSH load %q: kind=%q content=%+v err=%q", rel, s.files.view.kind, s.files.view.content, s.files.view.err)
		}
	}
	if len(fetched) < 2 {
		t.Fatalf("expected HTTP fetches for both SSH files, got %v", fetched)
	}

	// Local directory entry-point hooks must not fire for SSH workspace paths.
	var openedDirs, revealed []string
	prevOpenDir, prevReveal := mxOpenDirHook, fileReveal
	mxOpenDirHook = func(p string) { openedDirs = append(openedDirs, p) }
	fileReveal = func(p string) { revealed = append(revealed, p) }
	defer func() { mxOpenDirHook, fileReveal = prevOpenDir, prevReveal }()

	if a.srcIsExternalLocalDir(localCollidingUntracked) {
		t.Fatalf("srcIsExternalLocalDir must return false on SSH remote workspaces")
	}
	a.srcOpenInSidebar(localCollidingUntracked)
	if len(openedDirs) != 0 || len(revealed) != 0 {
		t.Fatalf("srcOpenInSidebar called local file manager on SSH workspace: opened=%v revealed=%v", openedDirs, revealed)
	}
	if s.files.pending != "untracked" {
		t.Fatalf("srcOpenInSidebar(SSH) pending=%q, want untracked", s.files.pending)
	}

	a.w5ReviewInSidebar(localCollidingUntracked, "untracked", true, true)
	if len(openedDirs) != 0 || len(revealed) != 0 {
		t.Fatalf("w5ReviewInSidebar called local file manager on SSH workspace: opened=%v revealed=%v", openedDirs, revealed)
	}

	if abs, dir := a.tsLocalPath(s, localCollidingConfig); abs != "" || dir {
		t.Fatalf("tsLocalPath on SSH workspace = (%q, %v), want (\"\", false)", abs, dir)
	}

	// Even on a local workspace, if the loaded tree explicitly marks a path as a file,
	// artPathIsDir trusts the tree instead of misclassifying it via local os.Stat.
	s.wsRemoteHostID = ""
	if a.artPathIsDir(s, "config") {
		t.Fatalf("artPathIsDir(config) = true when tree explicitly lists it as file")
	}
}
