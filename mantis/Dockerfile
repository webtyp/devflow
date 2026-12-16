FROM python:3.12-slim

ARG GO_VERSION=1.24.0
ARG MANTIS_REF=main

RUN apt-get update && apt-get install -y --no-install-recommends \
    ca-certificates \
    curl \
    git \
    && rm -rf /var/lib/apt/lists/*

RUN curl -fsSL "https://go.dev/dl/go${GO_VERSION}.linux-amd64.tar.gz" | tar -C /usr/local -xzf -
ENV PATH="/usr/local/go/bin:${PATH}"

RUN git clone --depth 1 --branch "${MANTIS_REF}" https://github.com/google/mantis.git /opt/mantis \
    && pip install --no-cache-dir -r /opt/mantis/requirements.txt || true

RUN useradd --create-home --shell /bin/bash mantis \
    && mkdir -p /workspace /reports \
    && chown -R mantis:mantis /opt/mantis /reports

USER mantis
WORKDIR /workspace

# Copy the read-only /workspace into /tmp/audit at runtime so the host tree is never modified.
ENTRYPOINT ["/bin/bash", "-c", "rm -rf /tmp/audit && cp -a /workspace /tmp/audit && cd /tmp/audit && exec \"$@\"", "--"]
CMD ["python3", "-m", "mantis"]
