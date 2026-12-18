// Package context provides git remote detection and context resolution for aide.
package context

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/pkg/seatbelt/guards"
)

// DefaultRemoteName is the git remote that identifies a repository: it is
// what match rules without remote_name are scored against, and the remote
// whose normalized URL CurrentRemote reports. This is the only place the
// name is spelled out; callers use CurrentRemote or GitRemotes.
const DefaultRemoteName = "origin"

// RemoteLookup returns the raw URL of the named git remote, or "" if there
// is no such remote. Resolve always passes a non-empty name. Raw URLs may
// embed credentials: compare them, but log or persist only ParseRemoteHost
// of them.
type RemoteLookup func(name string) string

// GitRemotes returns a RemoteLookup for the repository at dir. It runs git
// lazily, at most once per remote name, so resolving a configuration
// without remote rules never shells out. It is not safe for concurrent use.
func GitRemotes(dir string) RemoteLookup {
	cache := map[string]string{}
	return func(name string) string {
		if name == "" {
			name = DefaultRemoteName
		}
		if u, ok := cache[name]; ok {
			return u
		}
		u := DetectRemote(dir, name)
		cache[name] = u
		return u
	}
}

// CurrentRemote returns the normalized identity (see ParseRemoteHost) of
// the default remote of the repository at dir, or "" if dir is not in a
// git repository, has no such remote, or the remote has no host (a local
// path). The result never contains credentials.
func CurrentRemote(dir string) string {
	return ParseRemoteHost(DetectRemote(dir, DefaultRemoteName))
}

// DetectRemote returns the raw URL of the given git remote for the repository
// at dir. If remoteName is empty, it defaults to DefaultRemoteName.
// Returns an empty string if the directory is not a git repo or the remote
// does not exist. The raw URL may embed credentials; see RemoteLookup.
func DetectRemote(dir string, remoteName string) string {
	if remoteName == "" {
		remoteName = DefaultRemoteName
	}
	cmd := exec.Command("git", "-C", dir, "remote", "get-url", remoteName)
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// ParseRemoteHost normalizes a git remote URL to the form "host[:port]/org/repo".
// It accepts scp-style (git@host:org/repo.git), ssh://, https://, git:// and
// already-normalized forms. The host is lowercased, a port is kept unless
// it is the scheme's default (ssh 22, https 443, http 80, git 9418), a trailing ".git" and surrounding slashes are trimmed, and any
// userinfo (user names, passwords, tokens) is dropped. Path case is kept,
// since some hosts treat repository paths case-sensitively.
//
// The result never contains userinfo; inputs that cannot be parsed, and
// local paths or file:// URLs (which have no host), yield "". It is
// idempotent: ParseRemoteHost(ParseRemoteHost(x)) == ParseRemoteHost(x).
// Anything aide logs or persists about a remote uses this form only.
//
// An scp-style remote whose path starts with digits and no user
// ("host:2222/org/repo") is read as host:port, the normalized form,
// rather than as a relative path.
func ParseRemoteHost(rawURL string) string {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return ""
	}
	if strings.Contains(rawURL, "://") {
		return normalizeURLRemote(rawURL)
	}
	return normalizeSCPRemote(rawURL)
}

// normalizeURLRemote handles scheme URLs (https://, ssh://, git://, file://).
func normalizeURLRemote(rawURL string) string {
	if strayURLUserinfo(rawURL) {
		return ""
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return ""
	}
	port := u.Port()
	if port == schemeDefaultPorts[strings.ToLower(u.Scheme)] {
		port = "" // one identity for ssh://host:22/x and git@host:x
	}
	return joinRemote(host, port, u.Path)
}

// schemeDefaultPorts maps git transport schemes to the port they use when
// none is given; an explicit default port is dropped from the identity.
var schemeDefaultPorts = map[string]string{
	"ssh":     "22",
	"git+ssh": "22",
	"ssh+git": "22",
	"https":   "443",
	"http":    "80",
	"git":     "9418",
}

// stripRemoteUserinfo removes userinfo (user names, passwords, tokens)
// from a remote URL or remote rule without otherwise normalizing it, so a
// glob such as "https://tok@github.com/org/*" can be shown safely. It errs
// toward removing too much: text that only looks like userinfo goes too.
func stripRemoteUserinfo(s string) string {
	scheme := ""
	if i := strings.Index(s, "://"); i >= 0 {
		scheme, s = s[:i+3], s[i+3:]
	}
	hostEnds := ":" // scp-style: userinfo@host:path
	if scheme != "" {
		hostEnds = ":/"
	}
	if i := userinfoEnd(s, hostEnds); i >= 0 {
		return scheme + s[i+1:]
	}
	if i := strayUserinfoEnd(s); i >= 0 {
		return scheme + s[i+1:]
	}
	return scheme + s
}

// userinfoEnd returns the index of the '@' that ends the userinfo of a
// remote without its scheme, or -1. It is the last '@' followed by a host
// segment ended by one of hostEnds, so a password containing '/' or '@' is
// skipped over. Scp-style remotes pass ":" so that an '@' inside the path
// ("git@host:org/a@b/c") is not taken for the userinfo end.
func userinfoEnd(s, hostEnds string) int {
	for i := strings.LastIndex(s, "@"); i >= 0; i = strings.LastIndex(s[:i], "@") {
		rest := s[i+1:]
		j := strings.IndexAny(rest, hostEnds+"@")
		if j > 0 && rest[j] != '@' {
			return i
		}
	}
	return -1
}

// strayURLUserinfo reports whether a scheme URL has an '@' that url.Parse
// would not treat as userinfo but that follows a ':' after the scheme,
// e.g. "https://user:12/ss@host/x", where an unescaped '/' in the password
// makes "user:12" parse as host:port. Such URLs are refused rather than
// risk emitting part of a password.
func strayURLUserinfo(rawURL string) bool {
	_, after, _ := strings.Cut(rawURL, "://")
	authority, _, _ := strings.Cut(after, "/")
	if i := strings.LastIndex(authority, "@"); i >= 0 {
		after = after[i+1:] // well-formed userinfo; url.Parse strips it
	}
	return strayUserinfoEnd(after) >= 0
}

// strayUserinfoEnd is the fallback when userinfoEnd finds no host-shaped
// '@': it returns the last '@' if one appears before the first '/' or
// after a ':' (where only userinfo puts it, e.g. "user:pa/ss@host"), or
// -1 when every '@' looks like part of a path.
func strayUserinfoEnd(s string) int {
	at := strings.LastIndex(s, "@")
	if at < 0 {
		return -1
	}
	head, _, _ := strings.Cut(s, "/")
	if strings.Contains(head, "@") || strings.Contains(s[:at], ":") {
		return at
	}
	return -1
}

// normalizeSCPRemote handles scp-style remotes ([user@]host:path) and the
// normalized form itself (host[:port]/path). Local paths yield "".
func normalizeSCPRemote(rawURL string) string {
	if strings.HasPrefix(rawURL, "/") || strings.HasPrefix(rawURL, ".") {
		return ""
	}
	hadUser := false
	if i := userinfoEnd(rawURL, ":"); i >= 0 {
		rawURL = rawURL[i+1:]
		hadUser = true
	} else if strayUserinfoEnd(rawURL) >= 0 {
		return "" // userinfo with no recognizable host after it
	}

	host, rest := rawURL, ""
	if strings.HasPrefix(rawURL, "[") {
		end := strings.Index(rawURL, "]")
		if end < 0 {
			return ""
		}
		host, rest = rawURL[1:end], rawURL[end+1:]
		if rest != "" && rest[0] != ':' && rest[0] != '/' {
			return ""
		}
	} else if i := strings.IndexAny(rawURL, ":/"); i >= 0 {
		host, rest = rawURL[:i], rawURL[i:]
	}
	host = strings.ToLower(host)
	if host == "" {
		return ""
	}

	port := ""
	if strings.HasPrefix(rest, ":") {
		rest = rest[1:]
		if !hadUser {
			digits, after, _ := strings.Cut(rest, "/")
			if isPort(digits) {
				port, rest = digits, after
			}
		}
	}
	return joinRemote(host, port, rest)
}

// joinRemote assembles the normalized "host[:port]/path" form.
func joinRemote(host, port, path string) string {
	path = strings.Trim(path, "/")
	path = strings.TrimSuffix(path, ".git")
	path = strings.TrimRight(path, "/")
	if strings.Contains(host, ":") {
		host = "[" + host + "]" // IPv6 literal
	}
	if port != "" {
		host += ":" + port
	}
	if path == "" {
		return host
	}
	return host + "/" + path
}

// isPort reports whether s is a non-empty string of ASCII digits.
func isPort(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// ProjectRoot returns the root the .aide.yaml trust gate anchors on
// (config.CheckoutRoot): the symlink-resolved checkout containing cwd,
// or cwd itself when that cannot be determined.
func ProjectRoot(cwd string) string {
	if root, err := config.CheckoutRoot(cwd); err == nil {
		return root
	}
	return cwd
}

// MainWorktree returns the main worktree root when cwd is inside a
// verified linked git worktree, or "" otherwise.
func MainWorktree(cwd string) string {
	return config.DiscoverProject(cwd).MainCheckoutRoot
}

const (
	maxGitMetaFileBytes   = 64 * 1024
	maxGitConfigFileBytes = 1024 * 1024
)

// FileGitRemotes reads git remote URLs directly from the repository's
// .git/config (or linked worktree commondir/config) without spawning git.
// Returns (lookup, true, nil) for a valid repository, (nil, false, nil) when
// dir is outside any git repository, and (nil, false, err) when dir does not
// exist or has a malformed/spoofed .git worktree pointer.
func FileGitRemotes(dir string) (RemoteLookup, bool, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, false, errors.New("empty directory")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, false, err
	}
	if _, err := os.Stat(abs); err != nil {
		return nil, false, err
	}

	checkoutRoot, gitEntryInfo, found := findGitEntry(abs)
	if !found {
		return nil, false, nil
	}

	commonDir, err := resolveGitCommonDir(checkoutRoot, gitEntryInfo)
	if err != nil {
		return nil, false, err
	}

	remotes, err := parseGitConfigRemotes(commonDir)
	if err != nil {
		return nil, false, err
	}
	return func(name string) string {
		if name == "" {
			name = DefaultRemoteName
		}
		return remotes[name]
	}, true, nil
}

func isGitBoolTrue(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// HasDynamicAmbientGitConfig reports whether user/global/system git
// configuration under homeDir (or GIT_CONFIG_*) contains includes, URL
// rewrites, or remote definitions that alter effective remote URLs outside .git/config.
func HasDynamicAmbientGitConfig(homeDir string) bool {
	if cnt := strings.TrimSpace(os.Getenv("GIT_CONFIG_COUNT")); cnt != "" && cnt != "0" {
		return true
	}
	realHome, _ := os.UserHomeDir()
	customHome := homeDir != "" && (realHome == "" || !fsutil.SameDir(homeDir, realHome))

	var candidates []string
	if !customHome && !isGitBoolTrue(os.Getenv("GIT_CONFIG_NOSYSTEM")) {
		sysCfg := strings.TrimSpace(os.Getenv("GIT_CONFIG_SYSTEM"))
		if sysCfg == "" {
			sysCfg = "/etc/gitconfig"
		}
		candidates = append(candidates, sysCfg)
	}
	if globalEnv := strings.TrimSpace(os.Getenv("GIT_CONFIG_GLOBAL")); globalEnv != "" {
		candidates = append(candidates, globalEnv)
	} else {
		h := homeDir
		if h == "" {
			h = realHome
		}
		if h != "" {
			candidates = append(candidates,
				filepath.Join(h, ".gitconfig"),
				filepath.Join(h, ".config", "git", "config"),
			)
		}
		if xdg := fsutil.XDG(os.Getenv("XDG_CONFIG_HOME"), "", ""); xdg != "" {
			if !customHome || fsutil.IsUnderDir(xdg, homeDir) {
				candidates = append(candidates, filepath.Join(xdg, "git", "config"))
			}
		}
	}
	for _, p := range candidates {
		fi, err := os.Stat(p)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return true
		}
		if !fi.Mode().IsRegular() || fi.Size() > maxGitConfigFileBytes {
			return true
		}
		data, err := os.ReadFile(p) // #nosec G304 -- resolved user/system gitconfig path
		if err != nil {
			return true
		}
		remotes, err := guards.ParseGitConfigRemotes(data)
		if err != nil || len(remotes) > 0 {
			return true
		}
	}
	return false
}

func buildGitSubprocessEnv(homeDir string) []string {
	realHome, _ := os.UserHomeDir()
	customHome := homeDir != "" && (realHome == "" || !fsutil.SameDir(homeDir, realHome))
	if !customHome {
		return nil
	}
	xdg := filepath.Join(homeDir, ".config")
	if rawXDG := fsutil.XDG(os.Getenv("XDG_CONFIG_HOME"), "", ""); rawXDG != "" && fsutil.IsUnderDir(rawXDG, homeDir) {
		xdg = rawXDG
	}
	env := make([]string, 0, len(os.Environ())+3)
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "HOME=") || strings.HasPrefix(kv, "XDG_CONFIG_HOME=") || strings.HasPrefix(kv, "GIT_CONFIG_NOSYSTEM=") {
			continue
		}
		env = append(env, kv)
	}
	return append(env, "HOME="+homeDir, "XDG_CONFIG_HOME="+xdg, "GIT_CONFIG_NOSYSTEM=1")
}

// EffectiveGitRemotes resolves repository remotes identically to launch: it
// uses pure-Go FileGitRemotes first (enforcing worktree back-pointer checks
// without spawning git) and falls back to `git remote get-url` only when the
// verified repository or ambient git config uses includes or URL rewrites.
func EffectiveGitRemotes(dir, homeDir string, ambientDynamic bool) (RemoteLookup, bool, error) {
	lookup, isRepo, err := FileGitRemotes(dir)
	if err == nil && !isRepo {
		return nil, false, nil
	}
	if err != nil && !errors.Is(err, guards.ErrUnresolvedGitConfig) {
		return nil, false, err
	}
	if err == nil && !ambientDynamic {
		return lookup, true, nil
	}
	gitBin, lerr := exec.LookPath("git")
	if lerr != nil {
		return nil, false, guards.ErrUnresolvedGitConfig
	}
	gitEnv := buildGitSubprocessEnv(homeDir)
	// #nosec G204 -- gitBin from LookPath; dir verified by FileGitRemotes.
	listCmd := exec.Command(gitBin, "-C", dir, "remote")
	if gitEnv != nil {
		listCmd.Env = gitEnv
	}
	listOut, rerr := listCmd.Output()
	if rerr != nil {
		return nil, false, rerr
	}
	remotes := map[string]string{}
	for _, name := range strings.Fields(string(listOut)) {
		// #nosec G204 -- gitBin from LookPath; dir verified by FileGitRemotes; name from `git remote`.
		getCmd := exec.Command(gitBin, "-C", dir, "remote", "get-url", name)
		if gitEnv != nil {
			getCmd.Env = gitEnv
		}
		out, cerr := getCmd.Output()
		if cerr != nil {
			var exitErr *exec.ExitError
			if errors.As(cerr, &exitErr) {
				// Push-only secondary remotes (`pushurl` without fetch `url`) exit 128 on
				// `remote get-url` even after `git remote` validated the repository config.
				continue
			}
			return nil, false, cerr
		}
		if u := strings.TrimSpace(string(out)); u != "" {
			remotes[name] = u
		}
	}
	return func(name string) string {
		if name == "" {
			name = DefaultRemoteName
		}
		return remotes[name]
	}, true, nil
}

func findGitEntry(startDir string) (checkoutRoot string, info os.FileInfo, ok bool) {
	for cur := filepath.Clean(startDir); ; {
		fi, err := os.Lstat(filepath.Join(cur, ".git"))
		if err == nil {
			return cur, fi, true
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", nil, false
		}
		cur = parent
	}
}

func resolveGitCommonDir(checkoutRoot string, gitEntryInfo os.FileInfo) (string, error) {
	if gitEntryInfo.IsDir() {
		return filepath.Join(checkoutRoot, ".git"), nil
	}
	if !gitEntryInfo.Mode().IsRegular() {
		return "", fmt.Errorf("unsupported .git entry mode in %s", checkoutRoot)
	}

	rawGitFile, err := readSmallRegularInDir(checkoutRoot, ".git", maxGitMetaFileBytes)
	if err != nil {
		return "", fmt.Errorf("read .git file in %s: %w", checkoutRoot, err)
	}
	gitDir, err := parseGitDirPointer(checkoutRoot, rawGitFile)
	if err != nil {
		return "", err
	}

	// Linked worktrees live under <commonDir>/worktrees/<name> and must carry a
	// matching <gitdir>/gitdir back-pointer plus <gitdir>/commondir.
	if filepath.Base(filepath.Dir(filepath.Clean(gitDir))) == "worktrees" {
		backRaw, err := readSmallRegularInDir(gitDir, "gitdir", maxGitMetaFileBytes)
		if err != nil {
			return "", fmt.Errorf("worktree missing gitdir back-pointer in %s: %w", gitDir, err)
		}
		backPath := strings.TrimSpace(backRaw)
		if !filepath.IsAbs(backPath) {
			backPath = filepath.Join(gitDir, backPath)
		}
		backInfo, err := os.Lstat(backPath)
		if err != nil || !os.SameFile(gitEntryInfo, backInfo) {
			return "", fmt.Errorf("worktree back-pointer mismatch for %s", checkoutRoot)
		}
		commonRaw, err := readSmallRegularInDir(gitDir, "commondir", maxGitMetaFileBytes)
		if err != nil {
			return "", fmt.Errorf("worktree missing commondir in %s: %w", gitDir, err)
		}
		commonRel := strings.TrimSpace(commonRaw)
		if commonRel == "" {
			return "", fmt.Errorf("empty commondir in %s", gitDir)
		}
		commonDir := filepath.Clean(filepath.Join(gitDir, commonRel))
		if filepath.IsAbs(commonRel) {
			commonDir = filepath.Clean(commonRel)
		}
		if !fsutil.SameDir(filepath.Dir(gitDir), filepath.Join(commonDir, "worktrees")) {
			return "", fmt.Errorf("worktree commondir mismatch for %s", checkoutRoot)
		}
		return commonDir, nil
	}

	// Non-worktree gitdir (submodule or separate-git-dir) must not carry a commondir file.
	if _, err := os.Lstat(filepath.Join(gitDir, "commondir")); err == nil {
		return "", fmt.Errorf("unexpected commondir outside worktrees in %s", gitDir)
	}
	realCheckout, err := filepath.EvalSymlinks(checkoutRoot)
	if err != nil {
		return "", fmt.Errorf("resolve checkout root %s: %w", checkoutRoot, err)
	}
	realGitDir, err := filepath.EvalSymlinks(gitDir)
	if err != nil {
		return "", fmt.Errorf("resolve gitdir %s: %w", gitDir, err)
	}
	if !fsutil.IsUnderDir(realGitDir, realCheckout) {
		cfgRaw, err := readSmallRegularInDir(realGitDir, "config", maxGitConfigFileBytes)
		if err != nil {
			return "", fmt.Errorf("read separate gitdir config in %s: %w", realGitDir, err)
		}
		wt, err := guards.ParseGitConfigWorktree([]byte(cfgRaw))
		if err != nil {
			return "", fmt.Errorf("parse separate gitdir config in %s: %w", realGitDir, err)
		}
		if wt != "" {
			wtPath := wt
			if !filepath.IsAbs(wtPath) {
				wtPath = filepath.Join(realGitDir, wtPath)
			}
			if !fsutil.SameDir(wtPath, realCheckout) {
				return "", fmt.Errorf("external gitdir %s core.worktree mismatch for %s", gitDir, checkoutRoot)
			}
		} else if filepath.Base(realGitDir) == ".git" {
			// A plain standalone repository's `.git` directory has no core.worktree;
			// refuse unverified `.git` file pointers into another repo's `.git` dir.
			return "", fmt.Errorf("unverified external .git dir %s for %s (missing core.worktree)", gitDir, checkoutRoot)
		}
	}
	return gitDir, nil
}

func parseGitDirPointer(checkoutRoot, content string) (string, error) {
	line, _, _ := strings.Cut(strings.TrimSpace(content), "\n")
	raw, ok := strings.CutPrefix(strings.TrimSpace(line), "gitdir:")
	if !ok {
		return "", fmt.Errorf("malformed .git file in %s", checkoutRoot)
	}
	target := strings.TrimSpace(raw)
	if target == "" {
		return "", fmt.Errorf("empty gitdir pointer in %s", checkoutRoot)
	}
	if filepath.IsAbs(target) {
		return filepath.Clean(target), nil
	}
	return filepath.Clean(filepath.Join(checkoutRoot, target)), nil
}

func readSmallRegularInDir(dir, name string, limit int64) (string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()

	fi, err := root.Lstat(name)
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("refusing non-regular file %q", name)
	}
	if fi.Size() > limit {
		return "", fmt.Errorf("git metadata file %q exceeds %d bytes", name, limit)
	}
	f, err := root.Open(name)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()

	b, err := io.ReadAll(io.LimitReader(f, limit))
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func parseGitConfigRemotes(commonDir string) (map[string]string, error) {
	root, err := os.OpenRoot(commonDir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()

	fi, err := root.Lstat("config")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]string{}, nil
		}
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, errors.New("refusing non-regular git config")
	}
	if fi.Size() > maxGitConfigFileBytes {
		return nil, fmt.Errorf("git config exceeds %d bytes", maxGitConfigFileBytes)
	}
	f, err := root.Open("config")
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	data, err := io.ReadAll(io.LimitReader(f, maxGitConfigFileBytes))
	if err != nil {
		return nil, err
	}
	return guards.ParseGitConfigRemotes(data)
}
