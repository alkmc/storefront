# storefront

[![CI](https://github.com/alkmc/storefront/actions/workflows/ci.yaml/badge.svg)](https://github.com/alkmc/storefront/actions/workflows/ci.yaml)

A small shop backend written in Go. It manages a product catalog and takes orders, over both REST and gRPC.

I kept the features simple and spent the time on what usually goes wrong in this kind of system:

* two people buying the last item
* clients retrying requests
* dependencies going down

## What it does

* Never sells more than is in stock, even when orders come in at the same time
* Lets clients safely retry an order without placing it twice
* Publishes events to Kafka through a transactional outbox, so a broker outage doesn't lose them
* Keeps a separate view of stock and sales up to date from those events, counting each sale once
* Caches products in Valkey, but keeps working without it
* Only lets users see their own orders

Integration tests use Testcontainers to run against PostgreSQL, Valkey and Kafka, not mocks.
Run the unit tests with `make test`, or everything with `make integration`.

## Built with

Go, PostgreSQL, Valkey, Kafka, gRPC

## Running it

You'll need Docker and Go.

```bash
cp env/.env.example env/.env   # set AUTH_JWT_SECRET to at least 32 characters
make migrate-up
make up
```

The API listens on `localhost:8080` (REST) and `localhost:9090` (gRPC).
To check that it's up, list the products (there won't be any yet):

```bash
curl localhost:8080/v1/products
```

Get a token with `make token` to place orders, or with `make admin-token` to manage products.
Tokens last an hour. To renew one for the same user, run `make token SUB=<user id>`
or `make admin-token SUB=<user id>`.
There are sample requests in [`api/api.rest`](api/api.rest).

## How events flow

Every product change goes from the outbox to Kafka, and a second service, `event-consumer`, builds its own view of
stock and sales from there. An event may arrive twice or late, but each sale still counts once and old stock never
replaces newer. Events that can't be processed go to a dead-letter topic.

`make lag` shows how far behind the consumer is (needs [kaf](https://github.com/birdayz/kaf) 1.0+).

## Failure testing

Tested by stopping each dependency on a running system.  
No sale is lost or counted twice:

* **One of three Kafka brokers down:** orders are unaffected, but events are briefly delayed
* **Kafka fully down:** orders still succeed, and events wait in the outbox until Kafka is back
* **PostgreSQL down:** orders fail with a 503, cached products still load, and the consumer keeps retrying
* **Valkey down:** products load from PostgreSQL, but stock may be up to 5 minutes out of date once Valkey is back
