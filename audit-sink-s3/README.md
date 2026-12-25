# audit-sink-s3

Keeps a copy of [kigumi's audit log](../../kigumi/docs/operations/audit-sinks.md) in S3, or storage like it such as MinIO, Ceph or Cloudflare R2.

With the bucket's Object Lock, nobody can delete or change that copy until the time you set. In compliance mode not even the account's root can. So auditors have a copy that whoever runs kigumi can't rewrite.

## Quick start

1. Make the bucket with Object Lock on:

   ```sh
   aws s3api create-bucket --bucket acme-kigumi-audit --object-lock-enabled-for-bucket \
     --create-bucket-configuration LocationConstraint=eu-central-1
   ```

2. Configure the plugin and name it as a sink:

   ```yaml
   plugins:
     - name: audit-sink-s3
       run: ./kigumi-plugins/audit-sink-s3/bin/audit-sink-s3
       config:
         endpoint: https://s3.eu-central-1.amazonaws.com
         region: eu-central-1
         bucket: acme-kigumi-audit
         objectLock: { mode: compliance, retainDays: 2555 }   # seven years
         encryption: kms
   audit:
     sinks:
       - plugin: audit-sink-s3      # without this, the plugin gets no events
         batchWait: 1m              # fewer, bigger objects
         maxDelay: 30m
   ```

3. Give the plugin a role or keys that can put and read objects, but never delete them:
   - `s3:PutObject`, `s3:GetObject` and `s3:ListBucket`
   - `s3:PutObjectRetention` and `s3:GetBucketObjectLockConfiguration`, for `objectLock`
   - `s3:PutObjectLegalHold`, only for `legalHold`
   - `kms:GenerateDataKey` and `kms:Decrypt` on your key, only for `kmsKeyId`

4. Check that it works: `kigumi status` shows the condition `SinkReachable`. It is true when the last batch was stored, the bucket is there, and Object Lock is on if you asked for it.

| You want to | Read |
|---|---|
| Lock events for a time, or without an end | [Object Lock and legal holds](#object-lock-and-legal-holds) |
| Query events with Athena or a data lake | [Parquet](#parquet) |
| Send events to Amazon Security Lake | [Amazon Security Lake](#amazon-security-lake) |

## What it stores

Each batch is one object with one event per line, exactly as kigumi wrote it:

```
kigumi-audit/kigumi-0/2026/12/14/00000000000000000001-00000000000000000042.jsonl
<prefix>    <instance>/<yyyy>/<mm>/<dd>/<first>-<last>.jsonl
```

- **The day** is that of the batch's first event, in UTC.
- **The numbers** are the first and last event's. They have leading zeros, so names sort in order.
- **Metadata** repeats them: `kigumi-instance`, `kigumi-first` and `kigumi-last`.
- **The public keys** are at `<prefix><instance>/keys/<keyId>.pem`. With them, you can check the copy without kigumi.

### Which schema?

- **`schema: kigumi`,** the default, sends each event exactly as kigumi wrote it. `kigumi audit verify` checks the copy from its hashes and checkpoints. Use this for an archive.
- **`schema: ocsf`** sends [OCSF](../../kigumi/docs/audit-events.md#ocsf-output) events, for SIEMs and data lakes. Each holds the original whole under `unmapped.kigumi`, which `kigumi audit verify` can still check.

[Sending to a SIEM](../../kigumi/docs/operations/audit-sinks.md#sending-to-a-siem) has the settings for each product.

With `schema: ocsf`, objects end in `.ocsf.jsonl`.

## Object Lock and legal holds

**`objectLock`** locks each object, the public keys included, for `retainDays` from when it is stored.

| `mode` | Who can lift the lock early |
|---|---|
| `compliance` | Nobody. |
| `governance` | Those with `s3:BypassGovernanceRetention`. |

> [!WARNING]
> With `compliance`, you can't undo a mistake: the objects stay, and cost money, until the lock ends. Try your settings with a few days first.

**`legalHold: true`** puts every new object under an S3 legal hold. The hold keeps it, whatever its retention, until someone with `s3:PutObjectLegalHold` lifts it. Objects from before keep what they had.

This isn't one of [kigumi's legal holds](../../kigumi/docs/operations/audit.md#legal-holds) (`kigumi audit hold`), which cover the events of one matter. This sink doesn't apply those to objects. They stay as long as `objectLock` keeps them.

Both need Object Lock on the bucket, and the plugin checks that it is on.

## Credentials

Put the keys in files, and name them in `accessKeyFile` and `secretKeyFile`. They are read for each request, so new keys need no restart.

Without them, the plugin uses the AWS environment (`AWS_ACCESS_KEY_ID`, or `AWS_WEB_IDENTITY_TOKEN_FILE` as on EKS), or else the instance's role.

## If the storage fails

kigumi sends the same events again until the storage takes them, so none is skipped.

A batch sent again can start or end elsewhere than before, so two objects can hold the same events. Events with the same instance and seq are the same event. Deduplicate on them when you read the objects.

**Set `batchWait` on the sink.** Without it, a quiet system stores about one object per event. Each costs a request, and a locked one can't be cleaned up.

## Parquet

With `format: parquet`, events are stored as [OCSF](../../kigumi/docs/audit-events.md#ocsf-output) events in Apache Parquet, for Athena and data lakes:

```
kigumi-audit/authentication/eventDay=20261219/kigumi-0-00000000000000000001-00000000000000000042.parquet
<prefix>    <class>/eventDay=<yyyymmdd>/<instance>-<first>-<last>.parquet
```

- **Tables:** each class is one table, with `eventDay` as its partition. A batch becomes one object per class and day, in UTC.
- **Columns** are the same in every object of a class. `integer` is INT32. `long` and `time`, in milliseconds since 1970, are INT64.
- **The original event** is in `unmapped['kigumi']`. `unmapped` is a map of strings.
- **Layout:** rows sorted by time, zstd, pages of at most 1 MB, one row group.

To check a copy, write `unmapped['kigumi']` of each row to a file, one per line, and run `kigumi audit verify` on it. The public keys are stored as with JSON lines.

## Amazon Security Lake

Security Lake takes events from outside AWS as custom sources: OCSF events in Parquet, one class per source. With `securityLake`, the plugin writes each class to its source, with that source's provider role.

1. **Add three custom sources** in Security Lake, one per class kigumi writes. As its provider identity, give each the account kigumi runs in and an external ID. Use the same ID for all three:

   ```sh
   for s in authentication:AUTHENTICATION account-change:ACCOUNT_CHANGE api-activity:API_ACTIVITY; do
     aws securitylake create-custom-log-source --source-name "kigumi-${s%%:*}" --event-classes "${s##*:}" \
       --configuration '{"crawlerConfiguration":{"roleArn":"arn:aws:iam::111122223333:role/kigumi-lake-crawler"},
                         "providerIdentity":{"principal":"444455556666","externalId":"kigumi-audit"}}'
   done
   ```

   Security Lake makes a provider role for each, `AmazonSecurityLake-Provider-<source>-<region>`, and shows each source's location.
2. **Let kigumi assume them:** allow `sts:AssumeRole` on the three roles to the identity the plugin runs as, such as its EKS service account's role.
3. **Configure the plugin:**

   ```yaml
   plugins:
     - name: audit-sink-security-lake
       run: ./kigumi-plugins/audit-sink-s3/bin/audit-sink-s3
       config:
         endpoint: https://s3.eu-central-1.amazonaws.com
         region: eu-central-1
         bucket: aws-security-data-lake-eu-central-1-o7rwf0q3
         securityLake:
           externalId: kigumi-audit
           sources:
             authentication: { name: kigumi-authentication, roleArn: arn:aws:iam::111122223333:role/AmazonSecurityLake-Provider-kigumi-authentication-eu-central-1 }
             account_change: { name: kigumi-account-change, roleArn: arn:aws:iam::111122223333:role/AmazonSecurityLake-Provider-kigumi-account-change-eu-central-1 }
             api_activity:   { name: kigumi-api-activity,   roleArn: arn:aws:iam::111122223333:role/AmazonSecurityLake-Provider-kigumi-api-activity-eu-central-1 }
   audit:
     sinks:
       - plugin: audit-sink-security-lake
         batchWait: 5m      # Security Lake wants files 5 minutes to a day apart
   ```

### What it writes

Objects go where Security Lake wants them:

```
ext/<source>/region=<region>/accountId=<accountId>/eventDay=<yyyymmdd>/kigumi-<instance>-<first>-<last>.parquet
```

- **If a source's location differs,** set it as `location`.
- **Roles** are assumed with the external ID, and renewed before they expire. A role that can't be assumed makes `SinkReachable` false, and kigumi sends the events again later.
- **The public keys aren't stored,** because nothing is written outside the sources. Keep your own copy.
- **To query,** use the tables Security Lake's crawler makes, one per source. In Athena, `unmapped['kigumi']` is the original event, which `kigumi audit verify` can check.

**Keep an archive too.** Run the plugin a second time, under another name, to a bucket with Object Lock.

## Configuration

| Key | Default | Description |
|---|---|---|
| `endpoint` | `https://s3.amazonaws.com` | The storage's URL, such as `https://s3.eu-central-1.amazonaws.com`. `http` works only to a loopback address. |
| `region` | asked of the storage | The bucket's region, such as `eu-central-1`. |
| `bucket` | required | The bucket to store events in. |
| `prefix` | `kigumi-audit/` | Put before every object's name. |
| `pathStyle` | `false` | Put the bucket in the path (`https://host/bucket/...`) and not in the host name. Many S3-compatible stores need this. |
| `accessKeyFile` | | A file with the access key id. Needs `secretKeyFile`. See [Credentials](#credentials). |
| `secretKeyFile` | | A file with the secret access key, such as a mounted secret. |
| `objectLock` | | Lock each object. Needs `mode` and `retainDays`. See [Object Lock](#object-lock-and-legal-holds). |
| `objectLock.mode` | | `compliance` or `governance`. |
| `objectLock.retainDays` | | Days to lock each object, 1 to 36500. |
| `legalHold` | `false` | Put each new object under an [S3 legal hold](#object-lock-and-legal-holds). |
| `encryption` | `none` | Encryption by the storage: `none` leaves it to the bucket's default, `s3` is SSE-S3, `kms` is SSE-KMS. |
| `kmsKeyId` | the account's S3 key | The key for `encryption: kms`. |
| `caFile` | the system's | A PEM file of the certificate authorities to trust for the endpoint. |
| `format` | `jsonl` | `jsonl`, or `parquet` for [Parquet](#parquet) with OCSF events. |
| `schema` | `kigumi` | `kigumi`: events as kigumi wrote them. `ocsf`: [OCSF](../../kigumi/docs/audit-events.md#ocsf-output) 1.1.0 events. See [Which schema?](#which-schema). It is always `ocsf` with `parquet` or `securityLake`. |
| `securityLake` | | Write to [Amazon Security Lake](#amazon-security-lake), always as OCSF in Parquet. Needs `region`. You can't combine it with `prefix`, `objectLock` or `legalHold`. |
| `securityLake.accountId` | `external` | The AWS account the events are about, or `external` for events from outside AWS. |
| `securityLake.externalId` | required | The external ID you gave the custom sources. |
| `securityLake.stsEndpoint` | `https://sts.<region>.amazonaws.com` | Where roles are assumed. |
| `securityLake.sources` | required | The source of each class: `authentication`, `account_change` and `api_activity`. Each has a `name`, a `roleArn`, and a `location` (`s3://<bucket>/<path>/`) if it isn't `ext/<name>/` in `bucket`. |

## Development

```sh
make build
make test
```

`TestRealStore` runs against a real store. It needs these in the environment: `AUDIT_SINK_S3_ENDPOINT`, `AUDIT_SINK_S3_REGION`, `AUDIT_SINK_S3_BUCKET`, `AUDIT_SINK_S3_ACCESS_KEY` and `AUDIT_SINK_S3_SECRET_KEY`. It makes the bucket with Object Lock on if it isn't there. It puts a batch under `kigumi-test/`, locked for a day in governance mode. Then it checks that the store has the lock and refuses to delete the batch.

Without a cloud account, run it against [Versity S3 Gateway](https://github.com/versity/versitygw) (Apache-2.0), which serves S3 with Object Lock from a directory:

```sh
docker run -d --name s3test -p 127.0.0.1:7070:7070 \
  -e ROOT_ACCESS_KEY=testroot -e ROOT_SECRET_KEY=testroot-secret \
  --entrypoint sh docker.io/versity/versitygw:v1.12.0 \
  -c 'mkdir -p /tmp/data /tmp/vers && exec versitygw posix --versioning-dir /tmp/vers /tmp/data'

AUDIT_SINK_S3_ENDPOINT=http://127.0.0.1:7070 AUDIT_SINK_S3_REGION=us-east-1 \
AUDIT_SINK_S3_BUCKET=kigumi-audit-test AUDIT_SINK_S3_ACCESS_KEY=testroot \
AUDIT_SINK_S3_SECRET_KEY=testroot-secret go test -run TestRealStore -v .

docker rm -f s3test
```

Podman works the same, `podman` in place of `docker`. Before relying on a store in production, run it once against that store, such as a throwaway AWS S3 or R2 bucket.
