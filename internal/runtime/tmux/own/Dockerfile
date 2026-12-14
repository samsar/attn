# attn's own tmux for Linux, as make tmux-linux builds it: one static
# executable from pinned sources, the same bytes every time. It holds no
# code under the GPL: LLVM's compiler, linker and runtime take the place of
# GCC's. The recipe fails where something else gets in.
FROM alpine:3.22@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f AS build
SHELL ["/bin/sh", "-euo", "pipefail", "-c"]
# Pinned too, as the compiler and musl decide the bytes. Alpine keeps only
# the newest build of each, so once it has another this fails, naming it.
RUN apk add --no-cache \
	clang20=20.1.8-r0 lld20=20.1.8-r0 llvm20=20.1.8-r0 compiler-rt=20.1.8-r0 \
	musl=1.2.5-r13 musl-dev=1.2.5-r13 \
	ncurses=6.5_p20250503-r0 \
	make pkgconf curl
WORKDIR /src
ENV SOURCE_DATE_EPOCH=0 LC_ALL=C PREFIX=/opt/own PKG_CONFIG_PATH=/opt/own/lib/pkgconfig \
	CC="clang-20 --rtlib=compiler-rt --unwindlib=none" AR=llvm-ar RANLIB=llvm-ranlib \
	CFLAGS="-Os -fPIE -ffunction-sections -fdata-sections -fstack-protector-strong -ffile-prefix-map=/src=." \
	LDFLAGS="-fuse-ld=lld -static-pie -Wl,--gc-sections,--build-id=none,-z,relro,-z,now"

# The sources, by the SHA-256 Homebrew publishes for each.
RUN get() { curl -fsSL --retry 3 -o "$1.tar.gz" "$2"; echo "$3  $1.tar.gz" | sha256sum -c -; mkdir "$1"; tar xzf "$1.tar.gz" -C "$1" --strip-components 1; }; \
	get tmux https://github.com/tmux/tmux/releases/download/3.8a/tmux-3.8a.tar.gz fabf29af2d69e2760f3d07aed912f281907290a25ec4459e31e4b8cff154d0c9; \
	get libevent https://github.com/libevent/libevent/releases/download/release-2.1.13-stable/libevent-2.1.13-stable.tar.gz f7e9383b8c0baa81b687e5b5eecc01beefaf1b19b64151d95ed61647fe7a315c; \
	get ncurses https://invisible-mirror.net/archives/ncurses/ncurses-6.6.tar.gz 355b4cbbed880b0381a04c46617b7656e362585d52e9cf84a67e2009b749ff11; \
	get utf8proc https://github.com/JuliaStrings/utf8proc/archive/refs/tags/v2.12.0.tar.gz f564011d38b2888d583d510b08e69ffa15aa117155db1b9b49ef1dfe1fa25111

RUN cd libevent; \
	./configure --prefix=$PREFIX --disable-shared --enable-static --disable-openssl --disable-mbedtls --disable-samples --disable-libevent-regress \
		--disable-thread-support --disable-debug-mode; \
	make -j"$(nproc)"; make install

# Wide characters, the entries of the usual terminals built in, for a host
# with no terminfo database, and the places Linux systems keep theirs.
RUN cd ncurses; \
	./configure --prefix=$PREFIX --without-shared --without-debug --without-ada --without-cxx --without-cxx-binding --without-manpages --without-progs --without-tests \
		--enable-widec --enable-pc-files --with-pkg-config-libdir=$PREFIX/lib/pkgconfig --disable-db-install \
		--with-default-terminfo-dir=/usr/share/terminfo --with-terminfo-dirs=/etc/terminfo:/lib/terminfo:/usr/share/terminfo:/usr/lib/terminfo \
		--with-fallbacks=xterm-256color,xterm,tmux-256color,tmux,screen-256color,screen,linux,vt100; \
	make -j"$(nproc)"; make install

RUN cd utf8proc; \
	make libutf8proc.a libutf8proc.pc prefix=$PREFIX; \
	install -m 644 libutf8proc.a $PREFIX/lib/; install -m 644 utf8proc.h $PREFIX/include/; install -m 644 libutf8proc.pc $PREFIX/lib/pkgconfig/

# YACC=false: the release holds tmux's parser ready made, by Berkeley yacc.
RUN cd tmux; \
	YACC=false ./configure --prefix=/usr --enable-static --enable-utf8proc CPPFLAGS="-I$PREFIX/include -I$PREFIX/include/ncursesw" LDFLAGS="$LDFLAGS -L$PREFIX/lib -Wl,-Map=/tmp/map"; \
	make -j"$(nproc)"; \
	llvm-strip -o /tmux tmux; /tmux -V

# What is linked in: tmux's own files, the three libraries, musl and LLVM's
# runtime, and of none of their sources one that names the GNU licences.
RUN refuse() { if grep "$@"; then echo "that isn't expected in attn's own tmux" >&2; exit 1; fi; }; \
	sed -nE 's/^.* ([^ ]+\.[ao])(\([^)]*\))?:\(.*$/\1/p' /tmp/map | sort -u > /tmp/linked; \
	grep ^/ /tmp/linked; \
	grep ^/ /tmp/linked | refuse -vxE "/usr/lib/(libc\.a|(rcrt1|crti|crtn)\.o)|$PREFIX/lib/lib(ncursesw|event_core|utf8proc)\.a|/usr/lib/llvm20/lib/clang/20/lib/.*clang_rt\.(builtins|crtbegin|crtend)-.*"; \
	(cd tmux; grep -v ^/ /tmp/linked | sed 's/o$/c/' | xargs ls; ls *.h compat/*.h) > /tmp/sources; test "$(wc -l < /tmp/sources)" -gt 150; \
	(cd tmux; xargs cat < /tmp/sources) | refuse -E 'GNU (Lesser |Library )?General Public|GPL'; \
	find ncurses/ncurses ncurses/include libevent/*.[ch] libevent/include utf8proc/*.[ch] -name '*.[ch]' -print0 | xargs -0 cat | refuse -E 'GNU (Lesser |Library )?General Public|GPL'

# The executable gzipped, as the Linux builds embed it, and its SHA-256.
ARG TARGETARCH
RUN mkdir /out; gzip -9c /tmux > /out/linux-$TARGETARCH.gz; sha256sum /tmux | cut -d' ' -f1 > /out/linux-$TARGETARCH.sha256
FROM scratch
COPY --from=build /out/ /
