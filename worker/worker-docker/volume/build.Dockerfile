FROM debian:bookworm-slim AS build
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl autoconf automake build-essential pkg-config libtool libcurl4-openssl-dev libexpat1-dev libssl-dev zlib1g-dev libzstd-dev libfuse3-dev nbdkit-plugin-dev
RUN apt-get install -y --no-install-recommends nbdkit nbd-client
WORKDIR /src
RUN curl -fsSL https://codeload.github.com/archiecobbs/s3backer/tar.gz/76bab1493018e3388bf4da7ec714adb02ddd1d74 | tar xz --strip-components=1 && mkdir -p m4 && autoreconf -iv && ./configure --enable-nbd && make -j4 && make install && cp "$(find /usr/lib -name nbdkit-s3backer-plugin.so -print -quit)" /plugin.so
FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates nbdkit nbd-client e2fsprogs libcurl4 libexpat1 libfuse3-3 && rm -rf /var/lib/apt/lists/*
COPY --from=build /plugin.so /plugin.so
RUN mv /plugin.so "$(nbdkit --dump-config | sed -n 's/^plugindir=//p')/nbdkit-s3backer-plugin.so"
RUN set -eu; mkdir -p /bundle/bin /bundle/lib /bundle/licenses; \
    plugin="$(nbdkit --dump-config | sed -n 's/^plugindir=//p')/nbdkit-s3backer-plugin.so"; \
    for name in nbdkit nbd-client mke2fs wipefs; do cp -L "$(command -v "$name")" "/bundle/bin/$name"; done; \
    cp "$plugin" /bundle/lib/plugin.so; \
    for file in /bundle/bin/* "$plugin"; do ldd "$file"; done | awk '/=> \// {print $3} /^[[:space:]]*\// {print $1}' | sort -u | while read -r lib; do cp -L "$lib" /bundle/lib/; done; \
    cp -L /usr/lib/*/libgcc_s.so.1 /bundle/lib/; mv /bundle/lib/ld-linux* /bundle/loader; cp /etc/mke2fs.conf /bundle/; \
    for license in /usr/share/doc/*/copyright; do cp -L "$license" "/bundle/licenses/$(basename "$(dirname "$license")")"; done
COPY --from=build /src/COPYING /bundle/licenses/s3backer
RUN tar -C /bundle --sort=name --mtime=@0 --owner=0 --group=0 -czf /runtime.tar.gz .
FROM scratch AS artifact
COPY --from=1 /runtime.tar.gz /
