{
  description = "aide — Launchpad, chat-first config, and OS sandbox for coding agents";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
    flake-utils.url = "github:numtide/flake-utils";
    zig-overlay = {
      url = "github:mitchellh/zig-overlay";
      inputs.nixpkgs.follows = "nixpkgs";
    };
  };

  outputs =
    {
      self,
      nixpkgs,
      flake-utils,
      zig-overlay,
    }:
    flake-utils.lib.eachDefaultSystem (
      system:
      let
        pkgs = nixpkgs.legacyPackages.${system};
        zig = zig-overlay.packages.${system}."0.17.1";
        go = pkgs.go_1_26;

        ghosttyCommit = "74d1983f27eb004ef442c8353bd703eba19c93b6";

        ghosttySrc = pkgs.fetchzip {
          url = "https://github.com/ghostty-org/ghostty/archive/${ghosttyCommit}.tar.gz";
          hash = "sha256-smZll0j8/nWzkmQSrLClN1U9v82UNx+8/fUZ+8TE6tw=";
        };

        zigDepPackages = [
          {
            name = "aro";
            src = pkgs.fetchzip {
              url = "https://deps.files.ghostty.org/aro-d0c8c4d9c55daa7ef6e40cf0f630a5b5e900989b.tar.gz";
              hash = "sha256-hGxCOwFcqc+1V55j/4rmvMlwvISRHFwA5eK5CHrLaA8=";
            };
          }
          {
            name = "highway";
            src = pkgs.fetchzip {
              url = "https://deps.files.ghostty.org/highway-66486a10623fa0d72fe91260f96c892e41aceb06.tar.gz";
              hash = "sha256-1xn+WAxeQyrz9KA3y4EOCr5Z94mom7J5TNdippPe2Sw=";
            };
          }
          {
            name = "translate_c";
            src = pkgs.fetchzip {
              url = "https://deps.files.ghostty.org/translate_c-02ff0c523fb92a38939b04d0145c4a9602a74d56.tar.gz";
              hash = "sha256-13iPyWXUhBQXhF7AKbzKwrVdIrDQrMBNL8OfMyFdde0=";
            };
          }
          {
            name = "uucode";
            src = pkgs.fetchzip {
              url = "https://deps.files.ghostty.org/uucode-1fb73433bba5d93366c57f23ff2e9d7939746500.tar.gz";
              hash = "sha256-fZTYVFN0N10R0Ty+3tpMkTLqEBq4tTpkBK6G1m6VgmY=";
            };
          }
          {
            name = "wuffs";
            src = pkgs.fetchzip {
              url = "https://deps.files.ghostty.org/wuffs-7411f488fe2e2c205c3d3b3d28638b7356522930.tar.gz";
              hash = "sha256-sOuwt3R6xG7oqXaA66QGUjFHrEjGnTXjwYs6rSRb+7I=";
            };
          }
        ];

        zigDeps = pkgs.runCommand "ghostty-lib-vt-deps" {
          nativeBuildInputs = [ zig ];
        } ''
          export ZIG_GLOBAL_CACHE_DIR="$TMPDIR/zig-cache"
          mkdir -p "$out"
          ${pkgs.lib.concatMapStringsSep "\n" (pkg: ''
            hash=$(zig fetch "${pkg.src}")
            ln -s "${pkg.src}" "$out/$hash"
          '') zigDepPackages}
        '';

        zigTarget =
          {
            "x86_64-linux" = "x86_64-linux-musl";
            "aarch64-linux" = "aarch64-linux-musl";
          }
          .${system} or null;

        libghostty-vt = pkgs.stdenv.mkDerivation {
          pname = "libghostty-vt";
          version = "1.0.2-dev+${builtins.substring 0 7 ghosttyCommit}";
          src = ghosttySrc;

          nativeBuildInputs = [ zig ];
          dontConfigure = true;

          buildPhase = ''
            runHook preBuild
            (
              export ZIG_GLOBAL_CACHE_DIR="$TMPDIR/zig-cache"
              export ZIG_LOCAL_CACHE_DIR="$TMPDIR/zig-local-cache"
              ${pkgs.lib.optionalString pkgs.stdenv.hostPlatform.isDarwin ''
                unset SDKROOT DEVELOPER_DIR
                export PATH="/usr/bin:$PATH"
              ''}
              zig build \
                --system ${zigDeps} \
                -Dcpu=baseline \
                -Doptimize=ReleaseFast \
                -Demit-lib-vt=true \
                -Demit-xcframework=false${pkgs.lib.optionalString (zigTarget != null) " \\\n                -Dtarget=${zigTarget}"} \
                --prefix "$out"
            )
            runHook postBuild
          '';

          installPhase = ''
            runHook preInstall
            test -f "$out/lib/libghostty-vt.a"
            test -f "$out/include/ghostty/vt.h"
            test -f "$out/lib/pkgconfig/libghostty-vt-static.pc"
            runHook postInstall
          '';
        };

        ciBuildInputs = [
          go
          libghostty-vt
          pkgs.pkg-config
          pkgs.gnumake
          pkgs.golangci-lint
          pkgs.gosec
          pkgs.govulncheck
          pkgs.gitleaks
          pkgs.yq-go
          pkgs.pre-commit
        ];

        ciShellHook = ''
          # Export GOROOT so Go works outside the devshell (e.g. Claude Code sandbox)
          export GOROOT="${go}/share/go"
          export CGO_ENABLED=1
          export LIBGHOSTTY_PREFIX="${libghostty-vt}"
          export PKG_CONFIG_PATH="${libghostty-vt}/lib/pkgconfig''${PKG_CONFIG_PATH:+:$PKG_CONFIG_PATH}"
          export PKG_CONFIG_PATH_FOR_TARGET="${libghostty-vt}/lib/pkgconfig''${PKG_CONFIG_PATH_FOR_TARGET:+:$PKG_CONFIG_PATH_FOR_TARGET}"
          # Use project-local GOBIN so Go-installed tools match the devshell Go version
          export GOBIN="$PWD/.gobin"
          export PATH="$GOBIN:$PATH"
        '';
      in
      {
        packages = {
          inherit libghostty-vt;
          default = pkgs.buildGoModule.override { inherit go; } {
            pname = "aide";
            version = self.shortRev or self.dirtyShortRev or "dev";
            src = self;
            subPackages = [ "cmd/aide" ];
            vendorHash = "sha256-xDa79Aae47RSlG8Mwb5+POj7PIJpCaQaHxPuzFSegjo=";

            nativeBuildInputs = [ pkgs.pkg-config ];
            buildInputs = [ libghostty-vt ];
            env.CGO_ENABLED = "1";

            # ponytail: tests run via CI/pre-commit; skipping here avoids pulling
            # git+perl+python3 into the build closure just for two git-shelling tests.
            doCheck = false;

            ldflags = [
              "-s"
              "-w"
              "-X main.version=${self.shortRev or self.dirtyShortRev or "dev"}"
              "-X main.commit=${self.shortRev or self.dirtyShortRev or "none"}"
            ];

            meta = {
              description = "aide — Launchpad, chat-first config, and OS sandbox for coding agents";
              homepage = "https://getaide.dev/";
              mainProgram = "aide";
            };
          };
        };

        # Hugo only, so the website workflow does not build Go or Zig.
        devShells.site = pkgs.mkShell { buildInputs = [ pkgs.hugo ]; };

        # Shared Go, CGo, lint, and security toolchain used by both CI and local dev.
        # libghostty-vt is built once by Nix and exposed via LIBGHOSTTY_PREFIX and
        # PKG_CONFIG_PATH so Make targets reuse the Nix store artifact directly.
        devShells.ci = pkgs.mkShell {
          buildInputs = ciBuildInputs;
          shellHook = ciShellHook;
        };

        devShells.default = pkgs.mkShell {
          buildInputs = ciBuildInputs ++ [
            zig
            pkgs.hugo
          ];

          shellHook =
            ciShellHook
            + ''
              # Install all git hook stages declared in .pre-commit-config.yaml
              # (including Beads lifecycle hooks).
              if [ -z "''${CI:-}" ] && [ -f .pre-commit-config.yaml ]; then
                git config --local --unset core.hooksPath 2>/dev/null || true
                _sentinel=".git/hooks/.pre-commit-installed-v2"
                if [ ! -f "$_sentinel" ]; then
                  pre-commit install -q 2>/dev/null && \
                  touch "$_sentinel" 2>/dev/null || true
                fi
              fi

              if [ -z "''${CI:-}" ] && [ -t 1 ]; then
                echo "aide dev environment ready (Go $(go version | awk '{print $3}' | sed 's/go//'), Zig $(zig version))"
              fi
            '';
        };
      }
    );
}
