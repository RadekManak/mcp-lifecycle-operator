# Manifest lint profile registry for kube-linter.
#
# Include from the root Makefile (GNU Make):
#
#     include hack/lint-manifests.mk
#
# One explicit target per deployment context calls the generic engine
# (hack/lint-manifests.sh), which lints exactly one profile per
# invocation and never changes when profiles change. Targets are
# enumerated - not a pattern rule - so a mistyped profile name fails
# with "No rule to make target" instead of linting nothing.
#
# Profile names are lowercase alphanumeric segments with hyphens or
# underscores, optionally slash-separated (overlays/prod): CI validates
# this shape before using a profile name, so a name outside it fails
# the workflow instead of linting.
LINT_PROFILES := odh

.PHONY: lint-manifests print-lint-profiles

.PHONY: lint-manifests/odh
lint-manifests/odh:
	bash ./hack/lint-odh-manifests.sh

lint-manifests: ## Lint every manifest profile (all run; fails afterwards)
	@failed=0; for profile in $(LINT_PROFILES); do \
	  $(MAKE) --no-print-directory lint-manifests/$$profile || failed=1; done; exit $$failed

# CI discovers its matrix from this target: the workflow converts the
# output to a JSON matrix object. The contract - one plain profile per
# line, nothing else - is load-bearing.
print-lint-profiles: ## Print the lint profile list, one per line
	@printf '%s\n' $(LINT_PROFILES)
