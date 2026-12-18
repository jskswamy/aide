package guards

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseGitConfigINI(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    []gitConfigEntry
		wantErr bool
	}{
		{
			name:  "empty and comments only",
			input: "# leading comment\n; semicolon comment\n   \t\r\n",
			want:  nil,
		},
		{
			name:  "utf8 bom stripped",
			input: "\xEF\xBB\xBF[core]\n\texcludesFile = ~/.gitignore\n",
			want: []gitConfigEntry{
				{Section: "core", Key: "excludesfile", Value: "~/.gitignore", HasValue: true},
			},
		},
		{
			name:  "case folding and subsection preservation",
			input: "[IncludeIf \"gitdir:~/Work/\"] # trailing comment\n\tPATH = ~/.gitconfig-work ; inline\n",
			want: []gitConfigEntry{
				{Section: "includeif", Subsection: "gitdir:~/Work/", HasSubsection: true, Key: "path", Value: "~/.gitconfig-work", HasValue: true},
			},
		},
		{
			name:  "subsection escapes per git-config(1)",
			input: "[url \"https://example.com/a\\\"b\\\\c\"]\n\tinsteadOf = git://example.com/\n[includeIf \"gitdir:~/My\\ Projects\\/repo/\"]\n\tpath = ~/.gitconfig-proj\n",
			want: []gitConfigEntry{
				{Section: "url", Subsection: `https://example.com/a"b\c`, HasSubsection: true, Key: "insteadof", Value: "git://example.com/", HasValue: true},
				{Section: "includeif", Subsection: "gitdir:~/My Projects/repo/", HasSubsection: true, Key: "path", Value: "~/.gitconfig-proj", HasValue: true},
			},
		},
		{
			name:  "legacy dot subsection splits on first dot and lowercases subsection per git-config(1)",
			input: "[Section.Sub.Name]\n\tKey = val\n",
			want: []gitConfigEntry{
				{Section: "section", Subsection: "sub.name", HasSubsection: true, Key: "key", Value: "val", HasValue: true},
			},
		},
		{
			name:  "empty subsection tracked via HasSubsection",
			input: "[include \"\"]\n\tpath = ~/a\n[commit \"\"]\n\tgpgsign = true\n[include.]\n\tpath = ~/b\n",
			want: []gitConfigEntry{
				{Section: "include", Subsection: "", HasSubsection: true, Key: "path", Value: "~/a", HasValue: true},
				{Section: "commit", Subsection: "", HasSubsection: true, Key: "gpgsign", Value: "true", HasValue: true},
				{Section: "include", Subsection: "", HasSubsection: true, Key: "path", Value: "~/b", HasValue: true},
			},
		},
		{
			name:  "value-less key vs empty equals value",
			input: "[commit]\n\tgpgsign\n\tother # comment\n\tempty =\n",
			want: []gitConfigEntry{
				{Section: "commit", Key: "gpgsign", Value: "", HasValue: false},
				{Section: "commit", Key: "other", Value: "", HasValue: false},
				{Section: "commit", Key: "empty", Value: "", HasValue: true},
			},
		},
		{
			name:  "quoted spaces, escapes, and inline comments",
			input: "[user]\n\tname =   \"  Alice # ; \"   ; trailing comment\n\tsig = \"a\\nb\\tc\\bd\\\\e\\\"f\"\n\tinternal = foo   bar   \n",
			want: []gitConfigEntry{
				{Section: "user", Key: "name", Value: "  Alice # ; ", HasValue: true},
				{Section: "user", Key: "sig", Value: "a\nb\tc\bd\\e\"f", HasValue: true},
				{Section: "user", Key: "internal", Value: "foo   bar", HasValue: true},
			},
		},
		{
			name:  "line continuations inside and outside quotes LF and CRLF",
			input: "[core]\r\n\texcludesFile = ~/dir/\\\r\nmy-ignore\r\n\tattributesFile = \"~/dir/\\\nmy-attr\"\n",
			want: []gitConfigEntry{
				{Section: "core", Key: "excludesfile", Value: "~/dir/my-ignore", HasValue: true},
				{Section: "core", Key: "attributesfile", Value: "~/dir/my-attr", HasValue: true},
			},
		},
		{
			name:  "multiple entries preserve order",
			input: "[include]\n\tpath = ~/a\n[includeIf \"gitdir:~/work/\"]\n\tpath = ~/b\n\tpath = ~/c\n[include]\n\tpath = ~/d\n",
			want: []gitConfigEntry{
				{Section: "include", Key: "path", Value: "~/a", HasValue: true},
				{Section: "includeif", Subsection: "gitdir:~/work/", HasSubsection: true, Key: "path", Value: "~/b", HasValue: true},
				{Section: "includeif", Subsection: "gitdir:~/work/", HasSubsection: true, Key: "path", Value: "~/c", HasValue: true},
				{Section: "include", Key: "path", Value: "~/d", HasValue: true},
			},
		},
		{name: "key before section", input: "name = Alice\n", wantErr: true},
		{name: "empty section", input: "[]\n", wantErr: true},
		{name: "dot-leading legacy section", input: "[.sub]\n", wantErr: true},
		{name: "dot in section with quoted subsection", input: "[a.b \"sub\"]\n", wantErr: true},
		{name: "dot-only section with quoted subsection", input: "[. \"sub\"]\n", wantErr: true},
		{name: "unclosed section", input: "[core\n", wantErr: true},
		{name: "invalid char in section", input: "[core!]\n", wantErr: true},
		{name: "space before section name", input: "[ core]\n", wantErr: true},
		{name: "trailing garbage after section", input: "[core] 123foo\n", wantErr: true},
		{name: "raw newline in subsection quote", input: "[includeIf \"gitdir:~/\nwork/\"]\n", wantErr: true},
		{name: "backslash raw newline in subsection quote", input: "[includeIf \"gitdir:~/\\\n\"]\n", wantErr: true},
		{name: "bare carriage return in unquoted value", input: "[core]\n\tkey = a\rb\n", wantErr: true},
		{name: "bare carriage return in quoted value", input: "[core]\n\tkey = \"a\rb\"\n", wantErr: true},
		{name: "invalid key start", input: "[core]\n\t1key = val\n", wantErr: true},
		{name: "missing equals after key", input: "[core]\n\tkey val\n", wantErr: true},
		{name: "unknown escape in value", input: "[core]\n\tkey = \\x\n", wantErr: true},
		{name: "unknown escape in quoted value", input: "[core]\n\tkey = \"\\x\"\n", wantErr: true},
		{name: "unclosed quote at EOL", input: "[core]\n\tkey = \"unclosed\n", wantErr: true},
		{name: "unclosed quote at EOF", input: "[core]\n\tkey = \"unclosed", wantErr: true},
		{name: "trailing backslash at EOF", input: "[core]\n\tkey = abc\\", wantErr: true},
		{name: "nul byte", input: "[core]\n\tkey = a\x00b\n", wantErr: true},
		{name: "bare carriage return after section", input: "[core]\r", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := parseGitConfigINI([]byte(tc.input))
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %+v", cfg)
				}
				if cfg != nil {
					t.Fatalf("expected nil config on error, got %+v", cfg)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !reflect.DeepEqual(cfg.Entries, tc.want) {
				t.Fatalf("entries mismatch:\ngot:  %+v\nwant: %+v", cfg.Entries, tc.want)
			}
		})
	}
}

func FuzzParseGitConfig(f *testing.F) {
	seeds := []string{
		"",
		"\xEF\xBB\xBF[user]\n\tname = Test\n",
		"[core]\n\texcludesFile = ~/.gitignore\n\tattributesFile = ~/.gitattributes\n",
		"[commit]\n\tgpgsign\n\tgpgsign = false\n\tgpgsign = true\n",
		"[include]\n\tpath\n\tpath = ~/.gitconfig-work\n",
		"[includeIf \"gitdir:~/Work \\\"Org\\\"/\"]\n\tpath = ~/one\n\tpath = ~/two\n",
		"[section.LegacySub]\n\tkey = \"val\\n\\t\\b\\\\\\\"\" # comment\n",
		"[core]\r\n\texcludesFile = ~/line\\\r\ncontinued\r\n",
		"[core]\n\tkey = \"quoted\\\ncontinued\" ; comment\n",
		"\x00\xff\xfe garbage [[[",
		"orphan = value\n",
		"[core] trailing\n",
		"[core]\n\tkey = \"unterminated\n",
		"[core]\n\tkey = \\q\n",
	}
	for _, s := range seeds {
		f.Add([]byte(s))
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		cfg, err := parseGitConfigINI(data)
		if err != nil {
			if cfg != nil {
				t.Fatalf("expected nil config when err=%v", err)
			}
			return
		}
		if cfg == nil {
			t.Fatal("expected non-nil config when err == nil")
		}
		for _, e := range cfg.Entries {
			if e.Section == "" || e.Section != strings.ToLower(e.Section) {
				t.Fatalf("invalid section %q", e.Section)
			}
			if e.Key == "" || e.Key != strings.ToLower(e.Key) {
				t.Fatalf("invalid key %q", e.Key)
			}
			if !e.HasValue && e.Value != "" {
				t.Fatalf("value-less entry has non-empty value %q", e.Value)
			}
		}
	})
}
