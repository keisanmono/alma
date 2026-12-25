package app

// Two-level Legion folding in Alma and Herdr sidebars (Discord: 毛丁):
// a Legion commander folds all of its squad members inside it — expanding
// Level 0 (Commander) reveals Level 1 (each member agent: Engineer, Scout,
// Reviewer, …), and expanding a member reveals Level 2 (all sub-sessions for
// that member across rounds, plus any child threads / forks / sub-agents).
// Works across Alma-only, Herdr-only, and hybrid (Alma commander + Herdr
// members or Herdr commander + Alma members) squads.

import (
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/herdr"
	"github.com/yetone/alma/desktop-native/internal/i18n"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

// lgNestSession is one Level-2 sub-session under a Legion member agent.
type lgNestSession struct {
	Ref      string       // "alma:<id>", "herdr:<pane>", or "herdr:<host>/<pane>"
	ThreadID string       // non-empty for alma: sessions
	HostID   string       // non-empty for herdr: sessions
	PaneID   string       // non-empty for herdr: sessions
	Agent    string       // alma | claude | codex | pi | agy
	Title    string       // session display title
	State    string       // working | starting | needs_you | done | idle | ...
	Open     api.LeadOpen // target to open on click
	RowIdx   int          // index in a.sbThread space when present in rows, else -1
	Depth    int          // 2 for primary member session, 3 for sub-thread/fork under it
}

// lgNestAgent is one Level-1 member row (Engineer, Scout, Reviewer, …) under a
// Legion commander.
type lgNestAgent struct {
	Key      string          // fold key in leadNest.folded
	Callsign string          // lowercase callsign (e.g. "bolt")
	Label    string          // display name (e.g. "Bolt")
	Role     string          // eng | sco | rev | ""
	Agent    string          // alma | claude | codex | pi | agy
	State    string          // aggregated status across Sessions
	Sessions []lgNestSession // Level-2 sub-sessions
}

// lgNestTree is one Legion commander's complete 2-level hierarchy.
type lgNestTree struct {
	LeadRef  string
	FoldKey  string // key in leadNest.folded: "<threadID>" for alma:, "lgcmd:<ref>" for herdr:
	LeadOpen api.LeadOpen
	Title    string
	Agent    string
	Op       api.LegionOp
	Agents   []lgNestAgent
	Claimed  map[string]bool // Alma thread IDs nested under this commander
}

type lgFlatKind uint8

const (
	lgFlatThread lgFlatKind = iota // regular Alma thread row (rowIdx >= 0)
	lgFlatCmd                      // virtual Herdr commander header in Alma sidebar
	lgFlatAgent                    // Level-1 Legion agent row
	lgFlatHerdr                    // Level-2 Herdr session row inside Alma sidebar
)

// lgLeafInfo describes an innermost (Level-2+) Legion sub-session's placement
// under its Level-1 member agent row (Discord: 毛丁).
type lgLeafInfo struct {
	baseDepth int  // Commander's nesting depth (normally 0)
	sessDepth int  // 2 for primary member session, 3+ for sub-fork under it
	last      bool // last visible session under its Level-1 parent agent
}

// lgFlatRow is one flattened sidebar row produced by sbExpandTree.
type lgFlatRow struct {
	kind    lgFlatKind
	rowIdx  int            // lgFlatThread
	depth   int            // 0 = commander/top, 1 = agent (or plain lead kid), 2 = sub-session, 3 = sub-fork
	kids    int            // chevron count on lgFlatThread
	tree    *lgNestTree    // lgFlatCmd
	agent   *lgNestAgent   // lgFlatAgent
	session *lgNestSession // lgFlatHerdr
	isLeaf  bool           // true for Level-2+ Legion leaf sub-sessions (Alma or Herdr)
	leaf    lgLeafInfo     // placement under parent Level-1 agent when isLeaf
}

type lgNestIdx struct {
	byCmdThread map[string]*lgNestTree // alma commander threadID → tree
	herdrAnchor map[string]*lgNestTree // first alma member threadID in rows → herdr commander tree
	claimed     map[string]bool        // alma thread IDs tucked under any commander
	groupOf     map[string]string      // alma thread ID → cohesion root key
}

// lgIndexOpsByLead maps each commander ref to its most relevant Legion op
// (preferring an active op, otherwise the most recently started op).
func lgIndexOpsByLead(ops []api.LegionOp) map[string]api.LegionOp {
	out := make(map[string]api.LegionOp, len(ops))
	for _, op := range ops {
		if op.Lead == "" {
			continue
		}
		cur, ok := out[op.Lead]
		if !ok {
			out[op.Lead] = op
			continue
		}
		curAct := cur.State == "active"
		opAct := op.State == "active"
		if opAct && !curAct || (opAct == curAct && op.StartedAt > cur.StartedAt) {
			out[op.Lead] = op
		}
	}
	return out
}

func (a *App) lgFolded(key string, defaultFolded bool) bool {
	if key == "" {
		return defaultFolded
	}
	if f, ok := a.leadHub().nest.folded[key]; ok {
		return f
	}
	return defaultFolded
}

func (a *App) lgToggleFold(key string, defaultFolded bool) {
	if key == "" {
		return
	}
	n := &a.leadHub().nest
	if n.folded == nil {
		n.folded = map[string]bool{}
	}
	n.folded[key] = !a.lgFolded(key, defaultFolded)
	a.sbTouch()
}

func lgCmdFoldKey(leadRef string) string {
	if tid, ok := strings.CutPrefix(leadRef, "alma:"); ok {
		return tid
	}
	return "lgcmd:" + leadRef
}

func lgAgentFoldKey(leadRef, key string) string {
	return "lgag:" + leadRef + ":" + key
}

func lgRankState(s string) int {
	switch s {
	case "needs_you":
		return 4
	case "working", "starting":
		return 3
	case "error":
		return 2
	case "done":
		return 1
	default:
		return 0
	}
}

func lgBetterState(a, b string) string {
	if lgRankState(b) > lgRankState(a) {
		return b
	}
	if a == "" {
		return b
	}
	return a
}

func lgOpenForRef(ref string, open api.LeadOpen) api.LeadOpen {
	if open.ThreadID != "" || open.Pane != "" {
		return open
	}
	if tid, ok := strings.CutPrefix(ref, "alma:"); ok {
		return api.LeadOpen{ThreadID: tid}
	}
	if host, pane := hdsLeadPane(ref); pane != "" {
		o := api.LeadOpen{Pane: pane}
		if host != "" && host != herdr.LocalHostID {
			o.Computer = &api.LeadComputer{ID: host}
		}
		return o
	}
	return open
}

func lgMatchCallsignPrefix(title, callsign string) bool {
	if title == "" || callsign == "" {
		return false
	}
	lt := strings.ToLower(strings.TrimSpace(title))
	lc := strings.ToLower(callsign)
	if !strings.HasPrefix(lt, lc) {
		return false
	}
	rest := lt[len(lc):]
	if rest == "" {
		return true
	}
	return strings.HasPrefix(rest, ":") || strings.HasPrefix(rest, "：") || strings.HasPrefix(rest, " ") || strings.HasPrefix(rest, "·") || strings.HasPrefix(rest, "-")
}

func lgTitlePrefix(title string) string {
	for _, sep := range []string{":", "："} {
		if pre, _, ok := strings.Cut(title, sep); ok {
			pre = strings.TrimSpace(pre)
			if pre != "" && len([]rune(pre)) <= 24 {
				return pre
			}
		}
	}
	return ""
}

func (a *App) lgThreadTitle(tid string) string {
	for i := range a.threads {
		if a.threads[i].ID == tid {
			return sbTitle(&a.threads[i])
		}
	}
	return ""
}

func (a *App) lgLiveHerdrPane(host, pane string) *herdr.Pane {
	if a.hds.reg == nil || pane == "" {
		return nil
	}
	if host == "" {
		host = herdr.LocalHostID
	}
	st := a.hds.reg.Store(host)
	if st == nil {
		return nil
	}
	return st.State().Snapshot.FindPane(pane)
}

func lgHerdrPaneState(p *herdr.Pane) string {
	if p == nil {
		return ""
	}
	switch p.AgentStatus {
	case herdr.StatusBlocked:
		return "needs_you"
	case herdr.StatusWorking:
		return "working"
	case herdr.StatusDone:
		return "done"
	default:
		return "idle"
	}
}

func (a *App) lgActiveHerdrTarget() (host, pane string) {
	h, p, screen := hdsRouteOf(a.cvRoute())
	if screen || p == "" {
		return "", ""
	}
	if h == "" {
		h = herdr.LocalHostID
	}
	return h, p
}

func (a *App) lgSessionIsActive(s lgNestSession, activeHost, activePane string) bool {
	if s.ThreadID != "" && a.current != "" && s.ThreadID == a.current {
		return true
	}
	if s.PaneID != "" && activePane != "" && s.PaneID == activePane {
		h := s.HostID
		if h == "" {
			h = herdr.LocalHostID
		}
		return h == activeHost
	}
	return false
}

func (a *App) lgAgentHasActive(ag lgNestAgent, activeHost, activePane string) bool {
	for _, s := range ag.Sessions {
		if a.lgSessionIsActive(s, activeHost, activePane) {
			return true
		}
	}
	return false
}

// lgNestTreeFor builds the 2-level hierarchy for a Legion commander ref.
// Returns nil if leadRef is not a known Legion commander or has no sessions yet.
func (a *App) lgNestTreeFor(leadRef string, rowIdxByID map[string]int) *lgNestTree {
	h := a.leadHub()
	op, ok := h.legionOps[leadRef]
	if !ok || a.lgCommanderGone(leadRef) { // legion_gone.go
		return nil
	}
	// Gather child summaries from live links (if open), else GET /api/lead/all,
	// plus any member.Ref recorded directly on the Legion op.
	type rawChild struct {
		ref   string
		agent string
		title string
		state string
		open  api.LeadOpen
	}
	var kids []rawChild
	seenRef := map[string]bool{leadRef: true}
	addKid := func(rc rawChild) {
		if rc.ref == "" || seenRef[rc.ref] {
			return
		}
		seenRef[rc.ref] = true
		kids = append(kids, rc)
	}
	if r := h.refs[leadRef]; r != nil && r.links != nil && r.links.Lead != nil {
		for _, ch := range r.links.Children {
			if ch.Archived {
				continue
			}
			addKid(rawChild{ref: ch.Ref, agent: ch.Agent, title: ch.Title, state: leadNeeds(ch.State, ch.Phase), open: ch.Open})
		}
	}
	if sum, ok := h.all[leadRef]; ok {
		if len(sum.ChildItems) > 0 {
			for _, ci := range sum.ChildItems {
				addKid(rawChild{ref: ci.Ref, agent: ci.Agent, title: ci.Title, state: leadNeeds(ci.State, ci.Phase), open: ci.Open})
			}
		} else {
			for _, cr := range sum.Children {
				addKid(rawChild{ref: cr})
			}
		}
	}
	for _, m := range op.Members {
		if m.Ref != "" {
			addKid(rawChild{ref: m.Ref, agent: m.Agent, title: lgCallsign(m.Callsign), state: m.State})
		}
	}
	if len(kids) == 0 {
		return nil
	}

	// Build Level-1 agent buckets in squad member order.
	buckets := make([]lgNestAgent, 0, len(op.Members)+2)
	byCallsign := make(map[string]int, len(op.Members))
	byMemberRef := make(map[string]int, len(op.Members))
	for _, m := range op.Members {
		cs := strings.ToLower(m.Callsign)
		if cs == "" {
			continue
		}
		if _, dup := byCallsign[cs]; dup {
			continue
		}
		idx := len(buckets)
		byCallsign[cs] = idx
		if m.Ref != "" {
			byMemberRef[m.Ref] = idx
		}
		buckets = append(buckets, lgNestAgent{
			Key:      lgAgentFoldKey(leadRef, cs),
			Callsign: cs,
			Label:    lgCallsign(m.Callsign),
			Role:     m.Role,
			Agent:    m.Agent,
			State:    m.State,
		})
	}

	// Build reverse map of Alma sub-children / forks so a member's own child
	// threads stay nested inside that member instead of leaking to top level.
	nestParent := a.sbNestParents()
	subKidsOf := map[string][]string{}
	for cid, pid := range nestParent {
		if pid != "" && cid != "" && pid != cid {
			subKidsOf[pid] = append(subKidsOf[pid], cid)
		}
	}
	for pid := range subKidsOf {
		sort.Strings(subKidsOf[pid])
	}

	claimed := map[string]bool{}
	seenSession := map[string]bool{}
	var appendSubThreads func(ag *lgNestAgent, parentTID string, depth int)
	appendSubThreads = func(ag *lgNestAgent, parentTID string, depth int) {
		if depth > leadNestMax {
			return
		}
		for _, subID := range subKidsOf[parentTID] {
			subRef := leadAlmaRef(subID)
			if seenSession[subRef] {
				continue
			}
			ri := -1
			if rowIdxByID != nil {
				if v, ok := rowIdxByID[subID]; ok {
					ri = v
				} else {
					continue
				}
			} else if a.lgThreadGone(subID) {
				continue
			}
			seenSession[subRef] = true
			claimed[subID] = true
			title := a.lgThreadTitle(subID)
			if title == "" {
				title = subID
			}
			st := "idle"
			if a.generating[subID] {
				st = "working"
			}
			if sbWaitingCounts != nil {
				if ap, q := sbWaitingCounts(a, subID); ap > 0 || q > 0 {
					st = "needs_you"
				}
			}
			ag.Sessions = append(ag.Sessions, lgNestSession{
				Ref:      subRef,
				ThreadID: subID,
				Agent:    "alma",
				Title:    title,
				State:    st,
				Open:     api.LeadOpen{ThreadID: subID},
				RowIdx:   ri,
				Depth:    depth,
			})
			appendSubThreads(ag, subID, depth+1)
		}
	}

	fallbackIdx := map[string]int{}
	for _, rc := range kids {
		if seenSession[rc.ref] {
			continue
		}
		var tid, host, pane string
		if s, ok := strings.CutPrefix(rc.ref, "alma:"); ok {
			tid = s
		} else {
			host, pane = hdsLeadPane(rc.ref)
		}
		title := rc.title
		agent := rc.agent
		state := rc.state
		ri := -1
		if tid != "" {
			if rowIdxByID != nil {
				if v, ok := rowIdxByID[tid]; ok {
					ri = v
				} else {
					// Thread is archived, filtered, or deleted from current view.
					continue
				}
			} else if a.lgThreadGone(tid) {
				continue
			}
			if tt := a.lgThreadTitle(tid); tt != "" {
				title = tt
			}
			if agent == "" {
				agent = "alma"
			}
			if a.generating[tid] {
				state = "working"
			}
			if sbWaitingCounts != nil {
				if ap, q := sbWaitingCounts(a, tid); ap > 0 || q > 0 {
					state = "needs_you"
				}
			}
		} else if pane != "" {
			if lp := a.lgLiveHerdrPane(host, pane); lp != nil {
				if lp.SessionAgent != "" {
					agent = lp.SessionAgent
				} else if agent == "" && lp.Agent != "" {
					agent = lp.Agent
				}
				if st := lgHerdrPaneState(lp); st != "" {
					state = st
				}
				if title == "" {
					if lp.TurnTitle != "" {
						title = lp.TurnTitle
					} else if lp.Title != "" {
						title = lp.Title
					}
				}
			}
		}
		if title == "" {
			title = rc.ref
		}

		// Find Level-1 member bucket: exact ref, else callsign title prefix, else fallback.
		bIdx := -1
		if i, ok := byMemberRef[rc.ref]; ok {
			bIdx = i
		}
		if bIdx < 0 {
			for i, b := range buckets {
				if lgMatchCallsignPrefix(title, b.Callsign) {
					bIdx = i
					break
				}
			}
		}
		if bIdx < 0 {
			fk := strings.ToLower(lgTitlePrefix(title))
			lbl := lgTitlePrefix(title)
			if fk == "" {
				fk = agent
				if fk == "" {
					fk = "agent"
				}
				lbl = lgCallsign(fk)
			}
			if i, ok := fallbackIdx[fk]; ok {
				bIdx = i
			} else {
				bIdx = len(buckets)
				fallbackIdx[fk] = bIdx
				buckets = append(buckets, lgNestAgent{
					Key:      lgAgentFoldKey(leadRef, fk),
					Callsign: fk,
					Label:    lbl,
					Agent:    agent,
				})
			}
		}
		if buckets[bIdx].Agent == "" && agent != "" {
			buckets[bIdx].Agent = agent
		}

		seenSession[rc.ref] = true
		if tid != "" {
			claimed[tid] = true
		}
		buckets[bIdx].Sessions = append(buckets[bIdx].Sessions, lgNestSession{
			Ref:      rc.ref,
			ThreadID: tid,
			HostID:   host,
			PaneID:   pane,
			Agent:    agent,
			Title:    title,
			State:    state,
			Open:     lgOpenForRef(rc.ref, rc.open),
			RowIdx:   ri,
			Depth:    2,
		})
		if tid != "" {
			appendSubThreads(&buckets[bIdx], tid, 3)
		}
	}

	// Keep only agents that have at least one session and aggregate their status.
	var agents []lgNestAgent
	for _, b := range buckets {
		if len(b.Sessions) == 0 {
			continue
		}
		st := ""
		for _, s := range b.Sessions {
			st = lgBetterState(st, s.State)
		}
		if st != "" {
			b.State = st
		}
		agents = append(agents, b)
	}
	if len(agents) == 0 {
		return nil
	}

	// Commander metadata.
	cmdTitle := ""
	cmdAgent := "alma"
	cmdOpen := lgOpenForRef(leadRef, api.LeadOpen{})
	if sum, ok := h.all[leadRef]; ok {
		cmdTitle = sum.Title
		if sum.Open.ThreadID != "" || sum.Open.Pane != "" {
			cmdOpen = sum.Open
		}
	}
	if tid, ok := strings.CutPrefix(leadRef, "alma:"); ok {
		if tt := a.lgThreadTitle(tid); tt != "" {
			cmdTitle = tt
		}
	} else if host, pane := hdsLeadPane(leadRef); pane != "" {
		cmdAgent = "claude"
		if lp := a.lgLiveHerdrPane(host, pane); lp != nil {
			if lp.SessionAgent != "" {
				cmdAgent = lp.SessionAgent
			} else if lp.Agent != "" {
				cmdAgent = lp.Agent
			}
			if cmdTitle == "" {
				if lp.TurnTitle != "" {
					cmdTitle = lp.TurnTitle
				} else if lp.Title != "" {
					cmdTitle = lp.Title
				}
			}
		}
	}
	if cmdTitle == "" {
		cmdTitle = firstLineTrimmed(op.Task)
	}
	if cmdTitle == "" {
		cmdTitle = i18n.T("legion.role.cmd", "Commander")
	}

	return &lgNestTree{
		LeadRef:  leadRef,
		FoldKey:  lgCmdFoldKey(leadRef),
		LeadOpen: cmdOpen,
		Title:    cmdTitle,
		Agent:    cmdAgent,
		Op:       op,
		Agents:   agents,
		Claimed:  claimed,
	}
}

func firstLineTrimmed(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	return s
}

// lgNestIndex scans all Legion ops against rows and maps Alma commanders,
// Herdr-commanded Alma member anchors, and every claimed Alma thread ID.
func (a *App) lgNestIndex(rows []int) *lgNestIdx {
	a.sb.lgNestIdxCalls++
	h := a.leadHub()
	if len(h.legionOps) == 0 || len(rows) == 0 {
		return nil
	}
	rowIdxByID := make(map[string]int, len(rows))
	for _, ri := range rows {
		if t := a.sbThread(ri); t != nil && ri < len(a.threads) {
			rowIdxByID[t.ID] = ri
		}
	}
	if len(rowIdxByID) == 0 {
		return nil
	}
	refs := make([]string, 0, len(h.legionOps))
	for ref := range h.legionOps {
		refs = append(refs, ref)
	}
	sort.Strings(refs)

	idx := &lgNestIdx{
		byCmdThread: map[string]*lgNestTree{},
		herdrAnchor: map[string]*lgNestTree{},
		claimed:     map[string]bool{},
		groupOf:     map[string]string{},
	}
	for _, ref := range refs {
		if cmdID, ok := strings.CutPrefix(ref, "alma:"); ok {
			if _, present := rowIdxByID[cmdID]; !present {
				continue
			}
			tree := a.lgNestTreeFor(ref, rowIdxByID)
			if tree == nil {
				continue
			}
			idx.byCmdThread[cmdID] = tree
			idx.groupOf[cmdID] = cmdID
			for tid := range tree.Claimed {
				if tid != cmdID {
					idx.claimed[tid] = true
					idx.groupOf[tid] = cmdID
				}
			}
			continue
		}
		// Herdr commander owning Alma member threads in this list.
		tree := a.lgNestTreeFor(ref, rowIdxByID)
		if tree == nil || len(tree.Claimed) == 0 {
			continue
		}
		anchor := ""
		for _, ri := range rows {
			t := a.sbThread(ri)
			if t != nil && tree.Claimed[t.ID] && !idx.claimed[t.ID] {
				anchor = t.ID
				break
			}
		}
		if anchor == "" {
			continue
		}
		idx.herdrAnchor[anchor] = tree
		for tid := range tree.Claimed {
			idx.claimed[tid] = true
			idx.groupOf[tid] = tree.FoldKey
		}
	}
	if len(idx.byCmdThread) == 0 && len(idx.herdrAnchor) == 0 {
		return nil
	}
	return idx
}

// sbTreeRoot returns the cohesion root key for thread id within inSet:
// follows lead/fork parents while present in inSet, and unifies Alma members
// of a Herdr-commanded Legion op under the commander's key.
func (a *App) sbTreeRoot(id string, parent map[string]string, inSet map[string]bool, lgGroup map[string]string) string {
	if g, ok := lgGroup[id]; ok && g != "" {
		return g
	}
	cur := id
	for step := 0; step <= leadNestMax+4; step++ {
		pid := parent[cur]
		if pid == "" || pid == cur || !inSet[pid] {
			break
		}
		cur = pid
	}
	if g, ok := lgGroup[cur]; ok && g != "" {
		return g
	}
	return cur
}

// sbExpandTree builds the ordered sidebar rows with 2-level Legion folding
// (Commander → Level-1 Agents → Level-2 Sub-sessions) while preserving plain
// Lead and Fork nesting for non-Legion threads.
func (a *App) sbExpandTree(rows []int, keepCurrent bool, recordLeadNest bool) []lgFlatRow {
	return a.sbExpandTreeTo(nil, rows, keepCurrent, recordLeadNest)
}

// sbExpandTreeTo is sbExpandTree writing into dst's array when it is big
// enough: the sidebar rebuilds its rows every frame, and a fresh slice of
// 3,000 chats was a quarter of a megabyte a frame to collect.
func (a *App) sbExpandTreeTo(dst []lgFlatRow, rows []int, keepCurrent bool, recordLeadNest bool) []lgFlatRow {
	var idx *lgNestIdx
	if len(rows) > 0 {
		idx = a.lgNestIndex(rows)
	}
	return a.sbExpandTreeToWith(dst, rows, keepCurrent, recordLeadNest, idx)
}

// sbExpandTreeToWith is sbExpandTreeTo reusing a precomputed *lgNestIdx so
// callers that already indexed Legion ops (e.g. inboxSplitWith) do not run
// lgNestIndex a second time.
func (a *App) sbExpandTreeToWith(dst []lgFlatRow, rows []int, keepCurrent bool, recordLeadNest bool, idx *lgNestIdx) []lgFlatRow {
	h := a.leadHub()
	n := &h.nest
	if recordLeadNest {
		clear(n.depth)
		clear(n.kids)
		clear(n.lgLeaf)
		if n.depth == nil {
			n.depth, n.kids = map[string]int{}, map[string]int{}
		}
		if n.lgLeaf == nil {
			n.lgLeaf = map[string]lgLeafInfo{}
		}
	}
	if len(rows) == 0 {
		return nil
	}
	parent := a.sbNestParents()
	if idx == nil {
		// Fast path: no Legion ops in rows — preserve exact existing lead/fork nesting.
		marks := map[string]sbNestMark{}
		ordered := a.sbNestOrder(rows, parent, keepCurrent, func(id string, d, kids int) {
			if d > 0 || kids > 0 {
				marks[id] = sbNestMark{depth: d, kids: kids}
			}
			if recordLeadNest {
				if d > 0 {
					n.depth[id] = d
				}
				if kids > 0 {
					n.kids[id] = kids
				}
			}
		})
		out := lgFlatGrow(dst, len(ordered))[:len(ordered)]
		for i, ri := range ordered {
			var mk sbNestMark
			if t := a.sbThread(ri); t != nil && ri < len(a.threads) {
				mk = marks[t.ID]
			}
			out[i] = lgFlatRow{kind: lgFlatThread, rowIdx: ri, depth: mk.depth, kids: mk.kids}
		}
		return out
	}

	// Keep non-claimed rows + herdrAnchor placeholders in order, then run plain
	// lead/fork nesting on the non-Legion threads.
	base := make([]int, 0, len(rows))
	for _, ri := range rows {
		t := a.sbThread(ri)
		if t != nil && ri < len(a.threads) && idx.claimed[t.ID] {
			if _, isAnchor := idx.herdrAnchor[t.ID]; !isAnchor {
				continue
			}
		}
		base = append(base, ri)
	}
	// Strip parent edges pointing into or out of Legion trees from plain sbNestOrder
	// so Legion trees expand cleanly via our 2-level emitter below.
	plainParent := make(map[string]string, len(parent))
	for cid, pid := range parent {
		if idx.claimed[cid] || idx.byCmdThread[pid] != nil {
			continue
		}
		plainParent[cid] = pid
	}
	marks := map[string]sbNestMark{}
	ordered := a.sbNestOrder(base, plainParent, keepCurrent, func(id string, d, kids int) {
		if d > 0 || kids > 0 {
			marks[id] = sbNestMark{depth: d, kids: kids}
		}
	})

	activeHost, activePane := a.lgActiveHerdrTarget()
	emitLegionBody := func(out []lgFlatRow, tree *lgNestTree, baseDepth int) []lgFlatRow {
		cmdFolded := a.lgFolded(tree.FoldKey, true)
		for i := range tree.Agents {
			ag := &tree.Agents[i]
			agActive := keepCurrent && a.lgAgentHasActive(*ag, activeHost, activePane)
			if cmdFolded && !agActive {
				continue
			}
			out = append(out, lgFlatRow{
				kind:  lgFlatAgent,
				depth: min(baseDepth+1, leadNestMax),
				tree:  tree,
				agent: ag,
			})
			agFolded := a.lgFolded(ag.Key, true)
			var vis []*lgNestSession
			for j := range ag.Sessions {
				s := &ag.Sessions[j]
				sActive := keepCurrent && a.lgSessionIsActive(*s, activeHost, activePane)
				if agFolded && !sActive {
					continue
				}
				if (s.ThreadID != "" && s.RowIdx >= 0) || s.PaneID != "" {
					vis = append(vis, s)
				}
			}
			for k, s := range vis {
				info := lgLeafInfo{
					baseDepth: baseDepth,
					sessDepth: s.Depth,
					last:      k == len(vis)-1,
				}
				if s.ThreadID != "" && s.RowIdx >= 0 {
					// +1 step keeps depth >= 3 for Level-2 Alma sub-sessions; exact pixel
					// alignment uses lgLeafIndent via lgLeafInfo (Discord: 毛丁).
					d := min(baseDepth+s.Depth+1, leadNestMax)
					if recordLeadNest {
						if d > 0 {
							n.depth[s.ThreadID] = d
						}
						n.lgLeaf[s.ThreadID] = info
					}
					out = append(out, lgFlatRow{
						kind:   lgFlatThread,
						rowIdx: s.RowIdx,
						depth:  d,
						isLeaf: true,
						leaf:   info,
					})
				} else if s.PaneID != "" {
					d := min(baseDepth+s.Depth+1, leadNestMax)
					out = append(out, lgFlatRow{
						kind:    lgFlatHerdr,
						depth:   d,
						tree:    tree,
						agent:   ag,
						session: s,
						isLeaf:  true,
						leaf:    info,
					})
				}
			}
		}
		return out
	}

	out := lgFlatGrow(dst, len(rows)+len(idx.byCmdThread)*3)
	for _, ri := range ordered {
		t := a.sbThread(ri)
		if t != nil && ri < len(a.threads) {
			if tree := idx.herdrAnchor[t.ID]; tree != nil {
				out = append(out, lgFlatRow{kind: lgFlatCmd, depth: 0, tree: tree})
				out = emitLegionBody(out, tree, 0)
				continue
			}
			if tree := idx.byCmdThread[t.ID]; tree != nil {
				mk := marks[t.ID]
				kids := len(tree.Agents) + mk.kids
				if recordLeadNest {
					if mk.depth > 0 {
						n.depth[t.ID] = mk.depth
					}
					if kids > 0 {
						n.kids[t.ID] = kids
					}
				}
				out = append(out, lgFlatRow{kind: lgFlatThread, rowIdx: ri, depth: mk.depth, kids: kids})
				out = emitLegionBody(out, tree, mk.depth)
				continue
			}
			mk := marks[t.ID]
			if recordLeadNest {
				if mk.depth > 0 {
					n.depth[t.ID] = mk.depth
				}
				if mk.kids > 0 {
					n.kids[t.ID] = mk.kids
				}
			}
			out = append(out, lgFlatRow{kind: lgFlatThread, rowIdx: ri, depth: mk.depth, kids: mk.kids})
			continue
		}
		out = append(out, lgFlatRow{kind: lgFlatThread, rowIdx: ri})
	}
	return out
}

// ---- Alma sidebar Legion row renderers (monochrome, matching threadRow) ----

// lgCmdRow renders a virtual Commander row in Alma's sidebar when a Herdr
// commander (Claude/Codex/…) owns Alma member threads. Clicking the chevron
// folds/expands Level-1 agents; clicking the row opens the commander pane.
func (a *App) lgCmdRow(c *ui.Context, p *theme.Palette, tree *lgNestTree, indent float32) {
	if tree == nil {
		return
	}
	denH, denPS, _, denGap := p1DenRow()
	open := !a.lgFolded(tree.FoldKey, true)
	tip := i18n.T("legion.nest.showAgents", "Show squad agents")
	if open {
		tip = i18n.T("legion.nest.hideAgents", "Hide squad agents")
	}
	row := ui.ButtonBase(c.Key("lgcmd:"+tree.LeadRef)).Radius(mgRowRadius).Height(denH).
		PaddingStart(denPS).PaddingEnd(6).Gap(denGap).AlignItems(ui.Center).
		Margin(0, 0, float32(int(denH+3.75))-denH, indent).Label(tree.Title)
	if row.Hovered() {
		row.Background(sbHoverFill(p))
	}
	row.Transition(colorFade(rowDuration))
	fg := p.SidebarForeground
	if !w3On() {
		fg = mgCtlFg(p)
		if row.Hovered() {
			fg = p.Foreground
		}
	}
	fg = fadeColor(row, fgKey{}, fg, rowDuration)

	foldClicked := false
	row.Children(func() {
		cb := ui.ButtonBase(c.Key("chev-btn")).Size(12, 16).Radius(radiusSm).AlignItems(ui.Center).Justify(ui.Center).Shrink(0).Label(tip).Tooltip(tip)
		col := fg.Alpha(.55)
		if cb.Hovered() {
			col = fg
		}
		cb.Children(func() {
			ic := ui.Icon(c.Key("chev"), leadIcChevronR).Size(12, 12).TextColor(col)
			ic.Rotate(ic.AnimateWith(leadChevKey{}, 90*boolf(open), 180*time.Millisecond, ui.CubicBezier(.77, 0, .175, 1)))
		})
		if cb.Clicked() {
			foldClicked = true
			a.lgToggleFold(tree.FoldKey, true)
		}
		leadAgentMark(c, p, tree.Agent, 13)
		ui.Text(c, tree.Title).Grow(1).MinWidth(0).TextAlign(ui.Start).MaxLines(1).Ellipsis("…").
			FontSize(mgText).LineHeight(lhSm).TextColor(fg)
		ui.Icon(c.Key("flag"), lgIFlag).Size(11, 11).TextColor(p.MutedForeground.Alpha(.65)).Shrink(0)
		ui.Text(c, strconv.Itoa(len(tree.Agents))).FontSize(mgTextLabel).LineHeight(1.43).FontFeatures("tnum").
			TextColor(p.MutedForeground.Alpha(.75)).NoWrap().Shrink(0)
	})
	if row.Clicked() && !foldClicked {
		a.leadOpen(tree.LeadOpen)
	}
}

// lgAgentRow renders a Level-1 Legion member row (e.g. "Bolt · 工兵").
// Clicking toggles Level-2 sub-sessions open/closed.
func (a *App) lgAgentRow(c *ui.Context, p *theme.Palette, ag *lgNestAgent, indent float32) {
	if ag == nil {
		return
	}
	denH, denPS, _, denGap := p1DenRow()
	open := !a.lgFolded(ag.Key, true)
	tip := i18n.T("legion.nest.showSessions", "Show sub-sessions")
	if open {
		tip = i18n.T("legion.nest.hideSessions", "Hide sub-sessions")
	}
	label := ag.Label
	if role := lgRoleShort(ag.Role); role != "" {
		label += " · " + role
	}
	row := ui.ButtonBase(c.Key(ag.Key)).Radius(mgRowRadius).Height(denH).
		PaddingStart(denPS).PaddingEnd(6).Gap(denGap).AlignItems(ui.Center).
		Margin(0, 0, float32(int(denH+3.75))-denH, indent).Label(label).Tooltip(tip)
	if row.Hovered() {
		row.Background(sbHoverFill(p))
	}
	row.Transition(colorFade(rowDuration))
	fg := p.SidebarForeground.Alpha(.88)
	if !w3On() {
		fg = mgCtlFg(p)
		if row.Hovered() {
			fg = p.Foreground
		}
	}
	fg = fadeColor(row, fgKey{}, fg, rowDuration)

	row.Children(func() {
		ic := ui.Icon(c.Key("chev"), leadIcChevronR).Size(12, 12).TextColor(fg.Alpha(.6)).Shrink(0)
		ic.Rotate(ic.AnimateWith(leadChevKey{}, 90*boolf(open), 180*time.Millisecond, ui.CubicBezier(.77, 0, .175, 1)))
		leadAgentMark(c, p, ag.Agent, 13)
		ui.Row(c).Grow(1).MinWidth(0).Gap(4).AlignItems(ui.Center).Children(func() {
			ui.Text(c, ag.Label).Shrink(1).MinWidth(0).TextAlign(ui.Start).MaxLines(1).Ellipsis("…").
				FontSize(mgText).LineHeight(lhSm).TextColor(fg)
			if role := lgRoleShort(ag.Role); role != "" {
				ui.Text(c, "· "+role).Shrink(0).NoWrap().FontSize(mgTextLabel).LineHeight(1.43).TextColor(p.MutedForeground.Alpha(.75))
			}
		})
		switch ag.State {
		case "working", "starting":
			hdsWorking(c, p.MutedForeground.Alpha(.7), 11)
		case "needs_you":
			leadDotView(c, p, "needs_you", 5.5, 0)
		default:
			if len(ag.Sessions) > 0 {
				ui.Text(c, strconv.Itoa(len(ag.Sessions))).FontSize(mgTextLabel).LineHeight(1.43).FontFeatures("tnum").
					TextColor(p.MutedForeground.Alpha(.7)).NoWrap().Shrink(0)
			}
		}
	})
	if row.Clicked() {
		a.lgToggleFold(ag.Key, true)
	}
}

const (
	lgAgentChevW = 12 // chevron width in lgAgentRow
	lgAgentMarkW = 13 // leadAgentMark box width in lgAgentRow
)

// lgLeafOf returns the Legion Level-2+ leaf placement metadata for Alma thread
// id in the currently expanded sidebar tree.
func (a *App) lgLeafOf(id string) (lgLeafInfo, bool) {
	if id == "" {
		return lgLeafInfo{}, false
	}
	info, ok := a.leadHub().nest.lgLeaf[id]
	return info, ok
}

// lgIsLeafThread reports whether Alma thread id is currently rendered as an
// innermost (Level-2+) Legion leaf sub-session under a Level-1 member agent
// (Discord: 毛丁). Top-level threads, Legion commanders, and plain Lead/Fork
// child threads return false.
func (a *App) lgIsLeafThread(id string) bool {
	_, ok := a.lgLeafOf(id)
	return ok
}

// lgLeafIndent computes the MarginStart for a Level-2+ Legion leaf sub-session
// row (without a leading agent/chat-bubble icon) so its title aligns cleanly
// with its parent Level-1 agent's label text — strictly past Level-1's agent
// icon across all densities and themes — with Level-3+ sub-forks stepped one
// clear level further right (Discord: 毛丁).
func lgLeafIndent(baseDepth, sessDepth int, rowGap float32) float32 {
	_, _, _, denGap := p1DenRow()
	ind := leadNestIndent(baseDepth+1, rowGap) + lgAgentChevW + denGap + lgAgentMarkW + denGap
	if extra := sessDepth - 2; extra > 0 {
		ind += float32(extra) * (lgAgentChevW + rowGap)
	}
	return ind
}

// lgLeafGuideX returns the X offset (in the same coordinate space as
// lgLeafIndent) directly beneath the center of Level-1's agent icon, where the
// subtle vertical nesting hairline runs beside Level-2+ leaves.
func lgLeafGuideX(baseDepth int, rowGap float32) float32 {
	_, denPS, _, denGap := p1DenRow()
	return leadNestIndent(baseDepth+1, rowGap) + denPS + lgAgentChevW + denGap + lgAgentMarkW/2.0
}

// lgLeafGuide draws the subtle 1px vertical nesting hairline beneath Level-1's
// agent icon beside a Level-2+ Legion sub-session row (outside the row's
// hover/selected pill, matching Magpie's .nav-sub rail).
func lgLeafGuide(c *ui.Context, p *theme.Palette, x float32, last bool) {
	lgLeafGuidePad(c, p, x, 0, last)
}

func lgLeafGuidePad(c *ui.Context, p *theme.Palette, x, extraBottom float32, last bool) {
	col := lineSoft(p)
	if w3On() {
		col = w3Cur.t.shadow.Alpha(0.55)
	}
	bottom := extraBottom
	if last {
		bottom += 6
	}
	ui.Box(c.Key("lg-guide")).Absolute().Left(x).Top(0).Bottom(bottom).Width(1).Background(col).PassThrough()
}

// lgHerdrSessionRow renders a Level-2 Herdr pane session inside Alma's sidebar.
// Omits the redundant leading agent/chat-bubble icon (its parent Level-1
// lgAgentRow already displays it) and aligns cleanly past Level-1's icon column
// with a subtle vertical guide rail (Discord: 毛丁). Clicking jumps straight to
// that Herdr pane.
func (a *App) lgHerdrSessionRow(c *ui.Context, p *theme.Palette, s *lgNestSession, indent, guideX float32, last bool) {
	if s == nil {
		return
	}
	denH, denPS, _, denGap := p1DenRow()
	activeHost, activePane := a.lgActiveHerdrTarget()
	active := a.lgSessionIsActive(*s, activeHost, activePane)
	ui.Box(c.Key("lgh-wrap:" + s.Ref)).Children(func() {
		if guideX > 0 {
			lgLeafGuide(c, p, guideX, last)
		}
		row := ui.ButtonBase(c.Key("lgh:"+s.Ref)).Radius(mgRowRadius).Height(denH).
			PaddingStart(denPS).PaddingEnd(6).Gap(denGap).AlignItems(ui.Center).
			Margin(0, 0, float32(int(denH+3.75))-denH, indent).Label(s.Title)
		switch {
		case active:
			sbOnLook(row, p)
		case row.Hovered():
			row.Background(sbHoverFill(p))
		}
		fg := p.SidebarForeground
		if !w3On() {
			fg = mgCtlFg(p)
			if active || row.Hovered() {
				fg = p.Foreground
			}
		} else if active {
			fg = p.SidebarAccFg
		}
		fg = w3SideRow(c, row, active, fg)
		row.Transition(colorFade(rowDuration))
		fg = fadeColor(row, fgKey{}, fg, rowDuration)

		row.Children(func() {
			ui.Text(c, s.Title).Grow(1).MinWidth(0).TextAlign(ui.Start).MaxLines(1).Ellipsis("…").
				FontSize(mgText).LineHeight(lhSm).FontWeight(sbRowWeight(active)).TextColor(fg)
			switch s.State {
			case "working", "starting":
				hdsWorking(c, p.MutedForeground.Alpha(.7), 11)
			case "needs_you":
				leadDotView(c, p, "needs_you", 5.5, 0)
			}
		})
		if row.Clicked() {
			a.leadOpen(s.Open)
		}
	})
}

func lgRoleShort(r string) string {
	switch r {
	case "cmd", "eng", "rev", "sco":
		return lgRole(r)
	default:
		return ""
	}
}

// ---- Herdr sidebar Legion 2-level helpers ----

// hdsLegionTeamInfo maps each Herdr tab ID on hostID to its Alma-commanded
// Legion tree (so Herdr sidebar folds Alma-commanded squad members together
// under one collapsible Commander row instead of scattering them at top level).
func (a *App) hdsAlmaLegionOwners(snap herdr.Snapshot, hostID string) map[string]*lgNestTree {
	h := a.leadHub()
	if len(h.legionOps) == 0 {
		return nil
	}
	refs := make([]string, 0, len(h.legionOps))
	for ref := range h.legionOps {
		if strings.HasPrefix(ref, "alma:") {
			refs = append(refs, ref)
		}
	}
	if len(refs) == 0 {
		return nil
	}
	sort.Strings(refs)
	var out map[string]*lgNestTree
	for _, ref := range refs {
		tree := a.lgNestTreeFor(ref, nil)
		if tree == nil {
			continue
		}
		for _, ag := range tree.Agents {
			for _, s := range ag.Sessions {
				if s.PaneID == "" {
					continue
				}
				sh := s.HostID
				if sh == "" {
					sh = herdr.LocalHostID
				}
				if sh != hostID {
					continue
				}
				if p := snap.FindPane(s.PaneID); p != nil && p.TabID != "" {
					if out == nil {
						out = map[string]*lgNestTree{}
					}
					if _, exists := out[p.TabID]; !exists {
						out[p.TabID] = tree
					}
				}
			}
		}
	}
	return out
}

// hdsLegionAgentRow renders a Level-1 member agent row inside Herdr's sidebar.
func (a *App) hdsLegionAgentRow(c *ui.Context, p *theme.Palette, ag lgNestAgent, open bool, count int, status herdr.AgentStatus) bool {
	label := ag.Label
	if role := lgRoleShort(ag.Role); role != "" {
		label += " · " + role
	}
	tip := i18n.T("legion.nest.showSessions", "Show sub-sessions")
	if open {
		tip = i18n.T("legion.nest.hideSessions", "Hide sub-sessions")
	}
	b := ui.ButtonBase(c.Key("lgag-btn:"+ag.Key)).FillWidth().Shrink(0).Gap(w3Num(8, 7)).Radius(mgRowRadius).
		Padding(0, 8).Height(w3Num(mgRowH, 30)).AlignItems(ui.Center).Label(label).Tooltip(tip)
	hov := b.Hovered() && a.hds.ctxMenu == nil
	fg := hdsPick(mgCtlFg(p), p.Foreground.Alpha(.78))
	if hov {
		fg = p.Foreground
		if w3On() {
			b.Background(p.Foreground.Alpha(.035))
		}
	}
	b.Transition(colorFade(150 * time.Millisecond))
	fg = fadeColor(b, fgKey{}, fg, 150*time.Millisecond)
	b.Children(func() {
		rot := float32(-90)
		if open {
			rot = 0
		}
		sz := w3Num(11, 12)
		ic := ui.Icon(c.Key("chev"), hdsIChevronDown).Size(sz, sz).Shrink(0).TextColor(fg.Alpha(.65))
		if rot = ic.AnimateWith(hdsChevronKey{}, rot, 180*time.Millisecond, twEaseOut); rot != 0 {
			ic.Rotate(rot)
		}
		leadAgentMark(c, p, ag.Agent, 13)
		ui.Row(c).Grow(1).Shrink(1).MinWidth(0).Gap(4).AlignItems(ui.Center).Children(func() {
			ui.Text(c, ag.Label).FontSize(textSm).LineHeight(lhSm).TextColor(fg).Shrink(1).MinWidth(0).MaxLines(1).Ellipsis("…")
			if role := lgRoleShort(ag.Role); role != "" {
				ui.Text(c, "· "+role).FontSize(hdsSubFs()).LineHeight(1.4).TextColor(p.MutedForeground.Alpha(.7)).Shrink(0).NoWrap()
			}
		})
		switch status {
		case herdr.StatusBlocked:
			hdsStatusDot(c, p, herdr.StatusBlocked, "lgag:"+ag.Key)
		case herdr.StatusWorking:
			hdsWorking(c, hdsPick(p.MutedForeground, p.Foreground.Alpha(.4)), 11)
		default:
			if ag.State == "needs_you" {
				hdsStatusDot(c, p, herdr.StatusBlocked, "lgag:"+ag.Key)
			} else if ag.State == "working" || ag.State == "starting" {
				hdsWorking(c, hdsPick(p.MutedForeground, p.Foreground.Alpha(.4)), 11)
			} else if count > 0 {
				ui.Text(c, strconv.Itoa(count)).FontSize(hdsSubFs()).LineHeight(1.4).FontFeatures("tnum").
					TextColor(p.MutedForeground.Alpha(.65)).NoWrap().Shrink(0)
			}
		}
	})
	return b.Clicked()
}

// hdsLegionAlmaRow renders a clickable Level-2 Alma thread row inside Herdr's
// sidebar (when a Herdr Legion commander has Alma member sessions). Omits the
// redundant leading chat-bubble icon because its parent Level-1 agent row
// already displays it, while keeping live status visible on the trailing side
// (Discord: 毛丁).
func (a *App) hdsLegionAlmaRow(c *ui.Context, p *theme.Palette, s lgNestSession) {
	active := s.ThreadID != "" && a.current == s.ThreadID
	b := ui.ButtonBase(c.Key("lga:"+s.Ref)).FillWidth().Shrink(0).Gap(w3Num(9, 8)).Radius(mgRowRadius).
		Padding(0, 8).Height(w3Num(mgRowH, 32)).AlignItems(ui.Center).Label(s.Title)
	hov := b.Hovered() && a.hds.ctxMenu == nil
	fg := hdsPick(mgCtlFg(p), p.Foreground.Alpha(.78))
	if active || hov {
		fg = p.Foreground
	}
	if active && !w3On() {
		b.Background(mgNavHl(p))
	} else if hov && w3On() {
		b.Background(p.Foreground.Alpha(.035))
	}
	fg = w3SideRow(c, b, active, fg)
	b.Transition(colorFade(150 * time.Millisecond))
	fg = fadeColor(b, fgKey{}, fg, 150*time.Millisecond)
	b.Children(func() {
		ui.Text(c, s.Title).FontSize(textSm).LineHeight(lhSm).TextColor(fg).Grow(1).MinWidth(0).MaxLines(1).Ellipsis("…")
		switch {
		case s.State == "needs_you":
			hdsStatusDot(c, p, herdr.StatusBlocked, "lga:"+s.Ref)
		case s.State == "working" || s.State == "starting" || (s.ThreadID != "" && a.sbBusy(s.ThreadID)):
			hdsWorking(c, hdsPick(p.MutedForeground, p.Foreground.Alpha(.4)), 11)
		case s.ThreadID != "" && a.threadUnread(s.ThreadID):
			hdsStatusDot(c, p, herdr.StatusDone)
		}
	})
	if b.Clicked() && s.ThreadID != "" {
		a.hdsHoldCurrentSideForCrossOpen(false)
		a.navigate(s.ThreadID)
	}
	a.lgThreadMenuOn(b, s.ThreadID)
}

// hdsLegionAlmaCmdHeader renders a collapsible Commander row in Herdr's sidebar
// for an Alma-commanded Legion whose members run in Herdr.
func (a *App) hdsLegionAlmaCmdHeader(c *ui.Context, p *theme.Palette, tree *lgNestTree, open bool, status herdr.AgentStatus, agentCount int) (el ui.Element, toggled bool) {
	_, legion := a.leadHub().legionOps[tree.LeadRef]
	tip := i18n.T("legion.nest.showAgents", "Show squad agents")
	if open {
		tip = i18n.T("legion.nest.hideAgents", "Hide squad agents")
	}
	if !legion { // a chat that started agents itself (hds_lead_nest.go)
		tip = i18n.T("lead.showThreads", "Show its threads")
		if open {
			tip = i18n.T("lead.hideThreads", "Hide its threads")
		}
	}
	b := ui.ButtonBase(c.Key("lgacmd:"+tree.LeadRef)).FillWidth().Shrink(0).Gap(w3Num(8, 7)).Radius(mgRowRadius).
		Padding(0, 8).Height(w3Num(mgRowH, 32)).AlignItems(ui.Center).Label(tree.Title)
	hov := b.Hovered() && a.hds.ctxMenu == nil
	fg := hdsPick(mgCtlFg(p), p.Foreground.Alpha(.82))
	if hov {
		fg = p.Foreground
		if w3On() {
			b.Background(p.Foreground.Alpha(.035))
		}
	}
	b.Transition(colorFade(150 * time.Millisecond))
	fg = fadeColor(b, fgKey{}, fg, 150*time.Millisecond)
	b.Children(func() {
		cb := ui.ButtonBase(c.Key("chev-btn")).Size(14, 18).Radius(radiusSm).AlignItems(ui.Center).Justify(ui.Center).Shrink(0).Label(tip).Tooltip(tip)
		cb.Children(func() {
			rot := float32(-90)
			if open {
				rot = 0
			}
			sz := w3Num(11, 12)
			ic := ui.Icon(c.Key("chev"), hdsIChevronDown).Size(sz, sz).Shrink(0).TextColor(fg.Alpha(.65))
			if rot = ic.AnimateWith(hdsChevronKey{}, rot, 180*time.Millisecond, twEaseOut); rot != 0 {
				ic.Rotate(rot)
			}
		})
		if cb.Clicked() {
			toggled = true
		}
		leadAgentMark(c, p, "alma", 13)
		ui.Text(c, tree.Title).FontSize(textSm).LineHeight(lhSm).TextColor(fg).Grow(1).MinWidth(0).MaxLines(1).Ellipsis("…")
		if legion {
			ui.Icon(c.Key("flag"), lgIFlag).Size(11, 11).TextColor(p.MutedForeground.Alpha(.65)).Shrink(0)
		}
		switch status {
		case herdr.StatusBlocked:
			hdsStatusDot(c, p, herdr.StatusBlocked, "lgacmd:"+tree.LeadRef)
		case herdr.StatusWorking:
			hdsWorking(c, hdsPick(p.MutedForeground, p.Foreground.Alpha(.4)), 11)
		default:
			ui.Text(c, strconv.Itoa(agentCount)).FontSize(hdsSubFs()).LineHeight(1.4).FontFeatures("tnum").
				TextColor(p.MutedForeground.Alpha(.65)).NoWrap().Shrink(0)
		}
	})
	if b.Clicked() && !toggled {
		a.leadOpen(tree.LeadOpen)
	}
	a.lgThreadMenuOn(b, strings.TrimPrefix(tree.LeadRef, "alma:"))
	return b, toggled
}

// hdsUnitLegionAgents matches a Herdr Legion unit's kids (and any Alma-side
// sessions) into the 2-level Commander → Member Agents → Sub-sessions tree.
type hdsLegionGroup struct {
	Agent  lgNestAgent
	Panes  []herdr.Conversation // Herdr sessions (primary panes + their sub-agent tabs/splits)
	Almas  []lgNestSession      // Alma-side sessions for this member (if any)
	Status herdr.AgentStatus
	Active bool
}

func (a *App) hdsMatchLegionKids(tree *lgNestTree, kids []herdr.Conversation, hostID, activeTab string) []hdsLegionGroup {
	if tree == nil {
		return nil
	}
	// Map tab/pane ownership within kids: a subagent tab whose Under points to
	// a member tab, or a split pane sharing the member's Tab.ID, stays with
	// that member.
	paneToAgent := map[string]int{}
	tabToAgent := map[string]int{}
	out := make([]hdsLegionGroup, len(tree.Agents))
	for i, ag := range tree.Agents {
		out[i] = hdsLegionGroup{Agent: ag}
		for _, s := range ag.Sessions {
			if s.ThreadID != "" {
				out[i].Almas = append(out[i].Almas, s)
			}
			if s.PaneID != "" {
				sh := s.HostID
				if sh == "" {
					sh = herdr.LocalHostID
				}
				if sh == hostID {
					paneToAgent[s.PaneID] = i
				}
			}
		}
	}

	// Pass 1: direct pane match or callsign title prefix match.
	assigned := make([]int, len(kids))
	for i := range assigned {
		assigned[i] = -1
	}
	for i, k := range kids {
		if idx, ok := paneToAgent[k.Pane.ID]; ok {
			assigned[i] = idx
			if hdsIsLead(k) {
				tabToAgent[k.Tab.ID] = idx
			}
			continue
		}
		for j, ag := range tree.Agents {
			if lgMatchCallsignPrefix(k.Title, ag.Callsign) {
				assigned[i] = j
				if hdsIsLead(k) {
					tabToAgent[k.Tab.ID] = j
				}
				break
			}
		}
	}
	// Pass 2: propagate subagent tabs (Under) and split panes (same Tab.ID)
	// to their parent member agent.
	for pass := 0; pass < 4; pass++ {
		changed := false
		for i, k := range kids {
			if assigned[i] >= 0 {
				continue
			}
			if idx, ok := tabToAgent[k.Tab.ID]; ok {
				assigned[i] = idx
				changed = true
				continue
			}
			if k.Under != "" {
				if idx, ok := tabToAgent[k.Under]; ok {
					assigned[i] = idx
					if hdsIsLead(k) {
						tabToAgent[k.Tab.ID] = idx
					}
					changed = true
				}
			}
		}
		if !changed {
			break
		}
	}

	// Assign matched kids; any still-unmatched kid gets its own fallback bucket.
	var extras []hdsLegionGroup
	extraByKey := map[string]int{}
	for i, k := range kids {
		if idx := assigned[i]; idx >= 0 {
			out[idx].Panes = append(out[idx].Panes, k)
			continue
		}
		agName := k.Pane.SessionAgent
		if agName == "" {
			agName = k.Pane.Agent
		}
		if agName == "" {
			agName = "agent"
		}
		key := lgTitlePrefix(k.Title)
		lbl := key
		if key == "" {
			key = agName
			lbl = lgCallsign(agName)
		}
		fk := strings.ToLower(key)
		ei, ok := extraByKey[fk]
		if !ok {
			ei = len(extras)
			extraByKey[fk] = ei
			extras = append(extras, hdsLegionGroup{
				Agent: lgNestAgent{
					Key:      lgAgentFoldKey(tree.LeadRef, "hds:"+fk),
					Callsign: fk,
					Label:    lbl,
					Agent:    agName,
				},
			})
		}
		extras[ei].Panes = append(extras[ei].Panes, k)
	}
	out = append(out, extras...)

	// Filter non-empty and compute aggregated status & active state.
	var res []hdsLegionGroup
	for _, g := range out {
		if len(g.Panes) == 0 && len(g.Almas) == 0 {
			continue
		}
		for _, k := range g.Panes {
			if activeTab != "" && k.RowID() == activeTab {
				g.Active = true
			}
			st := hdsRowStatus(k)
			switch {
			case st == herdr.StatusBlocked:
				g.Status = herdr.StatusBlocked
			case st == herdr.StatusWorking && g.Status != herdr.StatusBlocked:
				g.Status = herdr.StatusWorking
			case st == herdr.StatusDone && g.Status == "":
				g.Status = herdr.StatusDone
			}
		}
		for _, s := range g.Almas {
			if a.current != "" && s.ThreadID == a.current {
				g.Active = true
			}
			if s.State == "needs_you" {
				g.Status = herdr.StatusBlocked
			} else if (s.State == "working" || s.State == "starting") && g.Status != herdr.StatusBlocked {
				g.Status = herdr.StatusWorking
			}
		}
		res = append(res, g)
	}
	return res
}

// hdsUnitHasSubKids checks whether any child in u.Kids is nested under another
// child in u.Kids (multi-level non-Legion tree: c → w → h or w → split pane).
func hdsUnitDirectTree(u hdsUnit) (topKids []herdr.Conversation, subByParent map[string][]herdr.Conversation) {
	if len(u.Kids) < 2 {
		return u.Kids, nil
	}
	kidLeadByTab := map[string]string{}
	for _, k := range u.Kids {
		if hdsIsLead(k) {
			kidLeadByTab[k.Tab.ID] = k.RowID()
		}
	}
	for _, k := range u.Kids {
		parentRow := ""
		if !hdsIsLead(k) {
			if lid, ok := kidLeadByTab[k.Tab.ID]; ok && lid != k.RowID() {
				parentRow = lid
			}
		} else if k.Under != "" && k.Under != u.Lead.Tab.ID {
			if lid, ok := kidLeadByTab[k.Under]; ok && lid != k.RowID() {
				parentRow = lid
			}
		}
		if parentRow != "" {
			if subByParent == nil {
				subByParent = map[string][]herdr.Conversation{}
			}
			subByParent[parentRow] = append(subByParent[parentRow], k)
		} else {
			topKids = append(topKids, k)
		}
	}
	if len(subByParent) == 0 {
		return u.Kids, nil
	}
	// Flatten any 3+ level Herdr sub-sub-kids onto their depth-1 parent so nothing drops.
	placed := map[string]bool{}
	for _, k := range topKids {
		placed[k.RowID()] = true
	}
	for _, subs := range subByParent {
		for _, k := range subs {
			placed[k.RowID()] = true
		}
	}
	for _, k := range u.Kids {
		if !placed[k.RowID()] {
			topKids = append(topKids, k)
		}
	}
	// Ensure deterministic order: topKids preserve u.Kids order.
	if slices.ContainsFunc(topKids, func(k herdr.Conversation) bool { return len(subByParent[k.RowID()]) > 0 }) {
		return topKids, subByParent
	}
	return u.Kids, nil
}

// lgFlatGrow is dst emptied, with room for n rows: its own array when that
// is big enough, else a new one.
func lgFlatGrow(dst []lgFlatRow, n int) []lgFlatRow {
	if cap(dst) >= n {
		return dst[:0]
	}
	return make([]lgFlatRow, 0, n)
}
