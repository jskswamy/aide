FROM golang:1.26-bookworm

RUN apt-get update && apt-get install -y --no-install-recommends \
    bubblewrap \
    git \
    age \
    make \
    curl \
    jq \
    pkg-config \
    xz-utils \
    ca-certificates \
    && rm -rf /var/lib/apt/lists/*

# Install Zig 0.17.1 (required by Ghostty libghostty-vt)
ARG ZIG_VERSION=0.17.1
RUN arch="$(dpkg --print-architecture)" && \
    case "${arch}" in \
      amd64) zig_arch="x86_64" ;; \
      arm64) zig_arch="aarch64" ;; \
      *) echo "unsupported arch: ${arch}" >&2; exit 1 ;; \
    esac && \
    curl -sSfL "https://ziglang.org/download/${ZIG_VERSION}/zig-${zig_arch}-linux-${ZIG_VERSION}.tar.xz" -o /tmp/zig.tar.xz && \
    mkdir -p /usr/local/zig && \
    tar -xf /tmp/zig.tar.xz -C /usr/local/zig --strip-components=1 && \
    ln -sf /usr/local/zig/zig /usr/local/bin/zig && \
    rm -f /tmp/zig.tar.xz

# Install sops
ARG SOPS_VERSION=3.9.4
RUN curl -Lo /usr/local/bin/sops \
    "https://github.com/getsops/sops/releases/download/v${SOPS_VERSION}/sops-v${SOPS_VERSION}.linux.$(dpkg --print-architecture)" \
    && chmod +x /usr/local/bin/sops

# Install golangci-lint
ARG GOLANGCI_LINT_VERSION=2.12.2
RUN curl -sSfL https://raw.githubusercontent.com/golangci/golangci-lint/HEAD/install.sh | \
    sh -s -- -b /usr/local/bin v${GOLANGCI_LINT_VERSION}

# Verify tools
RUN go version && zig version && pkg-config --version && git version && \
    age --version && sops --version && bwrap --version && golangci-lint --version

WORKDIR /workspace
