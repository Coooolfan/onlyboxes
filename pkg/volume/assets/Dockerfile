FROM debian:bookworm-slim AS build
RUN apt-get update && apt-get install -y --no-install-recommends \
    ca-certificates curl autoconf automake build-essential pkg-config libtool \
    libcurl4-openssl-dev libexpat1-dev libssl-dev zlib1g-dev libzstd-dev libfuse3-dev \
    nbdkit-plugin-dev nbdkit nbd-client
WORKDIR /src
RUN curl -fsSL https://codeload.github.com/archiecobbs/s3backer/tar.gz/76bab1493018e3388bf4da7ec714adb02ddd1d74 | tar xz --strip-components=1 \
    && mkdir -p m4 \
    && autoreconf -iv \
    && LDFLAGS="-Wl,--as-needed" ./configure --enable-nbd \
    && make -j4 \
    && make install \
    && plugin="$(find /usr/lib -name nbdkit-s3backer-plugin.so -print -quit)" \
    && strip --strip-unneeded "$plugin" \
    && cp "$plugin" /plugin.so

FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends \
    ca-certificates nbdkit nbd-client e2fsprogs libcurl4 libexpat1 libfuse3-3 \
    && rm -rf /var/lib/apt/lists/*
COPY --from=build /plugin.so /plugin.so
RUN set -eu; \
    mkdir -p /bundle/bin /bundle/lib /bundle/licenses; \
    cp /plugin.so /bundle/lib/plugin.so; \
    srcs=""; \
    for name in nbdkit nbd-client mke2fs; do \
        bin="$(command -v "$name")"; \
        cp -L "$bin" "/bundle/bin/$name"; \
        srcs="$srcs $bin"; \
    done; \
    libs="$(for file in /bundle/bin/* /bundle/lib/plugin.so; do ldd "$file"; done | awk '/=> \// {print $3} /^[[:space:]]*\// {print $1}' | sort -u)"; \
    for lib in $libs /usr/lib/*/libgcc_s.so.1; do \
        cp -L "$lib" /bundle/lib/; \
        srcs="$srcs $lib"; \
    done; \
    for src in $srcs /etc/mke2fs.conf; do \
        real="$(realpath "$src")"; \
        pkg="$(dpkg-query -S "$real" "$src" 2>/dev/null | head -n1 | cut -d: -f1)"; \
        if [ -n "$pkg" ] && [ -f "/usr/share/doc/$pkg/copyright" ]; then \
            cp -L "/usr/share/doc/$pkg/copyright" "/bundle/licenses/$pkg"; \
        fi; \
    done; \
    mv /bundle/lib/ld-linux* /bundle/loader; \
    cp /etc/mke2fs.conf /bundle/; \
    env -i /bundle/loader --library-path /bundle/lib /bundle/bin/nbdkit --dump-plugin /bundle/lib/plugin.so >/dev/null; \
    env -i /bundle/loader --library-path /bundle/lib /bundle/bin/mke2fs -V >/dev/null 2>&1
COPY --from=build /src/COPYING /bundle/licenses/s3backer
RUN tar -C /bundle --sort=name --mtime=@0 --owner=0 --group=0 -czf /runtime.tar.gz .

FROM scratch AS artifact
COPY --from=1 /runtime.tar.gz /
