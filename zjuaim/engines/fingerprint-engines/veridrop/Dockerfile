# fp-veridrop: self-hosted mintpopai/mintpop-veridrop (AGPL-3.0) behind traefik
# at /fp-veridrop.
#
# The upstream project publishes no image and no Dockerfile, so the source is
# fetched at build time from the pinned commit this deployment runs. The
# corresponding source for the served version is that upstream commit plus this
# Dockerfile; see ../../NOTICE.md.
FROM python:3.12-slim

ARG VERIDROP_REF=dca32815b7edd02bb347dfea51c35218fd88f604
ARG PIP_INDEX=https://pypi.tuna.tsinghua.edu.cn/simple

RUN set -eux; \
    apt-get update; \
    apt-get install -y --no-install-recommends git ca-certificates; \
    rm -rf /var/lib/apt/lists/*; \
    git clone --quiet https://github.com/mintpopai/mintpop-veridrop /src; \
    git -C /src checkout --quiet --detach "${VERIDROP_REF}"; \
    rm -rf /src/.git

WORKDIR /src

RUN pip install --no-cache-dir -i "${PIP_INDEX}" '.[web]'

ENV VERIDROP_JOBS_DIR=/app/jobs
RUN mkdir -p /app/jobs

EXPOSE 4701

# python -m keeps the working directory on sys.path so the web package resolves.
COPY axonhub_bridge.py test_axonhub_bridge.py /src/
RUN python test_axonhub_bridge.py && rm test_axonhub_bridge.py
CMD ["python", "-m", "uvicorn", "axonhub_bridge:app", "--host", "0.0.0.0", "--port", "4701"]
