package e2e_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

var (
	aideBin  string
	probeBin string
	repoRoot string
)

const probeMainSrc = `package main

import (
	"fmt"
	"net"
	"os"
	"syscall"
	"time"
)

func main() {
	if len(os.Args) < 2 {
		os.Exit(2)
	}
	switch os.Args[1] {
	case "sock":
		if len(os.Args) < 3 {
			os.Exit(2)
		}
		conn, err := net.DialTimeout("unix", os.Args[2], 2*time.Second)
		if err != nil {
			os.Exit(1)
		}
		_ = conn.Close()
	case "fds":
		for fd := 3; fd <= 12; fd++ {
			_, _, errno := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_GETFD, 0)
			if errno == 0 {
				fmt.Printf("FD_OPEN=%d\n", fd)
			}
		}
	default:
		os.Exit(2)
	}
}
`

func TestMain(m *testing.M) {
	os.Exit(runTests(m))
}

func runTests(m *testing.M) int {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		fmt.Fprintf(os.Stderr, "e2e setup: resolve repo root: %v\n", err)
		return 1
	}
	repoRoot = root

	tmpDir, err := os.MkdirTemp("", "aide-e2e-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "e2e setup: create temp dir: %v\n", err)
		return 1
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	probeSrcDir := filepath.Join(tmpDir, "probe")
	if err := os.MkdirAll(probeSrcDir, 0o700); err != nil {
		fmt.Fprintf(os.Stderr, "e2e setup: mkdir probe dir: %v\n", err)
		return 1
	}
	if err := os.WriteFile(filepath.Join(probeSrcDir, "main.go"), []byte(probeMainSrc), 0o600); err != nil {
		fmt.Fprintf(os.Stderr, "e2e setup: write probe main.go: %v\n", err)
		return 1
	}
	builtProbe := filepath.Join(tmpDir, "e2eprobe")
	probeCmd := exec.Command("go", "build", "-o", builtProbe, filepath.Join(probeSrcDir, "main.go"))
	probeCmd.Dir = repoRoot
	probeCmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, perr := probeCmd.CombinedOutput(); perr != nil {
		fmt.Fprintf(os.Stderr, "e2e setup: build e2eprobe failed: %v\n%s\n", perr, string(out))
		return 1
	}
	probeBin = builtProbe

	if envBin := os.Getenv("AIDE_E2E_BIN"); envBin != "" {
		absBin, absErr := filepath.Abs(envBin)
		if absErr != nil {
			fmt.Fprintf(os.Stderr, "e2e setup: resolve AIDE_E2E_BIN %q: %v\n", envBin, absErr)
			return 1
		}
		if info, statErr := os.Stat(absBin); statErr != nil || info.IsDir() {
			fmt.Fprintf(os.Stderr, "e2e setup: AIDE_E2E_BIN %q invalid: %v\n", absBin, statErr)
			return 1
		}
		aideBin = absBin
		return m.Run()
	}

	builtBin := filepath.Join(tmpDir, "aide")
	cmd := exec.Command("go", "build", "-o", builtBin, "./cmd/aide")
	cmd.Dir = repoRoot
	cmd.Env = cgoBuildEnv(os.Environ())
	out, buildErr := cmd.CombinedOutput()
	if buildErr != nil {
		fmt.Fprintf(os.Stderr, "e2e setup: go build ./cmd/aide failed: %v\n%s\n", buildErr, string(out))
		return 1
	}

	aideBin = builtBin
	return m.Run()
}

// cgoBuildEnv ensures CGO_ENABLED=1 and libghostty-vt pkg-config resolution
// from ../../.cache/libghostty-vt/<goos>-<goarch> are populated whenever
// CGO_LDFLAGS is empty, without injecting global CGO_LDFLAGS that can break
// -race linking on linux/arm64.
func cgoBuildEnv(base []string) []string {
	envMap := make(map[string]string, len(base)+6)
	var order []string
	set := func(k, v string) {
		if _, exists := envMap[k]; !exists {
			order = append(order, k)
		}
		envMap[k] = v
	}
	for _, kv := range base {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		set(k, v)
	}

	if envMap["CGO_LDFLAGS"] == "" {
		prefix := envMap["LIBGHOSTTY_PREFIX"]
		if prefix == "" {
			prefix = filepath.Join(repoRoot, ".cache", "libghostty-vt", runtime.GOOS+"-"+runtime.GOARCH)
		}
		pcDir := filepath.Join(prefix, "lib", "pkgconfig")
		set("CGO_ENABLED", "1")
		if _, err := exec.LookPath("pkg-config"); err == nil {
			prependPath := func(key string) {
				cur := envMap[key]
				switch {
				case cur == "":
					set(key, pcDir)
				case cur != pcDir && !strings.HasPrefix(cur, pcDir+":"):
					set(key, pcDir+":"+cur)
				}
			}
			prependPath("PKG_CONFIG_PATH")
			prependPath("PKG_CONFIG_PATH_FOR_TARGET")
		} else {
			set("LIBGHOSTTY_PREFIX", prefix)
			set("PKG_CONFIG", filepath.Join(repoRoot, "scripts", "pkg-config-libghostty.sh"))
		}
		if runtime.GOOS == "darwin" && envMap["IN_NIX_SHELL"] == "" && envMap["SDKROOT"] == "" {
			if _, err := os.Stat("/usr/bin/clang"); err == nil {
				set("CC", "/usr/bin/clang")
			}
		}
	}

	out := make([]string, 0, len(order))
	for _, k := range order {
		out = append(out, k+"="+envMap[k])
	}
	return out
}
