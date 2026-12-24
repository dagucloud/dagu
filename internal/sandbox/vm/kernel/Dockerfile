# Builds the guest kernel and mke2fs of the Linux VM on a Mac from upstream
# sources, with a toolchain that this file pins. The same inputs give the
# same bytes, which SHA256SUMS records. CI runs it on ARM64:
#
#	docker build --platform linux/arm64 --output type=local,dest=OUT internal/sandbox/vm/kernel
#
# Everything that changes the output is pinned here, in build.sh, or in config.
FROM debian:trixie-20261218-slim@sha256:faa19aad47c2bab02ff384beff2e98af8a452d6a089015a639b502e123d48979 AS build

# The Debian archive as it was when the image above was made, so that each
# package has the same version at every build.
ARG SNAPSHOT=20261218T000000Z
ARG LINUX_VERSION=6.18.71
ARG E2FSPROGS_VERSION=1.47.4

RUN printf '%s\n' \
		"Types: deb" \
		"URIs: http://snapshot.debian.org/archive/debian/${SNAPSHOT}" \
		"Suites: trixie trixie-updates" \
		"Components: main" \
		"Signed-By: /usr/share/keyrings/debian-archive-keyring.gpg" \
		"" \
		"Types: deb" \
		"URIs: http://snapshot.debian.org/archive/debian-security/${SNAPSHOT}" \
		"Suites: trixie-security" \
		"Components: main" \
		"Signed-By: /usr/share/keyrings/debian-archive-keyring.gpg" \
		>/etc/apt/sources.list.d/debian.sources \
	&& apt-get -o Acquire::Check-Valid-Until=false -o Acquire::Retries=5 update \
	&& apt-get install -y --no-install-recommends bc bison flex gcc libc6-dev make xz-utils

ADD --checksum=sha256:d11c81147c62c5e79497a5b21c53e157cc76ffca768b677f52d8433664896536 \
	https://cdn.kernel.org/pub/linux/kernel/v6.x/linux-${LINUX_VERSION}.tar.xz /src/
ADD --checksum=sha256:fd5bf388cbdbe006a3d3b318d983b2948382440acc85a87f1e7d108653e8db0b \
	https://cdn.kernel.org/pub/linux/kernel/people/tytso/e2fsprogs/v${E2FSPROGS_VERSION}/e2fsprogs-${E2FSPROGS_VERSION}.tar.xz /src/
COPY build.sh config /src/
RUN sh /src/build.sh /out

FROM scratch
COPY --from=build /out/ /
