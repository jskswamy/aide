package guards

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
)

type gitConfigEntry struct {
	Section       string
	Subsection    string
	HasSubsection bool
	Key           string
	Value         string
	HasValue      bool
}

type gitConfig struct {
	Entries []gitConfigEntry
}

// parseGitConfigINI parses git-config(1) INI syntax into an ordered entry list.
// It returns (nil, err) on malformed input so callers fail closed.
func parseGitConfigINI(data []byte) (*gitConfig, error) {
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	if bytes.IndexByte(data, 0) >= 0 {
		return nil, errors.New("gitconfig: unexpected NUL byte")
	}

	p := iniParser{src: string(data)}
	return p.parse()
}

type iniParser struct {
	src              string
	pos              int
	hasSection       bool
	curSection       string
	curSubsection    string
	curHasSubsection bool
}

func (p *iniParser) parse() (*gitConfig, error) {
	cfg := &gitConfig{}
	n := len(p.src)

	for p.pos < n {
		p.skipHorizWS()
		if p.pos >= n {
			break
		}

		c := p.src[p.pos]
		if c == '\n' {
			p.pos++
			continue
		}
		if c == '\r' {
			if p.pos+1 < n && p.src[p.pos+1] == '\n' {
				p.pos += 2
				continue
			}
			return nil, errors.New("gitconfig: unexpected carriage return")
		}
		if c == '#' || c == ';' {
			p.skipToEOL()
			continue
		}
		if c == '[' {
			if err := p.parseSectionHeader(); err != nil {
				return nil, err
			}
			continue
		}

		if !p.hasSection {
			return nil, errors.New("gitconfig: key outside section")
		}
		entry, err := p.parseKeyValue()
		if err != nil {
			return nil, err
		}
		cfg.Entries = append(cfg.Entries, entry)
	}

	return cfg, nil
}

func (p *iniParser) skipHorizWS() {
	for p.pos < len(p.src) && (p.src[p.pos] == ' ' || p.src[p.pos] == '\t') {
		p.pos++
	}
}

func (p *iniParser) skipToEOL() {
	for p.pos < len(p.src) && p.src[p.pos] != '\n' {
		p.pos++
	}
	if p.pos < len(p.src) && p.src[p.pos] == '\n' {
		p.pos++
	}
}

func (p *iniParser) parseSectionHeader() error {
	p.pos++ // consume '['
	n := len(p.src)
	secStart := p.pos
	for p.pos < n && isSectionChar(p.src[p.pos]) {
		p.pos++
	}
	rawSec := p.src[secStart:p.pos]
	if rawSec == "" {
		return errors.New("gitconfig: empty section name")
	}
	if p.pos >= n {
		return errors.New("gitconfig: unclosed section header")
	}

	switch p.src[p.pos] {
	case ']':
		p.pos++
		if strings.ContainsRune(rawSec, '.') {
			before, after, _ := strings.Cut(rawSec, ".")
			if before == "" {
				return errors.New("gitconfig: empty section name")
			}
			p.curSection = strings.ToLower(before)
			p.curSubsection = strings.ToLower(after)
			p.curHasSubsection = true
		} else {
			p.curSection = strings.ToLower(rawSec)
			p.curSubsection = ""
			p.curHasSubsection = false
		}
	case ' ', '\t':
		if strings.ContainsRune(rawSec, '.') {
			return errors.New("gitconfig: invalid '.' in section name with quoted subsection")
		}
		p.skipHorizWS()
		if p.pos >= n || p.src[p.pos] != '"' {
			return errors.New("gitconfig: expected subsection quote or ']'")
		}
		sub, err := p.parseQuotedSubsection()
		if err != nil {
			return err
		}
		if p.pos >= n || p.src[p.pos] != ']' {
			return errors.New("gitconfig: expected ']' after subsection")
		}
		p.pos++
		p.curSection = strings.ToLower(rawSec)
		p.curSubsection = sub
		p.curHasSubsection = true
	default:
		return fmt.Errorf("gitconfig: invalid character %q in section header", p.src[p.pos])
	}

	p.skipHorizWS()
	p.hasSection = true
	if p.pos >= n {
		return nil
	}
	switch p.src[p.pos] {
	case '\n':
		p.pos++
	case '\r':
		if p.pos+1 < n && p.src[p.pos+1] == '\n' {
			p.pos += 2
		} else {
			return errors.New("gitconfig: trailing garbage after section header")
		}
	case '#', ';':
		p.skipToEOL()
	default:
		// git-config(1) allows a setting (or another section header) on the
		// same line after ']', e.g. `[commit] gpgsign = true`. Leave p.pos
		// here so parse() processes it in the newly opened section.
	}
	return nil
}

func (p *iniParser) parseQuotedSubsection() (string, error) {
	p.pos++ // consume opening '"'
	n := len(p.src)
	var sub strings.Builder
	for p.pos < n {
		c := p.src[p.pos]
		if c == '"' {
			p.pos++
			return sub.String(), nil
		}
		if c == '\n' || c == '\r' {
			return "", errors.New("gitconfig: raw newline in subsection")
		}
		if c == '\\' {
			p.pos++
			if p.pos >= n {
				return "", errors.New("gitconfig: unterminated subsection escape")
			}
			esc := p.src[p.pos]
			if esc == '\n' || esc == '\r' {
				return "", errors.New("gitconfig: raw newline in subsection")
			}
			sub.WriteByte(esc)
			p.pos++
			continue
		}
		sub.WriteByte(c)
		p.pos++
	}
	return "", errors.New("gitconfig: unterminated subsection")
}

func (p *iniParser) parseKeyValue() (gitConfigEntry, error) {
	n := len(p.src)
	if !isKeyStartChar(p.src[p.pos]) {
		return gitConfigEntry{}, fmt.Errorf("gitconfig: invalid key start character %q", p.src[p.pos])
	}
	keyStart := p.pos
	p.pos++
	for p.pos < n && isKeyChar(p.src[p.pos]) {
		p.pos++
	}
	key := strings.ToLower(p.src[keyStart:p.pos])

	p.skipHorizWS()
	if p.pos >= n {
		return gitConfigEntry{Section: p.curSection, Subsection: p.curSubsection, HasSubsection: p.curHasSubsection, Key: key}, nil
	}

	switch p.src[p.pos] {
	case '\n':
		p.pos++
		return gitConfigEntry{Section: p.curSection, Subsection: p.curSubsection, HasSubsection: p.curHasSubsection, Key: key}, nil
	case '\r':
		if p.pos+1 < n && p.src[p.pos+1] == '\n' {
			p.pos += 2
			return gitConfigEntry{Section: p.curSection, Subsection: p.curSubsection, HasSubsection: p.curHasSubsection, Key: key}, nil
		}
		return gitConfigEntry{}, errors.New("gitconfig: unexpected carriage return after key")
	case '#', ';':
		p.skipToEOL()
		return gitConfigEntry{Section: p.curSection, Subsection: p.curSubsection, HasSubsection: p.curHasSubsection, Key: key}, nil
	case '=':
		p.pos++
		val, err := p.parseValue()
		if err != nil {
			return gitConfigEntry{}, err
		}
		return gitConfigEntry{
			Section:       p.curSection,
			Subsection:    p.curSubsection,
			HasSubsection: p.curHasSubsection,
			Key:           key,
			Value:         val,
			HasValue:      true,
		}, nil
	default:
		return gitConfigEntry{}, fmt.Errorf("gitconfig: unexpected character %q after key %q", p.src[p.pos], key)
	}
}

func (p *iniParser) parseValue() (string, error) {
	n := len(p.src)
	var out []byte
	lastNonTrimLen := 0
	inQuote := false

	for p.pos < n {
		c := p.src[p.pos]
		if !inQuote {
			if c == '\n' {
				p.pos++
				return string(out[:lastNonTrimLen]), nil
			}
			if c == '\r' {
				if p.pos+1 < n && p.src[p.pos+1] == '\n' {
					p.pos += 2
					return string(out[:lastNonTrimLen]), nil
				}
				return "", errors.New("gitconfig: unexpected carriage return in value")
			}
			if c == '#' || c == ';' {
				p.skipToEOL()
				return string(out[:lastNonTrimLen]), nil
			}
			if c == ' ' || c == '\t' {
				p.pos++
				if len(out) > 0 {
					out = append(out, c)
				}
				continue
			}
			if c == '"' {
				p.pos++
				inQuote = true
				lastNonTrimLen = len(out)
				continue
			}
			if c == '\\' {
				b, continued, err := p.parseValueEscape()
				if err != nil {
					return "", err
				}
				if !continued {
					out = append(out, b)
					lastNonTrimLen = len(out)
				}
				continue
			}
			out = append(out, c)
			p.pos++
			lastNonTrimLen = len(out)
			continue
		}

		// Inside double quotes.
		if c == '\n' || c == '\r' {
			if c == '\r' && (p.pos+1 >= n || p.src[p.pos+1] != '\n') {
				return "", errors.New("gitconfig: unexpected carriage return in quoted value")
			}
			return "", errors.New("gitconfig: unterminated quoted value")
		}
		if c == '"' {
			p.pos++
			inQuote = false
			lastNonTrimLen = len(out)
			continue
		}
		if c == '\\' {
			b, continued, err := p.parseValueEscape()
			if err != nil {
				return "", err
			}
			if !continued {
				out = append(out, b)
				lastNonTrimLen = len(out)
			}
			continue
		}
		out = append(out, c)
		p.pos++
		lastNonTrimLen = len(out)
	}

	if inQuote {
		return "", errors.New("gitconfig: unterminated quoted value")
	}
	return string(out[:lastNonTrimLen]), nil
}

// parseValueEscape consumes a backslash escape or line continuation.
// When continued is true, a trailing backslash before \n or \r\n was consumed
// and no byte should be emitted.
func (p *iniParser) parseValueEscape() (byte, bool, error) {
	p.pos++ // consume '\'
	n := len(p.src)
	if p.pos >= n {
		return 0, false, errors.New("gitconfig: trailing backslash at EOF")
	}
	esc := p.src[p.pos]
	if esc == '\n' {
		p.pos++
		return 0, true, nil
	}
	if esc == '\r' && p.pos+1 < n && p.src[p.pos+1] == '\n' {
		p.pos += 2
		return 0, true, nil
	}

	p.pos++
	switch esc {
	case 'n':
		return '\n', false, nil
	case 't':
		return '\t', false, nil
	case 'b':
		return '\b', false, nil
	case '"':
		return '"', false, nil
	case '\\':
		return '\\', false, nil
	default:
		return 0, false, fmt.Errorf("gitconfig: unknown escape sequence \\%c", esc)
	}
}

func isSectionChar(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '.'
}

func isKeyStartChar(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
}

func isKeyChar(c byte) bool {
	return isKeyStartChar(c) || (c >= '0' && c <= '9') || c == '-'
}

// ErrUnresolvedGitConfig is returned by ParseGitConfigRemotes when a git
// config file uses dynamic directives (include, includeIf, url.*.insteadOf,
// url.*.pushInsteadOf) that require full git config evaluation.
var ErrUnresolvedGitConfig = errors.New("gitconfig: unresolved dynamic directive")

// ParseGitConfigRemotes parses git-config(1) INI bytes using the hardened
// parser and returns a map of remote name -> trimmed url (first entry wins,
// matching `git remote get-url`). It fails closed on dynamic git config
// directives (`include`, `includeIf`, `url.<base>.insteadOf`,
// `url.<base>.pushInsteadOf`) that cannot be resolved without evaluating
// external files or global git config.
func ParseGitConfigRemotes(data []byte) (map[string]string, error) {
	cfg, err := parseGitConfigINI(data)
	if err != nil {
		return nil, err
	}
	remotes := make(map[string]string)
	for _, e := range cfg.Entries {
		if e.Section == "include" || e.Section == "includeif" {
			return nil, fmt.Errorf("%w: unsupported %s directive in pure-Go remote reader", ErrUnresolvedGitConfig, e.Section)
		}
		if e.Section == "url" && (e.Key == "insteadof" || e.Key == "pushinsteadof") {
			return nil, fmt.Errorf("%w: unsupported url.%s rewrite in pure-Go remote reader", ErrUnresolvedGitConfig, e.Key)
		}
		if e.Section == "remote" && e.HasSubsection && e.Key == "url" && e.HasValue {
			if u := strings.TrimSpace(e.Value); u != "" {
				if _, exists := remotes[e.Subsection]; !exists {
					remotes[e.Subsection] = u
				}
			}
		}
	}
	return remotes, nil
}

// ParseGitConfigWorktree parses git-config(1) INI bytes and returns the
// effective single-valued core.worktree path (last entry wins), or "" if unset.
func ParseGitConfigWorktree(data []byte) (string, error) {
	cfg, err := parseGitConfigINI(data)
	if err != nil {
		return "", err
	}
	worktree := ""
	for _, e := range cfg.Entries {
		if e.Section == "core" && !e.HasSubsection && e.Key == "worktree" && e.HasValue {
			worktree = strings.TrimSpace(e.Value)
		}
	}
	return worktree, nil
}
