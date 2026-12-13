FROM ghcr.io/astral-sh/uv:0.12.5@sha256:e85be844203885286c60ffad8a858d48afb6c5a5c237ca0e67f12e74b8f174b1 AS uv
FROM python:3.14-slim-bookworm@sha256:b295aff0442bf828c71e01c8e6f4eab2076635fd84acc31099132efda6baffb7 AS python

FROM python AS build
COPY --from=uv /uv /usr/local/bin/uv
USER 10001:10001
ENV HOME=/tmp
WORKDIR /opt/minsh
COPY --chmod=0444 pyproject.toml uv.lock README.md LICENSE NOTICE ./

FROM build AS wheel
RUN uv sync --locked --no-dev --no-install-project --no-cache --no-python-downloads
COPY --chmod=0444 minsh_server-*.whl ./
RUN uv pip install --offline --no-deps minsh_server-*.whl && uv pip check

FROM build AS source
COPY --chown=10001:10001 src/minsh_server/ src/minsh_server/
RUN uv sync --locked --no-dev --no-editable --no-cache --no-python-downloads

FROM python AS runtime
LABEL org.opencontainers.image.title="MINSH Server"
LABEL org.opencontainers.image.licenses="Apache-2.0"
COPY --chmod=0444 LICENSE NOTICE /usr/share/doc/minsh/
USER 10001:10001
ENV PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1 \
    MINSH_HOST=0.0.0.0 MINSH_PORT=3600 MINSH_DB=/var/lib/minsh/minsh.db
WORKDIR /var/lib/minsh
RUN chmod 0700 .
EXPOSE 3600
HEALTHCHECK --interval=30s --timeout=5s --start-period=15s --retries=3 \
    CMD python -c "import os, urllib.request; urllib.request.urlopen('http://127.0.0.1:' + os.environ['MINSH_PORT'] + '/health', timeout=3)"
ENTRYPOINT ["/opt/minsh/.venv/bin/minsh-server"]
CMD ["start"]

FROM runtime AS release
COPY --from=wheel /opt/minsh/.venv /opt/minsh/.venv
COPY --chmod=0444 deploy/check-upgrade.py /opt/minsh/check-upgrade.py

FROM runtime AS development
COPY --from=source /opt/minsh/.venv /opt/minsh/.venv
