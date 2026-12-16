# Packaged RHOAI upgrade hooks

Jenkins runs the existing smoke gates and owns the platform upgrade. The E2E
image adds three opt-in invocations. Each selects one test from the
upgrade package. With no phase override the image uses the ordinary package list.

| `MCPLO_UPGRADE_PHASE` | Image argument | Test |
| --- | --- | --- |
| `pre` | `-profile=pre-upgrade` | `^TestPreUpgrade$` |
| `observe` | None | `^TestUpgradeAvailabilityObserver$` |
| `post` | `-profile=post-upgrade` | `^TestPostUpgrade$` |

For `observe`, set a unique `MCPLO_OBSERVER_ID` and use a separate foreground
container with no profile. Follow the [observer handshake](availability-observer.md)
to start the upgrade, request a final sample, and collect the observer result.

Use the same immutable image digest, disposable cluster, and unique
`UPGRADE_TEST_RUN_ID` for all three phases. Set `MCPLO_SOURCE_VERSION` and
`MCPLO_TARGET_VERSION` on each invocation. A major/minor request such as
`3.7` compares major and minor. A full semantic version also compares the
patch and prerelease. For example, `3.7` accepts `3.7.0-ea.1`, while `3.7.0`
requires the final release. Explicitly set a positive `E2E_PACKAGE_TIMEOUT` and
use `E2E_COUNT=1`. Pass the cluster credentials via `KUBECONFIG` and mount a
separate writable result directory for each phase. The default location
inside the container is `/artifacts/e2e-results` and can be configured with
`ARTIFACTS` and `E2E_RESULTS_DIR`.

For an authorized RHOAI 3.6 to 3.7 pilot, run the ordinary source gate, then
run `run_hook pre` with the following helper. After pre and observer readiness,
Jenkins performs its existing upgrade. Join the observer before running
`run_hook post`, then run the ordinary target gate. Use a 20-minute Go package timeout,
24-minute workload timeout, and 25-minute outer phase timeout for pre and
post. Preflight may use up to 10 minutes within the Go budget, which
reserves 30 seconds at the end for cleanup to start. Use a 70-minute
Go package timeout, 55-minute observer lifetime, and 3-minute join for
observe.

Before asking for a normal stop, Jenkins waits within its 40-minute upgrade
window for the upgrade step to return, the DSC phase to be Ready, and the
owned observer signal to report `targetReady="true"`. The observer keeps
sampling while the Go platform checks and the changed operator rollout
converge. Abort does not require target readiness. The final Go image
transition check still runs on the normal path.

```sh
# Set these to the approved immutable image, disposable cluster kubeconfig,
# unique attempt ID, and an absolute results directory writable by the image.
# IMAGE, PILOT_KUBECONFIG, RUN_ID, RESULT_ROOT

run_hook() {
    phase=$1
    mkdir -p "$RESULT_ROOT/$phase"
    podman run --rm \
        -v "$PILOT_KUBECONFIG:/kubeconfig:ro,Z" \
        -v "$RESULT_ROOT/$phase:/artifacts:Z" \
        -e KUBECONFIG=/kubeconfig \
        -e MCPLO_UPGRADE_PHASE="$phase" \
        -e UPGRADE_TEST_RUN_ID="$RUN_ID" \
        -e MCPLO_SOURCE_VERSION=3.6 \
        -e MCPLO_TARGET_VERSION=3.7 \
        -e E2E_COUNT=1 -e E2E_PACKAGE_TIMEOUT=20m \
        "$IMAGE" "-profile=$phase-upgrade"
}
```

The read-only preflight requires a singleton DataScienceCluster with MCPLO
Managed and ready, the cluster-scoped `MCPLifecycleOperator/default` API at
`v1alpha1`, and the platform ConfigMap in the discovered module manager
namespace. It compares the DSC release, committed module distribution and
platform release, and desired ConfigMap release to the requested phase.
The readiness condition must report the current DSC generation when it
includes a nonzero `observedGeneration`. Missing and zero values are
accepted for releases that omit it. The ConfigMap's `distribution.version`
key takes precedence. An empty value falls back to `platformVersion`.
The module's own release uses a separate version. The preflight lists
MCPServers through `v1beta1` before pre and through `v1beta1` and `v1` before
post. Keep MCPLO Managed throughout the lifecycle.
The packaged hooks skip the shared image warm-up. The cluster must be able to
pull the workload and probe images. Pre refuses an existing run namespace.

Archive `junit.xml`, `log.jsonl`, and container logs separately for each
phase. A successful dedicated phase report includes a passing test root
(`upgrade/TestPreUpgrade` or `upgrade/TestPostUpgrade`) and a passing
nested assessment under that root. The stable wrapper segments are
`/baseline_transition/` for pre and `/post-upgrade_checks/` for post.
The feature and assessment follow the wrapper. A passing parent alone
is insufficient. Successful pre also writes `mcplo-upgrade.json` with top-level
`namespace`, `namespaceUID`, and `runID`. The upstream
`mcp-upgrade-test-state` ConfigMap in that namespace remains the baseline
for post. Capture its workload identities and manager image before cleanup.
Check that post observed a changed manager image, verified the mutable
workload at three replicas, and removed the recorded namespace. A second
post with a fresh artifact mount must fail with missing state.

A failure before post validates the namespace and registers cleanup can
leave pre's fixtures in place. Preserve the logs and baseline for diagnosis.
Delete the disposable cluster or have the cluster owner verify the
namespace name, UID, run annotation, hash label and create token against
the original run before using a UID-preconditioned deletion. Start a fresh
complete lifecycle to retry after cleanup. Roll back by disabling the extra
Jenkins invocations first.
