package app

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/herdr"
	"github.com/yetone/alma/desktop-native/internal/i18n"
)

const benchHdcUserMsg = `Please check https://github.com/yetone/alma/issues/1234 and compare with our current scroll pipeline!
Here are the numbers from 0.4.2722:
- Alma: App CPU +37.6 | WindowServer +15.0 | GPU +33.2
- Orca: App CPU +8.8 | WindowServer +3.0 | GPU +11.7
Let's verify overlayBarAlpha, textForeground, and hdc_items.go without breaking [brackets] or *stars* or _underscores_.`

var benchHdcReplyMsg = strings.Repeat("We reviewed `desktop-native/internal/app/hdc_items.go` and found repeated scans per frame during scrolling.\n\n", 40)

// legacyHdcLinkedMarkdown is the original regexp-based reference implementation,
// used here to verify byte-for-byte parity of hdcLinkedMarkdown.
func legacyHdcLinkedMarkdown(text string) string {
	punct := regexp.MustCompile("[\\\\`*_{}\\[\\]()#+\\-.!|<>~&$=:\"']")
	urlRe := regexp.MustCompile(`https?://[^\s<>"'` + "`" + `]+`)
	var b strings.Builder
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		n := len(line) - len(strings.TrimLeft(line, " \t"))
		b.WriteString(strings.Repeat(" ", n))
		line = line[n:]
		if line == "" && n == 0 {
			b.WriteString(" ")
		}
		cur := 0
		for _, m := range urlRe.FindAllStringIndex(line, -1) {
			url := strings.TrimRight(line[m[0]:m[1]], ".,;:!?*_~")
			for strings.HasSuffix(url, ")") && strings.Count(url, "(") < strings.Count(url, ")") {
				url = url[:len(url)-1]
			}
			b.WriteString(punct.ReplaceAllString(line[cur:m[0]], `\$0`))
			b.WriteString("<" + url + ">")
			cur = m[0] + len(url)
		}
		b.WriteString(punct.ReplaceAllString(line[cur:], `\$0`))
		if i < len(lines)-1 {
			b.WriteString("\\\n")
		}
	}
	return b.String()
}

func TestHdcLinkedMarkdownParity(t *testing.T) {
	cases := []string{
		"",
		"   ",
		"\t  indented *bold* _italic_ `code`",
		"\n\n",
		`all punct: \` + "`*_{}[]()#+-.!|<>~&$=:\"'",
		benchHdcUserMsg,
		"see (https://example.com/a_(b)), and http://localhost:23001/api/health?x=1&y=2!!",
		"中文段落 + https://alma.now/docs?a=1&b=2。",
	}
	for _, tc := range cases {
		want := legacyHdcLinkedMarkdown(tc)
		got1 := hdcLinkedMarkdown(tc)
		got2 := hdcLinkedMarkdown(tc) // cache hit
		if got1 != want {
			t.Fatalf("hdcLinkedMarkdown(%q)\n got: %q\nwant: %q", tc, got1, want)
		}
		if got2 != want {
			t.Fatalf("hdcLinkedMarkdown cached(%q)\n got: %q\nwant: %q", tc, got2, want)
		}
	}
}

func TestHdcDisplayQueuedFastPath(t *testing.T) {
	if got := hdcDisplayQueued("  hello world  "); got != "hello world" {
		t.Fatalf("plain = %q", got)
	}
	if got := hdcDisplayQueued(`<pasted_content id="1">hello</pasted_content>`); got != "hello" {
		t.Fatalf("pasted = %q", got)
	}
}

func TestHdcUserScanAndTwoGenCacheEviction(t *testing.T) {
	// Streaming growth must never return stale cached scan output.
	s1 := hdcUserScanFor("hello")
	s2 := hdcUserScanFor("hello /tmp/new-shot.png")
	if len(s1.imgPaths) != 0 || !slices.Equal(s2.imgPaths, []string{"/tmp/new-shot.png"}) {
		t.Fatalf("streaming scan mismatch: s1=%+v s2=%+v", s1, s2)
	}
	// Two-generation cache stays bounded past 1500 unique keys.
	var c hdcTwoGenCache[string, int]
	c.cap = 32
	for i := 0; i < 200; i++ {
		c.put("k"+strconv.Itoa(i), i)
	}
	if len(c.cur) > 32 || len(c.prev) > 32 {
		t.Fatalf("two-gen cache exceeded cap: cur=%d prev=%d", len(c.cur), len(c.prev))
	}
	if v, ok := c.get("k199"); !ok || v != 199 {
		t.Fatalf("recent key missing: ok=%v v=%d", ok, v)
	}
}

func TestTgsSegmentKeyStackAndOverflowParity(t *testing.T) {
	ref := func(scope string, ids []string) string {
		var clean []string
		for _, id := range ids {
			id = strings.TrimSpace(id)
			if id != "" {
				clean = append(clean, id)
			}
		}
		if len(clean) == 0 {
			return ""
		}
		sum := sha256.Sum256([]byte(scope + ":" + strings.Join(clean, "|")))
		return scope + ":" + hex.EncodeToString(sum[:8])
	}
	short := []string{" ", "id-1", "id-2 ", ""}
	if got, want := tgsSegmentKey("herdr", short), ref("herdr", short); got != want {
		t.Fatalf("short key = %q, want %q", got, want)
	}
	var long []string
	for i := 0; i < 40; i++ {
		long = append(long, "very-long-tool-call-identifier-"+strconv.Itoa(i))
	}
	if got, want := tgsSegmentKey("alma", long), ref("alma", long); got != want {
		t.Fatalf("long key = %q, want %q", got, want)
	}
	if got := tgsSegmentKey("herdr", []string{"", "  "}); got != "" {
		t.Fatalf("empty ids = %q, want empty", got)
	}
}

func TestScrollOverlaysEmitNoBackdropBlur(t *testing.T) {
	a := New()
	ps := &hdcPaneSt{atBottom: false, unseenBelow: 3}
	tt := ui.NewTester(func(c *ui.Context) {
		p := a.palette(c)
		ui.Box(c).Fill().Background(p.Background).Children(func() {
			a.hdcToBottom(c, p, ps, true)
		})
	}, 400, 200)
	tt.Frame()
	if tt.HasText("3") == false {
		t.Fatal("expected hdcToBottom badge to render")
	}
	if n := tt.SceneBackdropEffects(); n != 0 {
		t.Fatalf("hdcToBottom emitted %d backdrop effects during scroll; want 0", n)
	}

	ts := &threadState{id: "t-scroll", unseenBelow: 2}
	tt2 := ui.NewTester(func(c *ui.Context) {
		p := a.palette(c)
		ui.Box(c).Fill().Background(p.Background).Children(func() {
			a.cvScrollButtonInner(c, p, ts)
			hdcCapsule(c, p, "cap-test").Width(200)
			cvBanner(c, p, "ban-test", cviiX, func() { ui.Text(c, "banner") })
		})
	}, 400, 200)
	tt2.Frame()
	if n := tt2.SceneBackdropEffects(); n != 0 {
		t.Fatalf("cvScrollButtonInner/hdcCapsule/cvBanner emitted %d backdrop effects; want 0", n)
	}
}

func BenchmarkHdcLinkedMarkdown(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		if got := hdcLinkedMarkdown(benchHdcUserMsg); len(got) == 0 {
			b.Fatal("empty")
		}
	}
}

func BenchmarkHdcReplyLinkedIn_CacheHit(b *testing.B) {
	dirs := []string{"/tmp/nonexistent-bench-dir"}
	_ = hdcReplyLinkedIn(benchHdcReplyMsg, dirs, "/tmp")
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if got := hdcReplyLinkedIn(benchHdcReplyMsg, dirs, "/tmp"); len(got) == 0 {
			b.Fatal("empty")
		}
	}
}

func BenchmarkHdcReplyLinkedIn_StreamingCacheMiss(b *testing.B) {
	fileLinkResetAllCaches()
	b.Cleanup(fileLinkResetAllCaches)
	restoreStat := fileLinkSetStat(func(p string) (os.FileInfo, error) {
		time.Sleep(5 * time.Millisecond)
		return nil, os.ErrNotExist
	})
	b.Cleanup(restoreStat)

	dirs := []string{"/tmp/nonexistent-streaming-bench-dir"}
	b.ReportAllocs()
	b.ResetTimer()
	i := 0
	for b.Loop() {
		// Streaming deltas change the reply text on every frame, missing hdcLinked.
		msg := fmt.Sprintf("%s delta-%d", benchHdcReplyMsg, i)
		i++
		if got := hdcReplyLinkedIn(msg, dirs, "/tmp"); len(got) == 0 {
			b.Fatal("empty")
		}
	}
}

func BenchmarkHdcReplyFiles_CacheHit(b *testing.B) {
	_ = hdcReplyFiles(benchHdcReplyMsg, "/tmp/nonexistent-bench-dir", "/tmp")
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = hdcReplyFiles(benchHdcReplyMsg, "/tmp/nonexistent-bench-dir", "/tmp")
	}
}

func BenchmarkHdcStepsSummary(b *testing.B) {
	i18n.SetLanguage("en")
	tools := []*herdr.ToolCall{
		{ID: "t1", Name: "mcp_tools_bash", Input: map[string]any{"command": "go test ./..."}},
		{ID: "t2", Name: "mcp_tools_read", Input: map[string]any{"path": "a.go"}},
		{ID: "t3", Name: "default_api:edit_file", Input: map[string]any{"file_path": "b.go"}},
		{ID: "t4", Name: "grep_search", Input: map[string]any{"query": "overlayBarAlpha"}},
		{ID: "t5", Name: "read_url_content", Input: map[string]any{"url": "https://example.com"}},
		{ID: "t6", Name: "mcp_tools_bash", Input: map[string]any{"command": "git status"}},
	}
	b.ReportAllocs()
	for b.Loop() {
		if got := hdcStepsSummary(tools); got == "" {
			b.Fatal("empty")
		}
	}
}

func BenchmarkTgsHerdrFor_CacheHit(b *testing.B) {
	i18n.SetLanguage("en")
	a := &App{}
	sel := &hdcSel{HostID: "local", Pane: herdr.ChatPane{ID: "p1", SessionID: "s1"}}
	items := make([]herdr.ChatItem, 0, 12)
	var ids []string
	for i := 0; i < 12; i++ {
		id := "tool-call-id-" + string(rune('a'+i))
		ids = append(ids, id)
		items = append(items, herdr.ChatItem{
			ID:   id,
			Kind: herdr.KindTool,
			Tool: &herdr.ToolCall{
				ID:      id,
				Name:    "mcp_tools_bash",
				Summary: "Run command in workspace",
				Input:   map[string]any{"command": "cd /Users/me/workspace/projects/alma/desktop-native && go test -v ./..."},
				Done:    true,
			},
		})
	}
	key := tgsSegmentKey("herdr", ids)
	a.tgsPut(key, api.ToolGroupSummaryText{En: "Run desktop tests across packages"})
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if got := a.tgsHerdrFor(sel, items, true); got == "" {
			b.Fatal("expected cached summary")
		}
	}
}
