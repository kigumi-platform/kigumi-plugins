# software-source-prometheus

Finds out which version of a database, a cache or a cluster runs, from the metrics you already collect in [Prometheus](https://prometheus.io). The [end-of-life](../end-of-life/README.md) plugin then tells for how long it is supported.

Use it for what you run but don't build, so it has no image that kigumi could read: a database on a server or in a cloud, or a Kubernetes cluster. The software of your own services comes from [their images](../registry/docs/software.md).

It only reads. Prometheus, Thanos, Mimir and others with the same API work.

## Quick start

1. Check that Prometheus has the version. Search it for one of the metrics [below](#ready-made), such as `pg_static`.
2. Look at the labels of the result. Find one that names the database, and one that tells whose it is:

   ```
   pg_static{namespace="payments", service="receipts-db", short_version="17.12.0"}
   ```

3. Add the plugin, with a rule that makes these labels from the entity:

   ```yaml
   plugins:
     - name: software-source-prometheus
       run: ./kigumi-plugins/software-source-prometheus/bin/software-source-prometheus
       config:
         servers:
           - id: prod
             url: https://prometheus.example.com
         entities:
           - match: {kinds: [resource], types: [database]}
             software: [postgresql, mysql]
             labels: {service: "{name}"}
             limits: {namespace: ["{spec.owner|name}"]}
   ```

4. Grant [the permissions](#permissions).

Now the resource `receipts-db`, owned by `group:default/payments`, runs PostgreSQL 17.12.

## Which software it finds

### Ready-made

| Name | Metric | From |
|---|---|---|
| `postgresql` | `pg_static` | [postgres_exporter](https://github.com/prometheus-community/postgres_exporter) |
| `mysql`, `mariadb` | `mysql_version_info` | [mysqld_exporter](https://github.com/prometheus/mysqld_exporter) |
| `redis`, `valkey` | `redis_instance_info` | [redis_exporter](https://github.com/oliver006/redis_exporter) |
| `kubernetes` | `kubernetes_build_info` | Kubernetes itself |

MySQL and MariaDB are told apart, whichever of the two you name. So are Redis and Valkey. Kubernetes in Amazon EKS and Google Kubernetes Engine gets the dates of that service.

### Your own queries

Any metric with the version in a label works. Add a query to `software`, then name it in a rule:

```yaml
software:
  - name: rabbitmq                     # as on endoflife.date
    query: rabbitmq_build_info
    versionLabel: rabbitmq_version
  - name: postgresql                   # PostgreSQL run by CloudNativePG
    query: cnpg_collector_postgres_version
    versionLabel: full
```

- **The name** is the one in the software's address on [endoflife.date](https://endoflife.date). For software of your own, give its [`SoftwareSupport`](../end-of-life/README.md#your-own-software) the package `pkg:generic/<name>`.
- **A name that has a query already** gets a second one. Both are used.
- **The query finds every instance** you have, not a single one. It runs once every 5 minutes, however many entities there are. If it sums, keep the labels that your rules use.

## Whose metrics they are

`entities` is a list of rules. The first one whose `match` selects the entity is used. `labels`, `limits` and `server` are [templates](../guides/expressions.md) of the entity's fields.

```yaml
entities:
  - match: {kinds: [instance], filter: 'spec.instanceOf.startsWith("resource:")'}
    server: "{spec.environment|name}"          # one Prometheus for each environment
    software: [postgresql, redis]
    labels: {service: "{spec.instanceOf|name}"}
    limits: {namespace: ["{spec.owner|name}", "shared-*"]}
  - match: {kinds: [resource], types: [kubernetes-cluster]}
    server: central
    software: [kubernetes]
    labels: {cluster: "{name}"}
    limits: {job: ["*"]}
```

A series is the entity's when it has all of the labels. If several have different versions, such as during an upgrade, all of them show, and the oldest one counts.

### An entity with other labels

Give them on the entity:

```yaml
metadata:
  annotations:
    kigumi/labels.software-source-prometheus: service=payments-legacy
```

- Labels you don't give stay as the rule has them. For several, put commas between.
- If you run the plugin under another name, the annotation ends in that name.
- The entity's page shows whether metrics were found.

### Limits

Teams choose their entities' names and annotations. Without a limit, a team could name an entity after another team's database and see its version.

So every rule has `limits`: labels with the values they can have. An annotation can't change them. Use a field the team can't choose freely, such as its owner. `["*"]` allows every value, which fits when everyone may see all versions.

## How fresh it is

A new version shows about 5 minutes after Prometheus has it.

- **If a database is off,** Prometheus has no metrics of it. Its last version stays for the [`maxAgeDays`](../end-of-life/README.md#configuration) of end-of-life.
- **If Prometheus is away,** the same is true. The condition `PrometheusReachable` has the reason.

## Permissions

| Who | Needs | On |
|---|---|---|
| This plugin | `catalog.entity.read` | The entities its rules select, and those that `labels`, `limits` and `server` name, such as the group in `spec.owner` |
| The end-of-life plugin | `software-source.software.read` | The entities its rules select |

With [permission-rbac](../permission-rbac/README.md):

```yaml
apiVersion: rbac.kigumi/v1
kind: Policy
metadata: {name: software-from-prometheus}
spec:
  rules:
    - effect: allow
      plugins: [software-source-prometheus]
      permissions: [catalog.entity.read]
      resources: {types: [catalog-entity], kinds: [resource, instance, group]}
    - effect: allow
      plugins: [end-of-life]
      permissions: [software-source.software.read]
      resources: {types: [catalog-entity], kinds: [resource, instance]}
```

If Prometheus asks for a credential, give the plugin one that can only query.

## Configuration

| Key | Default | Description |
|---|---|---|
| `secretsDir` | none | The directory with the tokens, one file each, such as a mounted Kubernetes Secret. Files are read on every use. Required when a server has a token. |
| `servers` | required | The Prometheus servers to read, up to 20 |
| `servers[].id` | required | The server's id: lowercase letters, digits and `-` |
| `servers[].title` | `Prometheus` | What people see. With several servers, the default has the id too. |
| `servers[].url` | required | Its address, with the path before `/api/v1` if it has one. Use `https` with a token: with `http`, it travels readable. |
| `servers[].caFile` | the system's | A PEM file with your private CA |
| `servers[].tenant` | none | The tenant to read in Mimir or Cortex, sent as `X-Scope-OrgID` |
| `servers[].read.source` | `none` | `none` or `token` |
| `servers[].read.token.file` | required for `token` | The file in `secretsDir` with the token |
| `servers[].read.token.username` | none | Set it if the server wants a user name and password. The file then has the password. |
| `software` | none | [Your own queries](#your-own-queries), up to 50 |
| `software[].name` | required | The software's short name |
| `software[].query` | required | The PromQL query |
| `software[].versionLabel` | required | The label with the version |
| `entities` | required | [Whose metrics they are](#whose-metrics-they-are), up to 50 rules |
| `entities[].match` | required | The entities the rule is for, an [entity selector](../../kigumi/docs/catalog-entities.md#entity-selectors) |
| `entities[].software` | required | What they can run: [ready-made](#ready-made) names or yours |
| `entities[].server` | the only one | The id of the server with their metrics. Required with several servers. |
| `entities[].labels` | none | The labels their metrics have |
| `entities[].limits` | required | [Labels the entity can't choose](#limits), each with a list of values. `*` stands for any characters. |

## Is it working?

The Status page shows these conditions:

| Condition | If it is false |
|---|---|
| `PrometheusReachable` | A server is away, or refuses the credential. The message has the reason. |
| `QueriesAnswered` | A query is wrong, or its result has no such version label. |
| `Watching` | Changes to entities can't be heard, such as while core restarts. |

If an entity shows nothing:

- **Its page tells that a field is empty,** such as `spec.owner`. If the entity has it, the plugin can't read what it names. Grant it [`catalog.entity.read`](#permissions) on groups.
- **Otherwise,** run the query in Prometheus and compare the labels with those its rule makes.

A new permission takes up to 10 minutes to show.

### Metrics

| Metric | Labels | Meaning |
|---|---|---|
| `software_source_prometheus_server_up` | `server` | 1 while the Prometheus answers |
| `software_source_prometheus_series` | `server`, `software` | Series with a version |
| `software_source_prometheus_last_read_timestamp_seconds` | `server` | When all versions were last read |
| `software_source_prometheus_entities` | `result` | Entities the rules select. `result` is `found`, `missing` (no metrics) or `unmatched` (a field the rule needs is empty, or the annotation can't be used). |

It also serves [the SDK's](../sdk/README.md#the-sdks-metrics).

## Development

```sh
make build
make test
```

`testdata/answers.json` has what a real Prometheus answered for each exporter. The tests use it.
