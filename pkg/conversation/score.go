package conversation

import (
	"cmp"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Score ranks sessions by case-insensitive multi-token substring, prefix, and
// 1-edit typo tolerance across Title > Workspace basename > FirstUserSnippet /
// LastTurnSnippet > SearchBody, populating MatchExcerpt when a token matched
// only in middle-turn SearchBody.
func Score(sessions []Session, query string) []ScoredSession {
	q, tokens := tokenizeSearchQuery(query)
	if len(tokens) == 0 {
		out := make([]ScoredSession, len(sessions))
		for i, s := range sessions {
			out[i] = ScoredSession{Session: s}
		}
		return out
	}

	qJoin := strings.Join(tokens, " ")
	type rankedItem struct {
		scored  ScoredSession
		origIdx int
	}
	matches := make([]rankedItem, 0, len(sessions))
	for idx, s := range sessions {
		title := strings.ToLower(s.Title)
		ws := strings.ToLower(s.Workspace)
		wsBase := ""
		if ws != "" {
			wsBase = strings.ToLower(filepath.Base(s.Workspace))
		}
		snip := strings.ToLower(s.FirstUserSnippet) + "\n" + strings.ToLower(s.LastTurnSnippet)
		body := strings.ToLower(s.SearchBody)
		h := strings.ToLower(s.Harness)

		fieldScore := 0
		matchedTokens := 0
		excerptTok := ""
		for _, tok := range tokens {
			tokScore := 0
			allowTypo := utf8.RuneCountInString(tok) >= 5

			inTitle := false
			if strings.Contains(title, tok) {
				tokScore += 4
				inTitle = true
			} else if allowTypo && containsWordWithinOneEdit(title, tok) {
				tokScore += 2
				inTitle = true
			}

			switch {
			case wsBase != "" && strings.Contains(wsBase, tok):
				tokScore += 3
			case strings.Contains(ws, tok):
				tokScore += 2
			case allowTypo && containsWordWithinOneEdit(wsBase, tok):
				tokScore += 2
			case allowTypo && containsWordWithinOneEdit(ws, tok):
				tokScore++
			}

			inSnip := false
			if strings.Contains(snip, tok) {
				tokScore += 2
				inSnip = true
			} else if allowTypo && containsWordWithinOneEdit(snip, tok) {
				tokScore++
				inSnip = true
			}

			inBody := false
			if body != "" {
				if strings.Contains(body, tok) {
					tokScore++
					inBody = true
				} else if allowTypo && containsWordWithinOneEdit(body, tok) {
					tokScore++
					inBody = true
				}
			}
			if inBody && !inTitle && !inSnip && excerptTok == "" {
				excerptTok = tok
			}

			if strings.Contains(h, tok) || (allowTypo && withinOneEdit(h, tok)) {
				tokScore++
			}

			if tokScore > 0 {
				matchedTokens++
				fieldScore += tokScore
			}
		}

		allMatched := matchedTokens == len(tokens)
		if !allMatched && (len(tokens) < 2 || matchedTokens == 0 || fieldScore < 2) {
			continue
		}

		if len(tokens) >= 2 {
			switch {
			case strings.Contains(title, q) || (qJoin != q && strings.Contains(title, qJoin)):
				fieldScore += 10
			case strings.Contains(wsBase, q) || (qJoin != q && strings.Contains(wsBase, qJoin)):
				fieldScore += 7
			case strings.Contains(ws, q) || (qJoin != q && strings.Contains(ws, qJoin)):
				fieldScore += 6
			}
		}

		total := fieldScore + matchedTokens*12
		if allMatched {
			total += 6
		}

		var excerpt string
		if excerptTok != "" {
			excerpt = extractSearchBodyExcerpt(s.SearchBody, excerptTok, MaxMatchExcerptRunes)
		}
		matches = append(matches, rankedItem{
			scored: ScoredSession{
				Session:      s,
				Score:        total,
				MatchExcerpt: excerpt,
			},
			origIdx: idx,
		})
	}

	slices.SortFunc(matches, func(a, b rankedItem) int {
		if c := cmp.Compare(b.scored.Score, a.scored.Score); c != 0 {
			return c
		}
		if c := b.scored.Session.UpdatedAt.Compare(a.scored.Session.UpdatedAt); c != 0 {
			return c
		}
		if c := cmp.Compare(a.origIdx, b.origIdx); c != 0 {
			return c
		}
		return cmp.Compare(a.scored.Session.SessionID, b.scored.Session.SessionID)
	})

	out := make([]ScoredSession, len(matches))
	for i, m := range matches {
		out[i] = m.scored
	}
	return out
}

// Filter returns Score's matched sessions in ranked order. When query is blank,
// it returns sessions unchanged.
func Filter(sessions []Session, query string) []Session {
	if strings.TrimSpace(query) == "" {
		return sessions
	}
	scored := Score(sessions, query)
	out := make([]Session, len(scored))
	for i, s := range scored {
		out[i] = s.Session
	}
	return out
}

func tokenizeSearchQuery(query string) (string, []string) {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return "", nil
	}
	rawFields := strings.Fields(q)
	if len(rawFields) == 0 {
		return "", nil
	}
	minRunes := 2
	if len(rawFields) == 1 {
		minRunes = 1
	}
	tokens := make([]string, 0, len(rawFields))
	for _, rawTok := range rawFields {
		tok := strings.Trim(rawTok, ",.;:!?\"'()[]{}")
		if utf8.RuneCountInString(tok) < minRunes {
			continue
		}
		if !slices.Contains(tokens, tok) {
			tokens = append(tokens, tok)
		}
	}
	if len(tokens) == 0 {
		for _, rawTok := range rawFields {
			tok := strings.Trim(rawTok, ",.;:!?\"'()[]{}")
			if tok == "" {
				tok = rawTok
			}
			if tok != "" && !slices.Contains(tokens, tok) {
				tokens = append(tokens, tok)
			}
		}
	}
	return q, tokens
}

func isTokenWordRune(r rune, allowSep bool) bool {
	if unicode.IsLetter(r) || unicode.IsDigit(r) {
		return true
	}
	return allowSep && (r == '-' || r == '_' || r == '.')
}

func containsWordWithinOneEdit(textLower, tok string) bool {
	if textLower == "" {
		return false
	}
	allowSep := strings.ContainsAny(tok, "-_.")
	tokBytes := len(tok)
	start := -1
	for i, r := range textLower {
		if isTokenWordRune(r, allowSep) {
			if start < 0 {
				start = i
			}
			continue
		}
		if start >= 0 {
			word := textLower[start:i]
			start = -1
			if d := len(word) - tokBytes; d >= -4 && d <= 4 && withinOneEdit(word, tok) {
				return true
			}
		}
	}
	if start >= 0 {
		word := textLower[start:]
		if d := len(word) - tokBytes; d >= -4 && d <= 4 && withinOneEdit(word, tok) {
			return true
		}
	}
	return false
}

// withinOneEdit reports whether lowercase words a and b (each >= 4 runes) are
// within restricted Damerau-Levenshtein distance <= 1 (1 insertion, deletion,
// substitution, or adjacent transposition).
func withinOneEdit(a, b string) bool {
	if isASCIIString(a) && isASCIIString(b) {
		la, lb := len(a), len(b)
		if la < 4 || lb < 4 {
			return false
		}
		diff := la - lb
		if diff < -1 || diff > 1 {
			return false
		}
		if la == lb {
			for i := range la {
				if a[i] != b[i] {
					if a[i+1:] == b[i+1:] {
						return true
					}
					return i+1 < la && a[i] == b[i+1] && a[i+1] == b[i] && a[i+2:] == b[i+2:]
				}
			}
			return true
		}
		short, long := a, b
		if la > lb {
			short, long = b, a
		}
		for i := range len(short) {
			if short[i] != long[i] {
				return short[i:] == long[i+1:]
			}
		}
		return true
	}

	if len(a) > 256 || len(b) > 256 {
		return false
	}
	var ra, rb [128]rune
	la := decodeBoundedRunes(a, &ra)
	lb := decodeBoundedRunes(b, &rb)
	if la < 4 || lb < 4 {
		return false
	}
	diff := la - lb
	if diff < -1 || diff > 1 {
		return false
	}
	if la == lb {
		for i := range la {
			if ra[i] != rb[i] {
				if equalRunes(ra[i+1:la], rb[i+1:lb]) {
					return true
				}
				return i+1 < la && ra[i] == rb[i+1] && ra[i+1] == rb[i] && equalRunes(ra[i+2:la], rb[i+2:lb])
			}
		}
		return true
	}
	short, ls, long, ll := &ra, la, &rb, lb
	if la > lb {
		short, ls, long, ll = &rb, lb, &ra, la
	}
	for i := range ls {
		if short[i] != long[i] {
			return equalRunes(short[i:ls], long[i+1:ll])
		}
	}
	return true
}

func isASCIIString(s string) bool {
	for i := range len(s) {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

func decodeBoundedRunes(s string, dst *[128]rune) int {
	n := 0
	for _, r := range s {
		if n >= len(dst) {
			return -1
		}
		dst[n] = r
		n++
	}
	return n
}

func equalRunes(a, b []rune) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func extractSearchBodyExcerpt(searchBody, tok string, maxRunes int) string {
	if searchBody == "" || tok == "" || maxRunes <= 0 {
		return ""
	}
	runes := []rune(searchBody)
	if len(runes) <= maxRunes {
		return searchBody
	}
	matchStart, matchLen := findTokenSpanInRunes(runes, tok)
	if matchLen == 0 {
		return strings.TrimSpace(string(runes[:maxRunes-1])) + "…"
	}
	budget := max(maxRunes-2, 1)
	before := max((budget-matchLen)/2, 0)
	winStart := max(matchStart-before, 0)
	winEnd := min(winStart+budget, len(runes))
	if winEnd == len(runes) {
		winStart = max(winEnd-budget, 0)
	}
	slice := strings.TrimSpace(string(runes[winStart:winEnd]))
	if winStart > 0 {
		slice = "…" + slice
	}
	if winEnd < len(runes) {
		slice += "…"
	}
	return slice
}

func findTokenSpanInRunes(runes []rune, tok string) (int, int) {
	tokRunes := []rune(tok)
	tLen := len(tokRunes)
	if tLen == 0 {
		return 0, 0
	}
	for i := 0; i+tLen <= len(runes); i++ {
		matched := true
		for j := range tLen {
			if unicode.ToLower(runes[i+j]) != tokRunes[j] {
				matched = false
				break
			}
		}
		if matched {
			return i, tLen
		}
	}
	allowSep := strings.ContainsAny(tok, "-_.")
	start := -1
	for i, r := range runes {
		if isTokenWordRune(r, allowSep) {
			if start < 0 {
				start = i
			}
			continue
		}
		if start >= 0 {
			word := strings.ToLower(string(runes[start:i]))
			if withinOneEdit(word, tok) {
				return start, i - start
			}
			start = -1
		}
	}
	if start >= 0 {
		word := strings.ToLower(string(runes[start:]))
		if withinOneEdit(word, tok) {
			return start, len(runes) - start
		}
	}
	return 0, 0
}
