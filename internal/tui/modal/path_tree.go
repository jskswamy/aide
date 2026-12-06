package modal

import (
	"slices"
	"strconv"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/tui"
)

type pathEntry struct {
	id      string
	display string
	badge   string
	meta    pathItemMeta
}

type pathTreeNode struct {
	rootKey  string
	label    string
	entries  []pathEntry
	children map[string]*pathTreeNode
	ordered  []*pathTreeNode
}

type treeGlyphs struct {
	branch string
	last   string
	pipe   string
	blank  string
	stepW  int
}

func treeGlyphsForWidth(maxW int) treeGlyphs {
	if maxW < 56 {
		return treeGlyphs{
			branch: "├ ",
			last:   "└ ",
			pipe:   "│ ",
			blank:  "  ",
			stepW:  2,
		}
	}
	return treeGlyphs{
		branch: "├─ ",
		last:   "└─ ",
		pipe:   "│  ",
		blank:  "   ",
		stepW:  3,
	}
}

func filterPathEntries(entries []pathEntry, query string) []pathEntry {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return entries
	}
	out := make([]pathEntry, 0, len(entries))
	for _, e := range entries {
		if strings.Contains(strings.ToLower(e.display), q) ||
			strings.Contains(strings.ToLower(e.meta.path), q) ||
			strings.Contains(strings.ToLower(e.badge), q) ||
			strings.Contains(strings.ToLower(e.id), q) {
			out = append(out, e)
		}
	}
	return out
}

func splitTreePath(display string) (string, []string) {
	s := strings.TrimSpace(display)
	if s == "" {
		return "", nil
	}
	if s == "~" {
		return "~", nil
	}
	if rest, ok := strings.CutPrefix(s, "~/"); ok {
		return "~", nonEmptyPathSegments(rest)
	}
	if s == "/" {
		return "/", nil
	}
	if rest, ok := strings.CutPrefix(s, "/"); ok {
		return "/", nonEmptyPathSegments(rest)
	}
	segs := nonEmptyPathSegments(s)
	if len(segs) == 0 {
		return s, nil
	}
	return segs[0], segs[1:]
}

func nonEmptyPathSegments(s string) []string {
	raw := strings.Split(s, "/")
	out := make([]string, 0, len(raw))
	for _, seg := range raw {
		if seg != "" {
			out = append(out, seg)
		}
	}
	return out
}

func joinTreeLabel(parent, child string) string {
	if parent == "" {
		return child
	}
	if parent == "/" {
		return "/" + child
	}
	return parent + "/" + child
}

func pathEntryRank(e pathEntry) int {
	if e.meta.locked {
		return 0
	}
	stagedOffset := 1
	if e.meta.staged {
		stagedOffset = 0
	}
	switch e.meta.kind {
	case PathKindDeny:
		return 2 + stagedOffset
	case PathKindWrite:
		return 4 + stagedOffset
	case PathKindRead:
		return 6 + stagedOffset
	default:
		return 8 + stagedOffset
	}
}

func stagedKindTag(kind PathKind) string {
	switch kind {
	case PathKindDeny:
		return "+DENY staged"
	case PathKindWrite:
		return "+RW staged"
	case PathKindRead:
		return "+RO staged"
	default:
		return "+staged"
	}
}

func rootOrder(rootKey string) int {
	switch rootKey {
	case "~":
		return 0
	case "/":
		return 1
	default:
		return 2
	}
}

func compareTreeNodes(a, b *pathTreeNode) int {
	if c := strings.Compare(strings.ToLower(a.label), strings.ToLower(b.label)); c != 0 {
		return c
	}
	return strings.Compare(a.label, b.label)
}

func compressPathTreeNode(n *pathTreeNode) {
	for len(n.entries) == 0 && len(n.children) == 1 {
		var only *pathTreeNode
		for _, ch := range n.children {
			only = ch
		}
		n.label = joinTreeLabel(n.label, only.label)
		n.entries = only.entries
		n.children = only.children
	}
	if len(n.entries) > 1 {
		slices.SortStableFunc(n.entries, func(a, b pathEntry) int {
			if c := pathEntryRank(a) - pathEntryRank(b); c != 0 {
				return c
			}
			return strings.Compare(a.id, b.id)
		})
		// Keep only the highest-precedence effective rule per canonical path
		// (e.g. LOCKED > DENY > RW > RO; removes trailing-slash duplicates).
		n.entries = n.entries[:1]
	}
	n.ordered = make([]*pathTreeNode, 0, len(n.children))
	for _, ch := range n.children {
		compressPathTreeNode(ch)
		n.ordered = append(n.ordered, ch)
	}
	slices.SortFunc(n.ordered, compareTreeNodes)
}

type flatPathLeaf struct {
	label string
	entry pathEntry
}

func collectFlatLeaves(n *pathTreeNode, relPrefix string, out *[]flatPathLeaf) {
	lbl := joinTreeLabel(relPrefix, n.label)
	for _, e := range n.entries {
		*out = append(*out, flatPathLeaf{label: lbl, entry: e})
	}
	for _, ch := range n.ordered {
		collectFlatLeaves(ch, lbl, out)
	}
}

func canonicalTreePathKey(display string) string {
	rootKey, segs := splitTreePath(display)
	if rootKey == "" {
		return ""
	}
	if len(segs) == 0 {
		return rootKey
	}
	if rootKey == "/" {
		return "/" + strings.Join(segs, "/")
	}
	return rootKey + "/" + strings.Join(segs, "/")
}

func dedupPathEntries(entries []pathEntry, scopeLabel string) []pathEntry {
	type pathGroup struct {
		best    pathEntry
		entries []pathEntry
	}
	groupIdx := make(map[string]int, len(entries))
	groups := make([]pathGroup, 0, len(entries))
	for _, e := range entries {
		key := canonicalTreePathKey(e.display)
		if key == "" {
			continue
		}
		if idx, exists := groupIdx[key]; exists {
			g := &groups[idx]
			g.entries = append(g.entries, e)
			if pathEntryRank(e) < pathEntryRank(g.best) ||
				(pathEntryRank(e) == pathEntryRank(g.best) && strings.Compare(e.id, g.best.id) < 0) {
				g.best = e
			}
			continue
		}
		groupIdx[key] = len(groups)
		groups = append(groups, pathGroup{best: e, entries: []pathEntry{e}})
	}

	out := make([]pathEntry, 0, len(groups))
	for _, g := range groups {
		best := g.best
		var pending []string
		var pendingRefs []stagedPathRef
		for _, e := range g.entries {
			if !e.meta.staged {
				continue
			}
			if !best.meta.locked && e.meta.kind == best.meta.kind {
				continue
			}
			pendingRefs = append(pendingRefs, stagedPathRef{kind: e.meta.kind, path: e.meta.path})
			tag := stagedKindTag(e.meta.kind)
			if !slices.Contains(pending, tag) {
				pending = append(pending, tag)
			}
		}
		if len(pending) > 0 {
			best.badge += " (" + strings.Join(pending, ", ") + ")"
			if scopeLabel != "" {
				best.badge += "] [" + scopeLabel
			}
			best.meta.pendingStaged = pendingRefs
		}
		out = append(out, best)
	}
	return out
}

// buildPathTreeItems converts path entries into a prefix-compressed, width-aware
// tree of tui.ListItem rows with non-selectable intermediate group headers.
func buildPathTreeItems(entries []pathEntry, query string, maxW int, scopeLabel string) []tui.ListItem {
	// Resolve winning precedence per canonical path before filtering so search
	// queries (e.g. "RO") cannot resurrect superseded rules for a path.
	deduped := dedupPathEntries(entries, scopeLabel)
	filtered := filterPathEntries(deduped, query)
	if len(filtered) == 0 {
		return nil
	}

	rootsMap := make(map[string]*pathTreeNode)
	maxBadgeW := 0
	for _, e := range filtered {
		if e.badge != "" {
			if bw := lipgloss.Width(" [" + e.badge + "]"); bw > maxBadgeW {
				maxBadgeW = bw
			}
		}
		rootKey, segs := splitTreePath(e.display)
		if rootKey == "" {
			continue
		}
		rootNode := rootsMap[rootKey]
		if rootNode == nil {
			rootNode = &pathTreeNode{
				rootKey:  rootKey,
				label:    rootKey,
				children: make(map[string]*pathTreeNode),
			}
			rootsMap[rootKey] = rootNode
		}
		cur := rootNode
		for _, seg := range segs {
			next := cur.children[seg]
			if next == nil {
				next = &pathTreeNode{
					label:    seg,
					children: make(map[string]*pathTreeNode),
				}
				cur.children[seg] = next
			}
			cur = next
		}
		cur.entries = append(cur.entries, e)
	}

	roots := make([]*pathTreeNode, 0, len(rootsMap))
	for _, r := range rootsMap {
		compressPathTreeNode(r)
		roots = append(roots, r)
	}
	slices.SortFunc(roots, func(a, b *pathTreeNode) int {
		if c := rootOrder(a.rootKey) - rootOrder(b.rootKey); c != 0 {
			return c
		}
		return compareTreeNodes(a, b)
	})

	w := max(maxW, 20)
	glyphs := treeGlyphsForWidth(w)
	maxAllowed := max(w-2-maxBadgeW, 8)
	gap := 0
	if maxAllowed > 12 {
		gap = 1
	}
	treeBudget := maxAllowed - gap
	minLabelW := min(22, max(treeBudget/2, 12))
	indentBudget := max(treeBudget-minLabelW, glyphs.stepW*2)
	maxDepth := min(max(indentBudget/glyphs.stepW, 2), 6)

	var items []tui.ListItem
	hdrSeq := 0
	emitHeader := func(prefix, label string) {
		hdrSeq++
		availW := max(w-2-lipgloss.Width(prefix), 4)
		items = append(items, tui.ListItem{
			ID:            "hdr:" + label + ":" + strconv.Itoa(hdrSeq),
			Prefix:        prefix,
			Title:         middleTruncatePath(label, availW),
			NonSelectable: true,
		})
	}
	emitEntry := func(prefix, label string, e pathEntry) {
		availW := max(treeBudget-lipgloss.Width(prefix), 4)
		items = append(items, tui.ListItem{
			ID:         e.id,
			Prefix:     prefix,
			Title:      middleTruncatePath(label, availW),
			Badge:      e.badge,
			SearchText: e.display,
			Locked:     e.meta.locked,
			Meta:       e.meta,
		})
	}

	var emitChildren func(children []*pathTreeNode, depth int, ancestorPrefix string)
	emitChildren = func(children []*pathTreeNode, depth int, ancestorPrefix string) {
		if depth >= maxDepth {
			var leaves []flatPathLeaf
			for _, ch := range children {
				collectFlatLeaves(ch, "", &leaves)
			}
			for i, leaf := range leaves {
				conn := glyphs.branch
				if i == len(leaves)-1 {
					conn = glyphs.last
				}
				emitEntry(ancestorPrefix+conn, leaf.label, leaf.entry)
			}
			return
		}

		for i, ch := range children {
			isLast := i == len(children)-1
			conn := glyphs.branch
			nextAnc := ancestorPrefix + glyphs.pipe
			if isLast {
				conn = glyphs.last
				nextAnc = ancestorPrefix + glyphs.blank
			}
			rowPrefix := ancestorPrefix + conn
			if len(ch.entries) == 0 {
				emitHeader(rowPrefix, ch.label)
			} else {
				emitEntry(rowPrefix, ch.label, ch.entries[0])
			}
			if len(ch.ordered) > 0 {
				emitChildren(ch.ordered, depth+1, nextAnc)
			}
		}
	}

	for _, r := range roots {
		if len(r.entries) == 0 {
			emitHeader("", r.label)
		} else {
			for _, e := range r.entries {
				emitEntry("", r.label, e)
			}
		}
		if len(r.ordered) > 0 {
			emitChildren(r.ordered, 1, "")
		}
	}

	return items
}
