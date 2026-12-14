# Verify scaling and stream draining with kind

Run `./scripts/check-kind.sh` at the repository root with Bash, Docker, kind, kubectl, Helm, OpenSSL, curl and jq. Docker must support `docker image save --platform`. The script creates a one-node cluster with a unique name and a private kubeconfig. It deletes that cluster and the temporary gateway image on exit.

The check uses an independent Redis deployment and a slow mock provider inside the test cluster. It needs no model credentials. The gateway chart uses a ClusterIP Service, three initial replicas, a CPU-based HorizontalPodAutoscaler and a PodDisruptionBudget. The test exercises the following sequence.

1. Open an SSE request directly against one gateway. Wait for content, then delete the pod before the response ends.
2. Wait for the terminating pod to leave the ready Service endpoints. Send a new completion through the Service while the original stream drains. Require a successful completion and a final `[DONE]` on the original stream.
3. Scale to four replicas, then send a request directly to the newly added pod. The previous two requests used the shared Redis allowance of two requests per minute. The new pod must return HTTP 429 before the next request unit refills.
4. Upgrade the Helm release with its existing settings and verify that the deployment keeps four replicas.

The stream lasts about eight seconds. The quota check has a 30-second window from the first admission. If a slow cluster exceeds that window, the token bucket can legitimately refill. Inspect the test output before diagnosing a quota error.

## Deployment notes

The test drives the scale change manually. A cluster that scales from CPU observations also needs the Kubernetes resource metrics API, typically supplied by Metrics Server. Verify the HPA has current CPU data before relying on automatic scaling.

Keep Redis and PostgreSQL independent of the gateway release. All replicas need the same quota policy and Redis primary. In tenant mode, supply the PostgreSQL connection and dedicated admin credential through a pre-existing Secret. The local test uses shared mock quotas and leaves tenant mode off.

Allow time for service endpoints to update and existing streams to finish before Kubernetes stops a pod. The chart's termination grace period includes a five-second pre-stop delay and the configured gateway drain timeout. A stream that lasts beyond the drain timeout can terminate without a final marker. Clients should treat that as an incomplete response.
