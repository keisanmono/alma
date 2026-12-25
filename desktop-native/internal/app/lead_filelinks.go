package app

// A lead's chat (docs/lead.md) names files its threads wrote, in their
// folders: `src/app.ts` in its reply is under the folder of the thread
// that wrote it, not the lead's own. Each click looked only in the lead's
// workspace and said "src/app.ts is not in this workspace" (X: @Xezn_w:
// "主会话应该能打开所有的东西，不管它在哪个工作区……派生其他会话的会话就应该
// 能够直接访问子会话的工作区"). A path in a chat is now looked for in the
// chat's own folder, then in the folders of the threads it leads (and of
// a herdr swarm's workers), then in the git checkouts those are in; an
// absolute path is taken as written, wherever it is.

import (
	pathpkg "path"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/herdr"
	"github.com/yetone/alma/desktop-native/internal/i18n"
)

// fileLinkClean is a path as a chat wrote it, in the form this computer
// opens: Windows' \\?\ and //?/ prefixes dropped (\\?\UNC\ back to \\),
// and a file URL's /C:/… back to C:/….
func fileLinkClean(p string) string {
	p = strings.TrimSpace(p)
	switch {
	case strings.HasPrefix(p, `\\?\UNC\`):
		p = `\\` + p[len(`\\?\UNC\`):]
	case strings.HasPrefix(p, `\\?\`), strings.HasPrefix(p, `//?/`):
		p = p[4:]
	}
	if len(p) > 3 && p[0] == '/' && fileLinkDrive(p[1:]) {
		p = p[1:]
	}
	if rest, ok := strings.CutPrefix(p, "～"); ok && (rest == "" || rest[0] == '/' || rest[0] == '\\') {
		p = "~" + rest // a Chinese IME's full-width tilde
	}
	return p
}

// fileLinkHomeRel is whether p is in the home folder as a chat writes it:
// ~, ~/… or, as Windows writes it, ~\….
func fileLinkHomeRel(p string) bool {
	return p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`)
}

// fileLinkRooted is whether p names its place on its own, wherever the
// chat is: absolute, or in the home folder.
func fileLinkRooted(p string) bool {
	return fileLinkHomeRel(p) || filepath.IsAbs(p) || strings.HasPrefix(p, "/") || fileLinkDrive(p)
}

type fileLinkProbeState uint8

const (
	fileLinkStateUnknown fileLinkProbeState = iota
	fileLinkStateTrue
	fileLinkStateFalse
)

type fileLinkDirMissEntry struct {
	at      time.Time
	existed bool // true when stat succeeded with a non-dir (regular file), false on stat error
}

// fileLinkIsDir reports whether path is a folder here, asked as hdcIsFile
// asks for a file (tests replace it).
var fileLinkIsDir = fileLinkIsDirSync

func fileLinkIsDirSync(path string) bool {
	fileLinkDirMu.Lock()
	if _, ok := fileLinkDirs.get(path); ok {
		fileLinkDirMu.Unlock()
		return true
	}
	if e, ok := fileLinkDirMissed.get(path); ok && fileLinkSince(e.at) < 5*time.Second {
		fileLinkDirMu.Unlock()
		return false
	}
	fileLinkDirMu.Unlock()

	fi, err := fileLinkStatCall(path)
	now := fileLinkNowCall()

	discovered := false
	syncFileCache := false
	fileLinkDirMu.Lock()
	wantAny := fileLinkDirNotifyAny[path]
	delete(fileLinkDirNotifyAny, path)
	if err == nil && fi.IsDir() {
		if !fileLinkDirs.has(path) {
			discovered = true
		}
		fileLinkDirs.set(path, true)
		fileLinkDirMissed.del(path)
		fileLinkDirMu.Unlock()
		hdcFileMu.Lock()
		if hdcFileExist.has(path) {
			hdcFileExist.del(path)
			hdcFileMissed.set(path, now)
			discovered = true
		}
		hdcFileMu.Unlock()
		if discovered {
			fileLinkNotifyDiscovered()
		}
		return true
	}
	existed := err == nil && !fi.IsDir()
	prev, prevHad := fileLinkDirMissed.get(path)
	if wantAny || (prevHad && prev.existed != existed) {
		discovered = true
	}
	fileLinkDirMissed.set(path, fileLinkDirMissEntry{at: now, existed: existed})
	if !existed {
		syncFileCache = true
	}
	fileLinkDirMu.Unlock()
	if syncFileCache {
		hdcFileMu.Lock()
		if hdcFileExist.has(path) {
			hdcFileExist.del(path)
			hdcFileMissed.set(path, now)
			discovered = true
		}
		hdcFileMu.Unlock()
	}
	if discovered {
		fileLinkNotifyDiscovered()
	}
	return false
}

// fileLinkIsDirState reports whether path is known to be a folder, known not
// to be a folder, or unknown (cold cache / probe pending) without blocking on
// disk I/O. On a cold cache, it enqueues a deduplicated background probe that
// triggers a redraw regardless of whether the path resolves to a dir or file.
// When a previously confirmed non-dir entry expires past its 5s TTL, it uses
// stale-while-revalidate: it keeps returning fileLinkStateFalse while the
// background re-probe runs, and only notifies if the path's state actually
// changes (e.g. disappears or becomes a directory).
// Test overrides of fileLinkIsDir are preserved synchronously.
func fileLinkIsDirState(path string) fileLinkProbeState {
	if reflect.ValueOf(fileLinkIsDir).Pointer() != fileLinkIsDirDefaultPtr {
		if fileLinkIsDir(path) {
			return fileLinkStateTrue
		}
		return fileLinkStateFalse
	}
	fileLinkDirMu.Lock()
	if _, ok := fileLinkDirs.get(path); ok {
		fileLinkDirMu.Unlock()
		return fileLinkStateTrue
	}
	e, hadMiss := fileLinkDirMissed.get(path)
	if hadMiss && fileLinkSince(e.at) < 5*time.Second {
		fileLinkDirMu.Unlock()
		return fileLinkStateFalse
	}
	if !hadMiss {
		fileLinkDirNotifyAny[path] = true
	}
	if fileLinkDirPending[path] {
		fileLinkDirMu.Unlock()
		if hadMiss {
			return fileLinkStateFalse
		}
		return fileLinkStateUnknown
	}
	fileLinkDirPending[path] = true
	fileLinkDirMu.Unlock()

	if !fileLinkProbeEnqueue(fileLinkProbeJob{kind: fileLinkProbeDir, path: path}) {
		fileLinkDirMu.Lock()
		delete(fileLinkDirPending, path)
		if !hadMiss {
			delete(fileLinkDirNotifyAny, path)
		}
		fileLinkDirMu.Unlock()
	}
	if hadMiss {
		return fileLinkStateFalse
	}
	return fileLinkStateUnknown
}

// fileLinkIsDirCached reports whether path is known to be a folder without
// blocking on disk I/O. On a cache miss or expired negative entry, it
// enqueues a deduplicated background probe and returns false immediately.
// Test overrides of fileLinkIsDir are preserved synchronously.
func fileLinkIsDirCached(path string) bool {
	if reflect.ValueOf(fileLinkIsDir).Pointer() != fileLinkIsDirDefaultPtr {
		return fileLinkIsDir(path)
	}
	fileLinkDirMu.Lock()
	if _, ok := fileLinkDirs.get(path); ok {
		fileLinkDirMu.Unlock()
		return true
	}
	if e, ok := fileLinkDirMissed.get(path); ok && fileLinkSince(e.at) < 5*time.Second {
		fileLinkDirMu.Unlock()
		return false
	}
	if fileLinkDirPending[path] {
		fileLinkDirMu.Unlock()
		return false
	}
	fileLinkDirPending[path] = true
	fileLinkDirMu.Unlock()

	if !fileLinkProbeEnqueue(fileLinkProbeJob{kind: fileLinkProbeDir, path: path}) {
		fileLinkDirMu.Lock()
		delete(fileLinkDirPending, path)
		fileLinkDirMu.Unlock()
	}
	return false
}

var (
	fileLinkDirMu           sync.Mutex
	fileLinkDirs            = newFileLinkBoundedCache[bool](fileLinkDirsCap)
	fileLinkDirMissed       = newFileLinkBoundedCache[fileLinkDirMissEntry](fileLinkDirMissedCap)
	fileLinkDirPending      = map[string]bool{}
	fileLinkDirNotifyAny    = map[string]bool{}
	fileLinkIsDirDefaultPtr = reflect.ValueOf(fileLinkIsDirSync).Pointer()
)

// fileLinkFolder is the folder p, as a chat wrote it, is on this computer
// when p is absolute or in the home folder (~ itself too) and names one;
// "" otherwise, and for a disk's root (`/` in a reply is a command or a
// route far more often than the root folder).
func fileLinkFolder(p, home string) string {
	return fileLinkFolderWith(p, home, fileLinkIsDir)
}

// fileLinkFolderCached is the non-blocking render-time variant of
// fileLinkFolder.
func fileLinkFolderCached(p, home string) string {
	return fileLinkFolderWith(p, home, fileLinkIsDirCached)
}

func fileLinkFolderWith(p, home string, isDir func(string) bool) string {
	p = fileLinkClean(p)
	if p == "" || len(p) > 1024 || strings.ContainsAny(p, "\n`") || !fileLinkRooted(p) {
		return ""
	}
	x := hdcResolvePath(p, "", home)
	if x == "" || filepath.Dir(x) == x || pathpkg.Dir(x) == x {
		return ""
	}
	if !isDir(x) {
		return ""
	}
	return x
}

// fileLinkDrive is whether p starts with a drive: C:\ or C:/.
func fileLinkDrive(p string) bool {
	return len(p) >= 3 && (p[0]|0x20 >= 'a' && p[0]|0x20 <= 'z') && p[1] == ':' && (p[2] == '\\' || p[2] == '/')
}

// fileLinkPlaces is the folders a relative path of a chat is looked for
// in, in order: the chat's own, those of the threads it leads, then the
// git checkouts they are in (an agent in packages/app may name a path
// from the checkout's root); each once.
func fileLinkPlaces(own string, more []string) []string {
	return fileLinkPlacesWith(own, more, fileLinkGitRoot)
}

// fileLinkPlacesCached is the non-blocking render-time variant of
// fileLinkPlaces.
func fileLinkPlacesCached(own string, more []string) []string {
	return fileLinkPlacesWith(own, more, fileLinkGitRootCached)
}

func fileLinkPlacesWith(own string, more []string, gitRoot func(string) string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(d string) {
		if d == "" {
			return
		}
		k := filepath.Clean(d)
		if seen[k] {
			return
		}
		seen[k] = true
		out = append(out, d)
	}
	add(own)
	for _, d := range more {
		add(d)
	}
	n := len(out)
	for i := 0; i < n; i++ {
		add(gitRoot(out[i]))
	}
	return out
}

var (
	fileLinkGitMu             sync.Mutex
	fileLinkGitRoots          = newFileLinkBoundedCache[string](fileLinkGitRootsCap)
	fileLinkGitPending        = map[string]bool{}
	fileLinkGitRootDefaultPtr = reflect.ValueOf(fileLinkGitRootSync).Pointer()
)

func fileLinkFindGitRootUncached(dir string) string {
	clean := filepath.Clean(dir)
	for d, i := clean, 0; i < 64; i++ {
		if _, err := fileLinkStatCall(filepath.Join(d, ".git")); err == nil {
			if d != clean {
				return d
			}
			return ""
		}
		up := filepath.Dir(d)
		if up == d {
			break
		}
		d = up
	}
	return ""
}

// fileLinkGitRoot is the root of the git checkout dir is inside, "" when
// dir is that root or in none. Asked once per folder.
var fileLinkGitRoot = fileLinkGitRootSync

func fileLinkGitRootSync(dir string) string {
	if dir == "" {
		return ""
	}
	fileLinkGitMu.Lock()
	if r, ok := fileLinkGitRoots.get(dir); ok {
		fileLinkGitMu.Unlock()
		return r
	}
	fileLinkGitMu.Unlock()

	root := fileLinkFindGitRootUncached(dir)

	discovered := false
	fileLinkGitMu.Lock()
	prev, had := fileLinkGitRoots.get(dir)
	if root != "" && (!had || prev != root) {
		discovered = true
	}
	fileLinkGitRoots.set(dir, root)
	fileLinkGitMu.Unlock()
	if discovered {
		fileLinkNotifyDiscovered()
	}
	return root
}

// fileLinkGitRootCached returns the cached git root for dir without blocking
// on disk I/O. On a cache miss, it enqueues a deduplicated background probe
// and returns "" immediately. Test overrides of fileLinkGitRoot are preserved.
func fileLinkGitRootCached(dir string) string {
	if dir == "" {
		return ""
	}
	if reflect.ValueOf(fileLinkGitRoot).Pointer() != fileLinkGitRootDefaultPtr {
		return fileLinkGitRoot(dir)
	}
	fileLinkGitMu.Lock()
	if r, ok := fileLinkGitRoots.get(dir); ok {
		fileLinkGitMu.Unlock()
		return r
	}
	if fileLinkGitPending[dir] {
		fileLinkGitMu.Unlock()
		return ""
	}
	fileLinkGitPending[dir] = true
	fileLinkGitMu.Unlock()

	if !fileLinkProbeEnqueue(fileLinkProbeJob{kind: fileLinkProbeGitRoot, path: dir}) {
		fileLinkGitMu.Lock()
		delete(fileLinkGitPending, dir)
		fileLinkGitMu.Unlock()
	}
	return ""
}

// fileLinkFind is the file p, as a chat wrote it, is on this computer:
// p itself when it is absolute or in the home folder (~/…, ~\… on
// Windows), wherever that is; else p under the first of dirs that has
// it. tried is every place looked at, the first of them the path as the
// chat's own folder reads it.
func fileLinkFind(p string, dirs []string, home string) (abs string, tried []string) {
	return fileLinkFindWithState(p, dirs, home, func(x string, _ bool) fileLinkProbeState {
		if hdcIsFile(x) {
			return fileLinkStateTrue
		}
		return fileLinkStateFalse
	})
}

// fileLinkFindCached is the non-blocking render-time variant of fileLinkFind.
// It preserves strict primary-dir-first priority: if a higher-priority
// candidate is not yet probed (fileLinkStateUnknown), it stops and returns ""
// rather than falling through to a lower-priority cached workspace.
func fileLinkFindCached(p string, dirs []string, home string) (abs string, tried []string) {
	return fileLinkFindWithState(p, dirs, home, hdcIsFileState)
}

func fileLinkFindWithState(p string, dirs []string, home string, isFile func(string, bool) fileLinkProbeState) (abs string, tried []string) {
	p = fileLinkClean(p)
	if p == "" {
		return "", nil
	}
	if filepath.IsAbs(p) || fileLinkHomeRel(p) {
		x := hdcResolvePath(p, "", home)
		if x == "" {
			return "", nil
		}
		if isFile(x, false) == fileLinkStateTrue {
			return x, []string{x}
		}
		return "", []string{x}
	}
	var primary []string
	for _, d := range dirs {
		if x := hdcResolvePath(p, d, home); x != "" {
			primary = append(primary, x)
		}
	}
	var fallback []string
	// An agent may name a file from the folder above its own:
	// `proj/notes.md` from inside proj. Each dir whose name p starts with
	// reads p from that dir's parent, so proj/proj/notes.md, which is not
	// there, is not the only place looked (Discord: Steven).
	first, rest, ok := strings.Cut(filepath.ToSlash(p), "/")
	if ok && first != "" && first != "." && first != ".." && rest != "" {
		for _, d := range dirs {
			dd := filepath.Clean(d)
			if filepath.Base(dd) != first || filepath.Dir(dd) == dd {
				continue
			}
			if x := hdcResolvePath(rest, dd, home); x != "" {
				fallback = append(fallback, x)
			}
		}
	}
	for i, x := range primary {
		tried = append(tried, x)
		hasMore := i < len(primary)-1 || len(fallback) > 0
		switch isFile(x, hasMore) {
		case fileLinkStateTrue:
			return x, tried
		case fileLinkStateUnknown:
			return "", tried
		}
	}
	for i, x := range fallback {
		hasMore := i < len(fallback)-1
		switch isFile(x, hasMore) {
		case fileLinkStateTrue:
			return x, append(tried, x)
		case fileLinkStateUnknown:
			return "", tried
		}
	}
	return "", tried
}

// leadChildFolders is the folders, on this computer, of the threads the
// conversation ref leads: an Alma thread's workspace, a herdr chat's
// folder. A thread on another computer has none here.
func (a *App) leadChildFolders(ref string) []string {
	r := a.leadPeek(ref)
	if r == nil || r.links == nil {
		return nil
	}
	var out []string
	for _, ch := range r.links.Children {
		if d := a.leadChildFolder(ch); d != "" {
			out = append(out, d)
		}
	}
	return out
}

func (a *App) leadChildFolder(ch api.LeadChild) string {
	o := ch.Open
	if o.Computer != nil && o.Computer.ID != "" && o.Computer.ID != herdr.LocalHostID {
		return ""
	}
	switch {
	case o.ThreadID != "":
		if id := artTargetWorkspace(a.threadByID(o.ThreadID)); id != "" {
			if w := a.sbWorkspace(id); w != nil {
				return w.Path
			}
		}
	case o.Pane != "":
		return a.hdsPaneCwd(herdr.LocalHostID, o.Pane)
	}
	return ""
}

// hdsPaneCwd is the folder of a pane of host (one just made, before the
// store has it, too), "" when it is not known.
func (a *App) hdsPaneCwd(host, pane string) string {
	if pane == "" {
		return ""
	}
	if a.hds.reg != nil {
		if p := a.hds.reg.Store(host).State().Snapshot.FindPane(pane); p != nil {
			return p.Cwd
		}
	}
	if p := a.hdsFresh(host, pane); p != nil {
		return p.Cwd
	}
	return ""
}

// hdsSwarmFolders is the folders of the workers of the swarm pane
// coordinates on host (hds_swarms.go).
func (a *App) hdsSwarmFolders(host, pane string) []string {
	h := a.hds.swarms[host]
	if h == nil {
		return nil
	}
	var out []string
	for _, t := range h.teams {
		if t.Lead != pane {
			continue
		}
		for _, id := range t.Panes {
			if d := a.hdsPaneCwd(host, id); d != "" {
				out = append(out, d)
			}
		}
	}
	return out
}

// hdcLinkDirs is where the paths of a herdr chat on this computer are
// looked for: its folder, those of the threads it leads and of its
// swarm's workers, their git checkouts; none for a chat on another one.
func (a *App) hdcLinkDirs(sel *hdcSel) []string {
	if sel == nil || sel.Remote {
		return nil
	}
	more := a.leadChildFolders(leadSelRef(sel))
	more = append(more, a.hdsSwarmFolders(sel.HostID, sel.Pane.ID)...)
	return fileLinkPlaces(sel.Pane.Cwd, more)
}

// hdcLinkDirsCached is the non-blocking render-time variant of hdcLinkDirs.
func (a *App) hdcLinkDirsCached(sel *hdcSel) []string {
	if sel == nil || sel.Remote {
		return nil
	}
	more := a.leadChildFolders(leadSelRef(sel))
	more = append(more, a.hdsSwarmFolders(sel.HostID, sel.Pane.ID)...)
	return fileLinkPlacesCached(sel.Pane.Cwd, more)
}

// fileLinkNotFound is what a click on a path no folder has says: the
// folders it was looked for in, when there were several.
func fileLinkNotFound(name string, dirs []string, fallback func() string) string {
	if len(dirs) < 2 {
		return fallback()
	}
	return i18n.T("chat.fileReference.notFoundIn", "Couldn't find {{name}}. Looked in: {{places}}",
		"name", strings.TrimSpace(name), "places", strings.Join(dirs, ", "))
}
