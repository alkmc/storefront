# Kubernetes manifests

Kustomize manifests for the three binaries in this repo:

* `migrate` - a Job that applies the database migrations
* `storefront` - the REST and gRPC API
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
docker build --build-arg BINARY=storefront -t storefront:dev .
docker build --build-arg BINARY=event-consumer -t event-consumer:dev .
```

The images are tagged `dev`.  
To pull them from a registry, override the name and tag with Kustomize `images`.

Each binary has its own PostgreSQL account.  
Before the first deploy, create the accounts: connect to the `storefront` database as a superuser
and run [`postgres/roles.sql`](../postgres/roles.sql) with `psql -v ON_ERROR_STOP=1`.  
It reads `PG_MIGRATOR_PASSWORD`, `PG_STOREFRONT_PASSWORD` and `PG_EVENT_CONSUMER_PASSWORD` from the environment.

Put `PG_MIGRATOR_PASSWORD`, `PG_STOREFRONT_PASSWORD`, `PG_EVENT_CONSUMER_PASSWORD`, `VALKEY_PASSWORD` and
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
kubectl apply -k k8s/storefront
kubectl apply -k k8s/event-consumer
kubectl port-forward service/storefront 8080:8080
```

## Good to know

* After changing the config, apply `k8s/base` again and run
  `kubectl rollout restart deployment storefront event-consumer` to pick it up.
* The `storefront` readiness probe doesn't check PostgreSQL, so pods that are already running keep receiving
  traffic while the database is down and cached products still load.
