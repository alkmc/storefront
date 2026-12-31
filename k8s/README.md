# Kubernetes manifests

Kustomize manifests for the three binaries in this repo:

* `migrate` - a Job that applies the database migrations
* `api-server` - the REST and gRPC API
* `event-consumer` - builds the stock and sales view from Kafka events

`base` holds the config and network policy that all three share.

PostgreSQL, Valkey and Kafka are not included.  
Set their addresses in [`base/configmap.yaml`](base/configmap.yaml).
Connections to PostgreSQL are encrypted, but the server certificate isn't checked.  
To check it too, set `PG_SSLMODE` to `verify-full`.  
If your server doesn't support TLS, set it to `disable`.

## Deploying

Build the images from the repo root and load them into your cluster:

```bash
docker build --build-arg BINARY=migrate -t migrate:dev .
docker build --build-arg BINARY=api-server -t api-server:dev .
docker build --build-arg BINARY=event-consumer -t event-consumer:dev .
```

The images are tagged `dev`.  
To pull them from a registry, override the name and tag with Kustomize `images`.

Each binary has its own PostgreSQL account.  
Before the first deploy, create the accounts: connect to the `storefront` database as a superuser
and run [`postgres/roles.sql`](../postgres/roles.sql) with `psql -v ON_ERROR_STOP=1`.  
It reads `PG_MIGRATOR_PASSWORD`, `PG_API_SERVER_PASSWORD` and `PG_EVENT_CONSUMER_PASSWORD` from the environment.

Put `PG_MIGRATOR_PASSWORD`, `PG_API_SERVER_PASSWORD`, `PG_EVENT_CONSUMER_PASSWORD`, `VALKEY_PASSWORD` and
`AUTH_JWT_SECRET` (at least 32 characters) in a `secrets.env` file outside the repo, then create the Secret in your
current namespace:

```bash
kubectl create secret generic storefront --from-env-file=<path>/secrets.env
```

Apply the shared config and network policy:

```bash
kubectl apply -k k8s/base
```

Run the migrations and check that they succeeded:

```bash
kubectl delete job migrate --ignore-not-found   # a finished Job doesn't run again
kubectl apply -k k8s/migrate
kubectl wait --for=condition=complete --timeout=1m job/migrate
kubectl logs job/migrate
```

If they failed, stop here. The Job and its logs are kept for a day. Otherwise deploy the apps:

```bash
kubectl apply -k k8s/api-server
kubectl apply -k k8s/event-consumer
kubectl port-forward service/api-server 8080:8080
```

## Good to know

* Kubernetes runs 2 to 3 `api-server` pods, depending on CPU load.
* Autoscaling needs [metrics-server](https://github.com/kubernetes-sigs/metrics-server) in the cluster.
* Each `api-server` pod opens up to 11 PostgreSQL connections.
* Old and new pods overlap during a rollout, so their connections add up.
* Check `max_connections` before raising `maxReplicas` or `PG_MAX_OPEN_CONNS`.
* To change the config, apply `k8s/base` again and restart the apps:
  `kubectl rollout restart deployment api-server event-consumer`.
* Running `api-server` pods stay ready when PostgreSQL is down, so cached products still load.
