package app

import (
	"net/url"
	"os"
	pathpkg "path"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/i18n"
)

// File links in an agent's chat, after T3Code's file links: a path the
// agent writes, in code (`src/pages/Chat.tsx:42`) or as a Markdown link
// ([Chat.tsx](src/pages/Chat.tsx#L42), Claude Code's own form), opens in
// the editor chosen in Settings, at its line where the editor takes one.
// Only a file that is there, on this computer, becomes a link.

// hdcFileScheme marks a link made from a path in code.
const hdcFileScheme = "alma-file:"

// hdcCodePathRe is code that reads as a path: a folder or a name with an
// extension, then perhaps :line and :column.
var hdcCodePathRe = regexp.MustCompile(`^(~?[\w@.+-]*(?:/[\w@.+-]+)+|[\w@+-][\w@.+-]*\.[A-Za-z][A-Za-z0-9]{0,7})(?::(\d+)(?::(\d+))?)?$`)

// hdcInlineCodeRe is a one-backtick code span.
var hdcInlineCodeRe = regexp.MustCompile("`([^`\n]+)`")

// hdcSplitLoc splits path:line:col or path#L42 into its parts: a
// Windows path (C:\src\app.ts:42:7) too.
func hdcSplitLoc(s string) (path string, line, col int) {
	if i := strings.LastIndex(s, "#L"); i >= 0 {
		rest := s[i+2:]
		if j := strings.IndexAny(rest, "-C"); j >= 0 {
			rest = rest[:j]
		}
		if n, err := strconv.Atoi(rest); err == nil {
			return s[:i], n, 0
		}
		return s[:i], 0, 0
	}
	if m := hdcCodePathRe.FindStringSubmatch(s); m != nil {
		line, _ = strconv.Atoi(m[2])
		col, _ = strconv.Atoi(m[3])
		return m[1], line, col
	}
	if m := hdcLineColRe.FindStringSubmatchIndex(s); m != nil && m[0] > 0 {
		line, _ = strconv.Atoi(s[m[2]:m[3]])
		if m[4] >= 0 {
			col, _ = strconv.Atoi(s[m[4]:m[5]])
		}
		return s[:m[0]], line, col
	}
	return s, 0, 0
}

// hdcLineColRe is a path's :line or :line:col at its end.
var hdcLineColRe = regexp.MustCompile(`:(\d+)(?::(\d+))?$`)

// hdcResolvePath is where path is on this computer, for a chat in cwd.
func hdcResolvePath(path, cwd, home string) string {
	switch {
	case path == "":
		return ""
	case fileLinkHomeRel(path): // ~, ~/…, and Windows' ~\… (X: @Xezn_w)
		if home == "" {
			return ""
		}
		rest := path[1:]
		if strings.HasPrefix(home, "/") {
			if strings.HasPrefix(rest, `\`) {
				rest = strings.ReplaceAll(rest, `\`, "/")
			}
			return pathpkg.Join(home, rest)
		}
		return filepath.Join(home, rest)
	case filepath.IsAbs(path):
		return filepath.Clean(path)
	case strings.HasPrefix(path, "/"):
		// A POSIX path on Windows: a WSL (or remote) pane's own. Not
		// filepath.IsAbs there, it was joined under the pane's folder,
		// /home/a/w/home/a/w/x.go (Discord: Ray).
		return pathpkg.Clean(path)
	case cwd == "":
		return ""
	case strings.HasPrefix(cwd, "/"):
		return pathpkg.Join(cwd, filepath.ToSlash(path))
	}
	return filepath.Join(cwd, path)
}

type hdcReplyLinkKey struct {
	dirs string
	home string
	text string
}

const (
	hdcFileExistCap      = 4096
	hdcFileMissedCap     = 1024
	fileLinkDirsCap      = 4096
	fileLinkDirMissedCap = 1024
	fileLinkGitRootsCap  = 256
	fileLinkProbeCap     = 256
	fileLinkProbeWorkers = 2
)

// fileLinkBoundedCache is a two-generation bounded map (matching hdcLinked /
// hdcCardsM) whose total size (curr + prev) never exceeds cap. Rotating drops
// the older half instead of wiping the whole cache, and hits in prev promote
// to curr so hot entries survive overflow bursts.
type fileLinkBoundedCache[V any] struct {
	cap  int
	curr map[string]V
	prev map[string]V
}

func newFileLinkBoundedCache[V any](cap int) fileLinkBoundedCache[V] {
	if cap < 1 {
		cap = 1
	}
	return fileLinkBoundedCache[V]{
		cap:  cap,
		curr: map[string]V{},
		prev: map[string]V{},
	}
}

func (c *fileLinkBoundedCache[V]) half() int {
	h := c.cap / 2
	if h < 1 {
		return 1
	}
	return h
}

func (c *fileLinkBoundedCache[V]) get(k string) (V, bool) {
	if v, ok := c.curr[k]; ok {
		return v, true
	}
	if v, ok := c.prev[k]; ok {
		delete(c.prev, k)
		c.putCurr(k, v)
		return v, true
	}
	var zero V
	return zero, false
}

func (c *fileLinkBoundedCache[V]) has(k string) bool {
	if _, ok := c.curr[k]; ok {
		return true
	}
	_, ok := c.prev[k]
	return ok
}

func (c *fileLinkBoundedCache[V]) putCurr(k string, v V) {
	if c.curr == nil {
		c.curr = map[string]V{}
	}
	if _, ok := c.curr[k]; ok {
		c.curr[k] = v
		return
	}
	if len(c.curr) >= c.half() {
		if c.cap == 1 {
			c.prev = map[string]V{}
		} else {
			c.prev = c.curr
		}
		c.curr = map[string]V{}
	}
	c.curr[k] = v
}

func (c *fileLinkBoundedCache[V]) set(k string, v V) {
	delete(c.prev, k)
	c.putCurr(k, v)
}

func (c *fileLinkBoundedCache[V]) del(k string) {
	delete(c.curr, k)
	delete(c.prev, k)
}

func (c *fileLinkBoundedCache[V]) len() int {
	return len(c.curr) + len(c.prev)
}

func (c *fileLinkBoundedCache[V]) clear() {
	c.curr = map[string]V{}
	c.prev = map[string]V{}
}

type fileLinkProbeKind uint8

const (
	fileLinkProbeFile fileLinkProbeKind = iota
	fileLinkProbeDir
	fileLinkProbeGitRoot
)

type fileLinkProbeJob struct {
	kind fileLinkProbeKind
	path string
}

type fileLinkAppRedraw struct {
	closed atomic.Bool
	unreg  func()
}

var (
	hdcFileMu        sync.Mutex
	hdcFileExist     = newFileLinkBoundedCache[bool](hdcFileExistCap)
	hdcFileMissed    = newFileLinkBoundedCache[time.Time](hdcFileMissedCap)
	hdcFilePending   = map[string]bool{}
	hdcFileNotifyAny = map[string]bool{}
	hdcLinkedMu      sync.Mutex
	hdcLinked        = map[hdcReplyLinkKey]hdcLinkedText{}
	hdcLinkedPrev    = map[hdcReplyLinkKey]hdcLinkedText{}

	// Optional test hooks invoked between render computation and cache write-back.
	hdcReplyLinkedBeforeStore func()

	fileLinkProbeAfterJobMu sync.RWMutex
	fileLinkProbeAfterJob   func(fileLinkProbeJob)

	fileLinkStatMu sync.RWMutex
	fileLinkStat   = os.Stat

	fileLinkNowMu sync.RWMutex
	fileLinkNow   = time.Now

	fileLinkProbeOnce     sync.Once
	fileLinkProbeCh       chan fileLinkProbeJob
	fileLinkProbeGen      atomic.Uint64
	fileLinkProbeDropMu   sync.Mutex
	fileLinkProbeDropped  bool
	fileLinkProbeInFlight int

	fileLinkRedrawMu     sync.Mutex
	fileLinkRedrawNextID uint64
	fileLinkRedraws      = map[uint64]func(){}
	fileLinkAppRedraws   = map[*App]*fileLinkAppRedraw{}
	fileLinkRedrawTimer  *time.Timer
	fileLinkRedrawDelay  = 16 * time.Millisecond

	hdcIsFileDefaultPtr = reflect.ValueOf(hdcIsFileSync).Pointer()
)

func fileLinkNowCall() time.Time {
	fileLinkNowMu.RLock()
	fn := fileLinkNow
	fileLinkNowMu.RUnlock()
	return fn()
}

func fileLinkSince(t time.Time) time.Duration {
	return fileLinkNowCall().Sub(t)
}

// fileLinkSetNow replaces the clock used by file-link TTL checks (for
// deterministic tests) and returns a restore function.
func fileLinkSetNow(fn func() time.Time) func() {
	fileLinkNowMu.Lock()
	old := fileLinkNow
	if fn != nil {
		fileLinkNow = fn
	} else {
		fileLinkNow = time.Now
	}
	fileLinkNowMu.Unlock()
	return func() {
		fileLinkNowMu.Lock()
		fileLinkNow = old
		fileLinkNowMu.Unlock()
	}
}

func fileLinkStatCall(path string) (os.FileInfo, error) {
	fileLinkStatMu.RLock()
	fn := fileLinkStat
	fileLinkStatMu.RUnlock()
	return fn(path)
}

// fileLinkSetStat replaces the stat function used by file-link probes (for
// tests and benchmarks) and returns a restore function.
func fileLinkSetStat(fn func(string) (os.FileInfo, error)) func() {
	fileLinkStatMu.Lock()
	old := fileLinkStat
	if fn != nil {
		fileLinkStat = fn
	} else {
		fileLinkStat = os.Stat
	}
	fileLinkStatMu.Unlock()
	return func() {
		fileLinkStatMu.Lock()
		fileLinkStat = old
		fileLinkStatMu.Unlock()
	}
}

// fileLinkRegisterRedraw registers a UI redraw callback invoked (coalesced)
// when background file/dir/git-root probes resolve an entry, and returns an
// idempotent unregister function.
func fileLinkRegisterRedraw(fn func()) func() {
	if fn == nil {
		return func() {}
	}
	fileLinkRedrawMu.Lock()
	fileLinkRedrawNextID++
	id := fileLinkRedrawNextID
	fileLinkRedraws[id] = fn
	fileLinkRedrawMu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			fileLinkRedrawMu.Lock()
			delete(fileLinkRedraws, id)
			if len(fileLinkRedraws) == 0 && fileLinkRedrawTimer != nil {
				fileLinkRedrawTimer.Stop()
				fileLinkRedrawTimer = nil
			}
			fileLinkRedrawMu.Unlock()
		})
	}
}

// fileLinkSetRedraw registers a redraw callback (for tests) and returns its
// unregister function.
func fileLinkSetRedraw(fn func()) func() {
	return fileLinkRegisterRedraw(fn)
}

// fileLinkAttachRedraw registers a window's App to receive coalesced redraws
// when background file-link probes complete. Re-attaching replaces the prior
// registration cleanly; closing marks it closed so in-flight notifications
// become safe no-ops.
func (a *App) fileLinkAttachRedraw() {
	if a == nil {
		return
	}
	a.fileLinkDetachRedraw()
	reg := &fileLinkAppRedraw{}
	w := a.win
	unreg := fileLinkRegisterRedraw(func() {
		if reg.closed.Load() {
			return
		}
		if w != nil && w.IsDestroyed() {
			a.fileLinkDetachRedraw()
			return
		}
		a.updateMainOnly(func() {
			if reg.closed.Load() {
				return
			}
		})
	})
	reg.unreg = unreg
	fileLinkRedrawMu.Lock()
	fileLinkAppRedraws[a] = reg
	fileLinkRedrawMu.Unlock()
}

// fileLinkDetachRedraw unregisters a window's App from file-link redraw
// notifications and suppresses any in-flight callback already snapshotted.
func (a *App) fileLinkDetachRedraw() {
	if a == nil {
		return
	}
	fileLinkRedrawMu.Lock()
	reg := fileLinkAppRedraws[a]
	delete(fileLinkAppRedraws, a)
	fileLinkRedrawMu.Unlock()
	if reg != nil {
		reg.closed.Store(true)
		if reg.unreg != nil {
			reg.unreg()
		}
	}
}

func fileLinkSetRedrawDelay(d time.Duration) func() {
	fileLinkRedrawMu.Lock()
	old := fileLinkRedrawDelay
	fileLinkRedrawDelay = d
	fileLinkRedrawMu.Unlock()
	return func() {
		fileLinkRedrawMu.Lock()
		fileLinkRedrawDelay = old
		fileLinkRedrawMu.Unlock()
	}
}

func fileLinkSnapshotRedrawsLocked() []func() {
	if len(fileLinkRedraws) == 0 {
		return nil
	}
	cbs := make([]func(), 0, len(fileLinkRedraws))
	for _, cb := range fileLinkRedraws {
		cbs = append(cbs, cb)
	}
	return cbs
}

func fileLinkNotifyDiscovered() {
	fileLinkProbeGen.Add(1)
	hdcResetLinkedCache()
	fileLinkRedrawMu.Lock()
	if len(fileLinkRedraws) == 0 {
		fileLinkRedrawMu.Unlock()
		return
	}
	delay := fileLinkRedrawDelay
	if delay <= 0 {
		cbs := fileLinkSnapshotRedrawsLocked()
		fileLinkRedrawMu.Unlock()
		for _, cb := range cbs {
			cb()
		}
		return
	}
	if fileLinkRedrawTimer == nil {
		fileLinkRedrawTimer = time.AfterFunc(delay, func() {
			fileLinkRedrawMu.Lock()
			fileLinkRedrawTimer = nil
			cbs := fileLinkSnapshotRedrawsLocked()
			fileLinkRedrawMu.Unlock()
			for _, cb := range cbs {
				cb()
			}
		})
	}
	fileLinkRedrawMu.Unlock()
}

func fileLinkProbeStart() {
	fileLinkProbeOnce.Do(func() {
		fileLinkProbeCh = make(chan fileLinkProbeJob, fileLinkProbeCap)
		for range fileLinkProbeWorkers {
			go fileLinkProbeWorker(fileLinkProbeCh)
		}
	})
}

func fileLinkProbeEnqueue(job fileLinkProbeJob) bool {
	fileLinkProbeStart()
	select {
	case fileLinkProbeCh <- job:
		return true
	default:
	}
	fileLinkProbeDropMu.Lock()
	select {
	case fileLinkProbeCh <- job:
		fileLinkProbeDropMu.Unlock()
		return true
	default:
	}
	if len(fileLinkProbeCh) == 0 && fileLinkProbeInFlight == 0 {
		fileLinkProbeDropMu.Unlock()
		select {
		case fileLinkProbeCh <- job:
			return true
		default:
			fileLinkProbeDropMu.Lock()
			fileLinkProbeDropped = true
			fileLinkProbeDropMu.Unlock()
			return false
		}
	}
	fileLinkProbeDropped = true
	fileLinkProbeDropMu.Unlock()
	return false
}

func fileLinkProbeWorker(ch <-chan fileLinkProbeJob) {
	for job := range ch {
		fileLinkProbeDropMu.Lock()
		fileLinkProbeInFlight++
		fileLinkProbeDropMu.Unlock()

		discovered := false
		switch job.kind {
		case fileLinkProbeFile:
			fi, err := fileLinkStatCall(job.path)
			hdcFileMu.Lock()
			delete(hdcFilePending, job.path)
			wantAny := hdcFileNotifyAny[job.path]
			delete(hdcFileNotifyAny, job.path)
			if err == nil && !fi.IsDir() {
				if !hdcFileExist.has(job.path) {
					discovered = true
				}
				hdcFileExist.set(job.path, true)
				hdcFileMissed.del(job.path)
			} else {
				if wantAny {
					discovered = true
				}
				hdcFileMissed.set(job.path, fileLinkNowCall())
			}
			hdcFileMu.Unlock()
		case fileLinkProbeDir:
			fi, err := fileLinkStatCall(job.path)
			now := fileLinkNowCall()
			fileLinkDirMu.Lock()
			delete(fileLinkDirPending, job.path)
			wantAny := fileLinkDirNotifyAny[job.path]
			delete(fileLinkDirNotifyAny, job.path)
			syncFileCache := false
			if err == nil && fi.IsDir() {
				if !fileLinkDirs.has(job.path) {
					discovered = true
				}
				fileLinkDirs.set(job.path, true)
				fileLinkDirMissed.del(job.path)
				syncFileCache = true
			} else {
				existed := err == nil && !fi.IsDir()
				prev, prevHad := fileLinkDirMissed.get(job.path)
				if wantAny || (prevHad && prev.existed != existed) {
					discovered = true
				}
				fileLinkDirMissed.set(job.path, fileLinkDirMissEntry{at: now, existed: existed})
				if !existed {
					syncFileCache = true
				}
			}
			fileLinkDirMu.Unlock()
			if syncFileCache {
				hdcFileMu.Lock()
				if hdcFileExist.has(job.path) {
					hdcFileExist.del(job.path)
					hdcFileMissed.set(job.path, now)
					discovered = true
				}
				hdcFileMu.Unlock()
			}
		case fileLinkProbeGitRoot:
			root := fileLinkFindGitRootUncached(job.path)
			fileLinkGitMu.Lock()
			delete(fileLinkGitPending, job.path)
			prev, had := fileLinkGitRoots.get(job.path)
			if root != "" && (!had || prev != root) {
				discovered = true
			}
			fileLinkGitRoots.set(job.path, root)
			fileLinkGitMu.Unlock()
		}

		recoverDropped := false
		fileLinkProbeDropMu.Lock()
		fileLinkProbeInFlight--
		if fileLinkProbeDropped && len(ch) == 0 {
			fileLinkProbeDropped = false
			recoverDropped = true
		}
		fileLinkProbeDropMu.Unlock()

		if discovered || recoverDropped {
			fileLinkNotifyDiscovered()
		}

		fileLinkProbeAfterJobMu.RLock()
		afterFn := fileLinkProbeAfterJob
		fileLinkProbeAfterJobMu.RUnlock()
		if afterFn != nil {
			afterFn(job)
		}
	}
}

func hdcResetLinkedCache() {
	hdcLinkedMu.Lock()
	hdcLinked = map[hdcReplyLinkKey]hdcLinkedText{}
	hdcLinkedPrev = map[hdcReplyLinkKey]hdcLinkedText{}
	hdcLinkedMu.Unlock()
	hdcResetFileCardsCache()
}

// hdcIsFile reports whether path is a file here. A file found stays found;
// one missing is asked again after a few seconds, as the agent may be
// about to write it.
var hdcIsFile = hdcIsFileSync

func hdcIsFileSync(path string) bool {
	hdcFileMu.Lock()
	if _, ok := hdcFileExist.get(path); ok {
		hdcFileMu.Unlock()
		return true
	}
	if at, ok := hdcFileMissed.get(path); ok && fileLinkSince(at) < 5*time.Second {
		hdcFileMu.Unlock()
		return false
	}
	hdcFileMu.Unlock()

	fi, err := fileLinkStatCall(path)

	discovered := false
	hdcFileMu.Lock()
	wantAny := hdcFileNotifyAny[path]
	delete(hdcFileNotifyAny, path)
	if err == nil && !fi.IsDir() {
		if !hdcFileExist.has(path) {
			discovered = true
		}
		hdcFileExist.set(path, true)
		hdcFileMissed.del(path)
		hdcFileMu.Unlock()
		if discovered {
			fileLinkNotifyDiscovered()
		}
		return true
	}
	if wantAny {
		discovered = true
	}
	hdcFileMissed.set(path, fileLinkNowCall())
	hdcFileMu.Unlock()
	if discovered {
		fileLinkNotifyDiscovered()
	}
	return false
}

// hdcIsFileState reports whether path is known to be a regular file, known not
// to be one, or unknown (cold cache / expired negative entry / probe pending)
// without blocking on disk I/O. When notifyOnMiss is true and the path is
// unknown, resolving to non-file/missing also triggers a redraw so multi-dir
// resolution can advance to lower-priority workspaces.
// Test overrides of hdcIsFile are preserved synchronously.
func hdcIsFileState(path string, notifyOnMiss bool) fileLinkProbeState {
	if reflect.ValueOf(hdcIsFile).Pointer() != hdcIsFileDefaultPtr {
		if hdcIsFile(path) {
			return fileLinkStateTrue
		}
		return fileLinkStateFalse
	}
	hdcFileMu.Lock()
	if _, ok := hdcFileExist.get(path); ok {
		hdcFileMu.Unlock()
		return fileLinkStateTrue
	}
	if at, ok := hdcFileMissed.get(path); ok && fileLinkSince(at) < 5*time.Second {
		hdcFileMu.Unlock()
		return fileLinkStateFalse
	}
	if notifyOnMiss {
		hdcFileNotifyAny[path] = true
	}
	if hdcFilePending[path] {
		hdcFileMu.Unlock()
		return fileLinkStateUnknown
	}
	hdcFilePending[path] = true
	hdcFileMu.Unlock()

	if !fileLinkProbeEnqueue(fileLinkProbeJob{kind: fileLinkProbeFile, path: path}) {
		hdcFileMu.Lock()
		delete(hdcFilePending, path)
		if notifyOnMiss {
			delete(hdcFileNotifyAny, path)
		}
		hdcFileMu.Unlock()
	}
	return fileLinkStateUnknown
}

// hdcIsFileCached reports whether path is known to be a file without blocking
// the caller on disk I/O. On a cache miss or expired negative entry, it
// enqueues a deduplicated background probe and returns false immediately.
// Test overrides of hdcIsFile are preserved synchronously.
func hdcIsFileCached(path string) bool {
	return hdcIsFileState(path, false) == fileLinkStateTrue
}

// hdcReplyLinked is hdcLinkFilePaths for a reply as it is shown. The
// result is kept; one where a path named no file is made again after a
// few seconds, as the agent may be about to write it.
func hdcReplyLinked(text, cwd, home string) string {
	return hdcReplyLinkedIn(text, []string{cwd}, home)
}

// hdcReplyLinkedIn is hdcReplyLinked for a chat whose paths are looked
// for in dirs, in turn (hdcLinkDirs).
func hdcReplyLinkedIn(text string, dirs []string, home string) string {
	if len(dirs) == 1 {
		if dirs[0] == "" {
			return text
		}
	} else {
		dirs = hdcNonEmpty(dirs)
		if len(dirs) == 0 {
			return text
		}
	}
	if !strings.ContainsAny(text, "`/\\") {
		return text
	}
	dirKey := dirs[0]
	if len(dirs) > 1 {
		dirKey = strings.Join(dirs, "\x01")
	}
	key := hdcReplyLinkKey{dirs: dirKey, home: home, text: text}
	hdcLinkedMu.Lock()
	e, ok := hdcLinked[key]
	if !ok {
		if e, ok = hdcLinkedPrev[key]; ok {
			if len(hdcLinked) >= 512 {
				hdcLinkedPrev = hdcLinked
				hdcLinked = make(map[hdcReplyLinkKey]hdcLinkedText, 64)
			}
			hdcLinked[key] = e
		}
	}
	hdcLinkedMu.Unlock()
	if ok && (!e.missed || fileLinkSince(e.at) < 5*time.Second) {
		return e.out
	}
	gen := fileLinkProbeGen.Load()
	out, missed := hdcLinkFilePathsInCached(text, dirs, home)
	if fn := hdcReplyLinkedBeforeStore; fn != nil {
		fn()
	}
	hdcLinkedMu.Lock()
	if fileLinkProbeGen.Load() == gen {
		if len(hdcLinked) >= 512 {
			hdcLinkedPrev = hdcLinked
			hdcLinked = make(map[hdcReplyLinkKey]hdcLinkedText, 64)
		}
		hdcLinked[key] = hdcLinkedText{out, missed, fileLinkNowCall()}
	}
	hdcLinkedMu.Unlock()
	return out
}

type hdcLinkedText struct {
	out    string
	missed bool
	at     time.Time
}

// hdcLinkFilePaths makes the paths in code in an agent's reply links,
// those of files that are here; code blocks stay as they are. missed
// is whether a path named no file.
func hdcLinkFilePaths(text, cwd, home string) (out string, missed bool) {
	return hdcLinkFilePathsIn(text, []string{cwd}, home)
}

// hdcNonEmpty is dirs without its empty ones.
func hdcNonEmpty(dirs []string) []string {
	out := dirs[:0:0]
	for _, d := range dirs {
		if d != "" {
			out = append(out, d)
		}
	}
	return out
}

// hdcLinkFilePathsIn is hdcLinkFilePaths with a path looked for in each
// of dirs in turn (fileLinkFind); an absolute one is taken as written.
func hdcLinkFilePathsIn(text string, dirs []string, home string) (out string, missed bool) {
	return hdcLinkFilePathsInWith(text, dirs, home, fileLinkFind, fileLinkFolder)
}

// hdcLinkFilePathsInCached is the non-blocking render-time variant of
// hdcLinkFilePathsIn. Uncached paths enqueue background probes and stay
// plain inline code until the probe finishes and triggers a redraw.
func hdcLinkFilePathsInCached(text string, dirs []string, home string) (out string, missed bool) {
	return hdcLinkFilePathsInWith(text, dirs, home, fileLinkFindCached, fileLinkFolderCached)
}

func hdcLinkFilePathsInWith(
	text string,
	dirs []string,
	home string,
	find func(string, []string, string) (string, []string),
	folder func(string, string) string,
) (out string, missed bool) {
	dirs = hdcNonEmpty(dirs)
	if len(dirs) == 0 || !strings.ContainsAny(text, "`/\\") {
		return text, false
	}
	lines := strings.SplitAfter(text, "\n")
	fence := ""
	for i, line := range lines {
		t := strings.TrimLeft(line, " ")
		if fence != "" {
			if mdFenceCloses(t, fence) {
				fence = ""
			}
			continue
		}
		if fence = mdFenceOpen(t); fence != "" { // md_fence.go
			continue
		}
		if !strings.ContainsAny(line, "`/\\") {
			continue
		}
		var bareMissed bool
		lines[i], bareMissed = hdcLinkBarePathsInWith(line, dirs, home, find, folder)
		missed = missed || bareMissed
		lines[i] = hdcInlineCodeRe.ReplaceAllStringFunc(lines[i], func(span string) string {
			code := span[1 : len(span)-1]
			if !hdcCodePathRe.MatchString(code) && !hdcLoosePath(code) && !hdcRootedCode(code) {
				return span
			}
			p, _, _ := hdcSplitLoc(code)
			if abs, tried := find(p, dirs, home); abs == "" && folder(p, home) == "" {
				missed = missed || len(tried) > 0
				return span
			}
			return "[" + span + "](<" + hdcFileScheme + url.PathEscape(code) + ">)"
		})
	}
	return strings.Join(lines, ""), missed
}

// hdcRootedCode is code that may name a folder by where it is: ~ (the
// home folder), or an absolute or ~ path, perhaps ending in a slash
// (fileLinkFolder: a folder opens in Finder / File Explorer).
func hdcRootedCode(code string) bool {
	return code == "~" || len(code) > 1 && fileLinkRooted(code) && !strings.ContainsAny(code, "\n<>|*?\"")
}

// hdcKeepRe is what a bare path is not looked for in: code, a Markdown
// link, an autolink, a web address.
var hdcKeepRe = regexp.MustCompile("`[^`\n]+`|\\[[^\\]\n]*\\]\\([^)\n]*\\)|<[^>\n]+>|[A-Za-z][A-Za-z0-9+.-]*://\\S+")

// hdcBarePathRe is an absolute path written as plain text: at the start,
// or after a space or an opening mark. A Windows one (C:\Users\…, C:/…)
// too.
var hdcBarePathRe = regexp.MustCompile(`(?:^|[\s(（:：，、])((?:~?/|~\\|[A-Za-z]:[\\/])[^\s` + "`" + `<>()\[\]{}"'，。；、！？）」》*|]+)`)

// hdcLinkBarePaths links the absolute paths a line names as plain text,
// those of files that are here (Discord: edc, a picture's path on its own
// line that a click did nothing on). The path keeps its look: its Markdown
// characters are escaped, not put in code.
func hdcLinkBarePaths(line, cwd, home string) string {
	return hdcLinkBarePathsIn(line, []string{cwd}, home)
}

func hdcLinkBarePathsIn(line string, dirs []string, home string) string {
	out, _ := hdcLinkBarePathsInWith(line, dirs, home, fileLinkFind, fileLinkFolder)
	return out
}

func hdcLinkBarePathsInWith(
	line string,
	dirs []string,
	home string,
	find func(string, []string, string) (string, []string),
	folder func(string, string) string,
) (string, bool) {
	if !strings.ContainsAny(line, "/\\") {
		return line, false
	}
	var b strings.Builder
	missed := false
	last := 0
	plain := func(seg string) {
		locs := hdcBarePathRe.FindAllStringSubmatchIndex(seg, -1)
		at := 0
		for _, l := range locs {
			p := strings.TrimRight(seg[l[2]:l[3]], ".,:;!?")
			if strings.HasPrefix(strings.TrimPrefix(p, "~"), "//") {
				continue
			}
			if abs, tried := find(p, dirs, home); abs == "" && folder(p, home) == "" {
				missed = missed || len(tried) > 0
				continue
			}
			b.WriteString(seg[at:l[2]])
			b.WriteString("[" + hdcMDEscape(p) + "](<" + hdcFileScheme + url.PathEscape(p) + ">)")
			at = l[2] + len(p)
		}
		b.WriteString(seg[at:])
	}
	for _, k := range hdcKeepRe.FindAllStringIndex(line, -1) {
		plain(line[last:k[0]])
		b.WriteString(line[k[0]:k[1]])
		last = k[1]
	}
	plain(line[last:])
	return b.String(), missed
}

// hdcMDEscape escapes what Markdown would read in a path.
func hdcMDEscape(s string) string {
	var b strings.Builder
	for _, r := range s {
		if strings.ContainsRune("\\_*[]~", r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// hdcFileLinkPath is the file a link in an agent's chat names, with its
// line and column, or "" for a link to elsewhere (the web, a heading).
func hdcFileLinkPath(link, cwd, home string) (abs string, line, col int) {
	abs, line, col, _ = hdcFileLinkPathIn(link, []string{cwd}, home)
	return abs, line, col
}

// hdcFileLinkPathIn is hdcFileLinkPath with the path looked for in each
// of dirs in turn; tried is where it was looked for, also when it was
// found nowhere (a link to elsewhere has none).
func hdcFileLinkPathIn(link string, dirs []string, home string) (abs string, line, col int, tried []string) {
	return hdcFileLinkPathInWith(link, dirs, home, fileLinkFind)
}

// hdcFileLinkPathInCached is the non-blocking render-time variant of
// hdcFileLinkPathIn.
func hdcFileLinkPathInCached(link string, dirs []string, home string) (abs string, line, col int, tried []string) {
	return hdcFileLinkPathInWith(link, dirs, home, fileLinkFindCached)
}

func hdcFileLinkPathInWith(
	link string,
	dirs []string,
	home string,
	find func(string, []string, string) (string, []string),
) (abs string, line, col int, tried []string) {
	p, line, col, ok := hdcLinkLoc(link)
	if !ok {
		return "", 0, 0, nil
	}
	abs, tried = find(p, hdcNonEmpty(dirs), home)
	if abs == "" {
		return "", 0, 0, tried
	}
	return abs, line, col, tried
}

// hdcFolderLinkPath is the folder a link in an agent's chat names by
// where it is (fileLinkFolder), "" for any other link.
func hdcFolderLinkPath(link, home string) string {
	p, _, _, ok := hdcLinkLoc(link)
	if !ok {
		return ""
	}
	return fileLinkFolder(p, home)
}

// hdcLinkLoc is the path a link in an agent's chat names, with its line
// and column; false for a link to elsewhere (the web, a heading).
func hdcLinkLoc(link string) (p string, line, col int, ok bool) {
	switch {
	case strings.HasPrefix(link, hdcFileScheme):
		s, err := url.PathUnescape(strings.TrimPrefix(link, hdcFileScheme))
		if err != nil {
			return "", 0, 0, false
		}
		link = s
	case strings.HasPrefix(link, "file://"):
		u, err := url.Parse(link)
		if err != nil {
			return "", 0, 0, false
		}
		link = u.Path
		if u.Fragment != "" {
			link += "#" + u.Fragment
		}
	case strings.HasPrefix(link, "#") || strings.Contains(link, "://") || strings.HasPrefix(link, "mailto:"):
		return "", 0, 0, false
	default:
		if s, err := url.PathUnescape(link); err == nil {
			link = s
		}
	}
	p, line, col = hdcSplitLoc(fileLinkClean(link))
	return p, line, col, true
}

// edOpenAt opens path at line in the editor id, where the editor takes a
// line; otherwise as edOpen.
var edOpenAt = func(id, path string, line, col int) error {
	argv, u := edAtCommand(runtime.GOOS, id, path, line, col)
	switch {
	case len(argv) > 0:
		return edRun(argv[0], argv[1:]...)
	case u != "":
		return edShellOpen(u)
	}
	return edOpen(id, path)
}

// edShellOpen opens a URL with the system: ShellExecute on Windows, no
// cmd.exe (tests replace it).
var edShellOpen = func(u string) error {
	if !mygo.App.IsReady() {
		return nil
	}
	return mygo.Shell.OpenExternal(u)
}

// edAtCommand is how path opens at line in the editor id on goos: a
// program and its arguments, or else a URL the system opens; neither when
// there is no line or the editor takes none (edOpen then).
//
//   - macOS: the editor's URL (vscode://file/…:42), through open, as before;
//   - Windows and Linux: the editor's own program with --goto (Zed and
//     Sublime Text read path:line themselves). On Windows that is Code.exe,
//     not code.cmd (edProgram), and never `cmd /c start <url>`: cmd.exe
//     flashed a console window at each click (X: @Xezn_w), and VS Code
//     asks before opening a file a vscode:// URL names. The URL is left
//     only for an editor whose program isn't found, opened by ShellExecute.
func edAtCommand(goos, id, path string, line, col int) (argv []string, u string) {
	if line <= 0 || id == edFiles {
		return nil, ""
	}
	loc := path + ":" + strconv.Itoa(line)
	if col > 0 {
		loc += ":" + strconv.Itoa(col)
	}
	scheme := map[string]string{"vscode": "vscode", "cursor": "cursor", "windsurf": "windsurf", "vscode-insiders": "vscode-insiders"}[id]
	if goos == "darwin" {
		if scheme == "" {
			return nil, ""
		}
		return []string{"open", scheme + "://file" + filepath.ToSlash(loc)}, ""
	}
	var e edApp
	for _, x := range edApps {
		if x.id == id {
			e = x
		}
	}
	switch id {
	case "zed", "sublime":
		if p := edProgram(goos, e); p != "" {
			return []string{p, loc}, ""
		}
		return nil, ""
	}
	if scheme == "" {
		return nil, ""
	}
	if p := edProgram(goos, e); p != "" {
		return []string{p, "--goto", loc}, ""
	}
	if goos == "windows" {
		return nil, scheme + "://file/" + strings.ReplaceAll(loc, `\`, "/")
	}
	return nil, ""
}

// hdcPreviewsInDock is whether a file an agent linked is one to look at
// rather than edit: a picture, a Markdown note, a page or a PDF. Those
// open in the dock's preview, as Alma's own chat opens them; code and
// anything else still goes to the editor, at its line (Discord: Lifesign).
func hdcPreviewsInDock(abs string) bool {
	if _, kind := outKind(abs); kind == 1 {
		return true
	}
	return artIsMarkdown(abs) || artIsHTML(abs) || artExt(abs) == "pdf"
}

// hdcOpenFileLink opens a link in an agent's chat that names a file here,
// reporting whether it was one. A chat on another computer has its files
// there: its links are left to the browser. Code goes to the editor; a
// document, sheet, deck or media file to its own app (hdcOpensInApp), and
// so does every file when no editor is here; a program is shown in its
// folder. Cmd/Ctrl-click always takes the file to the editor. Right-click
// offers the rest (hdc_linkmenu.go).
func (a *App) hdcOpenFileLink(link string, mods ui.Modifiers) bool {
	sel := a.hdcFileSelection()
	if sel == nil || sel.Remote {
		return false
	}
	dirs := a.hdcLinkDirs(sel)
	abs, line, col, tried := hdcFileLinkPathIn(link, dirs, hdcHome())
	if abs == "" {
		if d := hdcFolderLinkPath(link, hdcHome()); d != "" { // a folder: Finder / File Explorer (a .app bundle reveals rather than launches)
			mxOpenDirOrReveal(d)
			return true
		}
		if strings.HasPrefix(link, hdcFileScheme) || len(tried) > 0 && len(dirs) > 1 {
			name, _ := url.PathUnescape(strings.TrimPrefix(link, hdcFileScheme))
			a.showToast(fileLinkNotFound(name, hdcFileLinkLooked(tried, dirs), func() string {
				return i18n.T("herdr.chat.fileGone", "That file isn't there anymore")
			}))
			return true
		}
		return false
	}
	a.hdcOpenLocalFile(abs, line, col, mods)
	return true
}

// hdcFileLinkLooked is the folders a relative path was looked for in;
// none for an absolute one (only its own place).
func hdcFileLinkLooked(tried, dirs []string) []string {
	if len(tried) < 2 {
		return nil
	}
	return dirs
}

// hdcOpenLocalFile opens a file of this computer a chat names as a click
// on its link does: a picture, note, page or PDF in the dock, a program
// shown in its folder, a document in its own app, code in the editor (at
// its line); Cmd/Ctrl takes it to the editor.
func (a *App) hdcOpenLocalFile(abs string, line, col int, mods ui.Modifiers) {
	id, _ := a.edFavorite()
	if mods&(ui.Super|ui.Ctrl) == 0 {
		switch {
		case hdcPreviewsInDock(abs):
			a.artOpenChatFile(abs)
			return
		case hdcRunsWhenOpened(abs): // never run by a click
			fileReveal(abs)
			return
		case hdcOpensInApp(abs) || id == edFiles: // a document, or no editor here
			a.fileOpenDefault(abs)
			return
		}
	}
	if err := edOpenAt(id, abs, line, col); err != nil {
		a.showError(err.Error())
	}
}

var hdcHomeDir = sync.OnceValue(func() string { h, _ := os.UserHomeDir(); return h })

// hdcHome is this computer's home folder.
func hdcHome() string { return hdcHomeDir() }
