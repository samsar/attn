# The hosts make test-ssh-linux adds over ssh: Ubuntu 24.04 with its own
# tmux (3.4, older than attn starts agents in), gzip, and an sshd that
# takes keys alone. The user dev has bash and a home holding folders of
# its own, which attn must leave as they are. No Go, no attn.
#
# plain runs sshd alone, as a container's command. systemd runs systemd
# as init (docker run --privileged --cgroupns=private --tmpfs /run --tmpfs
# /run/lock), with lingering on for dev and pam_systemd out of sshd's
# PAM, so systemctl --user answers over ssh only with XDG_RUNTIME_DIR set,
# and there is no user D-Bus.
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

FROM plain AS systemd

RUN apt-get update \
	&& apt-get install -y --no-install-recommends systemd systemd-sysv dbus libpam-systemd \
	&& rm -rf /var/lib/apt/lists/* \
	&& sed -i '/pam_systemd/d' /etc/pam.d/common-session \
	&& install -d /var/lib/systemd/linger \
	&& touch /var/lib/systemd/linger/dev \
	&& systemctl enable ssh

STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
