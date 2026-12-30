FROM ubuntu:24.04 AS default

ARG TARGETARCH
ARG USE_CN_MIRROR=false

RUN set -eux; \
    if [ "${USE_CN_MIRROR}" = "true" ]; then \
      apt-get update; \
      apt-get install -y --no-install-recommends ca-certificates; \
      sed -i -E \
        -e "s#https?://(archive|security)\\.ubuntu\\.com/ubuntu/?#https://mirrors.tuna.tsinghua.edu.cn/ubuntu/#g" \
        -e "s#https?://ports\\.ubuntu\\.com/ubuntu-ports/?#https://mirrors.tuna.tsinghua.edu.cn/ubuntu-ports/#g" \
        /etc/apt/sources.list.d/ubuntu.sources; \
    fi; \
    apt-get update; \
    apt-get install -y --no-install-recommends \
      python3 \
      python3-pip \
      python3-venv \
      curl \
      wget \
      git \
      ca-certificates \
      jq \
      ripgrep \
      fd-find \
      tree \
      file \
      less \
      unzip \
      zip \
      procps \
      sqlite3; \
    rm -rf /var/lib/apt/lists/*

RUN set -eux; \
    if [ "${USE_CN_MIRROR}" = "true" ]; then \
      printf '[global]\nindex-url = %s\n' 'https://pypi.tuna.tsinghua.edu.cn/simple' > /etc/pip.conf; \
    fi; \
    ln -sf /usr/bin/python3 /usr/local/bin/python; \
    python3 -m pip install --no-cache-dir --break-system-packages \
      python-docx \
      pypdf \
      openpyxl \
      Pillow

RUN set -eux; \
    curl -fsSL https://deb.nodesource.com/setup_24.x | bash -; \
    apt-get install -y --no-install-recommends nodejs; \
    corepack enable; \
    rm -rf /var/lib/apt/lists/*

RUN set -eux; \
    arch="${TARGETARCH:-$(dpkg --print-architecture)}"; \
    case "${arch}" in \
      amd64) agent_browser_url="https://github.com/vercel-labs/agent-browser/releases/download/v0.24.1/agent-browser-linux-x64" ;; \
      arm64) agent_browser_url="https://github.com/vercel-labs/agent-browser/releases/download/v0.24.1/agent-browser-linux-arm64" ;; \
      *) echo "unsupported TARGETARCH: ${arch}" >&2; exit 1 ;; \
    esac; \
    curl -fsSL "${agent_browser_url}" -o /usr/local/bin/agent-browser; \
    chmod 755 /usr/local/bin/agent-browser

RUN bash -o pipefail -c 'curl -fsSL https://pkg.lightpanda.io/install.sh | bash'

WORKDIR /tmp

ENV PIP_BREAK_SYSTEM_PACKAGES=1 \
    PIP_ROOT_USER_ACTION=ignore \
    AGENT_BROWSER_ENGINE=lightpanda

FROM default AS lobehub

RUN set -eux; \
    apt-get update; \
    apt-get install -y --no-install-recommends \
      bash \
      gh \
      build-essential \
      ffmpeg \
      fonts-noto-cjk \
      fonts-noto-color-emoji \
      libreoffice \
      pandoc \
      poppler-utils; \
    rm -rf /var/lib/apt/lists/*

RUN set -eux; \
    python3 -m pip install --no-cache-dir --break-system-packages \
      aiofiles \
      anyio \
      fastapi \
      matplotlib \
      numpy \
      opencv-python-headless \
      pandas \
      plotly \
      pydantic \
      python-dotenv \
      PyPDF2 \
      pytest \
      reportlab \
      scipy \
      scikit-learn \
      toml \
      uvicorn \
      xlrd \
      pyyaml

RUN set -eux; \
    npm install -g \
      @anthropic-ai/claude-code \
      @lobehub/cli \
      @openai/codex \
      @earendil-works/pi-coding-agent \
      tsx \
      @marp-team/marp-cli; \
    rm -rf /root/.npm

RUN set -eux; \
    BUN_INSTALL=/usr/local/bun bash -o pipefail -c 'curl -fsSL https://bun.sh/install | bash'; \
    ln -sf /usr/local/bun/bin/bun /usr/local/bin/bun; \
    ln -sf /usr/local/bun/bin/bunx /usr/local/bin/bunx
