# Manifest linting

Run `make lint-manifests` from the repository root with Go, GNU Make, Bash, and jq. The command renders and checks the `odh` profile, and fails on findings or tool errors. GitHub Actions uses the same profile on pull requests to `main`.

The profile covers the rendered resources from `config/overlays/odh` and its inputs. This is the overlay the MCP Lifecycle Module Operator selects when it builds the operand installer. Standalone overlays such as `manager-debug`, `e2e-restricted`, `coverage`, `default-with-webhook`, and `storage-migration`, along with samples and test data, are outside that installer.

The lint renderer uses a versioned placeholder on `example.invalid` in place of `controller:latest`, using the same parent-overlay image transform that the module operator uses to insert a published digest. This keeps the tag check active for all rendered containers. The profile does not validate whether the published image exists or whether its digest matches a particular build.

The manager ClusterRoleBinding carries two check-specific exceptions. The manager reads referenced Secrets for configuration and TLS and creates workload Deployments for MCPServer resources. Kube-linter includes Deployment creation in its Pod-creation check. Delete the corresponding binding annotation to restore the signal for that object when the grant is no longer needed. The ODH health-port patch can be removed once the upstream manager declares port 8081 and that change is synced down.

The lint covers static manifests. Admission, runtime-created workloads and their effective permissions are outside its scope. The pinned tools are Kustomize v5.7.1 (matching the repository), kube-linter v0.8.3, and yq v4.54.3. The CEL controls can be rerun with `bash test/kube-linter/custom-checks.sh`.
