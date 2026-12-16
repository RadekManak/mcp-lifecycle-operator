# Observe MCPServer availability during a split upgrade

The observer samples the stable MCPServer saved by pre. Each sample
checks the original resource identities and sends a real MCP initialize request
through the workload Service from one in-cluster probe. The observer verifies
the saved source operator image before readiness. It checks the target release
and the changed, settled operator image during sampling and again after the
final sample.

## Invocation

Run the packaged `upgrade` test from the same digest as pre and post with
`MCPLO_UPGRADE_PHASE=observe` and no profile. The runner supplies
`-test.run=^TestUpgradeAvailabilityObserver$`. Set `E2E_COUNT=1` and
`E2E_PACKAGE_TIMEOUT=70m` for the observer. The pre and post phases each use a
20-minute Go package, 24-minute workload, and 25-minute outer phase budget. Pass the
same nonempty `UPGRADE_TEST_RUN_ID`, `MCPLO_SOURCE_VERSION`, and
`MCPLO_TARGET_VERSION` as pre and post. Generate a unique nonempty
`MCPLO_OBSERVER_ID` for the observer invocation.

The observer needs permissions to get its Namespace and the saved state
ConfigMap, create/get/update its coordination ConfigMap, create/get/delete its
probe Pod, and use the Pod exec subresource (get/create). It also needs the
read and list access used by the upstream workload and operator image checks,
and the DSC, MCPLO module, and configuration reads used by packaged post.
Jenkins needs get/patch access to the coordination ConfigMap. Keep the
observer attached to a supervised branch and forward cancellation to the test
process when possible.

## Jenkins handshake

The observer creates `mcplo-availability` in the verified test namespace
reported by pre. An existing ConfigMap rejects a second observer. Use a fresh
run ID and a fresh baseline for every retry.

| String data key | Writer | Meaning |
| --- | --- | --- |
| `runID`, `namespaceUID`, `observerID` | Observer at creation | Match all three values against the expected invocation. |
| `ready` | Observer | Initially `false`. Set to `true` only after the initial sample succeeds. |
| `targetReady` | Observer | Initially `false`. Set to `true` after the target passes the shared Go platform checks and the changed operator image has settled. |
| `stopRequested` | Jenkins after creation | Initially `false`. Set to `true` once when the upgrade completes or aborts. |
| `aborted` | Jenkins after creation | Initially `false`. Set to `true` in the same patch as an abort stop. |
| `finished` | Observer | Initially `false`. Set to `true` after probe cleanup. Join the process to get the result. |

1. Wait up to the startup budget of four minutes plus container startup time
   for matching identities and `ready=true`, `stopRequested=false`,
   `aborted=false`, and `finished=false`. Pin the first matching
   ConfigMap UID. Fail early if the observer exits.
2. Start the existing upgrade. Within the 40-minute upgrade window, wait for the
   upgrade step to return, DSC phase Ready, and `targetReady=true` for the same
   ConfigMap identity. Then patch `data.stopRequested` to the string `true`.
   Test `targetReady` in the normal-stop patch. On failure patch
   `data.stopRequested` and `data.aborted` to the string `true` atomically.
   Abort requires only the identity checks.
   Use a JSON Patch with `test` operations for the ConfigMap UID and the three
   data identities so a signal cannot land on a replacement. Leave
   observer-owned fields out of the patch. For example, with `payload`
   containing the checked identity values:

   ```bash
   kubectl -n "$namespace" patch configmap mcplo-availability --type=json -p "$payload"
   ```

   The normal-stop patch has this shape:

   ```json
   [
     {"op":"test","path":"/metadata/uid","value":"configmap-uid"},
     {"op":"test","path":"/data/runID","value":"run-123"},
     {"op":"test","path":"/data/namespaceUID","value":"namespace-uid"},
     {"op":"test","path":"/data/observerID","value":"observer-456"},
     {"op":"test","path":"/data/ready","value":"true"},
     {"op":"test","path":"/data/targetReady","value":"true"},
     {"op":"test","path":"/data/finished","value":"false"},
     {"op":"test","path":"/data/aborted","value":"false"},
     {"op":"add","path":"/data/stopRequested","value":"true"}
   ]
   ```

3. Join the observer before post can delete the namespace. Allow up to three
   minutes after the stop patch for an in-flight sample, the final sample,
   operator verification, and UID-guarded probe cleanup. Cleanup retries transient
   API failures within its budget and verifies the original Pod has gone.
   After a successful upgrade, require confirmed normal shutdown before post.
   Run post even if a sample failed, and keep that failure in the pilot result.
   Preserve the original upgrade error on abort. The observer has a 55-minute work
   budget, shortened when necessary to leave 45 seconds for cleanup before the
   Go test deadline. On forced termination, dispose of the isolated cluster or
   use the existing verified owned-namespace recovery procedure.

## Evidence

Archive the observer's own `junit.xml` and `log.jsonl` using the existing
component name and a unique results mount. Archive
`availability-summary.json` from the runner-provided results directory. The
summary is also logged in JSON. Sample events record UTC start/end times and
whether each sample is initial, periodic, or final.

The configured cadence is one second, with a 30-second deadline per sample.
Samples run serially while target convergence checks run independently. A
start-to-start gap above 37 seconds fails the sample. The limit budgets 30
seconds for the preceding sample, two cadence intervals, and up to five seconds
for readiness publication or a stop-signal read. Sample failures remain
sticky regardless of signal latency. The summary records attempted samples, failed samples,
first start, last end, largest start gap, and p95 sample duration. Use Jenkins
timestamps to confirm readiness preceded the upgrade, periodic samples landed
inside it, and the final sample followed target readiness. These are sampled
observations.

For the live pilot, exercise one successful 3.6-to-3.7 transition on an
isolated TestOps run. On a disposable Kind fixture, repeat with an interruption
to the stable test workload after readiness, then restore service and request
stop. Require the observer to fail even after recovery. Exercise cancellation
and verify the dedicated probe is gone before post. Compare p95 and largest
gap against the upstream `StableAvailabilityCheck` on the same disposable
endpoint. Keep the pilot disabled until the packaged observer and Jenkins
handshake have live coverage.
