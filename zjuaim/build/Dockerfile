# Runtime image for the ZJUAIM AxonHub build.
# The official rc.6 image supplies the base (alpine, axonhub user, /app
# entrypoint); the binary built from this source tree embeds the frontend.
FROM looplj/axonhub:v1.0.0-rc.6
COPY --chown=65532:65532 axonhub /app/axonhub
