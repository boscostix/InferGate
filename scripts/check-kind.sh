#!/usr/bin/env bash
# Run only in a throwaway kind cluster. Never use the caller's kubeconfig.
set -euo pipefail
cd "$(dirname "$0")/.."
for tool in docker kind kubectl helm curl jq openssl; do
  command -v "$tool" >/dev/null || { echo "Missing $tool" >&2; exit 1; }
done

work=$(mktemp -d)
cluster="infergate-$(openssl rand -hex 6)"
image="infergate:$cluster"
export KUBECONFIG="$work/kubeconfig"
unset HELM_KUBECONTEXT HELM_KUBEAPISERVER HELM_KUBETOKEN HELM_NAMESPACE
cleanup() {
  if [[ -n ${forward:-} ]]; then
    kill "$forward" 2>/dev/null || true
    wait "$forward" 2>/dev/null || true
  fi
  if [[ -n ${created:-} ]]; then kind delete cluster --name "$cluster"; fi
  docker image rm "$image" >/dev/null 2>&1 || true
  rm -f "$work"/{kubeconfig,images.tar,mock.yaml,forward.log,events,reply}
  rmdir "$work"
}
trap cleanup EXIT

docker build -t "$image" .
docker image inspect redis:7.4-alpine >/dev/null 2>&1 || docker pull redis:7.4-alpine
kind create cluster --name "$cluster" --kubeconfig "$KUBECONFIG" --wait 120s
created=1
[[ $(kubectl config current-context) == "kind-$cluster" ]]
# Export only the node platform. Docker's multi-platform image index can
# also reference layers for architectures that have never been pulled.
platform=$(docker version --format '{{.Server.Os}}/{{.Server.Arch}}')
docker image save --platform="$platform" -o "$work/images.tar" "$image" redis:7.4-alpine
kind load image-archive "$work/images.tar" --name "$cluster"

# Standalone test dependencies. Slow the mock enough to observe a live drain.
kubectl create deployment redis --image=redis:7.4-alpine
kubectl expose deployment redis --port=6379
sed 's/^  tokens_per_second:.*/  tokens_per_second: 3/' configs/mock.example.yaml >"$work/mock.yaml"
kubectl create configmap mock-settings --from-file="$work/mock.yaml"
kubectl apply -f - <<YAML
apiVersion: v1
kind: Pod
metadata:
  name: mock
  labels:
    app: mock
spec:
  containers:
    - name: mock
      image: $image
      command: ["/app/mock-provider"]
      env:
        - {name: INFERGATE_MOCK_ADDR, value: "0.0.0.0:8081"}
        - {name: INFERGATE_MOCK_CONFIG, value: "/config/mock.yaml"}
      volumeMounts:
        - {name: settings, mountPath: /config, readOnly: true}
  volumes:
    - name: settings
      configMap:
        name: mock-settings
YAML
kubectl expose pod mock --port=8081
kubectl wait --for=condition=Ready pod/mock --timeout=90s
kubectl rollout status deployment/redis --timeout=90s

# Use manual scaling here so the smoke test works without Metrics Server.
helm install gateway deploy/helm/infergate --set image.tag="$cluster" \
  --set quota.rpm=2 --wait --timeout 120s
kubectl rollout status deployment/gateway --timeout=90s
kubectl get pdb/gateway hpa/gateway
selector=app.kubernetes.io/instance=gateway
pods() {
  kubectl get pod -l "$selector" -o json |
    jq -r '.items[] | select(.metadata.deletionTimestamp == null) | .metadata.name' | sort
}
[[ $(pods | wc -l) -eq 3 ]]
forward_pod() {
  kubectl port-forward --address 127.0.0.1 "pod/$1" :8080 >"$work/forward.log" 2>&1 &
  forward=$!
  for _ in {1..100}; do
    port=$(sed -n 's/^Forwarding from 127.0.0.1:\([0-9]*\) .*/\1/p' "$work/forward.log")
    if [[ -n $port ]]; then
      url="http://127.0.0.1:$port/v1/chat/completions"
      return
    fi
    sleep 0.1
  done
  cat "$work/forward.log" >&2
  exit 1
}

victim=$(pods | sed -n '1p')
forward_pod "$victim"
body='{"model":"auto","messages":[{"role":"user","content":"x"}],"max_tokens":1}'
curl -fsSN --max-time 35 "$url" -H 'Content-Type: application/json' \
  -d '{"model":"auto","messages":[{"role":"user","content":"x"}],"stream":true,"max_tokens":24}' >"$work/events" &
stream=$!
for _ in {1..100}; do
  if grep -q '"content"' "$work/events"; then break; fi
  sleep 0.1
done
grep -q '"content"' "$work/events"
if grep -q '\[DONE\]' "$work/events"; then
  echo "Stream completed before pod deletion" >&2
  exit 1
fi
kubectl delete pod "$victim" --wait=false
# Wait until service discovery excludes the terminating endpoint.
removed=false
for _ in {1..60}; do
  if kubectl get endpointslice -l kubernetes.io/service-name=gateway -o json |
    jq -e --arg pod "$victim" '[.items[].endpoints[] | select(.conditions.ready) | .targetRef.name] | length >= 2 and index($pod) == null' >/dev/null; then
    removed=true
    break
  fi
  sleep 0.2
done
[[ $removed == true ]] || { echo "Terminating pod remained a ready endpoint" >&2; exit 1; }
kubectl exec mock -- wget -T 5 -qO- --header='Content-Type: application/json' \
  --post-data="$body" http://gateway:8080/v1/chat/completions | jq -e '.usage.completion_tokens == 1'
wait "$stream"
[[ $(grep -c '"content"' "$work/events") -eq 24 ]]
grep -q '^data: \[DONE\]' "$work/events"
kill "$forward" 2>/dev/null || true
wait "$forward" 2>/dev/null || true
unset forward
echo 'Stream drained and a new completion succeeded through the Service.'
kubectl rollout status deployment/gateway --timeout=60s
before=$(pods)
kubectl scale deployment/gateway --replicas=4
kubectl rollout status deployment/gateway --timeout=60s
[[ $(pods | wc -l) -eq 4 ]]
added=$(comm -13 <(echo "$before") <(pods))
[[ -n $added && $added != *$'\n'* ]] || { echo "Expected one added pod" >&2; exit 1; }
forward_pod "$added"
code=$(curl -sS --max-time 8 -o "$work/reply" -w '%{http_code}' \
  "$url" -H 'Content-Type: application/json' -d "$body")
[[ $code == 429 ]] || { echo "Expected 429 on fourth replica, got $code" >&2; exit 1; }
jq -e '.error.type == "rate_limit_error"' "$work/reply"
echo 'Fourth replica enforced the same two-request budget.'

# Helm must preserve the scale set by an operator or autoscaler.
helm upgrade gateway deploy/helm/infergate --reuse-values --wait --timeout 90s
[[ $(kubectl get deployment gateway -o jsonpath='{.spec.replicas}') == 4 ]]
echo 'Helm upgrade preserved all four replicas.'
