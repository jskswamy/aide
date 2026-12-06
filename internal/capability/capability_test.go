package capability

import (
	"os"
	"slices"
	"strings"
	"testing"
)

func TestResolveOne_Builtin(t *testing.T) {
	registry := map[string]Capability{
		"k8s": {
			Name:        "k8s",
			Description: "Kubernetes cluster access",
			Readable:    []string{"~/.kube"},
			EnvAllow:    []string{"KUBECONFIG"},
		},
	}

	resolved, err := ResolveOne("k8s", registry)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resolved.Name != "k8s" {
		t.Errorf("expected name k8s, got %s", resolved.Name)
	}
	if len(resolved.Readable) != 1 || resolved.Readable[0] != "~/.kube" {
		t.Errorf("expected readable [~/.kube], got %v", resolved.Readable)
	}
}

func TestResolveOne_Extends(t *testing.T) {
	registry := map[string]Capability{
		"k8s": {
			Name:     "k8s",
			Readable: []string{"~/.kube"},
			EnvAllow: []string{"KUBECONFIG"},
		},
		"k8s-dev": {
			Name:     "k8s-dev",
			Extends:  "k8s",
			Readable: []string{"~/.kube/dev-config"},
			Deny:     []string{"~/.kube/prod-config"},
		},
	}

	resolved, err := ResolveOne("k8s-dev", registry)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resolved.Name != "k8s-dev" {
		t.Errorf("expected name k8s-dev, got %s", resolved.Name)
	}
	// Should merge readable (parent + child)
	if len(resolved.Readable) != 2 {
		t.Errorf("expected 2 readable paths, got %d: %v", len(resolved.Readable), resolved.Readable)
	}
	// Should have child's deny
	if len(resolved.Deny) != 1 || resolved.Deny[0] != "~/.kube/prod-config" {
		t.Errorf("expected deny [~/.kube/prod-config], got %v", resolved.Deny)
	}
	// Should have parent's env_allow
	if len(resolved.EnvAllow) != 1 || resolved.EnvAllow[0] != "KUBECONFIG" {
		t.Errorf("expected env_allow [KUBECONFIG], got %v", resolved.EnvAllow)
	}
}

func TestResolveOne_Combines(t *testing.T) {
	registry := map[string]Capability{
		"aws":    {Name: "aws", EnvAllow: []string{"AWS_PROFILE"}},
		"k8s":    {Name: "k8s", EnvAllow: []string{"KUBECONFIG"}},
		"docker": {Name: "docker"},
		"my-deploy": {
			Name:     "my-deploy",
			Combines: []string{"aws", "k8s", "docker"},
			Deny:     []string{"~/.kube/prod-config"},
		},
	}

	resolved, err := ResolveOne("my-deploy", registry)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(resolved.EnvAllow) != 2 {
		t.Errorf("expected 2 env_allow entries, got %d: %v", len(resolved.EnvAllow), resolved.EnvAllow)
	}
	if len(resolved.Deny) != 1 {
		t.Errorf("expected 1 deny entry, got %d: %v", len(resolved.Deny), resolved.Deny)
	}
}

func TestResolveOne_CircularReference(t *testing.T) {
	registry := map[string]Capability{
		"a": {Name: "a", Extends: "b"},
		"b": {Name: "b", Extends: "a"},
	}
	_, err := ResolveOne("a", registry)
	if err == nil {
		t.Fatal("expected circular reference error")
	}
}

func TestResolveOne_MutualExclusion(t *testing.T) {
	registry := map[string]Capability{
		"bad": {Name: "bad", Extends: "k8s", Combines: []string{"aws"}},
		"k8s": {Name: "k8s"},
		"aws": {Name: "aws"},
	}
	_, err := ResolveOne("bad", registry)
	if err == nil {
		t.Fatal("expected mutual exclusion error")
	}
}

func TestResolveOne_UnknownCapability(t *testing.T) {
	registry := map[string]Capability{}
	_, err := ResolveOne("nonexistent", registry)
	if err == nil {
		t.Fatal("expected unknown capability error")
	}
}

func TestResolveAll(t *testing.T) {
	registry := map[string]Capability{
		"aws":    {Name: "aws", Readable: []string{"~/.aws"}, EnvAllow: []string{"AWS_PROFILE"}},
		"k8s":    {Name: "k8s", Readable: []string{"~/.kube"}, EnvAllow: []string{"KUBECONFIG"}},
		"docker": {Name: "docker", Readable: []string{"~/.docker"}},
	}

	set, err := ResolveAll([]string{"aws", "k8s", "docker"}, registry, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(set.Capabilities) != 3 {
		t.Errorf("expected 3 capabilities, got %d", len(set.Capabilities))
	}

	overrides := set.ToSandboxOverrides()
	if len(overrides.ReadableExtra) != 3 {
		t.Errorf("expected 3 readable, got %d: %v", len(overrides.ReadableExtra), overrides.ReadableExtra)
	}
	if len(overrides.EnvAllow) != 2 {
		t.Errorf("expected 2 env_allow, got %d: %v", len(overrides.EnvAllow), overrides.EnvAllow)
	}
}

func TestResolveAll_NeverAllow(t *testing.T) {
	registry := map[string]Capability{
		"k8s": {Name: "k8s", Readable: []string{"~/.kube"}},
	}
	neverAllow := []string{"~/.kube/prod-config"}

	set, err := ResolveAll([]string{"k8s"}, registry, neverAllow, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	overrides := set.ToSandboxOverrides()
	if len(overrides.DeniedExtra) != 1 || overrides.DeniedExtra[0] != "~/.kube/prod-config" {
		t.Errorf("expected never_allow in denied, got %v", overrides.DeniedExtra)
	}
}

func TestResolveAll_NeverAllowEnv(t *testing.T) {
	registry := map[string]Capability{
		"aws": {Name: "aws", EnvAllow: []string{"AWS_PROFILE", "AWS_SECRET_ACCESS_KEY"}},
	}
	neverAllowEnv := []string{"AWS_SECRET_ACCESS_KEY"}

	set, err := ResolveAll([]string{"aws"}, registry, nil, neverAllowEnv)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	overrides := set.ToSandboxOverrides()
	if len(overrides.EnvAllow) != 1 || overrides.EnvAllow[0] != "AWS_PROFILE" {
		t.Errorf("expected AWS_SECRET_ACCESS_KEY stripped, got %v", overrides.EnvAllow)
	}
}

func TestResolveAll_DuplicateNames(t *testing.T) {
	registry := map[string]Capability{
		"k8s": {Name: "k8s"},
	}
	set, err := ResolveAll([]string{"k8s", "k8s"}, registry, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(set.Capabilities) != 1 {
		t.Errorf("expected dedup to 1 capability, got %d", len(set.Capabilities))
	}
}

func TestResolveOne_EnableGuard(t *testing.T) {
	registry := map[string]Capability{
		"git-remote": {
			Name:        "git-remote",
			EnableGuard: []string{"git-remote"},
			EnvAllow:    []string{"SSH_AUTH_SOCK"},
		},
	}
	resolved, err := ResolveOne("git-remote", registry)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(resolved.EnableGuard) != 1 || resolved.EnableGuard[0] != "git-remote" {
		t.Errorf("expected EnableGuard [git-remote], got %v", resolved.EnableGuard)
	}
}

func TestResolveOne_EnableGuard_Inherits(t *testing.T) {
	registry := map[string]Capability{
		"base-remote": {Name: "base-remote", EnableGuard: []string{"git-remote"}},
		"my-remote":   {Name: "my-remote", Extends: "base-remote", EnvAllow: []string{"SSH_AUTH_SOCK"}},
	}
	resolved, err := ResolveOne("my-remote", registry)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(resolved.EnableGuard) != 1 || resolved.EnableGuard[0] != "git-remote" {
		t.Errorf("expected inherited EnableGuard [git-remote], got %v", resolved.EnableGuard)
	}
}

func TestToSandboxOverrides_EnableGuard(t *testing.T) {
	registry := map[string]Capability{
		"git-remote": {Name: "git-remote", EnableGuard: []string{"git-remote"}, EnvAllow: []string{"SSH_AUTH_SOCK"}},
	}
	set, err := ResolveAll([]string{"git-remote"}, registry, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	overrides := set.ToSandboxOverrides()
	if len(overrides.EnableGuard) != 1 || overrides.EnableGuard[0] != "git-remote" {
		t.Errorf("expected EnableGuard [git-remote] in overrides, got %v", overrides.EnableGuard)
	}
}

func TestCapability_NetworkMode_Resolves(t *testing.T) {
	registry := map[string]Capability{
		"network": {
			Name:        "network",
			NetworkMode: "unrestricted",
		},
	}
	resolved, err := ResolveOne("network", registry)
	if err != nil {
		t.Fatal(err)
	}
	if resolved.NetworkMode != "unrestricted" {
		t.Errorf("expected NetworkMode unrestricted, got %q", resolved.NetworkMode)
	}
}

func TestCapability_NetworkMode_ToSandboxOverrides(t *testing.T) {
	set := &Set{
		Capabilities: []ResolvedCapability{
			{Name: "network", NetworkMode: "unrestricted"},
		},
	}
	o := set.ToSandboxOverrides()
	if o.NetworkMode != "unrestricted" {
		t.Errorf("expected NetworkMode unrestricted, got %q", o.NetworkMode)
	}
}

func TestCapability_NetworkMode_EmptyWhenNotSet(t *testing.T) {
	set := &Set{
		Capabilities: []ResolvedCapability{
			{Name: "k8s"},
		},
	}
	o := set.ToSandboxOverrides()
	if o.NetworkMode != "" {
		t.Errorf("expected empty NetworkMode, got %q", o.NetworkMode)
	}
}

func TestMergeSelectedVariants_UnionWithDedup(t *testing.T) {
	base := &ResolvedCapability{
		Name:     "python",
		Sources:  []string{"python"},
		Writable: []string{"/shared"},
		EnvAllow: []string{"VIRTUAL_ENV"},
	}
	selected := []Variant{
		{
			Name:     "uv",
			Writable: []string{"~/.local/share/uv", "/shared"}, // /shared is a duplicate
			EnvAllow: []string{"UV_CACHE_DIR"},
		},
	}
	out := MergeSelectedVariants(base, selected)

	// Base must not mutate.
	if len(base.Writable) != 1 {
		t.Errorf("base mutated; Writable = %v", base.Writable)
	}

	wantWritable := map[string]bool{"/shared": true, "~/.local/share/uv": true}
	if len(out.Writable) != len(wantWritable) {
		t.Errorf("out.Writable = %v, want 2 deduped entries", out.Writable)
	}
	for _, w := range out.Writable {
		if !wantWritable[w] {
			t.Errorf("unexpected writable: %s", w)
		}
	}

	wantEnv := map[string]bool{"VIRTUAL_ENV": true, "UV_CACHE_DIR": true}
	for _, e := range out.EnvAllow {
		if !wantEnv[e] {
			t.Errorf("unexpected env: %s", e)
		}
	}

	// Sources trail includes the variant stamp.
	if !slices.Contains(out.Sources, "python/uv") {
		t.Errorf("out.Sources = %v, missing python/uv stamp", out.Sources)
	}
}

func TestMergeSelectedVariants_NoSelected_ReturnsEquivalent(t *testing.T) {
	base := &ResolvedCapability{
		Name:     "python",
		Sources:  []string{"python"},
		Writable: []string{"/a"},
	}
	out := MergeSelectedVariants(base, nil)
	if len(out.Writable) != 1 || out.Writable[0] != "/a" {
		t.Errorf("out.Writable = %v, want [/a]", out.Writable)
	}
	// Mutating out must not affect base.
	out.Writable = append(out.Writable, "/b")
	if len(base.Writable) != 1 {
		t.Errorf("base mutated via returned slice aliasing")
	}
}

func TestMergeSelectedVariants_DoesNotAliasNonVariantSlices(t *testing.T) {
	base := &ResolvedCapability{
		Name:    "k",
		Unguard: []string{"a"},
		Deny:    []string{"b"},
		Allow:   []string{"c"},
	}
	out := MergeSelectedVariants(base, nil)
	out.Unguard = append(out.Unguard, "x")
	out.Deny = append(out.Deny, "y")
	out.Allow = append(out.Allow, "z")
	if len(base.Unguard) != 1 || len(base.Deny) != 1 || len(base.Allow) != 1 {
		t.Errorf("base aliased: Unguard=%v Deny=%v Allow=%v", base.Unguard, base.Deny, base.Allow)
	}
}

// TestResolveAll_DetectsSymlinkCycleInNeverAllow asserts that the
// never_allow cycle-check path also surfaces the error. Without this,
// any future regression in validateNeverAllowNoCycles (e.g. an early
// return on empty input, a swapped wrapping order) would slip through
// because no other test exercises the never_allow branch of ResolveAll's
// validation.
func TestResolveAll_DetectsSymlinkCycleInNeverAllow(t *testing.T) {
	tmp := t.TempDir()
	a := tmp + "/never-a"
	b := tmp + "/never-b"
	if err := os.Symlink(b, a); err != nil {
		t.Fatalf("symlink a: %v", err)
	}
	if err := os.Symlink(a, b); err != nil {
		t.Fatalf("symlink b: %v", err)
	}

	_, err := ResolveAll(nil, map[string]Capability{}, []string{a}, nil)
	if err == nil {
		t.Fatal("expected error from never_allow symlink cycle, got nil")
	}
	if !strings.Contains(err.Error(), "never_allow") {
		t.Errorf("error must identify the never_allow source; got: %q", err)
	}
	if !strings.Contains(err.Error(), a) {
		t.Errorf("error must name the offending path %q; got: %q", a, err)
	}
}

func TestResolveAll_DetectsSymlinkCycle(t *testing.T) {
	// A symlink loop on disk: a -> b -> a. EvalSymlinks returns ELOOP.
	// ResolveAll must surface this as a clear config-level error rather
	// than silently falling back to the literal path (which would leave
	// the agent with a non-functional capability and no diagnostic).
	tmp := t.TempDir()
	a := tmp + "/a"
	b := tmp + "/b"
	if err := os.Symlink(b, a); err != nil {
		t.Fatalf("symlink a: %v", err)
	}
	if err := os.Symlink(a, b); err != nil {
		t.Fatalf("symlink b: %v", err)
	}

	registry := map[string]Capability{
		"loopy": {
			Name:     "loopy",
			Readable: []string{a},
		},
	}

	_, err := ResolveAll([]string{"loopy"}, registry, nil, nil)
	if err == nil {
		t.Fatal("expected error from symlink cycle, got nil")
	}
	msg := err.Error()
	if !strings.Contains(msg, "loopy") {
		t.Errorf("error message must name the capability; got: %q", msg)
	}
	if !strings.Contains(msg, a) {
		t.Errorf("error message must name the offending path %q; got: %q", a, msg)
	}
}

func TestResolveAll_NeverAllowEnvWildcard(t *testing.T) {
	registry := map[string]Capability{
		"aws": {Name: "aws", EnvAllow: []string{"AWS_PROFILE", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "KUBECONFIG"}},
	}
	set, err := ResolveAll([]string{"aws"}, registry, nil, []string{"AWS_SECRET_*", "AWS_SESSION_TOKEN"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	overrides := set.ToSandboxOverrides()
	want := []string{"AWS_PROFILE", "KUBECONFIG"}
	if !slices.Equal(overrides.EnvAllow, want) {
		t.Errorf("EnvAllow = %v, want %v", overrides.EnvAllow, want)
	}
}

func TestIsHighAccess(t *testing.T) {
	for _, name := range []string{"aws", "gcp", "azure", "docker", "k8s", "ssh", "vault", "gpg", "network"} {
		if !IsHighAccess(Capability{Name: name}, false) {
			t.Errorf("expected built-in %q to be high access", name)
		}
	}
	if IsHighAccess(Capability{Name: "go", Writable: []string{"~/go"}}, false) {
		t.Error("expected built-in go capability not to be flagged as high access")
	}
	if !IsHighAccess(Capability{Name: "custom-net", NetworkMode: "unrestricted"}, true) {
		t.Error("expected NetworkMode=unrestricted to be high access")
	}
	if IsHighAccess(Capability{
		Name:     "custom-cache",
		Readable: []string{"/etc/hosts"},
		Writable: []string{"~/.cache/mytool", "~/Library/Caches/mytool/**", "{{ .project_root }}/dist", "build/out"},
	}, true) {
		t.Error("expected custom capability writing only to project/cache dirs not to be high access")
	}
	for _, unsafe := range []string{"~/secrets", "~/.ssh", "/var/data", "{{ .project_root }}/../../.ssh", "~/.cache/../../.aws"} {
		if !IsHighAccess(Capability{Name: "custom-unsafe", Writable: []string{unsafe}}, true) {
			t.Errorf("expected custom capability writing to %q to be high access", unsafe)
		}
	}
	if !IsHighAccess(Capability{Name: "custom-ext", Extends: "aws"}, true) {
		t.Error("expected custom capability extending aws to be high access")
	}
}
