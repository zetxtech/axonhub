# fp-dubias: scores LLM number-fingerprint challenges with the Dubias SDK
# (lmfpd-sdk@0.3.0, MIT — Ikaleio/dubias) and a pinned reference bank.
#
# The bank is fetched at build time from the upstream commit this deployment was
# built against and verified against the recorded sha256, so the image is
# reproducible and a later upstream update cannot silently change the scoring
# baseline.
FROM node:22-bookworm-slim

ARG DUBIAS_REF=320d03d900013e54df2d39190b19905805935c03
ARG BANK_SHA256=866ae73584299f1a443399d70ca410a9c3590057a14ee642aa1625f0ae15ed89
ARG DETECTOR_SHA256=a209ffa4f8b88620c884bbb3ae4494308b2a81d95996672f034413cb759ebf0f

WORKDIR /app

RUN apt-get update \
    && apt-get install -y --no-install-recommends curl ca-certificates \
    && rm -rf /var/lib/apt/lists/*

COPY package.json ./
RUN npm install --registry=https://registry.npmmirror.com --no-audit --no-fund

RUN set -eux; \
    base="https://raw.githubusercontent.com/Ikaleio/dubias/${DUBIAS_REF}/data"; \
    mkdir -p /app/data; \
    curl -fsSL "$base/unified_bank.json" -o /app/data/unified_bank.json; \
    curl -fsSL "$base/shared_detector.bin" -o /app/data/shared_detector.bin; \
    echo "${BANK_SHA256}  /app/data/unified_bank.json" | sha256sum -c -; \
    echo "${DETECTOR_SHA256}  /app/data/shared_detector.bin" | sha256sum -c -

COPY server.mjs ./

ENV DATA_DIR=/data
RUN mkdir -p /data && cp /app/data/unified_bank.json /app/data/shared_detector.bin /data/

EXPOSE 4700

CMD ["node", "server.mjs"]
