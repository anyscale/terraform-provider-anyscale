# Terraform Provider Anyscale - Makefile
# ============================================================================

BINARY_NAME := terraform-provider-anyscale
BUILD_DIR := ./build
INSTALL_DIR := $(HOME)/.terraform.d/plugins/registry.terraform.io/anyscale/anyscale/0.0.1/darwin_arm64
GO := go
GOFLAGS := -v
GOLANGCI_LINT := golangci-lint
# tfplugindocs is pinned by its own module (tools/docsgen) so its ~25 dependencies
# never enter the provider's go.mod. -modfile points the go tool at that module.
TFPLUGINDOCS := go tool -modfile=tools/docsgen/go.mod tfplugindocs

# Column limit for Registry-rendered examples; enforced by docs-validate.
# See "Registry example width" in .agents/skills/provider-conventions/SKILL.md.
EXAMPLE_WIDTH ?= 72

# Per-run suffix used by example apply/destroy targets to isolate state and
# cloud names across parallel runs. Defaults to a timestamp.
# Override with: make apply-aws-vm-basic SUFFIX=mytest
SUFFIX ?= $(shell date +%s)

# Acceptance-test parallelism. Conservative default; override with PARALLEL=8.
PARALLEL ?= 4

# Get version info
# Auto-detect version from git tags (e.g., v0.1.0 -> 0.1.0)
# Falls back to VERSION env var, then to 0.0.1
GIT_TAG := $(shell git describe --tags --abbrev=0 2>/dev/null | sed 's/^v//')
GIT_VERSION := $(shell git describe --tags --always --dirty 2>/dev/null | sed 's/^v//')
VERSION ?= $(if $(GIT_TAG),$(GIT_TAG),0.0.1)
COMMIT := $(shell git rev-parse --short HEAD 2>/dev/null || echo "unknown")
BUILD_DATE := $(shell date -u +"%Y-%m-%dT%H:%M:%SZ")
# Set version in both main.version and provider.Version for compatibility
LDFLAGS := -ldflags "-X github.com/anyscale/terraform-provider-anyscale/internal/provider.Version=$(VERSION)"

# Default target
.DEFAULT_GOAL := help

# ============================================================================
# HELP
# ============================================================================

.PHONY: help
help: ## Show this help message
	@echo "Terraform Provider Anyscale"
	@echo ""
	@echo "Usage: make [target]"
	@echo ""
	@echo "Targets:"
	@awk 'BEGIN {FS = ":.*##"; printf ""} /^[a-zA-Z_-]+:.*?##/ { printf "  \033[36m%-15s\033[0m %s\n", $$1, $$2 }' $(MAKEFILE_LIST)

# ============================================================================
# BUILD
# ============================================================================

.PHONY: build
build: ## Build the provider binary
	@echo "==> Building $(BINARY_NAME)..."
	@echo "==> Version: $(VERSION) (from $(if $(GIT_TAG),git tag: $(GIT_TAG),default/override))"
	$(GO) build $(GOFLAGS) $(LDFLAGS) -o $(BINARY_NAME)
	@echo "==> Build complete: $(BINARY_NAME)"

.PHONY: build-dir
build-dir: ## Build the provider binary to build directory
	@echo "==> Building $(BINARY_NAME) to $(BUILD_DIR)..."
	@echo "==> Version: $(VERSION) (from $(if $(GIT_TAG),git tag: $(GIT_TAG),default/override))"
	@mkdir -p $(BUILD_DIR)
	$(GO) build $(GOFLAGS) $(LDFLAGS) -o $(BUILD_DIR)/$(BINARY_NAME)
	@echo "==> Build complete: $(BUILD_DIR)/$(BINARY_NAME)"

.PHONY: install
install: build ## Install the provider locally for dev_overrides
	@echo "==> Provider built. Using dev_overrides in ~/.terraformrc"
	@echo "==> Provider location: $(shell pwd)/$(BINARY_NAME)"

# ============================================================================
# TEST
# ============================================================================

.PHONY: test
test: ## Run unit tests
	@echo "==> Running unit tests..."
	$(GO) test ./... -v -timeout 120s

# ----------------------------------------------------------------------------
# Acceptance-test credential resolution -- FAILS CLOSED.
#
# The acctest token is read from the macOS Keychain, and an empty read REFUSES to
# run rather than falling through to a pre-set $$ANYSCALE_CLI_TOKEN or to
# ~/.anyscale/credentials.json. That silent fall-through is the bug this exists to
# stop, not a convenience being removed: a token is scoped to exactly one
# organization and the provider has no org selector, so a stale credential and a
# correct one both "work". A full suite ran against the wrong org on 2026-08-02
# and left four real AWS clouds behind with nothing in the output to say so.
#
# Every part of the shape below is deliberate:
#   - resolved INSIDE the recipe, never with := at parse time, so `make help` and
#     every non-acctest target stay Keychain-free (no auth prompt to run `make`)
#   - the using recipe line is @-prefixed, so the token never reaches make's echo
#   - exported once; `go test` and any nested shell inherit it, so one ~36ms read
#   - deliberately OVERRIDES an already-set $$ANYSCALE_CLI_TOKEN. Pointing at the
#     wrong org is precisely the failure being prevented, so the Keychain wins
#   - macOS-only by construction: where `security` is absent the read is empty and
#     the target refuses loudly with instructions, which is the fail-closed path
#
# Scope boundary, stated so it is not over-read: this guards the `make` targets
# only. CI does not use them (.github/workflows/ci.yml:197,210 call `go test`
# directly, with its own correctly-scoped secret). A hand-run `go test` bypasses
# this Keychain logic, but the provider's test-binary guard
# (localCredentialFilesAllowed in internal/provider/client.go) refuses the local
# credentials file and profile token files there unless
# ANYSCALE_TEST_REAL_CREDENTIALS=1 is set.
# ----------------------------------------------------------------------------
ACCTEST_TOKEN_SERVICE ?= anyscale-tfacc
# Overridable ONLY so the test matrix can exercise the non-macOS branch from a Mac.
ACCTEST_KEYCHAIN_CMD ?= security

define resolve_acctest_token
	if ! command -v $(ACCTEST_KEYCHAIN_CMD) >/dev/null 2>&1; then \
		if [ -z "$$ANYSCALE_CLI_TOKEN" ]; then \
			echo "ERROR: no macOS Keychain on this platform, and ANYSCALE_CLI_TOKEN is unset." >&2; \
			echo "       Provide it from the CI secret store. Refusing to run without a token." >&2; \
			exit 1; \
		fi; \
		echo "==> No Keychain here; using ANYSCALE_CLI_TOKEN from the environment ($${#ANYSCALE_CLI_TOKEN} chars)"; \
	else \
	ANYSCALE_CLI_TOKEN="$$($(ACCTEST_KEYCHAIN_CMD) find-generic-password -s $(ACCTEST_TOKEN_SERVICE) -w 2>/dev/null || true)"; \
	if [ -z "$$ANYSCALE_CLI_TOKEN" ]; then \
		echo "ERROR: no acceptance-test token in the macOS Keychain." >&2; \
		echo "       service: $(ACCTEST_TOKEN_SERVICE)" >&2; \
		echo "" >&2; \
		echo "Refusing to run. Falling back to \$$ANYSCALE_CLI_TOKEN or" >&2; \
		echo "~/.anyscale/credentials.json is exactly how a previous acceptance run" >&2; \
		echo "created real clouds in the wrong organization, silently." >&2; \
		echo "" >&2; \
		echo "Store the token -- use this form, it is the only one that keeps a" >&2; \
		echo "full-length token intact (the interactive -w prompt silently truncates" >&2; \
		echo "at 128 chars via readpassphrase(3); piping to stdin stores nothing," >&2; \
		echo "since security reads /dev/tty):" >&2; \
		echo "" >&2; \
		echo "  security add-generic-password -a \"\$$USER\" -s $(ACCTEST_TOKEN_SERVICE) -U -w \"\$$ANYSCALE_CLI_TOKEN\"" >&2; \
		echo "" >&2; \
		echo "Sourcing the value from a variable already in scope keeps the literal" >&2; \
		echo "token out of shell history; it is briefly visible in this user's own" >&2; \
		echo "process list, which is the accepted tradeoff for not truncating." >&2; \
		echo "" >&2; \
		exit 1; \
	fi; \
	echo "==> Acctest token resolved from Keychain (service: $(ACCTEST_TOKEN_SERVICE), $${#ANYSCALE_CLI_TOKEN} chars)"; \
	fi; \
	export ANYSCALE_CLI_TOKEN; \
	if [ $${#ANYSCALE_CLI_TOKEN} -eq 128 ]; then \
		echo "==> WARNING: token is exactly 128 chars, which is the readpassphrase(3)" >&2; \
		echo "==>          truncation length, not a natural token length. If auth fails" >&2; \
		echo "==>          with a 401, re-store it with the -w \"\$$VALUE\" argv form above." >&2; \
	fi;
endef

.PHONY: testacc
testacc: ## Run acceptance tests (requires TF_ACC=1; token from Keychain, fails closed)
	@echo "==> Running acceptance tests..."
	@$(resolve_acctest_token) \
	TF_ACC=1 $(GO) test ./internal/acctest/ -v -timeout 120m -parallel $(PARALLEL)

.PHONY: testacc-cover
testacc-cover: ## Run acceptance tests with coverage (token from Keychain, fails closed)
	@echo "==> Running acceptance tests with coverage..."
	@$(resolve_acctest_token) \
	TF_ACC=1 $(GO) test ./... -v -timeout 120m -parallel $(PARALLEL) -coverprofile=coverage.out -covermode=atomic
	$(GO) tool cover -html=coverage.out -o coverage.html
	@echo "==> Coverage report: coverage.html"

.PHONY: sweep
sweep: ## Run sweepers to clean up leaked test resources
	@echo "==> Running sweepers..."
	TF_ACC=1 ANYSCALE_TEST_REAL_CREDENTIALS=1 $(GO) test ./internal/acctest/ -v -timeout 50m -sweep=anyscale -sweep-run=

.PHONY: sweep-dry-run
sweep-dry-run: ## List what sweepers would delete without actually deleting
	@echo "==> Running sweepers in dry-run mode..."
	TF_ACC=1 ANYSCALE_TEST_REAL_CREDENTIALS=1 ANYSCALE_SWEEP_DRY_RUN=1 $(GO) test ./internal/acctest/ -v -timeout 50m -sweep=anyscale -sweep-run=

.PHONY: test-compile
test-compile: ## Verify tests compile without running
	@echo "==> Verifying test compilation..."
	$(GO) test -c ./... -o /dev/null

# ============================================================================
# LINT & FORMAT
# ============================================================================

.PHONY: lint
lint: ## Run golangci-lint
	@echo "==> Running linter..."
	@if command -v $(GOLANGCI_LINT) >/dev/null 2>&1; then \
		$(GOLANGCI_LINT) run ./...; \
	else \
		echo "golangci-lint not installed. Install with: brew install golangci-lint"; \
		exit 1; \
	fi

.PHONY: lint-fix
lint-fix: ## Run golangci-lint with auto-fix
	@echo "==> Running linter with auto-fix..."
	@if command -v $(GOLANGCI_LINT) >/dev/null 2>&1; then \
		$(GOLANGCI_LINT) run --fix ./...; \
	else \
		echo "golangci-lint not installed. Install with: brew install golangci-lint"; \
		exit 1; \
	fi

.PHONY: fmt
fmt: ## Format Go code
	@echo "==> Formatting code..."
	$(GO) fmt ./...
	@echo "==> Format complete"

.PHONY: vet
vet: ## Run go vet
	@echo "==> Running go vet..."
	$(GO) vet ./...

.PHONY: validate-examples
# Example dirs exempt from terraform init+validate, as `<dir>|<one-line reason>;` entries, e.g.
#   VALIDATE_EXAMPLES_SKIP += examples/resources/anyscale_foo|needs a file generated at apply time;
# Expected empty: every example should type-check against the provider schema.
VALIDATE_EXAMPLES_SKIP :=

# validate-examples depends on `build` and pins that binary itself (via its own TF_CLI_CONFIG_FILE
# dev_overrides, ignoring the caller's), so validate always checks this tree's provider schema.
validate-examples: build ## Validate every examples/ dir: terraform fmt, tflint, and terraform init+validate
	@echo "==> Checking terraform fmt across examples/..."
	@terraform fmt -check -recursive -diff examples/
	@echo "==> Running tflint (repo config) across every examples/ subdirectory with .tf files..."
	@fail=0; \
	for d in $$(find examples -name "*.tf" -exec dirname {} \; | sort -u); do \
		out=$$(cd "$$d" && tflint --config="$(CURDIR)/.tflint.hcl" 2>&1); \
		if [ -n "$$out" ]; then echo "--- tflint: $$d ---"; echo "$$out"; fail=1; fi; \
	done; \
	echo "==> Running terraform init + validate on every examples/ subdirectory with .tf files (mirrored to a temp dir; no credentials needed, no apply)..."; \
	VALIDATE_EXAMPLES_SKIP='$(VALIDATE_EXAMPLES_SKIP)' ./.github/scripts/validate-examples.sh "$(CURDIR)/$(BINARY_NAME)" || fail=1; \
	if [ $$fail -ne 0 ]; then echo "==> validate-examples FAILED - see output above"; exit 1; fi; \
	echo "==> validate-examples: all checks passed"

# ============================================================================
# DEPENDENCIES
# ============================================================================

.PHONY: tidy
tidy: ## Run go mod tidy
	@echo "==> Tidying dependencies..."
	$(GO) mod tidy
	@echo "==> Tidy complete"

.PHONY: deps
deps: ## Download dependencies
	@echo "==> Downloading dependencies..."
	$(GO) mod download
	@echo "==> Dependencies downloaded"

.PHONY: deps-update
deps-update: ## Update all dependencies
	@echo "==> Updating dependencies..."
	$(GO) get -u ./...
	$(GO) mod tidy
	@echo "==> Dependencies updated"

# ============================================================================
# DOCUMENTATION
# ============================================================================

.PHONY: docs
docs: ## Generate provider documentation
	@echo "==> Generating documentation..."
	$(TFPLUGINDOCS) generate --provider-name $(BINARY_NAME)

.PHONY: docs-validate
docs-validate: ## Validate provider documentation
	@echo "==> Validating documentation..."
	$(TFPLUGINDOCS) validate --provider-name $(BINARY_NAME)
	@echo "==> Checking example width..."
	@.github/scripts/check-example-width.sh $(EXAMPLE_WIDTH)
	@echo "==> Checking published prose with Vale..."
	@.github/scripts/check-doc-jargon.sh --self-test
	@.github/scripts/check-doc-jargon.sh

# ============================================================================
# CLEAN
# ============================================================================

.PHONY: clean
clean: ## Clean build artifacts
	@echo "==> Cleaning build artifacts..."
	rm -f $(BINARY_NAME)
	rm -rf $(BUILD_DIR)
	rm -f coverage.out coverage.html
	@echo "==> Clean complete"

.PHONY: clean-tests
clean-tests: ## Remove stale local test artifacts (binaries, example tfstate)
	@echo "==> Cleaning local test artifacts..."
	rm -f acctest.test provider.test
	find examples -maxdepth 2 -name 'terraform.tfstate*' -delete
	find examples -maxdepth 2 -name '.terraform.lock.hcl' -delete
	find examples -maxdepth 2 -type d -name '.terraform' -exec rm -rf {} +
	@echo "==> Clean complete"

# ============================================================================
# DEVELOPMENT HELPERS
# ============================================================================

.PHONY: dev
dev: clean build ## Clean and build for development
	@echo "==> Development build complete"

.PHONY: check
check: fmt vet lint test-compile ## Run all checks (fmt, vet, lint, test-compile)
	@echo "==> All checks passed"

.PHONY: ci
ci: deps check test ## Run CI pipeline (deps, check, test)
	@echo "==> CI pipeline complete"

# ============================================================================
# PRIMARY TERRAFORM TESTS - Efficient coverage of all provider variations
# ============================================================================
# These 6 tests efficiently cover all major variations:
#   - Cloud Providers: AWS, GCP
#   - Compute Stacks: VM, K8S
#   - Patterns: All-in-one (basic), Split (full)
#   - Features: EFS/MemoryDB (AWS), Filestore/Memorystore (GCP)
#
# Test Matrix:
#   aws-vm-basic  : AWS + VM + All-in-one pattern (simplest AWS)
#   aws-vm-full   : AWS + VM + Split pattern + EFS + MemoryDB
#   aws-eks-basic : AWS + K8S + kubernetes_config
#   gcp-vm-basic  : GCP + VM + All-in-one pattern (simplest GCP)
#   gcp-vm-full   : GCP + VM + Split pattern + Filestore + Memorystore
#   gcp-gke-basic : GCP + K8S + kubernetes_config
# ============================================================================

# Unique per run, so concurrent runs never collide on names: the GitHub Actions run ID, else the
# Buildkite build number and retry count, else the time and shell PID.
SCENARIO_SUFFIX = $${GITHUB_RUN_ID:-$${BUILDKITE_BUILD_NUMBER:+bk$${BUILDKITE_BUILD_NUMBER}-$${BUILDKITE_RETRY_COUNT:-0}}}; SUFFIX=$${SUFFIX:-$$(date +%s)-$$$$}

.PHONY: test-primary
test-primary: build ## Run primary test suite (6 tests covering all variations)
	@echo "==> Running primary test suite..."
	@echo "==> This covers: AWS/GCP, VM/K8S, All-in-one/Split patterns, all features"
	$(MAKE) test-aws-vm-basic
	$(MAKE) test-aws-vm-full
	$(MAKE) test-aws-eks-basic
	$(MAKE) test-gcp-vm-basic
	$(MAKE) test-gcp-vm-full
	$(MAKE) test-gcp-gke-basic
	@echo "==> Primary test suite completed"

.PHONY: test-primary-vm
test-primary-vm: build ## Run primary VM tests only (4 tests)
	@echo "==> Running primary VM tests..."
	$(MAKE) test-aws-vm-basic
	$(MAKE) test-aws-vm-full
	$(MAKE) test-gcp-vm-basic
	$(MAKE) test-gcp-vm-full
	@echo "==> Primary VM tests completed"

.PHONY: test-primary-k8s
test-primary-k8s: build ## Run primary K8S tests only (2 tests)
	@echo "==> Running primary K8S tests..."
	$(MAKE) test-aws-eks-basic
	$(MAKE) test-gcp-gke-basic
	@echo "==> Primary K8S tests completed"

.PHONY: test-primary-aws
test-primary-aws: build ## Run primary AWS tests only (3 tests)
	@echo "==> Running primary AWS tests..."
	$(MAKE) test-aws-vm-basic
	$(MAKE) test-aws-vm-full
	$(MAKE) test-aws-eks-basic
	@echo "==> Primary AWS tests completed"

.PHONY: test-primary-gcp
test-primary-gcp: build ## Run primary GCP tests only (3 tests)
	@echo "==> Running primary GCP tests..."
	$(MAKE) test-gcp-vm-basic
	$(MAKE) test-gcp-vm-full
	$(MAKE) test-gcp-gke-basic
	@echo "==> Primary GCP tests completed"

# ============================================================================
# TERRAFORM TESTING - AWS VM
# ============================================================================

.PHONY: test-aws-vm-basic
test-aws-vm-basic: build ## Test AWS VM basic (all-in-one pattern)
	@echo "==> Testing aws-vm-basic scenario..."
	@SUFFIX=$(SCENARIO_SUFFIX); \
	  export TF_VAR_cloud_name=tfacc-aws-vm-basic-$$SUFFIX; \
	  .github/scripts/scenario-test.sh $(BINARY_NAME) examples/aws-vm-basic $(BUILD_DIR)/aws-vm-basic-$$SUFFIX.tfstate

.PHONY: test-aws-vm-full
test-aws-vm-full: build ## Test AWS VM full (split pattern + EFS + MemoryDB)
	@echo "==> Testing aws-vm-full scenario..."
	@SUFFIX=$(SCENARIO_SUFFIX); \
	  export TF_VAR_cloud_name=tfacc-aws-vm-full-$$SUFFIX TF_VAR_common_prefix=avf-$$SUFFIX- TF_VAR_enable_efs=true TF_VAR_enable_memorydb=true TF_VAR_vpc_cidr_block=172.27.0.0/16 TF_VAR_vpc_public_subnets='["172.27.21.0/24","172.27.22.0/24","172.27.23.0/24"]'; \
	  .github/scripts/scenario-test.sh $(BINARY_NAME) examples/aws-vm $(BUILD_DIR)/aws-vm-full-$$SUFFIX.tfstate

.PHONY: apply-aws-vm-basic
apply-aws-vm-basic: build ## Apply AWS VM basic only (override SUFFIX=<id> to pair with destroy)
	@mkdir -p $(BUILD_DIR)
	cd examples/aws-vm-basic && terraform apply -auto-approve \
	  -state=$(CURDIR)/$(BUILD_DIR)/aws-vm-basic-$(SUFFIX).tfstate \
	  -var=cloud_name=tfacc-aws-vm-basic-$(SUFFIX)

.PHONY: apply-aws-vm-full
apply-aws-vm-full: build ## Apply AWS VM full only (override SUFFIX=<id> to pair with destroy)
	@mkdir -p $(BUILD_DIR)
	cd examples/aws-vm && terraform apply -auto-approve \
	  -state=$(CURDIR)/$(BUILD_DIR)/aws-vm-full-$(SUFFIX).tfstate \
	  -var="cloud_name=tfacc-aws-vm-full-$(SUFFIX)" \
	  -var="common_prefix=aws-vm-full-$(SUFFIX)-" \
	  -var="enable_efs=true" -var="enable_memorydb=true" \
	  -var="vpc_cidr_block=172.27.0.0/16" \
	  -var='vpc_public_subnets=["172.27.21.0/24", "172.27.22.0/24", "172.27.23.0/24"]'

.PHONY: destroy-aws-vm-basic
destroy-aws-vm-basic: ## Destroy AWS VM basic (must match SUFFIX used by apply)
	cd examples/aws-vm-basic && terraform destroy -auto-approve \
	  -state=$(CURDIR)/$(BUILD_DIR)/aws-vm-basic-$(SUFFIX).tfstate \
	  -var=cloud_name=tfacc-aws-vm-basic-$(SUFFIX)

.PHONY: destroy-aws-vm-full
destroy-aws-vm-full: ## Destroy AWS VM full (must match SUFFIX used by apply)
	cd examples/aws-vm && terraform destroy -auto-approve \
	  -state=$(CURDIR)/$(BUILD_DIR)/aws-vm-full-$(SUFFIX).tfstate \
	  -var="cloud_name=tfacc-aws-vm-full-$(SUFFIX)" \
	  -var="common_prefix=aws-vm-full-$(SUFFIX)-" \
	  -var="enable_efs=true" -var="enable_memorydb=true" \
	  -var="vpc_cidr_block=172.27.0.0/16" \
	  -var='vpc_public_subnets=["172.27.21.0/24", "172.27.22.0/24", "172.27.23.0/24"]'

# ============================================================================
# TERRAFORM TESTING - AWS EKS
# ============================================================================

.PHONY: test-aws-eks-basic
test-aws-eks-basic: build ## Test AWS EKS basic (K8S), including the Anyscale Operator install (second apply)
	@echo "==> Testing aws-eks-basic scenario..."
	@SUFFIX=$(SCENARIO_SUFFIX); \
	  test -f examples/aws-eks-basic/.charts/gateway-helm-1.8.2.tgz || \
	    { mkdir -p examples/aws-eks-basic/.charts && \
	      helm pull oci://docker.io/envoyproxy/gateway-helm --version 1.8.2 -d examples/aws-eks-basic/.charts; } || exit 1; \
	  export SCENARIO_SECOND_APPLY_VARS=install_gateway_resources=true; \
	  export TF_VAR_cloud_name=tfacc-aws-eks-basic-$$SUFFIX TF_VAR_eks_cluster_name=tfacc-eks-$$SUFFIX TF_VAR_tags='{"Environment":"test","workload":"tf-provider-e2e-test","Test":"true","Repo":"terraform-kubernetes-anyscale-foundation-modules","Example":"aws/eks-public"}'; \
	  .github/scripts/scenario-test.sh $(BINARY_NAME) examples/aws-eks-basic $(BUILD_DIR)/aws-eks-basic-$$SUFFIX.tfstate

.PHONY: apply-aws-eks-basic
apply-aws-eks-basic: build ## Apply AWS EKS basic only (override SUFFIX=<id> to pair with destroy)
	@mkdir -p $(BUILD_DIR)
	@printf '{"tags":{"Environment":"test","workload":"tf-provider-e2e-test","Test":"true","Repo":"terraform-kubernetes-anyscale-foundation-modules","Example":"aws/eks-public"}}' \
	  > $(BUILD_DIR)/aws-eks-basic-$(SUFFIX).tfvars.json
	cd examples/aws-eks-basic && terraform apply -auto-approve \
	  -state=$(CURDIR)/$(BUILD_DIR)/aws-eks-basic-$(SUFFIX).tfstate \
	  -var=cloud_name=tfacc-aws-eks-basic-$(SUFFIX) \
	  -var=eks_cluster_name=tfacc-eks-$(SUFFIX) \
	  -var-file=$(CURDIR)/$(BUILD_DIR)/aws-eks-basic-$(SUFFIX).tfvars.json

.PHONY: destroy-aws-eks-basic
destroy-aws-eks-basic: ## Destroy AWS EKS basic (must match SUFFIX used by apply)
	cd examples/aws-eks-basic && terraform destroy -auto-approve \
	  -state=$(CURDIR)/$(BUILD_DIR)/aws-eks-basic-$(SUFFIX).tfstate \
	  -var=cloud_name=tfacc-aws-eks-basic-$(SUFFIX) \
	  -var=eks_cluster_name=tfacc-eks-$(SUFFIX) \
	  -var-file=$(CURDIR)/$(BUILD_DIR)/aws-eks-basic-$(SUFFIX).tfvars.json

# ============================================================================
# TERRAFORM TESTING - GCP VM
# ============================================================================

.PHONY: test-gcp-vm-basic
test-gcp-vm-basic: build ## Test GCP VM basic (all-in-one pattern)
	@echo "==> Testing gcp-vm-basic scenario..."
	@SUFFIX=$(SCENARIO_SUFFIX); \
	  export TF_VAR_cloud_name=tfacc-gcp-vm-basic-$$SUFFIX; \
	  .github/scripts/scenario-test.sh $(BINARY_NAME) examples/gcp-vm-basic $(BUILD_DIR)/gcp-vm-basic-$$SUFFIX.tfstate

.PHONY: test-gcp-vm-full
test-gcp-vm-full: build ## Test GCP VM full (split pattern + Filestore + Memorystore)
	@echo "==> Testing gcp-vm-full scenario..."
	@SUFFIX=$(SCENARIO_SUFFIX); \
	  if command -v shasum >/dev/null 2>&1; then HASHER=shasum; \
	  elif command -v sha1sum >/dev/null 2>&1; then HASHER=sha1sum; \
	  elif command -v cksum >/dev/null 2>&1; then HASHER=cksum; \
	  else echo "error: could not derive a per-run prefix: need shasum, sha1sum or cksum on PATH" >&2; exit 1; fi; \
	  HASHOUT=$$(printf '%s' "$$SUFFIX" | $$HASHER) || { echo "error: $$HASHER failed while deriving a per-run prefix" >&2; exit 1; }; \
	  HASH=$$(printf '%s' "$$HASHOUT" | cut -d' ' -f1 | cut -c1-8); \
	  case "$$HASH" in ""|*[!0-9a-f]*) echo "error: $$HASHER gave no usable hash for the per-run prefix" >&2; exit 1;; esac; \
	  export TF_VAR_cloud_name=tfacc-gcp-vm-full-$$SUFFIX TF_VAR_common_prefix=gvf-$$HASH- TF_VAR_enable_filestore=true TF_VAR_enable_memorystore=true TF_VAR_vpc_public_subnet_cidr=10.103.0.0/16; \
	  .github/scripts/scenario-test.sh $(BINARY_NAME) examples/gcp-vm $(BUILD_DIR)/gcp-vm-full-$$SUFFIX.tfstate

.PHONY: apply-gcp-vm-basic
apply-gcp-vm-basic: build ## Apply GCP VM basic only (override SUFFIX=<id> to pair with destroy)
	@mkdir -p $(BUILD_DIR)
	cd examples/gcp-vm-basic && terraform apply -auto-approve \
	  -state=$(CURDIR)/$(BUILD_DIR)/gcp-vm-basic-$(SUFFIX).tfstate \
	  -var=cloud_name=tfacc-gcp-vm-basic-$(SUFFIX)

.PHONY: apply-gcp-vm-full
apply-gcp-vm-full: build ## Apply GCP VM full only (override SUFFIX=<id> to pair with destroy)
	@mkdir -p $(BUILD_DIR)
	cd examples/gcp-vm && terraform apply -auto-approve \
	  -state=$(CURDIR)/$(BUILD_DIR)/gcp-vm-full-$(SUFFIX).tfstate \
	  -var="cloud_name=tfacc-gcp-vm-full-$(SUFFIX)" \
	  -var="common_prefix=gcp-vm-full-$(SUFFIX)-" \
	  -var="enable_filestore=true" -var="enable_memorystore=true" \
	  -var="vpc_public_subnet_cidr=10.103.0.0/16"

.PHONY: destroy-gcp-vm-basic
destroy-gcp-vm-basic: ## Destroy GCP VM basic (must match SUFFIX used by apply)
	cd examples/gcp-vm-basic && terraform destroy -auto-approve \
	  -state=$(CURDIR)/$(BUILD_DIR)/gcp-vm-basic-$(SUFFIX).tfstate \
	  -var=cloud_name=tfacc-gcp-vm-basic-$(SUFFIX)

.PHONY: destroy-gcp-vm-full
destroy-gcp-vm-full: ## Destroy GCP VM full (must match SUFFIX used by apply)
	cd examples/gcp-vm && terraform destroy -auto-approve \
	  -state=$(CURDIR)/$(BUILD_DIR)/gcp-vm-full-$(SUFFIX).tfstate \
	  -var="cloud_name=tfacc-gcp-vm-full-$(SUFFIX)" \
	  -var="common_prefix=gcp-vm-full-$(SUFFIX)-" \
	  -var="enable_filestore=true" -var="enable_memorystore=true" \
	  -var="vpc_public_subnet_cidr=10.103.0.0/16"

# ============================================================================
# TERRAFORM TESTING - GCP GKE
# ============================================================================

.PHONY: test-gcp-gke-basic
test-gcp-gke-basic: build ## Test GCP GKE basic (K8S), including the Anyscale Operator install (second apply)
	@echo "==> Testing gcp-gke-basic scenario..."
	@SUFFIX=$(SCENARIO_SUFFIX); \
	  export SCENARIO_SECOND_APPLY_VARS=install_operator=true TF_VAR_cloud_name=tfacc-gcp-gke-basic-$$SUFFIX; \
	  .github/scripts/scenario-test.sh $(BINARY_NAME) examples/gcp-gke-basic $(BUILD_DIR)/gcp-gke-basic-$$SUFFIX.tfstate

.PHONY: apply-gcp-gke-basic
apply-gcp-gke-basic: build ## Apply GCP GKE basic only (override SUFFIX=<id> to pair with destroy)
	@mkdir -p $(BUILD_DIR)
	cd examples/gcp-gke-basic && terraform apply -auto-approve \
	  -state=$(CURDIR)/$(BUILD_DIR)/gcp-gke-basic-$(SUFFIX).tfstate \
	  -var=cloud_name=tfacc-gcp-gke-basic-$(SUFFIX)

.PHONY: destroy-gcp-gke-basic
destroy-gcp-gke-basic: ## Destroy GCP GKE basic (must match SUFFIX used by apply)
	cd examples/gcp-gke-basic && terraform destroy -auto-approve \
	  -state=$(CURDIR)/$(BUILD_DIR)/gcp-gke-basic-$(SUFFIX).tfstate \
	  -var=cloud_name=tfacc-gcp-gke-basic-$(SUFFIX)

# ============================================================================
# TERRAFORM TESTING - OTHER SCENARIOS
# ============================================================================

.PHONY: test-aws-vm-basic-resource
test-aws-vm-basic-resource: build ## Test AWS VM split pattern (empty cloud + anyscale_cloud_resource)
	@echo "==> Testing aws-vm-basic-resource scenario..."
	@SUFFIX=$(SCENARIO_SUFFIX); \
	  export TF_VAR_cloud_name=tfacc-aws-vm-basic-resource-$$SUFFIX TF_VAR_common_prefix=tfacc-avbr-$$SUFFIX-; \
	  .github/scripts/scenario-test.sh $(BINARY_NAME) examples/aws-vm-basic-resource $(BUILD_DIR)/aws-vm-basic-resource-$$SUFFIX.tfstate

.PHONY: test-kitchen-sink
test-kitchen-sink: build ## Test kitchen-sink (two clouds incl. EKS split pattern, projects, images, compute configs)
	@echo "==> Testing kitchen-sink scenario..."
	@SUFFIX=$(SCENARIO_SUFFIX); \
	  export TF_VAR_name_prefix=tfacc-ks-$$SUFFIX; \
	  .github/scripts/scenario-test.sh $(BINARY_NAME) examples/kitchen-sink $(BUILD_DIR)/kitchen-sink-$$SUFFIX.tfstate

.PHONY: test-container-image-compute-config
test-container-image-compute-config: build ## Test container image + compute config on an existing cloud (TF_VAR_cloud_id required)
	@echo "==> Testing container-image-compute-config scenario..."
	@test -n "$$TF_VAR_cloud_id" || { echo "TF_VAR_cloud_id must name an existing cloud for this scenario" >&2; exit 2; }
	@SUFFIX=$(SCENARIO_SUFFIX); \
	  export SCENARIO_NO_CLOUD=1 TF_VAR_image_name=tfacc-cicc-$$SUFFIX TF_VAR_compute_config_name=tfacc-cicc-$$SUFFIX; \
	  .github/scripts/scenario-test.sh $(BINARY_NAME) examples/container-image-compute-config $(BUILD_DIR)/container-image-compute-config-$$SUFFIX.tfstate

.PHONY: test-role-binding-workflow
test-role-binding-workflow: build ## Test the role-binding walkthrough on an existing cloud (TF_VAR_cloud_name required; converted org)
	@echo "==> Testing role_binding_workflow scenario..."
	@test -n "$$TF_VAR_cloud_name" || { echo "TF_VAR_cloud_name must name an existing cloud for this scenario" >&2; exit 2; }
	@SUFFIX=$(SCENARIO_SUFFIX); \
	  export SCENARIO_NO_CLOUD=1 TF_VAR_name_prefix=tfacc-rbw-$$SUFFIX; \
	  .github/scripts/scenario-test.sh $(BINARY_NAME) examples/resources/role_binding_workflow $(BUILD_DIR)/role-binding-workflow-$$SUFFIX.tfstate

.PHONY: test-azure-aks-basic
test-azure-aks-basic: build ## Test Azure AKS basic (K8S). Creates real Azure infra; refuses to run without ANYSCALE_TEST_AZURE_APPROVED=1
	@echo "==> Testing azure-aks-basic scenario..."
	@test "$$ANYSCALE_TEST_AZURE_APPROVED" = "1" || { echo "Real Azure infrastructure is not approved for testing. Set ANYSCALE_TEST_AZURE_APPROVED=1 only once it is." >&2; exit 2; }
	@SUFFIX=$(SCENARIO_SUFFIX); \
	  export TF_VAR_cloud_name=tfacc-azure-aks-basic-$$SUFFIX TF_VAR_aks_cluster_name=tfacc-aks-$$SUFFIX; \
	  .github/scripts/scenario-test.sh $(BINARY_NAME) examples/azure-aks-basic $(BUILD_DIR)/azure-aks-basic-$$SUFFIX.tfstate

# ============================================================================
# VERSION HELPERS
# ============================================================================

.PHONY: version
version: ## Show current version information
	@echo "Current Version Information:"
	@echo "  VERSION: $(VERSION)"
	@echo "  Git Tag: $(if $(GIT_TAG),$(GIT_TAG),none found)"
	@echo "  Git Version: $(if $(GIT_VERSION),$(GIT_VERSION),unknown)"
	@echo "  Commit: $(COMMIT)"
	@echo "  Build Date: $(BUILD_DATE)"

.PHONY: version-check
version-check: ## Check if version is set correctly (useful for CI)
	@if [ "$(VERSION)" = "0.0.1" ] && [ -z "$(GIT_TAG)" ]; then \
		echo "WARNING: No git tag found and VERSION is default (0.0.1)"; \
		echo "Consider cutting a release: make changelog-release VERSION=0.1.0"; \
		exit 1; \
	fi
	@echo "Version check passed: $(VERSION)"

# ============================================================================
# RELEASE
# ============================================================================

GORELEASER := goreleaser

.PHONY: release-check
release-check: ## Validate goreleaser configuration
	@echo "==> Validating goreleaser configuration..."
	@if command -v $(GORELEASER) >/dev/null 2>&1; then \
		$(GORELEASER) check; \
	else \
		echo "goreleaser not installed. Install with: brew install goreleaser"; \
		exit 1; \
	fi

.PHONY: release-snapshot
release-snapshot: ## Create a snapshot release (no publish, no tag required)
	@echo "==> Creating snapshot release..."
	@if command -v $(GORELEASER) >/dev/null 2>&1; then \
		$(GORELEASER) release --snapshot --clean; \
	else \
		echo "goreleaser not installed. Install with: brew install goreleaser"; \
		exit 1; \
	fi

.PHONY: release-dry-run
release-dry-run: ## Dry run release (validate everything without publishing)
	@echo "==> Running release dry-run..."
	@if command -v $(GORELEASER) >/dev/null 2>&1; then \
		$(GORELEASER) release --skip=publish --clean; \
	else \
		echo "goreleaser not installed. Install with: brew install goreleaser"; \
		exit 1; \
	fi

.PHONY: release
release: ## Create and publish a release (requires GPG_FINGERPRINT env var)
	@echo "==> Creating release..."
	@if [ -z "$(GPG_FINGERPRINT)" ]; then \
		echo "ERROR: GPG_FINGERPRINT environment variable is required"; \
		echo "Set it with: export GPG_FINGERPRINT=<your-gpg-key-fingerprint>"; \
		echo "Find your fingerprint with: gpg --list-secret-keys --keyid-format=long"; \
		exit 1; \
	fi
	@if command -v $(GORELEASER) >/dev/null 2>&1; then \
		$(GORELEASER) release --clean; \
	else \
		echo "goreleaser not installed. Install with: brew install goreleaser"; \
		exit 1; \
	fi

# ============================================================================
# CHANGELOG
# ============================================================================
# Fragment-based changelog automation. See RELEASING.md
# and tools/changelog-build/.

.PHONY: changelog-build
changelog-build: ## Fold .changelog/ fragments into Unreleased, or finalize a release with VERSION=x.y.z
	@if [ "$(origin VERSION)" = "command line" ] && [ "$(VERSION)" != "0.0.1" ]; then \
		go run ./tools/changelog-build -finalize $(VERSION); \
	else \
		go run ./tools/changelog-build; \
	fi

.PHONY: changelog-check
changelog-check: ## Validate .changelog/ fragments parse cleanly, without writing anything
	@go run ./tools/changelog-build -check

define require_semver_version
	@if [ "$(origin VERSION)" != "command line" ] || [ "$(VERSION)" = "0.0.1" ]; then \
		echo "ERROR: VERSION is required. Usage: make $(1) VERSION=0.1.0"; \
		exit 1; \
	fi
	@case "$(VERSION)" in \
		[0-9]*.[0-9]*.[0-9]*) ;; \
		*) echo "ERROR: VERSION must look like a semantic version, e.g. 0.2.0 (got: $(VERSION))"; exit 1 ;; \
	esac
endef

# ============================================================================
# TAGGING HELPERS
# ============================================================================
# `main` requires 1 approval + code-owner review + passing checks (branch
# protection; enforce_admins is off, so an admin token COULD push straight to
# main, but this deliberately doesn't rely on that). So finalizing the
# changelog and cutting the tag are two steps with a normal PR in between,
# same as every other change to main -- not one command that only works for
# whoever happens to have an admin bypass.

.PHONY: changelog-release
# Two shapes are accepted, both with every check intact:
#
#   - HEAD on main: the original path. It creates changelog/vX.Y.Z, then
#     returns to main at the end.
#   - HEAD already on changelog/vX.Y.Z, which is what an isolated worktree
#     looks like while main is checked out in the primary checkout (a worktree
#     cannot check main out, and `git checkout -b` is blocked there by the
#     same rule that protects the worktree). It skips both checkouts and
#     leaves HEAD on the branch.
#
# Both shapes fetch origin/main first and require HEAD to be exactly that
# fetched tip before finalizing, so the release PR holds the finalize commit
# and nothing else: a stale local main, a release branch cut from an older
# main, and a branch carrying any extra commit are all refused. The fetch uses
# an explicit refspec for the reason `make tag` gives below: a narrow
# remote.origin.fetch would leave origin/main stale and the tip check would
# pass against the wrong commit.
#
# There is deliberately no flag that skips a check. DRY_RUN=1 stops after the
# commit, before the push and `gh pr create`, and says so; it is for checking
# the finalized CHANGELOG.md, not for cutting a release.
#
# START_BRANCH is a target-specific variable rather than plain shell state
# because the final `git checkout` in the main shape has to return to the
# branch make started on, not to whatever the recipe leaves behind - the v0.1.2
# release hit an empty-pathspec checkout when that value was a shell variable
# set on an earlier recipe line (cosmetic only: every step before it had
# already succeeded).
changelog-release: START_BRANCH := $(shell git rev-parse --abbrev-ref HEAD)
changelog-release: ## Open a PR that finalizes CHANGELOG.md for a release (usage: make changelog-release VERSION=0.1.0)
	$(call require_semver_version,changelog-release)
	@set -e; \
	branch="changelog/v$(VERSION)"; \
	case "$(START_BRANCH)" in \
		main) create_branch=1 ;; \
		"$$branch") create_branch=0 ;; \
		*) \
			echo "ERROR: run 'make changelog-release' from main, or from a worktree already on $$branch (currently on $(START_BRANCH))."; \
			echo "       To set that up while main is checked out elsewhere:"; \
			echo "       git fetch origin main && git branch $$branch origin/main && git worktree add ../tfp-changelog $$branch"; \
			exit 1 ;; \
	esac; \
	git fetch --quiet origin '+refs/heads/main:refs/remotes/origin/main' || { \
		echo "ERROR: 'git fetch origin main' failed, so HEAD cannot be confirmed as the origin/main tip."; \
		echo "Nothing was finalized. Check network and credentials, then retry."; \
		exit 1; \
	}; \
	head_sha=$$(git rev-parse HEAD); \
	origin_main=$$(git rev-parse refs/remotes/origin/main); \
	if [ "$$head_sha" != "$$origin_main" ]; then \
		echo "ERROR: HEAD ($$head_sha) is not the freshly fetched origin/main tip ($$origin_main)."; \
		echo "       The release PR must hold the finalize commit and nothing else, so nothing was finalized"; \
		echo "       and nothing was discarded: HEAD has not moved."; \
		ahead=$$(git rev-list --count "refs/remotes/origin/main..HEAD"); \
		behind=$$(git rev-list --count "HEAD..refs/remotes/origin/main"); \
		if [ "$$create_branch" = 1 ]; then \
			if [ "$$ahead" = 0 ]; then \
				echo "       main is $$behind commit(s) behind origin/main."; \
				echo "       Bring it to the tip with a fast-forward, then retry."; \
			elif [ "$$behind" = 0 ]; then \
				echo "       main carries $$ahead commit(s) that origin/main does not have."; \
				echo "       Bring it to the tip without dropping anything, then retry."; \
			else \
				echo "       main has diverged: $$ahead commit(s) origin/main does not have, $$behind behind."; \
				echo "       Bring it to the tip without dropping anything, then retry."; \
			fi; \
		elif [ "$$ahead" = 0 ]; then \
			echo "       $$branch is $$behind commit(s) behind origin/main and holds none of its own."; \
			echo "       Recreate it at origin/main and retry."; \
		elif [ "$$behind" = 0 ]; then \
			echo "       $$branch carries $$ahead commit(s) that origin/main does not have."; \
			echo "       Keep them on another branch first, e.g. git branch <name>-keep HEAD, then"; \
			echo "       recreate the release branch at origin/main and retry."; \
		else \
			echo "       $$branch has diverged: $$ahead commit(s) origin/main does not have, $$behind behind."; \
			echo "       Keep them on another branch first, e.g. git branch <name>-keep HEAD, then"; \
			echo "       recreate the release branch at origin/main and retry."; \
		fi; \
		echo "       See 'Finalize the changelog' in RELEASING.md."; \
		exit 1; \
	fi; \
	if ! git diff --quiet || ! git diff --quiet --cached; then \
		echo "ERROR: working tree has uncommitted changes; commit or stash first"; \
		exit 1; \
	fi; \
	echo "==> Finalizing CHANGELOG.md for v$(VERSION)..."; \
	go run ./tools/changelog-build -finalize $(VERSION); \
	if [ "$$create_branch" = 1 ]; then git checkout -b "$$branch"; fi; \
	git add CHANGELOG.md .changelog; \
	git commit -m "chore: finalize CHANGELOG.md for v$(VERSION)"; \
	if [ "$(DRY_RUN)" = "1" ]; then \
		echo "==> DRY RUN: nothing pushed and no PR opened. $$branch holds the finalize commit;"; \
		echo "    delete it once you are off that branch with: git branch -D $$branch"; \
		exit 0; \
	fi; \
	git push origin "$$branch"; \
	gh pr create --title "chore: finalize CHANGELOG.md for v$(VERSION)" \
		--body "Mechanical: renames Unreleased to v$(VERSION) and dates it. Every entry in it already went through review as its own .changelog/ fragment PR; this just reorganizes them. Merge before running 'make tag VERSION=$(VERSION)'." \
		--base main; \
	if [ "$$create_branch" = 1 ]; then git checkout "$(START_BRANCH)"; fi; \
	echo "==> Get that PR reviewed and merged, THEN run: make tag VERSION=$(VERSION)"

.PHONY: tag
# Runs from a checkout of `main` OR from a clean worktree at a detached HEAD
# (a release should not need the maintainer's working tree emptied first). Both
# shapes are accepted only when HEAD is the freshly fetched `origin/main` tip:
# on branch main that is what catches a stale local main, and on a detached
# HEAD it is what makes the checkout provably the release commit. The fetch uses
# an explicit refspec because `git fetch origin main` with a narrow
# remote.origin.fetch only updates FETCH_HEAD, leaving a stale origin/main that
# would pass the check. The verified SHA is the one tagged, so a checkout cannot
# move between the check and `git tag`. Untracked files are deliberately allowed
# -- they are not part of the tagged commit.
tag: ## Create and push a release tag once CHANGELOG.md is finalized on main (usage: make tag VERSION=0.1.0)
	$(call require_semver_version,tag)
	@set -e; \
	git fetch --quiet origin '+refs/heads/main:refs/remotes/origin/main' || { \
		echo "ERROR: 'git fetch origin main' failed, so HEAD cannot be confirmed as the origin/main tip."; \
		echo "Nothing was tagged. Check network and credentials, then retry."; \
		exit 1; \
	}; \
	branch="$$(git rev-parse --abbrev-ref HEAD)"; \
	head="$$(git rev-parse HEAD)"; \
	tip="$$(git rev-parse refs/remotes/origin/main)"; \
	if [ "$$branch" != "main" ] && [ "$$branch" != "HEAD" ]; then \
		echo "ERROR: run 'make tag' from main or from a detached HEAD at origin/main (currently on '$$branch')."; \
		echo "Release worktree: git fetch origin main && git worktree add --detach <dir> origin/main && cd <dir> && make tag VERSION=$(VERSION)"; \
		exit 1; \
	fi; \
	if [ "$$head" != "$$tip" ]; then \
		echo "ERROR: HEAD ($$head) is not the origin/main tip ($$tip)."; \
		if [ "$$branch" = "main" ]; then \
			echo "Update main first: git pull --ff-only origin main"; \
		else \
			echo "Recreate the worktree at the current tip: git fetch origin main && git worktree add --detach <dir> origin/main"; \
		fi; \
		exit 1; \
	fi; \
	if ! git diff --quiet || ! git diff --quiet --cached; then \
		echo "ERROR: working tree has uncommitted changes; commit or stash first."; \
		echo "To tag without touching this checkout: git fetch origin main && git worktree add --detach <dir> origin/main && cd <dir> && make tag VERSION=$(VERSION)"; \
		exit 1; \
	fi; \
	if ! grep "^## \[" CHANGELOG.md | grep -qF "[$(VERSION)]"; then \
		echo "ERROR: CHANGELOG.md has no '## [$(VERSION)]' section at HEAD."; \
		echo "Run 'make changelog-release VERSION=$(VERSION)' and merge that PR first."; \
		exit 1; \
	fi; \
	leftover="$$(find .changelog -maxdepth 1 -name '*.txt' 2>/dev/null | head -1)"; \
	if [ -n "$$leftover" ]; then \
		echo "ERROR: .changelog/ still has an unconsumed fragment (e.g. $$leftover)."; \
		echo "It would silently roll into the NEXT release. Run 'make changelog-release VERSION=$(VERSION)' and merge that PR so all fragments are folded into CHANGELOG.md before tagging."; \
		exit 1; \
	fi; \
	echo "==> Creating tag v$(VERSION) at $$head..."; \
	git tag -a "v$(VERSION)" -m "Release v$(VERSION)" "$$head"; \
	echo "==> Pushing tag v$(VERSION)..."; \
	git push origin "v$(VERSION)"; \
	echo "==> Tag v$(VERSION) created and pushed"

.PHONY: tag-delete
tag-delete: ## Delete a release tag locally and remotely (usage: make tag-delete VERSION=0.1.0)
	@if [ -z "$(VERSION)" ] || [ "$(VERSION)" = "0.0.1" ]; then \
		echo "ERROR: VERSION is required. Usage: make tag-delete VERSION=0.1.0"; \
		exit 1; \
	fi
	@echo "==> Deleting tag v$(VERSION) locally..."
	-git tag -d "v$(VERSION)"
	@echo "==> Deleting tag v$(VERSION) remotely..."
	-git push origin --delete "v$(VERSION)"
	@echo "==> Tag v$(VERSION) deleted"

.PHONY: tag-list
tag-list: ## List all version tags
	@echo "==> Version tags:"
	@git tag -l "v*" --sort=-version:refname
