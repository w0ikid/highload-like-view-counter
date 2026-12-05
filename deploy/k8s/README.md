# SIS4: Kubernetes deployment (kind)

```sh
go install sigs.k8s.io/kind@latest
docker build -t highload-counters:sis4 .
kind create cluster --config deploy/k8s/kind.yaml
kind load docker-image highload-counters:sis4 --name counters

# metrics-server (HPA needs it); kind kubelets use self-signed certs
kubectl apply -f https://github.com/kubernetes-sigs/metrics-server/releases/download/v0.7.2/components.yaml
kubectl -n kube-system patch deploy metrics-server --type=json \
  -p='[{"op":"add","path":"/spec/template/spec/containers/0/args/-","value":"--kubelet-insecure-tls"}]'

kubectl apply -f deploy/k8s/00-namespace.yaml -f deploy/k8s/01-config.yaml \
  -f deploy/k8s/10-postgres.yaml -f deploy/k8s/11-redis.yaml -f deploy/k8s/12-kafka.yaml
kubectl -n counters wait --for=condition=ready pod -l 'app in (postgres,redis,kafka)' --timeout=300s
kubectl apply -f deploy/k8s/20-jobs.yaml        # migrate, topic (6 partitions), seed 10k posts
kubectl -n counters wait --for=condition=complete job --all --timeout=300s
kubectl apply -f deploy/k8s/30-api.yaml -f deploy/k8s/31-workers.yaml

curl -H 'X-User-ID: 1' 'localhost:18080/v1/counters?postIds=1,2'   # NodePort 30080
curl localhost:18080/debug/vars                                     # cache/kafka/breaker counters
```

| File | What |
|---|---|
| `10-postgres.yaml`, `11-redis.yaml`, `12-kafka.yaml` | StatefulSets with PVCs, Guaranteed QoS for PG/Redis |
| `20-jobs.yaml` | migrate, Kafka topic, seed |
| `30-api.yaml` | api Deployment (Burstable, probes, preStop, GOMAXPROCS=limit), NodePort Service, HPA 2..8 @ 70% CPU, PDB |
| `31-workers.yaml` | Kafka consumer (2 replicas, ≤ 6 partitions), flusher worker (singleton, Recreate) |

Load test: `python3 benchmarks/sis4/run.py NAME --peak 1500 [--chaos kafka|rollout]`.
