package diag

import (
	"os"
	"strings"
	"testing"
	"time"
)

func fixtureReport() Report {
	return Report{
		AideVersion:    "1.8.1",
		AideCommit:     "abcd123",
		AideBuildDate:  "2026-05-07",
		OS:             "darwin",
		Arch:           "arm64",
		Shell:          "/bin/zsh",
		Locale:         "en_US.UTF-8",
		CWD:            "/Users/alice/proj",
		ResolvedConfig: "/Users/alice/.config/aide/secrets",
		AgentBinary:    "/usr/bin/sandbox-exec",
		Argv:           []string{"sandbox-exec", "-f", "/tmp/p.sb", "claude"},
		EnvKeys: []EnvKey{
			{Name: "PATH", Length: 80},
			{Name: "ANTHROPIC_API_KEY", Length: 51},
		},
		SecretSourcePaths: []string{"/Users/alice/.config/aide/secrets/secrets.yaml"},
		AgeKeySource:      "yubikey",
		Sandbox: SandboxInfo{
			Variants:   []string{"network-outbound", "code-only"},
			GuardNames: []string{"network", "filesystem", "toolchain"},
			RenderedSB: "(version 1)\n(deny default)\n",
		},
		ExitCode:   1,
		Runtime:    250 * time.Millisecond,
		StderrTail: "error: An unknown error occurred (Unexpected)\n",
	}
}

func TestMarkdownGolden(t *testing.T) {
	got := Markdown(fixtureReport())
	want, err := os.ReadFile("testdata/golden_full.md")
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		_ = os.WriteFile("testdata/golden_full.actual.md", []byte(got), 0o644)
		t.Errorf("markdown mismatch — see testdata/golden_full.actual.md (diff against testdata/golden_full.md)")
	}
}

func TestSummaryGolden(t *testing.T) {
	got := Summary(fixtureReport())
	want, err := os.ReadFile("testdata/golden_summary.txt")
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		_ = os.WriteFile("testdata/golden_summary.actual.txt", []byte(got), 0o644)
		t.Errorf("summary mismatch — see testdata/golden_summary.actual.txt")
	}
}

func TestSummaryDoesNotIncludeRenderedSB(t *testing.T) {
	if strings.Contains(Summary(fixtureReport()), "(deny default)") {
		t.Error("rendered .sb leaked into terminal summary; it should appear only in the markdown file output")
	}
}

func TestMarkdownIncludesRenderedSB(t *testing.T) {
	if !strings.Contains(Markdown(fixtureReport()), "(deny default)") {
		t.Error("rendered .sb should be in the markdown file output")
	}
}

func TestMarkdownDoesNotLeakSecretValues(t *testing.T) {
	r := fixtureReport()
	if !strings.Contains(Markdown(r), "len=51") {
		t.Error("expected env Length to be rendered (e.g. 'len=51')")
	}
}

func TestMarkdownEmptyReport(t *testing.T) {
	// Should not panic and should produce something parseable.
	out := Markdown(Report{})
	if !strings.Contains(out, "# aide diagnose report") {
		t.Errorf("empty report missing top-level heading: %q", out)
	}
	if !strings.Contains(out, "## TL;DR") {
		t.Errorf("empty report missing TL;DR section")
	}
	// No truncated indicator on a fresh empty report.
	if strings.Contains(out, "dropped") {
		t.Errorf("empty report should not say 'dropped' bytes")
	}
}

func TestSummaryEmptyReport(t *testing.T) {
	out := Summary(Report{})
	if !strings.Contains(out, "── aide diagnose ──") {
		t.Errorf("empty summary missing header: %q", out)
	}
}

func TestMarkdown_HeaderShowsTruncatedBytes(t *testing.T) {
	r := fixtureReport()
	r.StderrTruncated = 12345
	out := Markdown(r)
	if !strings.Contains(out, "12345 dropped") {
		t.Errorf("expected '12345 dropped' in header, got:\n%s", out)
	}
}

func TestMarkdown_GenerationsRenderedOnlyWhenMultiple(t *testing.T) {
	single := fixtureReport()
	single.Generations = []GenerationReport{
		BuildGeneration(GenerationInput{
			Generation: 1,
			PID:        1001,
			Argv:       []string{"claude", "--api-key=secret-123"},
			Env:        []string{"OPENAI_API_KEY=sk-secret-val"},
			ExitCode:   0,
			Runtime:    100 * time.Millisecond,
			OutputTail: "/Users/alice/output",
			HomeDir:    "/Users/alice",
		}),
	}
	if strings.Contains(Markdown(single), "## Generations") {
		t.Errorf("single generation should not emit ## Generations section")
	}

	multi := fixtureReport()
	multi.Generations = []GenerationReport{
		single.Generations[0],
		BuildGeneration(GenerationInput{
			Generation:      2,
			PID:             1002,
			Argv:            []string{"claude", "--token", "secret-456"},
			Env:             []string{"OPENAI_API_KEY=sk-secret-val"},
			ExitCode:        1,
			Signal:          "SIGTERM",
			Runtime:         200 * time.Millisecond,
			OutputTail:      "/Users/alice/gen2",
			StderrTruncated: 42,
			HomeDir:         "/Users/alice",
			Denials:         []Denial{{Operation: "file-read-data", Path: "/etc/passwd", PID: 1002}},
		}),
	}
	md := Markdown(multi)
	if !strings.Contains(md, "## Generations") || !strings.Contains(md, "### Generation 1") || !strings.Contains(md, "### Generation 2") {
		t.Errorf("multi-generation report missing Generations headings:\n%s", md)
	}
	for _, secret := range []string{"secret-123", "secret-456", "sk-secret-val"} {
		if strings.Contains(md, secret) {
			t.Errorf("multi-generation report leaked secret %q:\n%s", secret, md)
		}
	}
	if !strings.Contains(md, "<redacted:") || !strings.Contains(md, "OPENAI_API_KEY(len=13)") {
		t.Errorf("multi-generation report missing redaction markers:\n%s", md)
	}
	if !strings.Contains(md, "~/gen2") || strings.Contains(md, "/Users/alice/gen2") {
		t.Errorf("multi-generation report did not collapse home path:\n%s", md)
	}
}
