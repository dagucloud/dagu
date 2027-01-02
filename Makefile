##############################################################################
# Arguments
##############################################################################

VERSION=
TEST_TARGET?=$(shell go list ./... | awk '$$0 !~ /\/tests$$/ && $$0 !~ /\/conformance(\/|$$)/' | xargs)
CONFORMANCE_TEST_TARGET?=$(shell go list -f '{{if or .TestGoFiles .XTestGoFiles}}{{.ImportPath}}{{end}}' ./conformance/... | xargs)
CONFORMANCE_GOTESTSUM_ARGS?=--format=testname --format-hide-empty-pkg
CONFORMANCE_GO_TEST_FLAGS?=${GO_TEST_FLAGS} -parallel=4

##############################################################################
# Variables
##############################################################################

# This Makefile's directory
SCRIPT_DIR=$(abspath $(dir $(lastword $(MAKEFILE_LIST))))

# Remote repository for the project
REMOTE_REPO_URL=https://github.com/dagucloud/dagu

# Directories for miscellaneous files for the local environment
LOCAL_DIR=$(SCRIPT_DIR)/.local
LOCAL_BIN_DIR=$(LOCAL_DIR)/bin

# Configuration directory
CONFIG_DIR=$(SCRIPT_DIR)/config

# Local build settings
BIN_DIR=$(SCRIPT_DIR)/.local/bin
# The nearest release tag, without its v, as releases stamp it; the chart's
# tags are left out.
BUILD_VERSION=$(shell git describe --tags --match 'v[0-9]*' | sed 's/^v//')
LDFLAGS=-X 'main.version=$(BUILD_VERSION)'
# GO_BUILD_TAGS are the build tags of the binary. The conformance suite needs
# the test hooks of CONFORMANCE_BUILD_TAGS, which releases leave out.
GO_BUILD_TAGS?=
CONFORMANCE_BUILD_TAGS=dagu_desktop_test

# Application name
APP_NAME=dagu
ifeq ($(shell go env GOOS),windows)
EXE_EXT=.exe
else
EXE_EXT=
endif
APP_BIN_NAME=${APP_NAME}${EXE_EXT}
DAGU_BIN?=${LOCAL_BIN_DIR}/${APP_BIN_NAME}
GOTESTSUM_BIN=${LOCAL_BIN_DIR}/gotestsum${EXE_EXT}

# Docker image build configuration
DOCKER_CMD := docker buildx build --platform linux/amd64,linux/arm64,linux/arm/v7,linux/arm64/v8 --builder container --build-arg LDFLAGS="$(LDFLAGS)" --push --no-cache

# Arguments for the tests
GOTESTSUM_ARGS=--format=standard-quiet
GO_TEST_FLAGS=-v --race
ifeq ($(shell go env GOOS),darwin)
# Work around Xcode linker warnings in race builds on macOS.
# See https://github.com/golang/go/issues/61229#issuecomment-1988965927
GO_TEST_FLAGS += -ldflags=-extldflags=-Wl,-ld_classic
endif

# OpenAPI configuration
OAPI_SPEC_DIR_V1=./api/v1
OAPI_SPEC_FILE_V1=${OAPI_SPEC_DIR_V1}/api.yaml
OAPI_CONFIG_FILE_V1=${OAPI_SPEC_DIR_V1}/config.yaml

# Frontend directories

FE_DIR=./internal/service/frontend
FE_GEN_DIR=${FE_DIR}/gen
FE_ASSETS_DIR=${FE_DIR}/assets
FE_BUILD_DIR=./ui/dist
FE_BUNDLE_JS=${FE_ASSETS_DIR}/bundle.js

# Colors for the output

COLOR_GREEN=\033[0;32m
COLOR_RESET=\033[0m
COLOR_RED=\033[0;31m

# Go packages for the tools

PKG_golangci_lint=github.com/golangci/golangci-lint/v2/cmd/golangci-lint
PKG_gotestsum=gotest.tools/gotestsum
PKG_addlicense=github.com/google/addlicense
PKG_changelog-from-release=github.com/rhysd/changelog-from-release/v3@latest
PKG_oapi_codegen=github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen
PKG_kin_openapi_validate=github.com/getkin/kin-openapi/cmd/validate
PKG_protolint=github.com/yoheimuta/protolint/cmd/protolint
PKG_protoc_gen_go=google.golang.org/protobuf/cmd/protoc-gen-go
PKG_protoc_gen_go_grpc=google.golang.org/grpc/cmd/protoc-gen-go-grpc

# Certificates for the development environment

CERTS_DIR=${LOCAL_DIR}/certs

DEV_CERT_SUBJ_CA="/C=TR/ST=ASIA/L=TOKYO/O=DEV/OU=DAGU/CN=*.dagu.dev/emailAddress=ca@dev.com"
DEV_CERT_SUBJ_SERVER="/C=TR/ST=ASIA/L=TOKYO/O=DEV/OU=SERVER/CN=*.server.dev/emailAddress=server@dev.com"
DEV_CERT_SUBJ_CLIENT="/C=TR/ST=ASIA/L=TOKYO/O=DEV/OU=CLIENT/CN=*.client.dev/emailAddress=client@dev.com"
DEV_CERT_SUBJ_ALT="subjectAltName=DNS:localhost"

CA_CERT_FILE=${CERTS_DIR}/ca-cert.pem
CA_KEY_FILE=${CERTS_DIR}/ca-key.pem
SERVER_CERT_REQ=${CERTS_DIR}/server-req.pem
SERVER_CERT_FILE=${CERTS_DIR}/server-cert.pem
SERVER_KEY_FILE=${CERTS_DIR}/server-key.pem
CLIENT_CERT_REQ=${CERTS_DIR}/client-req.pem
CLIENT_CERT_FILE=${CERTS_DIR}/client-cert.pem
CLIENT_KEY_FILE=${CERTS_DIR}/client-key.pem
OPENSSL_CONF=${CONFIG_DIR}/openssl.local.conf

# Variables for installing protoc

# Detect the OS
OS := $(shell uname -s)
ifeq (${OS},Darwin)
	OS := osx
else
	OS := linux
endif

# Detect the Architecture
ARCH := $(shell uname -m)
ifeq (${ARCH},arm64)
	ARCH := aarch_64
else
	ARCH := x86_64
endif

# Protobuf release URL
PB_RELEASE_URL=https://github.com/protocolbuffers/protobuf/releases
PB_VERSION=31.1
PB_RELEASE_NAME=protoc-${PB_VERSION}-${OS}-${ARCH}

##############################################################################
# Targets
##############################################################################

# run starts the frontend server and the scheduler.
.PHONY: run
run: ${FE_BUNDLE_JS}
	@printf '%b\n' "${COLOR_GREEN}Starting the frontend server and the scheduler...${COLOR_RESET}"
	@DAGU_DEBUG=1 go run ./cmd start-all

# server build the binary and start the server.
.PHONY: run-server
run-server: bin
	@printf '%b\n' "${COLOR_GREEN}Starting the server...${COLOR_RESET}"
	${LOCAL_BIN_DIR}/${APP_BIN_NAME} server

# scheduler build the binary and start the scheduler.
.PHONY: run-scheduler
run-scheduler: golangci-lint bin
	@printf '%b\n' "${COLOR_GREEN}Starting the scheduler...${COLOR_RESET}"
	${LOCAL_BIN_DIR}/${APP_BIN_NAME} scheduler

# check if the frontend assets are built.
${FE_BUNDLE_JS}:
	@printf '%b\n' "${COLOR_RED}Error: frontend assets are not built.${COLOR_RESET}"
	@printf '%b\n' "${COLOR_RED}Please run 'make ui' before starting the server.${COLOR_RESET}"

# https starts the server with the HTTPS protocol.
.PHONY: run-server-https
run-server-https: ${SERVER_CERT_FILE} ${SERVER_KEY_FILE}
	@printf '%b\n' "${COLOR_GREEN}Starting the server with HTTPS...${COLOR_RESET}"
	@DAGU_DEBUG=1 \
		DAGU_CERT_FILE=${SERVER_CERT_FILE} \
		DAGU_KEY_FILE=${SERVER_KEY_FILE} \
		go run ./cmd start-all

# test runs Go tests except conformance tests.
.PHONY: test
test: bin
	@printf '%b\n' "${COLOR_GREEN}Running tests...${COLOR_RESET}"
	@GOBIN=${LOCAL_BIN_DIR} go install ${PKG_gotestsum}
	@go clean -testcache
	@GORACE=atexit_sleep_ms=0 ${GOTESTSUM_BIN} ${GOTESTSUM_ARGS} -- ${GO_TEST_FLAGS} ${TEST_TARGET}

# conformance runs binary-level conformance tests.
.PHONY: conformance
conformance: export DAGU_BIN := ${DAGU_BIN}
conformance: GO_BUILD_TAGS=${CONFORMANCE_BUILD_TAGS}
conformance: bin
	@printf '%b\n' "${COLOR_GREEN}Running conformance tests...${COLOR_RESET}"
	@GOBIN=${LOCAL_BIN_DIR} go install ${PKG_gotestsum}
	@${GOTESTSUM_BIN} ${CONFORMANCE_GOTESTSUM_ARGS} -- ${CONFORMANCE_GO_TEST_FLAGS} -count=1 ${CONFORMANCE_TEST_TARGET}

# formal checks the TLA+ models under formal/ with TLC. Requires Java 11+.
.PHONY: formal
formal:
	@printf '%b\n' "${COLOR_GREEN}Checking formal models...${COLOR_RESET}"
	@./formal/check.sh

# test-coverage runs Go tests except conformance tests with coverage by default.
.PHONY: test-coverage
test-coverage:
	@printf '%b\n' "${COLOR_GREEN}Running tests with coverage...${COLOR_RESET}"
	@GOBIN=${LOCAL_BIN_DIR} go install ${PKG_gotestsum}
	@${GOTESTSUM_BIN} ${GOTESTSUM_ARGS} -- ${GO_TEST_FLAGS} -coverpkg=./... -coverprofile="coverage.out" -covermode=atomic ${TEST_TARGET}
	@go tool cover -html=coverage.out -o coverage.html

# lint runs the linter.
.PHONY: lint
lint: golangci-lint

# api generates the server code from the OpenAPI specification.
.PHONY: api
api: api-validate
	@printf '%b\n' "${COLOR_GREEN}Generating API...${COLOR_RESET}"
	@GOBIN=${LOCAL_BIN_DIR} go install ${PKG_oapi_codegen}
	@${LOCAL_BIN_DIR}/oapi-codegen --config=${OAPI_CONFIG_FILE_V1} ${OAPI_SPEC_FILE_V1}

# llms generates the AI-agent index and full reference files.
.PHONY: llms
llms:
	@printf '%b\n' "${COLOR_GREEN}Generating llms.txt and llms-full.txt...${COLOR_RESET}"
	@go run ./internal/tools/llmsgen/cmd -source skills/dagu -source-prefix skills/dagu -output llms.txt -full-output llms-full.txt

# schema generates the parts of the DAG schema and of the skill reference
# that derive from the built-in agent CLIs.
.PHONY: schema
schema:
	@printf '%b\n' "${COLOR_GREEN}Generating the CLI parts of dag.schema.json and steptypes.md...${COLOR_RESET}"
	@go run ./internal/tools/schemagen/cmd -schema internal/cmn/schema/dag.schema.json -reference skills/dagu/references/steptypes.md

# api-validate validates the OpenAPI specification.
.PHONY: api-validate
api-validate:
	@printf '%b\n' "${COLOR_GREEN}Validating API...${COLOR_RESET}"
	@GOBIN=${LOCAL_BIN_DIR} go install ${PKG_kin_openapi_validate}
	@${LOCAL_BIN_DIR}/validate ${OAPI_SPEC_FILE_V1}

# api generates the swagger server code.
.PHONY: swagger
swagger: clean-swagger gen-swagger

.PHONY: proto
proto: protolint protoc

# Lint proto files
protolint:
	@GOBIN=${LOCAL_BIN_DIR} go install ${PKG_protolint}
	@printf '%b\n' "${COLOR_GREEN}Linting proto files...${COLOR_RESET}"
	@${LOCAL_BIN_DIR}/protolint lint ${SCRIPT_DIR}/proto

# Generate Go code from proto files
protoc: ${LOCAL_DIR}/${PB_RELEASE_NAME}
	@ln -sf ${LOCAL_DIR}/${PB_RELEASE_NAME}/bin/protoc ${LOCAL_BIN_DIR}/protoc
	@GOBIN=${LOCAL_BIN_DIR} go install ${PKG_protoc_gen_go}
	@GOBIN=${LOCAL_BIN_DIR} go install ${PKG_protoc_gen_go_grpc}
	@printf '%b\n' "${COLOR_GREEN}Generating Go code from proto files...${COLOR_RESET}"
	@env PATH="${LOCAL_BIN_DIR}:/usr/local/bin:/usr/bin:/bin" ${LOCAL_BIN_DIR}/protoc --go_out=. --go_opt=paths=source_relative \
	    --go_opt=apilevelMproto/coordinator/v1/coordinator.proto=API_HYBRID \
	    --go-grpc_out=. --go-grpc_opt=paths=source_relative \
	    proto/coordinator/v1/*.proto
	@env PATH="${LOCAL_BIN_DIR}:/usr/local/bin:/usr/bin:/bin" ${LOCAL_BIN_DIR}/protoc --go_out=. --go_opt=paths=source_relative \
	    proto/index/v1/*.proto

# Download protoc
${LOCAL_DIR}/${PB_RELEASE_NAME}:
	@printf '%b\n' "${COLOR_GREEN}Downloading protoc...${COLOR_RESET}"
	@mkdir -p ${LOCAL_BIN_DIR}
	@curl -L ${PB_RELEASE_URL}/download/v${PB_VERSION}/${PB_RELEASE_NAME}.zip -o ${LOCAL_DIR}/${PB_RELEASE_NAME}.zip
	@unzip ${LOCAL_DIR}/${PB_RELEASE_NAME} -d ${LOCAL_DIR}/${PB_RELEASE_NAME}
	@rm ${LOCAL_DIR}/${PB_RELEASE_NAME}.zip

# certs generates the certificates to use in the development environment.
.PHONY: certs
certs: ${CERTS_DIR} ${SERVER_CERT_FILE} ${CLIENT_CERT_FILE} certs-check

# build build the binary.
.PHONY: build
build: ui bin

# build-image build the docker image and push to the registry.
# VERSION should be set via the argument as follows:
# ```sh
# make build-image VERSION={version}
# ```
# {version} should be the version number such as "1.13.0".

.PHONY: build-image
build-image: build-image-version

.PHONY: build-image-version
build-image-version:
	@if [ -z "$(VERSION)" ]; then \
		printf '%b\n' "${COLOR_RED}Error: VERSION is not set${COLOR_RESET}"; \
		echo "Usage: make build-image VERSION={version}"; \
		exit 1; \
	fi
	@printf '%b\n' "${COLOR_GREEN}Building the docker image with the version $(VERSION)...${COLOR_RESET}"
	@$(DOCKER_CMD) -t ghcr.io/dagucloud/${APP_NAME}:$(VERSION) .

# build-image-latest build the docker image with the latest tag and push to 
# the registry.
.PHONY: build-image-latest
build-image-latest:
	@printf '%b\n' "${COLOR_GREEN}Building the docker image...${COLOR_RESET}"
	@$(DOCKER_CMD) -t ghcr.io/dagucloud/${APP_NAME}:latest .

${LOCAL_DIR}/merged:
	@mkdir -p ${LOCAL_DIR}/merged

# addlicense adds license header to all files.
.PHONY: addlicense
addlicense:
	@printf '%b\n' "${COLOR_GREEN}Adding license headers...${COLOR_RESET}"
	@GOBIN=${LOCAL_BIN_DIR} go install ${PKG_addlicense}
	@${LOCAL_BIN_DIR}/addlicense \
		-ignore "**/node_modules/**" \
		-ignore "./**/gen/**" \
		-ignore "Dockerfile" \
		-ignore "ui/*" \
		-ignore "ui/**/*" \
		-ignore "bin/*" \
		-ignore "local/*" \
		-ignore "docs/**" \
		-ignore "**/examples/**" \
		-ignore ".github/*" \
		-ignore ".github/**/*" \
		-ignore ".*" \
		-ignore "**/*.yml" \
		-ignore "**/*.yaml" \
		-ignore "**/filenotify/*" \
		-ignore "**/testdata/**" \
		-c "The Dagu Authors" \
		-f scripts/header.txt \
		.

# rfc creates a new RFC draft with the next available number.
# Usage: make rfc NAME=my-feature-name
.PHONY: rfc
rfc:
	@if [ -z "$(NAME)" ]; then \
		printf '%b\n' "${COLOR_RED}Error: NAME is not set${COLOR_RESET}"; \
		echo "Usage: make rfc NAME=my-feature-name"; \
		exit 1; \
	fi
	@NEXT=$$(find rfcs -name '*.md' ! -name 'README.md' ! -name 'TEMPLATE.md' | sed 's/.*\///' | grep -oE '^[0-9]+' | sort -n | tail -1 | awk '{printf "%03d", $$1+1}'); \
	if [ -z "$$NEXT" ]; then NEXT="001"; fi; \
	FILE="rfcs/draft/$${NEXT}-$(NAME).md"; \
	sed "s/RFC NNN: Title/RFC $${NEXT}: $(NAME)/" rfcs/TEMPLATE.md > "$$FILE"; \
	printf '%b\n' "${COLOR_GREEN}Created $$FILE${COLOR_RESET}"

# cpuprof opens the CPU profile in the browser.
cpuprof:
	@go tool pprof -http=:9999 cpu.prof

##############################################################################
# Internal targets
##############################################################################

# bin builds the go application.
.PHONY: bin
bin:
	@printf '%b\n' "${COLOR_GREEN}Building the binary...${COLOR_RESET}"
	@mkdir -p ${BIN_DIR}
	@go build -tags "$(GO_BUILD_TAGS)" -ldflags="$(LDFLAGS)" -o ${BIN_DIR}/${APP_BIN_NAME} ./cmd

# sandbox-init builds the init of sandboxes, a static Linux program, for each
# CPU architecture that sandboxes run on.
.PHONY: sandbox-init
sandbox-init:
	@printf '%b\n' "${COLOR_GREEN}Building the init of sandboxes...${COLOR_RESET}"
	@mkdir -p ${BIN_DIR}
	@for arch in amd64 arm64; do \
		CGO_ENABLED=0 GOOS=linux GOARCH=$$arch go build -o ${BIN_DIR}/dagu-sandbox-init-linux-$$arch ./internal/sandbox/init || exit 1; \
	done

# sandbox builds dagu with the programs of sandboxes beside it, in
# dagu-sandbox, and pins their digests in the build of dagu. For Linux, they
# are the files of the gVisor release that dagu pins, checked against their
# digests, and init. For macOS, they are the parts of the VM that sandbox-vm
# builds. Set GOOS and GOARCH to build for another host, such as GOOS=linux
# on a Mac.
SANDBOX_DIR=${BIN_DIR}/dagu-sandbox
SANDBOX_INIT_DIGEST=github.com/dagucloud/dagu/v3/internal/sandbox/gvisor.initSHA256
SANDBOX_VM_PKG=github.com/dagucloud/dagu/v3/internal/sandbox/vm
SANDBOX_PROGRAMS=GOOS=$$(go env GOHOSTOS) GOARCH=$$(go env GOHOSTARCH) go run ./internal/sandbox/gvisor/fetch -arch $$(go env GOARCH) -dir ${SANDBOX_DIR}
# SANDBOX_GOOS is the system of the build: GOOS of the command line or of the
# environment, or else of this host. The make of macOS does not give the
# variables of its command line to $(shell).
SANDBOX_GOOS=$(or $(GOOS),$(shell go env GOOS))
ifeq ($(SANDBOX_GOOS),darwin)
SANDBOX_PROGRAM_TARGETS=sandbox-vm
# SANDBOX_PINS sets flags to the flags of the linker that pin the digests.
SANDBOX_PINS=helper=$$(shasum -a 256 ${SANDBOX_DIR}/dagu-sandbox-vm | cut -d' ' -f1) && \
	initrd=$$(shasum -a 256 ${SANDBOX_DIR}/vm-initrd | cut -d' ' -f1) && \
	flags="-X '$(SANDBOX_VM_PKG).helperSHA256=$$helper' -X '$(SANDBOX_VM_PKG).initrdSHA256=$$initrd'"
# The cases that run a program of the test in the VM need a build of the
# tests for Linux.
SANDBOX_TEST_GUEST=GOOS=linux GOARCH=arm64 go test -c -o ${BIN_DIR}/sandbox-owner-linux-arm64.test ./internal/sandbox/owner
else
SANDBOX_PROGRAM_TARGETS=
SANDBOX_PINS=digest=$$(${SANDBOX_PROGRAMS}) && flags="-X '$(SANDBOX_INIT_DIGEST)=$$digest'"
SANDBOX_TEST_GUEST=true
endif
.PHONY: sandbox
sandbox: ${SANDBOX_PROGRAM_TARGETS}
	@printf '%b\n' "${COLOR_GREEN}Building dagu with the programs of sandboxes...${COLOR_RESET}"
	@mkdir -p ${SANDBOX_DIR}
	@${SANDBOX_PINS} && \
		go build -tags "$(GO_BUILD_TAGS)" -ldflags="$(LDFLAGS) $$flags" -o ${BIN_DIR}/${APP_BIN_NAME} ./cmd

# sandbox-test builds the tests of real sandboxes, of package owner, as
# sandbox-owner.test beside the programs of sandboxes, and on macOS also as
# sandbox-owner-linux-arm64.test. The documentation of the package tells how
# to run them. It builds the tests of package platform, which start no
# sandbox but need the digests of the programs, as sandbox-platform.test.
.PHONY: sandbox-test
sandbox-test: ${SANDBOX_PROGRAM_TARGETS}
	@printf '%b\n' "${COLOR_GREEN}Building the tests of sandboxes...${COLOR_RESET}"
	@mkdir -p ${SANDBOX_DIR}
	@${SANDBOX_PINS} && \
		go test -c -ldflags="$$flags" -o ${BIN_DIR}/sandbox-owner.test ./internal/sandbox/owner && \
		go test -c -ldflags="$$flags" -o ${BIN_DIR}/sandbox-platform.test ./internal/sandbox/platform
	@${SANDBOX_TEST_GUEST}

# sandbox-vm builds the programs of the VM of a sandbox on a Mac, in
# dagu-sandbox: the helper that starts it, the guest kernel, and the initial
# RAM disk with init and mke2fs. internal/sandbox/vm/README.md describes
# them.
SANDBOX_VM_DIR=${LOCAL_DIR}/sandbox-vm
.PHONY: sandbox-vm
sandbox-vm: sandbox-vm-helper sandbox-init
	@printf '%b\n' "${COLOR_GREEN}Building the VM of sandboxes...${COLOR_RESET}"
	@internal/sandbox/vm/kernel/fetch.sh ${SANDBOX_VM_DIR}
	@cp ${SANDBOX_VM_DIR}/kernel ${SANDBOX_DIR}/vm-kernel
	@go run ./internal/sandbox/vm/initrd -init ${BIN_DIR}/dagu-sandbox-init-linux-arm64 \
		-mke2fs ${SANDBOX_VM_DIR}/mke2fs -o ${SANDBOX_DIR}/vm-initrd

# sandbox-vm-helper builds the helper that starts the VM of a sandbox, signed
# with the entitlement that the Virtualization framework requires, by the
# identity APPLE_SIGNING_IDENTITY, as a release is, or else ad hoc.
SANDBOX_VM_HELPER_BUILD=swift build -c release --package-path internal/sandbox/vm/helper \
	--scratch-path ${LOCAL_DIR}/sandbox-vm-helper
SANDBOX_VM_HELPER_SIGN=$(if $(APPLE_SIGNING_IDENTITY),--sign "$(APPLE_SIGNING_IDENTITY)" --timestamp,--sign -)
.PHONY: sandbox-vm-helper
sandbox-vm-helper:
	@printf '%b\n' "${COLOR_GREEN}Building the helper of sandbox VMs...${COLOR_RESET}"
	@mkdir -p ${SANDBOX_DIR}
	@${SANDBOX_VM_HELPER_BUILD}
	@cp "$$(${SANDBOX_VM_HELPER_BUILD} --show-bin-path)/dagu-sandbox-vm" ${SANDBOX_DIR}/dagu-sandbox-vm
	@codesign --force ${SANDBOX_VM_HELPER_SIGN} --options runtime \
		--entitlements internal/sandbox/vm/helper/entitlements.plist ${SANDBOX_DIR}/dagu-sandbox-vm

# bin-e2e builds the go application for browser E2E tests.
.PHONY: bin-e2e
bin-e2e:
	@printf '%b\n' "${COLOR_GREEN}Building the E2E binary...${COLOR_RESET}"
	@mkdir -p ${BIN_DIR}
	@go build -ldflags="$(LDFLAGS)" -o ${BIN_DIR}/${APP_NAME}-e2e ./cmd

# build-keepalive builds the keepalive binary for all architectures using Zig.
ZIG ?= zig
.PHONY: build-keepalive
build-keepalive:
	@printf '%b\n' "${COLOR_GREEN}Building keepalive binaries with Zig for all architectures...${COLOR_RESET}"
	@mkdir -p internal/runtime/builtin/docker/assets
	@rm -f internal/runtime/builtin/docker/assets/keepalive_*
	@cd internal/runtime/builtin/docker/keepalive && \
	echo "Building Darwin binaries..." && \
	$(ZIG) build-exe main.zig -target x86_64-macos -O ReleaseSmall -femit-bin=../assets/keepalive_darwin_amd64 && \
	$(ZIG) build-exe main.zig -target aarch64-macos -O ReleaseSmall -femit-bin=../assets/keepalive_darwin_arm64 && \
	echo "Building Linux binaries..." && \
	$(ZIG) build-exe main.zig -target x86-linux-musl -O ReleaseSmall -femit-bin=../assets/keepalive_linux_386 && \
	$(ZIG) build-exe main.zig -target x86_64-linux-musl -O ReleaseSmall -femit-bin=../assets/keepalive_linux_amd64 && \
	$(ZIG) build-exe main.zig -target aarch64-linux-musl -O ReleaseSmall -femit-bin=../assets/keepalive_linux_arm64 && \
	$(ZIG) build-exe main.zig -target arm-linux-musleabihf -O ReleaseSmall -mcpu=generic+v7a -femit-bin=../assets/keepalive_linux_armv7 && \
	$(ZIG) build-exe main.zig -target arm-linux-musleabi -O ReleaseSmall -mcpu=generic+v6 -femit-bin=../assets/keepalive_linux_armv6 && \
	$(ZIG) build-exe main.zig -target powerpc64le-linux-musl -O ReleaseSmall -femit-bin=../assets/keepalive_linux_ppc64le && \
	$(ZIG) build-exe main.zig -target s390x-linux-musl -O ReleaseSmall -femit-bin=../assets/keepalive_linux_s390x && \
	echo "Skipping BSD targets (require additional setup)..."
	@chmod +x internal/runtime/builtin/docker/assets/keepalive_* 2>/dev/null || true
	@printf '%b\n' "${COLOR_GREEN}Cleaning up build artifacts...${COLOR_RESET}"
	@rm -f internal/runtime/builtin/docker/assets/keepalive_*.o internal/runtime/builtin/docker/assets/keepalive_*.obj
	@printf '%b\n' "${COLOR_GREEN}Generating checksums...${COLOR_RESET}"
	@cd internal/runtime/builtin/docker/assets && \
		if command -v sha256sum >/dev/null 2>&1; then \
			sha256sum keepalive_* > keepalive_checksums.txt; \
		else \
			shasum -a 256 keepalive_* > keepalive_checksums.txt; \
		fi
	@printf '%b\n' "${COLOR_GREEN}Done! Checksums saved to internal/runtime/builtin/docker/assets/keepalive_checksums.txt${COLOR_RESET}"

.PHONY: ui
# ui builds the frontend codes.
ui: clean-ui build-ui cp-assets

.PHONY: test-e2e
test-e2e:
	@printf '%b\n' "${COLOR_GREEN}Installing frontend dependencies...${COLOR_RESET}"
	@cd ui; pnpm install --frozen-lockfile
	@printf '%b\n' "${COLOR_GREEN}Installing Playwright browser...${COLOR_RESET}"
	@cd ui; pnpm test:e2e:install
	@$(MAKE) test-e2e-build
	@$(MAKE) test-e2e-run

.PHONY: test-e2e-build
test-e2e-build:
	@printf '%b\n' "${COLOR_GREEN}Building browser E2E assets...${COLOR_RESET}"
	@cd ui; NODE_OPTIONS="--max-old-space-size=8192" pnpm build
	@$(MAKE) cp-assets
	@$(MAKE) bin-e2e

.PHONY: test-e2e-run
test-e2e-run:
	@printf '%b\n' "${COLOR_GREEN}Running browser E2E tests...${COLOR_RESET}"
	@cd ui; pnpm test:e2e $(PLAYWRIGHT_TEST_ARGS)

# build-ui builds the frontend codes.
.PHONY: build-ui
build-ui:
	@printf '%b\n' "${COLOR_GREEN}Building UI...${COLOR_RESET}"
	@cd ui; \
		pnpm install; \
		NODE_OPTIONS="--max-old-space-size=8192" pnpm webpack --config webpack.dev.js --progress --color; \
		pnpm webpack --config webpack.prod.js --progress --color
	@printf '%b\n' "${COLOR_GREEN}Waiting for the build to finish...${COLOR_RESET}"
	@sleep 3 # wait for the build to finish

# build-ui-prod builds the frontend codes for production.
.PHONY: cp-assets
cp-assets:
	@printf '%b\n' "${COLOR_GREEN}Copying UI assets...${COLOR_RESET}"
	@rm -f ${FE_ASSETS_DIR}/*
	@cp ${FE_BUILD_DIR}/* ${FE_ASSETS_DIR}

# clean-ui removes the UI build cache.
.PHONY: clean-ui
clean-ui:
	@printf '%b\n' "${COLOR_GREEN}Cleaning UI build cache...${COLOR_RESET}"
	@cd ui; \
		rm -rf node_modules; \
		rm -rf .cache;

# fmt auto-fixes all code style issues (go fix + go fmt + linter --fix).
# AI agents and developers should run this before committing.
.PHONY: fmt
fmt:
	@printf '%b\n' "${COLOR_GREEN}Running go fix...${COLOR_RESET}"
	@go fix -embedlit=false ./...
	@printf '%b\n' "${COLOR_GREEN}Running go fmt...${COLOR_RESET}"
	@go fmt ./...
	@printf '%b\n' "${COLOR_GREEN}Running linter with --fix...${COLOR_RESET}"
	@GOBIN=${LOCAL_BIN_DIR} go install $(PKG_golangci_lint)
	@${LOCAL_BIN_DIR}/golangci-lint run --fix ./...
	@printf '%b\n' "${COLOR_GREEN}Running linter with --fix (GOOS=windows)...${COLOR_RESET}"
	@GOOS=windows CGO_ENABLED=0 ${LOCAL_BIN_DIR}/golangci-lint run --fix ./...
	@printf '%b\n' "${COLOR_GREEN}Running linter with --fix (GOOS=darwin)...${COLOR_RESET}"
	@GOOS=darwin CGO_ENABLED=0 ${LOCAL_BIN_DIR}/golangci-lint run --fix ./...

# check verifies code style without modifying files (for CI).
.PHONY: check
check:
	@printf '%b\n' "${COLOR_GREEN}Checking go fix...${COLOR_RESET}"
	@diff=$$(go fix -embedlit=false -diff ./... 2>&1); if [ -n "$$diff" ]; then echo "$$diff"; printf '%b\n' "${COLOR_RED}Run 'make fmt'${COLOR_RESET}"; exit 1; fi
	@printf '%b\n' "${COLOR_GREEN}Checking go fmt...${COLOR_RESET}"
	@go fmt ./...
	@git diff --exit-code || (printf '%b\n' "${COLOR_RED}Run 'make fmt'${COLOR_RESET}" && exit 1)
	@printf '%b\n' "${COLOR_GREEN}Running linter...${COLOR_RESET}"
	@GOBIN=${LOCAL_BIN_DIR} go install $(PKG_golangci_lint)
	@${LOCAL_BIN_DIR}/golangci-lint run --timeout=10m ./...
	@printf '%b\n' "${COLOR_GREEN}Running linter (GOOS=windows)...${COLOR_RESET}"
	@GOOS=windows CGO_ENABLED=0 ${LOCAL_BIN_DIR}/golangci-lint run --timeout=10m ./...
	@printf '%b\n' "${COLOR_GREEN}Running linter (GOOS=darwin)...${COLOR_RESET}"
	@GOOS=darwin CGO_ENABLED=0 ${LOCAL_BIN_DIR}/golangci-lint run --timeout=10m ./...

# golangci-lint run linting tool.
.PHONY: golangci-lint
golangci-lint:
	@printf '%b\n' "${COLOR_GREEN}Running linter...${COLOR_RESET}"
	@GOBIN=${LOCAL_BIN_DIR} go install $(PKG_golangci_lint)
	@${LOCAL_BIN_DIR}/golangci-lint run --fix ./...
	@printf '%b\n' "${COLOR_GREEN}Running linter (GOOS=windows)...${COLOR_RESET}"
	@GOOS=windows CGO_ENABLED=0 ${LOCAL_BIN_DIR}/golangci-lint run --fix ./...

# changelog generates a changelog from the releases.
.PHONY: changelog
changelog:
	@printf '%b\n' "${COLOR_GREEN}Running changelog...${COLOR_RESET}"
	@GOBIN=${LOCAL_BIN_DIR} go install $(PKG_changelog-from-release)
	@${LOCAL_BIN_DIR}/changelog-from-release -r ${REMOTE_REPO_URL} -c > CHANGELOG.md

##############################################################################
# Certificates
##############################################################################

${CA_CERT_FILE}:
	@printf '%b\n' "${COLOR_GREEN}Generating CA certificates...${COLOR_RESET}"
	@openssl req -x509 -newkey rsa:4096 \
		-nodes -days 365 -keyout ${CA_KEY_FILE} \
		-out ${CA_CERT_FILE} \
		-subj "$(DEV_CERT_SUBJ_CA)"

${SERVER_KEY_FILE}:
	@printf '%b\n' "${COLOR_GREEN}Generating server key...${COLOR_RESET}"
	@openssl req -newkey rsa:4096 -nodes -keyout ${SERVER_KEY_FILE} \
		-out ${SERVER_CERT_REQ} \
		-subj "$(DEV_CERT_SUBJ_SERVER)"

${SERVER_CERT_FILE}: ${CA_CERT_FILE} ${SERVER_KEY_FILE}
	@printf '%b\n' "${COLOR_GREEN}Generating server certificate...${COLOR_RESET}"
	@openssl x509 -req -in ${SERVER_CERT_REQ} -CA ${CA_CERT_FILE} -CAkey ${CA_KEY_FILE} \
		-CAcreateserial -out ${SERVER_CERT_FILE} \
		-extfile ${OPENSSL_CONF}

${CLIENT_KEY_FILE}:
	@printf '%b\n' "${COLOR_GREEN}Generating client key...${COLOR_RESET}"
	@openssl req -newkey rsa:4096 -nodes -keyout ${CLIENT_KEY_FILE} \
		-out ${CLIENT_CERT_REQ} \
		-subj "$(DEV_CERT_SUBJ_CLIENT)"

${CLIENT_CERT_FILE}: ${CA_CERT_FILE} ${CLIENT_KEY_FILE}
	@printf '%b\n' "${COLOR_GREEN}Generating client certificate...${COLOR_RESET}"
	@openssl x509 -req -in ${CLIENT_CERT_REQ} -days 60 -CA ${CA_CERT_FILE} \
		-CAkey ${CA_KEY_FILE} -CAcreateserial -out ${CLIENT_CERT_FILE} \
		-extfile ${OPENSSL_CONF}

${CERTS_DIR}:
	@printf '%b\n' "${COLOR_GREEN}Creating the certificates directory...${COLOR_RESET}"
	@mkdir -p ${CERTS_DIR}

.PHONY: certs-check
certs-check:
	@printf '%b\n' "${COLOR_GREEN}Checking CA certificate...${COLOR_RESET}"
	@openssl x509 -in ${SERVER_CERT_FILE} -noout -text
