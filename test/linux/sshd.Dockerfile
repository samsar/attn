# The hosts make test-ssh-linux adds over ssh: Ubuntu 24.04 with its own
# tmux (3.4, older than attn starts agents in), gzip, and an sshd that
# takes keys alone. The user dev has bash and a home holding folders of
# its own, which attn must leave as they are. No Go, no attn.
#
# plain runs sshd alone, as a container's command. agents is plain as an
# Ubuntu VM set up for agents often is: tmux 3.8, built from its release, first on
# the login PATH in /usr/local/bin, with Ubuntu's /bin/tmux 3.4 kept;
# claude on the login PATH alone, ~/.local/bin/claude naming the version's
# file as Claude's native installer does (the test mounts the fake there);
# dev's ~/.bashrc as Ubuntu's skeleton writes it, then that folder on PATH
# and a mark of its own, both past its early return, so only a login
# shell has them; and Claude's settings holding a theme alone. systemd is
# agents with systemd as init (docker run --privileged
# --cgroupns=private --tmpfs /run --tmpfs /run/lock), with lingering on
# for dev and pam_systemd out of sshd's PAM, so systemctl --user answers
# over ssh only with XDG_RUNTIME_DIR set, and there is no user D-Bus.
# exe is plain as exe.dev for the end-to-end tests: the user exe's every
# login runs a fake of exe.dev's CLI (the test mounts it at
# /opt/exe/fakeexe), and vm1, vm2 and vm3 are the homes the VMs the fake
# makes are reached as. password is plain taking a password as well, which
# the test gives dev as it runs: none is in the image.
FROM ubuntu:24.04 AS plain

RUN apt-get update \
	&& apt-get install -y --no-install-recommends openssh-server tmux gzip procps \
	&& rm -rf /var/lib/apt/lists/*

RUN useradd --create-home --shell /bin/bash dev \
	&& install -d -m 700 -o dev -g dev /home/dev/.ssh /home/dev/.config /home/dev/projects/keep \
	&& echo "a file of theirs" > /home/dev/projects/keep/notes.txt \
	&& echo "theirs = true" > /home/dev/.config/theirs.conf \
	&& chown -R dev:dev /home/dev \
	&& mkdir -p /run/sshd \
	&& ssh-keygen -A \
	&& printf '%s\n' 'PasswordAuthentication no' 'KbdInteractiveAuthentication no' 'PermitRootLogin no' \
		> /etc/ssh/sshd_config.d/attn-test.conf

EXPOSE 22
CMD ["/usr/sbin/sshd", "-D", "-e"]

FROM plain AS exe
RUN useradd --create-home --shell /bin/sh exe \
	&& useradd --create-home --shell /bin/bash vm1 \
	&& useradd --create-home --shell /bin/bash vm2 \
	&& useradd --create-home --shell /bin/bash vm3 \
	&& install -d -m 700 -o exe -g exe /home/exe/.ssh \
	&& install -d -m 700 -o vm1 -g vm1 /home/vm1/.ssh \
	&& install -d -m 700 -o vm2 -g vm2 /home/vm2/.ssh \
	&& install -d -m 700 -o vm3 -g vm3 /home/vm3/.ssh \
	&& install -d -m 755 /opt/exe \
	&& printf '%s\n' 'Match User exe' '  ForceCommand /opt/exe/fakeexe' >> /etc/ssh/sshd_config.d/attn-test.conf

FROM plain AS password
RUN sed -i 's/^PasswordAuthentication no$/PasswordAuthentication yes/' /etc/ssh/sshd_config.d/attn-test.conf \
	&& grep -qx 'PasswordAuthentication yes' /etc/ssh/sshd_config.d/attn-test.conf

FROM plain AS tmux
ARG TMUX_VERSION=3.8
ARG TMUX_SHA256=e79c699c7e949dccd0a4a125e17b8d1261e311b16979dbc8eb34542f3966d82e
RUN apt-get update \
	&& apt-get install -y --no-install-recommends build-essential pkg-config bison libevent-dev libncurses-dev curl ca-certificates \
	&& rm -rf /var/lib/apt/lists/* \
	&& curl -fsSLo /tmp/tmux.tar.gz "https://github.com/tmux/tmux/releases/download/${TMUX_VERSION}/tmux-${TMUX_VERSION}.tar.gz" \
	&& echo "${TMUX_SHA256}  /tmp/tmux.tar.gz" | sha256sum -c - \
	&& tar -xzf /tmp/tmux.tar.gz -C /tmp \
	&& cd "/tmp/tmux-${TMUX_VERSION}" \
	&& ./configure --prefix=/usr/local \
	&& make -j"$(nproc)" \
	&& make install

FROM plain AS agents
COPY --from=tmux /usr/local/bin/tmux /usr/local/bin/tmux
RUN install -d /home/dev/.local/bin /home/dev/.local/share/claude/versions /home/dev/.claude /home/dev/.e2e/hosted \
	&& ln -s /home/dev/.local/share/claude/versions/2.1.322 /home/dev/.local/bin/claude \
	&& echo "[]" > /home/dev/.e2e/agents.json \
	&& printf '%s\n' '{' '  "theme": "dark"' '}' > /home/dev/.claude/settings.json \
	&& grep -q '\*) return;;' /home/dev/.bashrc \
	&& printf '%s\n' 'export PATH="$HOME/.local/bin:$PATH"' 'export ATTN_E2E_LOGIN=1' >> /home/dev/.bashrc \
	&& chown -R dev:dev /home/dev \
	&& chmod 700 /home/dev/.claude /home/dev/.e2e \
	&& chmod 600 /home/dev/.claude/settings.json

FROM agents AS systemd

RUN apt-get update \
	&& apt-get install -y --no-install-recommends systemd systemd-sysv dbus libpam-systemd \
	&& rm -rf /var/lib/apt/lists/* \
	&& sed -i '/pam_systemd/d' /etc/pam.d/common-session \
	&& install -d /var/lib/systemd/linger \
	&& touch /var/lib/systemd/linger/dev \
	&& systemctl enable ssh

STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
