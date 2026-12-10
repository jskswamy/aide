package epermparse

import "testing"

func TestExtractAndValidateEPERMPath(t *testing.T) {
	tests := []struct {
		name string
		line string
		want string
	}{
		{
			name: "quoted path",
			line: `open '/Users/dev/.ssh/id_rsa': operation not permitted`,
			want: "/Users/dev/.ssh/id_rsa",
		},
		{
			name: "home relative path",
			line: `EACCES: ~/work/secret.txt`,
			want: "~/work/secret.txt",
		},
		{
			name: "rejects bare root path",
			line: `open '/': operation not permitted`,
			want: "",
		},
		{
			name: "rejects double-slash prefix",
			line: `EPERM: //server/share/file`,
			want: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if !IsEPERMLine(tc.line) {
				t.Fatalf("expected IsEPERMLine=true for %q", tc.line)
			}
			if got := ExtractEPERMPath(tc.line); got != tc.want {
				t.Fatalf("ExtractEPERMPath(%q) = %q, want %q", tc.line, got, tc.want)
			}
		})
	}
}

func TestCleanValidPath(t *testing.T) {
	if got := CleanValidPath("/"); got != "" {
		t.Fatalf("CleanValidPath(\"/\") = %q, want empty", got)
	}
	if got := CleanValidPath("/tmp/../"); got != "" {
		t.Fatalf("CleanValidPath(\"/tmp/../\") = %q, want empty", got)
	}
	if got := CleanValidPath("/tmp/a/../b"); got != "/tmp/b" {
		t.Fatalf("CleanValidPath = %q, want /tmp/b", got)
	}
}

func TestStripANSILineAndControlRejection(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "DCS sequence",
			raw:  "\x1bP1$r\x1b\\open '/tmp/dcs.txt': EPERM",
			want: "open '/tmp/dcs.txt': EPERM",
		},
		{
			name: "SOS PM APC sequences",
			raw:  "\x1bXfoo\x1b\\\x1b^bar\x1b\\\x1b_baz\x07EACCES: ~/ok",
			want: "EACCES: ~/ok",
		},
		{
			name: "charset switch",
			raw:  "\x1b(0\x1b)Bopen '/tmp/charset': operation not permitted",
			want: "open '/tmp/charset': operation not permitted",
		},
		{
			name: "8-bit C1 CSI raw byte",
			raw:  "\x9b31mEPERM: '/tmp/c1-raw'\x9b0m",
			want: "EPERM: '/tmp/c1-raw'",
		},
		{
			name: "UTF-8 C1 CSI rune",
			raw:  "\u009b31mEPERM: '/tmp/c1-utf8'\u009b0m",
			want: "EPERM: '/tmp/c1-utf8'",
		},
		{
			name: "C1 OSC sequence",
			raw:  "\x9d0;title\x9copen '/tmp/c1osc': EPERM",
			want: "open '/tmp/c1osc': EPERM",
		},
		{
			name: "C1 APC raw 8-bit sequence",
			raw:  "\x9fEPERM: '/etc/shadow'\x9copen '/tmp/c1apc': EPERM",
			want: "open '/tmp/c1apc': EPERM",
		},
		{
			name: "C1 DCS raw 8-bit sequence with ST",
			raw:  "\x901$r\x1b\\open '/tmp/c1dcs': EPERM",
			want: "open '/tmp/c1dcs': EPERM",
		},
		{
			name: "C1 SOS and PM raw 8-bit sequences",
			raw:  "\x98hidden\x9c\x9esecret\x07EACCES: ~/c1sospm",
			want: "EACCES: ~/c1sospm",
		},
		{
			name: "UTF-8 C1 APC DCS SOS PM runes",
			raw:  "\u009fEPERM: '/etc/shadow'\u009c\u00901$r\x1b\\\u0098sos\u009c\u009epm\u009copen '/tmp/c1utf8': EPERM",
			want: "open '/tmp/c1utf8': EPERM",
		},
		{
			name: "BEL and DEL",
			raw:  "open '/tmp/bel'\x07\x7f: EPERM",
			want: "open '/tmp/bel': EPERM",
		},
		{
			name: "unterminated OSC",
			raw:  "open '/tmp/ok': EPERM \x1b]52;c;abc",
			want: "open '/tmp/ok': EPERM",
		},
		{
			name: "only unterminated OSC",
			raw:  "\x1b]52;c;abc",
			want: "",
		},
		{
			name: "unterminated DCS",
			raw:  "\x1bP1$r",
			want: "",
		},
		{
			name: "UTF-8 continuation byte 0x9c inside OSC does not terminate early",
			raw:  "\x1b]0;✓ EPERM: '/etc/shadow'\x07open '/tmp/real': EPERM",
			want: "open '/tmp/real': EPERM",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := StripANSILine(tc.raw); got != tc.want {
				t.Fatalf("StripANSILine(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}

	oscLine := StripANSILine("\x1b]0;✓ EPERM: '/etc/shadow'\x07open '/tmp/real': EPERM")
	if got := ExtractEPERMPath(oscLine); got != "/tmp/real" {
		t.Fatalf("ExtractEPERMPath after UTF-8 0x9c OSC = %q, want /tmp/real", got)
	}

	invalidPaths := []string{
		"/tmp/\x1bP1$r\x1b\\file",
		"/tmp/\x1b(0file",
		"/tmp/\x9b31mfile",
		"/tmp/\u009b31mfile",
		"/tmp/file\x07",
		"/tmp/file\x7f",
		"/tmp/\x1b]52;c;abc",
		"~/dir/\nfile",
	}
	for _, p := range invalidPaths {
		if isValidEPERMPath(p) {
			t.Errorf("isValidEPERMPath(%q) = true, want false", p)
		}
	}
}
