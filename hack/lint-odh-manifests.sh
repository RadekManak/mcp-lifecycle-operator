#!/usr/bin/env bash
# Mirror the module operator's parent Kustomize overlay for image substitution.
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/.."
render_root="$(mktemp -d)"
trap 'rm -rf -- "$render_root"' EXIT
ln -s "$PWD/config/overlays/odh" "$render_root/base"
# The module operator supplies a published digest. This non-pullable,
# versioned placeholder exercises the same transform for static linting.
cat > "$render_root/kustomization.yaml" <<'EOF'
apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources:
- base
images:
- name: controller
  newName: example.invalid/mcp-lifecycle-operator
  newTag: v0.0.0-lint
EOF

bash ./hack/lint-manifests.sh odh config/overlays/odh/kustomization.yaml \
  sigs.k8s.io/kustomize/kustomize/v5@v5.7.1 build "$render_root"
