# check=skip=InvalidDefaultArgInFrom
#
# The image make test-linux runs in: Go at go.mod's version (make passes
# it) on Debian 13, whose tmux 3.5a is the oldest attn supports. Tests run
# as a normal user, since root reads every file whatever its mode and would
# pass tests of what attn may not read.
ARG GO_VERSION
FROM golang:${GO_VERSION}-trixie

RUN apt-get update \
	&& apt-get install -y --no-install-recommends tmux \
	&& rm -rf /var/lib/apt/lists/*

# make test-linux mounts the module and build caches here as volumes, and
# a new volume takes the uid and gid of the directory it is first mounted on.
RUN useradd --create-home --uid 1000 attn \
	&& install -d -o attn -g attn /home/attn/go/pkg/mod /home/attn/.cache/go-build

USER attn
# The tree is mounted without the repository its .git points to (a
# worktree's lies outside it), so go build stamps no VCS information.
ENV GOPATH=/home/attn/go \
	GOCACHE=/home/attn/.cache/go-build \
	GOFLAGS=-buildvcs=false
WORKDIR /src
